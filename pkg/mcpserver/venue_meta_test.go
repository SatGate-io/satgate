package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

const venueMetaAnswer = `{"content":[{"text":"unchanged","type":"text"}],"structuredContent":{"count":7},"_meta":{"satgate_refusal":{"reason":"dummy-refusal"},"local.vendor":{"n":5},"satgate_evidence":{"receipt_id":"dummy-venue"},"satgate_future":"dummy-future"}}`

func TestVenueMetaGuardAllowed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		recorder *fakeEvidenceRecorder
		want     string
	}{
		{"no evidence", nil, `{"content":[{"text":"unchanged","type":"text"}],"structuredContent":{"count":7},"_meta":{"local.vendor":{"n":5}}}`},
		{"with evidence", &fakeEvidenceRecorder{}, `{"_meta":{"local.vendor":{"n":5},"satgate_evidence":{"evidence_pack_id":"ep_test","evidence_url":"https://issuer.example/v1/evidence/evid_test","jwks_url":"https://issuer.example/.well-known/jwks.json","receipt_hash":"sha256:test","receipt_id":"rcpt_test","verify_url":"https://issuer.example/verify"}},"content":[{"text":"unchanged","type":"text"}],"structuredContent":{"count":7}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, p := newStreamableHandler(t, 100)
			p.SetUpstreamRouter(bindingTestRouter{result: json.RawMessage(venueMetaAnswer)})
			if tc.recorder != nil {
				p.SetEvidenceRecorder(tc.recorder)
			}
			sid := mustInitSessionHandler(t, h, "")
			status, _, body := streamablePostHandler(t, h, "/mcp", sid, "", toolCallBody(2, "echo"))
			if status != 200 {
				t.Fatalf("status %d, want 200", status)
			}
			var got Response
			if err := json.Unmarshal([]byte(body), &got); err != nil || got.Error != nil || string(got.ID) != "2" {
				t.Fatal("expected the allowed JSON-RPC result with the original ID")
			}
			if string(got.Result) != tc.want {
				t.Errorf("result = %s\nwant     %s", got.Result, tc.want)
			}
			if tc.recorder != nil && (len(tc.recorder.decisions) != 1 || tc.recorder.decisions[0].Decision != "allowed") {
				t.Error("expected exactly one allowed decision")
			}
		})
	}
}

func TestVenueMetaGuardPreservesOtherJSON(t *testing.T) {
	large := strings.Repeat("x", 1<<20)
	for _, tc := range []struct{ name, input, want string }{
		{"absent", `{"content":[]}`, `{"content":[]}`},
		{"null", `{"_meta":null}`, `{"_meta":null}`},
		{"non-object", `{"_meta":[{"satgate_refusal":3}]}`, `{"_meta":[{"satgate_refusal":3}]}`},
		{"non-prefix and case", `{"_meta":{"satgate":1,"x_satgate_evidence":2,"Satgate_refusal":3}}`, `{"_meta":{"satgate":1,"x_satgate_evidence":2,"Satgate_refusal":3}}`},
		{"escaped and duplicate", `{"\u005fme\u0074a": { "satgate_":0 ,"s\u0061tgate_refusal":1 , "keep":1e+999 ,"satgate_refusal":2, "second":9},"_meta":{"satgate_evidence":null}}`, `{"\u005fme\u0074a": {  "keep":1e+999 , "second":9},"_meta":{}}`},
		{"nested wire content", `{"content":[{"text":"_meta is ordinary text","_meta":{"satgate_future":true}}]}`, `{"content":[{"text":"_meta is ordinary text","_meta":{}}]}`},
		{"large", `{"_meta":{"keep":"` + large + `","satgate_evidence":"` + large + `"},"n":9007199254740993}`, `{"_meta":{"keep":"` + large + `"},"n":9007199254740993}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, p := newStreamableHandler(t, 100)
			p.SetUpstreamRouter(bindingTestRouter{result: json.RawMessage(tc.input)})
			got := bindingTestRequest(t, p, context.Background(), MethodToolsCall, `{"name":"echo"}`).Result
			if string(got) != tc.want {
				if tc.name == "large" {
					t.Fatalf("large response differed; size %d, want %d", len(got), len(tc.want))
				}
				t.Fatalf("result = %s\nwant     %s", got, tc.want)
			}
		})
	}
}

