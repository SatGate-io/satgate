package mcpserver

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestUpstreamErrorOnlyV2CompleteEnvelope(t *testing.T) {
	const v = `{"id":1,"jsonrpc":"2.0",`
	const e = `"error":{"code":-32602,"message":"fixture"}`
	const exact = v + e + `}`
	var extensions strings.Builder
	for i := range 300 {
		fmt.Fprintf(&extensions, `,"extension%d":0`, i)
	}
	for _, tc := range []struct {
		name, body                 string
		complete, legacy, hasError bool
	}{
		{"exact", exact, true, true, true},
		{"escaped-names-and-version", `{"\u0069d":1,"json\u0072pc":"2\u002e0","\u0065rror":{}}`, true, true, true},
		{"unique-extension-members", v + e + extensions.String() + `}`, true, true, true},
		{"duplicate-extension-after-index-full", v + e + extensions.String() + `,"Extension299":1}`, false, true, true},
		{"duplicate-extension", v + e + `,"extra":0,"\u0045xtra":1}`, false, true, true},
		{"duplicate-id", v + e + `,"id":1}`, false, true, true},
		{"id-alias", `{"ID":1,"jsonrpc":"2.0",` + e + `}`, false, true, true},
		{"missing-version", `{"id":1,` + e + `}`, false, false, true},
		{"wrong-version", `{"id":1,"jsonrpc":"1.0",` + e + `}`, false, false, true},
		{"version-alias", `{"id":1,"j\u017fonrpc":"2.0",` + e + `}`, false, false, true},
		{"duplicate-version", v + e + `,"jsonrpc":"2.0"}`, false, false, true},
		{"error-alias", v + `"Error":{}}`, false, false, true},
		{"duplicate-error", v + e + `,"\u0065rror":{}}`, false, false, true},
		{"null-error", v + `"error":null}`, false, false, false},
		{"result-only", v + `"result":null}`, false, false, false},
		{"result-member", v + e + `,"result":null}`, false, false, true},
		{"result-alias", v + e + `,"re\u017fult":null}`, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := callResultReply(t, "json", resultReplyFixture{body: tc.body})
			if err != nil || resp == nil {
				t.Fatalf("missing upstream reply: %v", err)
			}
			if resp.UpstreamErrorOnlyV2Complete != tc.complete || resp.UpstreamErrorOnlyV2 != tc.legacy || (resp.Error != nil) != tc.hasError {
				t.Errorf("complete/legacy/decoded error = %t/%t/%t, want %t/%t/%t", resp.UpstreamErrorOnlyV2Complete, resp.UpstreamErrorOnlyV2, resp.Error != nil, tc.complete, tc.legacy, tc.hasError)
			}
		})
	}
}

func TestUpstreamErrorOnlyV2CompleteFraming(t *testing.T) {
	const exact = `{"id":1,"jsonrpc":"2.0","error":{"code":-32602,"message":"fixture"}}`
	// Keep the delivered capped prefix valid JSON without inflating the error.
	atCap := exact + strings.Repeat(" ", upstreamReplyLimit-len(exact))
	for _, tc := range []struct {
		name, path, body, ending string
		complete                 bool
	}{
		{"complete-json", "json", exact, "", true},
		{"complete-open-stream", "streamable-sse", exact, "\n\n", true},
		{"complete-legacy-stream", "legacy-sse", exact, "\r\n\r\n", true},
		{"unterminated-stream-line", "streamable-sse", exact, "\r", false},
		{"flushed-incomplete-event", "streamable-sse", exact, "\n", false},
		{"at-cap-chunked", "json", atCap, "", false},
		{"at-cap-known-length", "json", atCap, "", true},
		{"capped-prefix", "json", atCap + " ", "", false},
		{"under-cap-chunked", "json", atCap[:len(atCap)-1], "", true},
		{"batch-item", "json", "[" + exact + "]", "", false},
		{"non-json-whitespace", "json", "\u00a0" + exact, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := callResultReply(t, tc.path, resultReplyFixture{
				body: tc.body, ending: tc.ending, flushEvent: tc.name == "flushed-incomplete-event",
				knownLength: tc.name == "at-cap-known-length",
			})
			if err != nil || resp == nil || resp.Error == nil || !resp.UpstreamErrorOnlyV2 {
				t.Fatalf("missing decoded, spelling-attested error reply: %v", err)
			}
			if resp.UpstreamErrorOnlyV2Complete != tc.complete {
				t.Errorf("complete error-only attestation = %t, want %t", resp.UpstreamErrorOnlyV2Complete, tc.complete)
			}
		})
	}
}

func TestUpstreamErrorOnlyV2CompleteLocalMetadata(t *testing.T) {
	const wire = `{"jsonrpc":"2.0","id":1,"error":{"code":-32602,"message":"fixture"}}`
	resp, err := callResultReply(t, "json", resultReplyFixture{body: wire})
	if err != nil || resp == nil || !resp.UpstreamErrorOnlyV2Complete {
		t.Fatalf("missing attested reply: %v", err)
	}
	out, err := json.Marshal(resp)
	if err != nil || string(out) != wire {
		t.Fatal("attestation changed serialized reply")
	}
	_, parsed, err := ParseMessage(out)
	if err != nil || parsed == nil || parsed.UpstreamErrorOnlyV2Complete {
		t.Fatal("parsing a serialized response must not attest it")
	}
	_, parsed, err = ParseMessage([]byte(wire[:len(wire)-1] + `,"UpstreamErrorOnlyV2Complete":true}`))
	if err != nil || parsed == nil || parsed.UpstreamErrorOnlyV2Complete {
		t.Fatal("a JSON member must not set reader metadata")
	}
}
