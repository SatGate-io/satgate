package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestUpstreamReplyEnvelopeMembers(t *testing.T) {
	const exactVersion = `"jsonrpc":"2.0"`
	const exactError = `,"error":{"code":-32602,"message":"fixture"}`
	for _, tc := range []struct {
		name, version, body string
		want                bool
	}{
		{"exact", exactVersion, exactError, true},
		{"escaped-name-and-value", `"json\u0072pc":"2\u002e0"`, exactError, true},
		{"uppercase-version", `"JSONRPC":"2.0"`, exactError, false},
		{"mixed-case-version", `"Jsonrpc":"2.0"`, exactError, false},
		{"missing-version", `"other":null`, exactError, false},
		{"wrong-version", `"jsonrpc":"1.0"`, exactError, false},
		{"uppercase-error", exactVersion, strings.Replace(exactError, `"error"`, `"ERROR"`, 1), false},
		{"mixed-case-error", exactVersion, strings.Replace(exactError, `"error"`, `"Error"`, 1), false},
		{"conflicting-version-alias", exactVersion + `,"JSONRPC":"2.0"`, exactError, false},
		{"conflicting-error-alias", exactVersion, exactError + `,"ERROR":{"code":-32601}`, false},
		{"result", exactVersion, exactError + `,"result":{}`, false},
		{"odd-case-result", exactVersion, exactError + `,"RESULT":null`, false},
		{"success", exactVersion, `,"result":{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertUpstreamReplyMembers(t, "{"+tc.version+`,"id":1`+tc.body+"}", tc.want)
		})
	}
}

func TestUpstreamReplyRepeatedMembers(t *testing.T) {
	const version = `"jsonrpc":"2.0"`
	const oldVersion = `"jsonrpc":"1.0"`
	const rpcError = `"error":{"code":-32602,"message":"fixture"}`
	const internalError = `"error":{"code":-32603}`
	for _, tc := range []struct {
		name, fields string
		want         bool
	}{
		{"version-conflict-forward", oldVersion + "," + version + "," + rpcError, false},
		{"version-conflict-reverse", version + "," + oldVersion + "," + rpcError, false},
		{"error-conflict-forward", version + "," + internalError + "," + rpcError, false},
		{"error-conflict-reverse", version + "," + rpcError + "," + internalError, false},
		{"identical-version", version + "," + version + "," + rpcError, false},
		{"identical-error", version + "," + rpcError + "," + rpcError, false},
		{"escaped-version-repeat", version + `,"json\u0072pc":"2.0",` + rpcError, false},
		{"escaped-error-repeat", version + "," + rpcError + `,"\u0065rror":{"code":-32602}`, false},
		{"nested-repeats", `"extension":[{"jsonrpc":"1.0","jsonrpc":null,"error":{},"error":{},"result":true},[1,-2.5e3,null,false],"} ], \"error\": {}, \\"] , ` + version + "," + rpcError, true},
		{"string-before-repeat", version + `,"extension":"} ] \\\" \"jsonrpc\":\"2.0\"",` + version + "," + rpcError, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertUpstreamReplyMembers(t, ` { "id" : 1, `+tc.fields+` } `, tc.want)
		})
	}
}

func TestUpstreamEnvelopeInvalidJSON(t *testing.T) {
	for _, wire := range []string{
		``, ` `, `42`, `null`, `[]`, `{}`, ` { `,
		`{"jsonrpc":"2.0","error":{} } extra`, `{"jsonrpc":"2.0","error":{},}`,
		`{"jsonrpc":"2.0","error":{} "extra":null}`, `{"jsonrpc":"2.0","error":{]}`,
		`{"jsonrpc":"2.0","error":0x5}`, `{"jsonrpc":"2.0","error":{},"bad\escape":0}`,
		`{"jsonrpc":"2.0","error":{},"extra":"unfinished\\`,
		"\u00a0" + `{"jsonrpc":"2.0","error":{}}`,
	} {
		if upstreamErrorOnlyV2(json.RawMessage(wire)) {
			t.Errorf("invalid or incomplete envelope yielded provenance: %q", wire)
		}
	}
}

func assertUpstreamReplyMembers(t *testing.T, wire string, want bool) {
	t.Helper()
	_, before, err := ParseMessage(json.RawMessage(wire))
	if err != nil || before == nil || before.UpstreamErrorOnlyV2 {
		t.Fatal("ordinary parser must return a response without upstream provenance")
	}
	client := &UpstreamClient{transport: NewStdioTransport(strings.NewReader(wire+"\n"), io.Discard, nil)}
	client.closed.Store(true) // The scripted EOF is not a reconnect event.
	replies := make(chan *Response, 1)
	client.pending.Store("1", replies)
	new(UpstreamManager).readLoop(context.Background(), client)
	var got *Response
	select {
	case got = <-replies:
	default:
		t.Fatal("upstream response did not reach the waiting call")
	}
	if got.UpstreamErrorOnlyV2 != want {
		t.Fatalf("upstream error-only provenance = %t, want %t", got.UpstreamErrorOnlyV2, want)
	}
	beforeJSON, beforeErr := json.Marshal(before)
	gotJSON, gotErr := json.Marshal(got)
	if beforeErr != nil || gotErr != nil || !bytes.Equal(gotJSON, beforeJSON) {
		t.Fatal("upstream provenance changed the JSON response")
	}
	decoded := *got
	decoded.UpstreamErrorOnlyV2 = false
	if !reflect.DeepEqual(&decoded, before) {
		t.Fatal("upstream provenance changed the decoded response")
	}
}
