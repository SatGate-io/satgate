package mcpserver

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestUpstreamResultOnlyV2(t *testing.T) {
	for _, path := range []string{"json", "streamable-sse", "legacy-sse"} {
		for _, tc := range resultReplyFixtures(path) {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				resp, err := callResultReply(t, path, tc)
				if path == "legacy-sse" && tc.name == "cut-before-blank" {
					if resp != nil || err == nil || err.Error() != "upstream timeout after 100ms" {
						t.Fatalf("unterminated legacy event was not dropped: response=%t, err=%v", resp != nil, err)
					}
					return
				}
				if err != nil || resp == nil {
					t.Fatalf("missing upstream reply: %v", err)
				}
				if resp.UpstreamResultOnlyV2 != tc.result {
					t.Errorf("result-only provenance = %t, want %t", resp.UpstreamResultOnlyV2, tc.result)
				}
				if resp.UpstreamErrorOnlyV2 != tc.rpcError {
					t.Errorf("error-only provenance = %t, want %t", resp.UpstreamErrorOnlyV2, tc.rpcError)
				}
			})
		}
	}
}

func TestUpstreamResultOnlyV2NotSerialized(t *testing.T) {
	const want = `{"jsonrpc":"2.0","id":1,"result":null}`
	for _, flag := range []bool{false, true} {
		resp := Response{JSONRPC: "2.0", ID: json.RawMessage("1"), Result: json.RawMessage("null"), UpstreamResultOnlyV2: flag}
		got, err := json.Marshal(resp)
		if err != nil || string(got) != want {
			t.Errorf("marshaled response (provenance=%t) = %s, err=%v; want %s", flag, got, err, want)
		}
	}
}

func TestUpstreamResultOnlyV2ManyMembers(t *testing.T) {
	var extended strings.Builder
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&extended, `,"extension%d":0`, i)
	}
	prefix := `{"id":1,"jsonrpc":"2.0","result":true` + extended.String()
	for _, tc := range []resultReplyFixture{
		{name: "unique", body: prefix + "}", result: true},
		{name: "repeat-after-index-full", body: prefix + `,"Extension299":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := callResultReply(t, "json", tc)
			if err != nil || resp == nil || resp.UpstreamResultOnlyV2 != tc.result {
				t.Fatalf("want provenance %t on reply, err=%v", tc.result, err)
			}
		})
	}
}
