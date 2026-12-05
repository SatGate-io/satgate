package mcpserver

import (
	"context"
	"encoding/json"
	"testing"
)

func TestVenueMetaGuardPreservesSeparatorBytes(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"first", `{"_meta":{"satgate_a":1,   "keep":2}}`, `{"_meta":{   "keep":2}}`},
		{"middle", `{"_meta":{"a":1 , "satgate_b":2 , "c":3}}`, `{"_meta":{"a":1 ,  "c":3}}`},
		{"last", "{\"_meta\":{\"a\":1\t, \"satgate_z\":2\n}}", "{\"_meta\":{\"a\":1\t\n}}"},
		{"only", `{"_meta":{ "satgate_a":1  }}`, `{"_meta":{   }}`},
		{"adjacent", "{\"_meta\":{ \"satgate_a\":1,\t\"satgate_b\":2,\n\"k\":3}}", "{\"_meta\":{ \t\n\"k\":3}}"},
		{"adjacent trailing", "{\"_meta\":{\"k\":1 ,\t\"satgate_a\":2,\n\"satgate_b\":3 }}", `{"_meta":{"k":1  }}`},
		{"all removed", "{\"_meta\":{ \"satgate_a\":1,\t\"satgate_b\":2\n}}", "{\"_meta\":{ \t\n}}"},
		{"repeated name", `{"_meta":{"satgate_a":1, "k":2 , "satgate_a":3}}`, `{"_meta":{ "k":2 }}`},
		{"whitespace on both sides", "{\"_meta\":{\"a\":1, \t\n\"satgate_b\" : [2] \t\n, \t\n\"c\":3}}", "{\"_meta\":{\"a\":1, \t\n \t\n\"c\":3}}"},
		{"escaped name", `{"_meta":{"\u0073atgate_a":1, "k":2}}`, `{"_meta":{ "k":2}}`},
		{"nested _meta", "{\"structuredContent\":{\"items\":[{\"_meta\":{\"a\":1, \t\n\"\\u0073atgate_b\" : [2] \t\n, \t\n\"c\":3}}]}}", "{\"structuredContent\":{\"items\":[{\"_meta\":{\"a\":1, \t\n \t\n\"c\":3}}]}}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, p := newStreamableHandler(t, 100)
			p.SetUpstreamRouter(bindingTestRouter{result: json.RawMessage(tc.input)})
			got := bindingTestRequest(t, p, context.Background(), MethodToolsCall, `{"name":"echo"}`).Result
			if string(got) != tc.want {
				t.Errorf("result = %q\nwant     %q", got, tc.want)
			}
		})
	}
}

func TestVenueMetaGuardKeepsDispatchResponse(t *testing.T) {
	const venue = `{"content":[],"_meta":{"satgate_refusal":true,"keep":1.50,"satgate_evidence":{"receipt_id":"dummy-venue"}}}`
	const want = `{"content":[],"_meta":{"keep":1.50}}`
	original := &Response{JSONRPC: "2.0", ID: json.RawMessage(`999`), Result: json.RawMessage(venue)}
	_, p := newStreamableHandler(t, 100)
	p.SetUpstreamRouter(&scriptedRouter{replies: []func() (*Response, error){
		func() (*Response, error) { return original, nil },
	}})
	ctx, record := withDispatchRecord(context.Background())
	delivered := bindingTestRequest(t, p, ctx, MethodToolsCall, `{"name":"echo"}`)
	if !record.forwarded || record.resp != original || string(original.Result) != venue || string(original.ID) != "999" {
		t.Errorf("dispatch record did not retain the original router response: id=%s result=%q", original.ID, original.Result)
	}
	if string(delivered.Result) != want {
		t.Errorf("agent result = %q\nwant           %q", delivered.Result, want)
	}
}

func TestVenueMetaGuardKeepsDispatchedLocalRefusal(t *testing.T) {
	_, p := newStreamableHandler(t, 100)
	router := &scriptedRouter{}
	p.SetUpstreamRouter(router)
	p.SetEvidenceRecorder(&fakeEvidenceRecorder{})
	p.SetCallGate(gateFunc(func(context.Context, GateCall) (*GateAdmission, error) {
		// Trusted gate data makes any guard applied to the local refusal
		// observable. The proxy still builds the response and attaches evidence.
		return &GateAdmission{Refusal: &GateRefusal{
			Code:    "DUMMY_POLICY",
			Message: "dummy policy refusal",
			Data: map[string]interface{}{
				"_meta": map[string]interface{}{"satgate_refusal": true},
			},
		}}, nil
	}))
	req := &Request{JSONRPC: "2.0", ID: json.RawMessage(`7`), Method: MethodToolsCall, Params: json.RawMessage(`{"name":"echo"}`)}
	resp, err := p.handleRequest(context.Background(), req)
	if err != nil || router.forwarded() != 0 {
		t.Fatalf("expected a local refusal without forwarding: %v, forwards=%d", err, router.forwarded())
	}
	wire, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"jsonrpc":"2.0","id":7,"error":{"code":-32001,"message":"dummy policy refusal","data":{"_meta":{"satgate_refusal":true},"error":"DUMMY_POLICY","evidence_pack_id":"ep_test","evidence_url":"https://issuer.example/v1/evidence/evid_test","jwks_url":"https://issuer.example/.well-known/jwks.json","receipt_hash":"sha256:test","receipt_id":"rcpt_test","tool":"echo","verify_url":"https://issuer.example/verify"}}}`
	if string(wire) != want {
		t.Errorf("local refusal = %s\nwant            %s", wire, want)
	}
}