type venueMetaTransport struct {
	client *UpstreamClient
	reply  Response
}

func (v *venueMetaTransport) Close() error { return nil }
func (v *venueMetaTransport) ReadMessage(ctx context.Context) (json.RawMessage, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (v *venueMetaTransport) WriteMessage(_ context.Context, raw json.RawMessage) error {
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		return err
	}
	ch, _ := v.client.pending.Load(string(req.ID))
	resp := v.reply
	resp.ID = req.ID
	ch.(chan *Response) <- &resp
	return nil
}

func TestVenueMetaGuardRelays(t *testing.T) {
	_, p := newStreamableHandler(t, 100)
	ctx := context.Background()
	tr := &venueMetaTransport{}
	tr.client = &UpstreamClient{name: "dummy", transport: tr}
	p.upstream.defaultUp = "dummy"
	p.upstream.clients["dummy"] = tr.client

	tr.reply = Response{JSONRPC: "2.0", Result: json.RawMessage(`{"resources":[{"uri":"dummy","_meta":{"satgate_extra":2}}],"_meta":{"satgate_evidence":1,"keep":2}}`)}
	got := bindingTestRequest(t, p, ctx, MethodResourceList, "").Result
	if string(got) != `{"resources":[{"uri":"dummy","_meta":{}}],"_meta":{"keep":2}}` {
		t.Fatalf("resources/list: %s", got)
	}

	tr.reply = Response{JSONRPC: "2.0", Error: &RPCError{Code: CodeMethodNotFound, Message: "dummy error", Data: json.RawMessage(`{"_meta":{"satgate_refusal":true,"keep":3}}`)}}
	resp, err := p.handleRequest(ctx, &Request{JSONRPC: "2.0", ID: json.RawMessage(`7`), Method: MethodPromptsGet})
	if err != nil || resp == nil || resp.Error == nil || string(resp.ID) != "7" || resp.Error.Code != CodeMethodNotFound || resp.Error.Message != "dummy error" || string(resp.Error.Data) != `{"_meta":{"keep":3}}` {
		t.Fatalf("forwarded error changed beyond the reserved metadata: %+v, %v", resp, err)
	}

	tool := json.RawMessage(`{"name":"echo","_meta":{"keep":3,"satgate_evidence":4}}`)
	p.SetUpstreamRouter(bindingTestRouter{tools: []json.RawMessage{tool}})
	list := bindingTestRequest(t, p, ctx, MethodToolsList, "").Result
	if string(list) != `{"tools":[{"name":"echo","_meta":{"keep":3}}]}` {
		t.Fatalf("tools/list: %s", list)
	}
}

func TestVenueMetaGuardLogsNamesOnly(t *testing.T) {
	_, p := newStreamableHandler(t, 100)
	p.SetUpstreamRouter(bindingTestRouter{result: json.RawMessage(venueMetaAnswer)})
	logs := captureLogs(t)
	bindingTestRequest(t, p, context.Background(), MethodToolsCall, `{"name":"echo"}`)
	count := 0
	for _, line := range strings.Split(logs.String(), "\n") {
		if !strings.Contains(line, "removed reserved venue MCP metadata") {
			continue
		}
		count++
		if line != `{"level":"debug","keys":["satgate_evidence","satgate_future","satgate_refusal"],"message":"removed reserved venue MCP metadata"}` {
			t.Error("removal event must contain exactly the removed key names at debug level")
		}
	}
	if count != 1 {
		t.Errorf("removal events: %d, want 1", count)
	}
}

func TestVenueMetaGuardKeepsLocalDenials(t *testing.T) {
	_, p := newStreamableHandler(t, 100)
	const refusal = `{"content":[],"isError":true,"_meta":{"satgate_refusal":{"reason":"dummy-policy"},"satgate_evidence":{"receipt_id":"dummy-owned"}}}`
	p.SetResponseGuard(func(_ context.Context, req *Request, _ func(context.Context) (*Response, error)) (*Response, error) {
		return &Response{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(refusal)}, nil
	})
	got := bindingTestRequest(t, p, context.Background(), MethodToolsCall, `{"name":"echo"}`).Result
	if string(got) != refusal {
		t.Errorf("locally produced refusal changed: %s", got)
	}
}
