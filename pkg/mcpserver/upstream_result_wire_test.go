package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

type resultReplyFixture struct {
	name, body, ending string
	result, rpcError   bool
	flushEvent         bool
	knownLength        bool
}

func resultReplyFixtures(path string) []resultReplyFixture {
	const v = `{"id":1,"jsonrpc":"2.0",`
	const exact = v + `"result":{"ok":true}}`
	cases := []resultReplyFixture{
		{name: "exact", body: exact, result: true},
		{name: "result-case-alias", body: v + `"result":1,"Result":2}`},
		{name: "result-repeated", body: v + `"result":1,"result":2}`},
		{name: "result-and-error", body: v + `"result":1,"error":null}`},
		{name: "missing-version", body: `{"id":1,"result":1}`},
		{name: "repeated-version", body: v + `"jsonrpc":"2.0","result":1}`},
		{name: "wrong-version", body: `{"id":1,"jsonrpc":"1.0","result":1}`},
		{name: "error-only", body: v + `"error":{"code":-32602,"message":"fixture"}}`, rpcError: true},
		{name: "escaped-names", body: `{"id":1,"json\u0072pc":"2\u002e0","re\u0073ult":null}`, result: true},
		{name: "repeated-extension", body: v + `"result":1,"extra":0,"extra":1}`},
		{name: "extension-case-alias", body: v + `"result":1,"extra":0,"\u0045xtra":1}`},
		{name: "escaped-extension-repeat", body: v + `"result":1,"😀":0,"\ud83d\ude00":1}`},
		{name: "distinct-non-ascii", body: v + `"result":1,"Ä":0,"ä":1}`, result: true},
		{name: "unicode-result-alias", body: v + `"result":1,"reſult":2}`},
		{name: "nested-repeats", body: v + `"result":[{"result":1,"result":2}]}`, result: true},
	}
	if path == "json" {
		const start = v + `"result":"`
		const end = `"}`
		const capBytes = 10 * 1024 * 1024
		atCap := start + strings.Repeat("x", capBytes-len(start)-len(end)) + end
		return append(cases,
			resultReplyFixture{name: "at-cap", body: atCap},
			resultReplyFixture{name: "over-cap", body: atCap + "!"},
			resultReplyFixture{name: "batch", body: "[" + exact + "]"},
			resultReplyFixture{name: "non-json-whitespace", body: "\u00a0" + exact},
		)
	}
	return append(cases,
		resultReplyFixture{name: "cut-bare-cr", body: exact, ending: "\n\r"},
		resultReplyFixture{name: "crlf", body: exact, ending: "\r\n\r\n", result: true},
		resultReplyFixture{name: "cut-before-blank", body: exact, ending: "\n"},
		resultReplyFixture{name: "non-json-whitespace", body: "\u00a0" + exact},
		resultReplyFixture{name: "over-frame-limit", body: exact + strings.Repeat("\n:"+strings.Repeat("x", 5*1024*1024), 2)},
	)
}

func resultReplyUpstream(t *testing.T, path string, tc resultReplyFixture) (*UpstreamManager, *UpstreamClient) {
	t.Helper()
	requests := make(chan struct{}, 1)
	done := make(chan struct{})
	event := func(w http.ResponseWriter, r *http.Request) {
		ending := tc.ending
		if ending == "" {
			ending = "\n\n"
		}
		_, _ = io.WriteString(w, "data: "+tc.body+ending)
		if tc.flushEvent {
			w.(http.Flusher).Flush()
		}
		if strings.HasSuffix(ending, "\n\n") || ending == "\r\n\r\n" {
			// Framed replies must be delivered while the stream remains open.
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-done:
			}
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path == "legacy-sse" && r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: endpoint\ndata: /message\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-requests:
				event(w, r)
			case <-r.Context().Done():
			}
			return
		}
		var req Request
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&req) != nil || string(req.ID) != "1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch path {
		case "legacy-sse":
			requests <- struct{}{}
			w.WriteHeader(http.StatusAccepted)
		case "streamable-sse":
			w.Header().Set("Content-Type", "text/event-stream")
			event(w, r)
		default:
			w.Header().Set("Content-Type", "application/json")
			if tc.knownLength {
				w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)))
			} else {
				w.(http.Flusher).Flush()
			}
			_, _ = io.WriteString(w, tc.body)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(done) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	var transport interface {
		Transport
		Connect(context.Context) error
	}
	if path == "legacy-sse" {
		transport = NewSSETransport(srv.URL, nil, false, true)
	} else {
		transport = NewStreamableHTTPTransport(srv.URL, nil, false, true)
	}
	t.Cleanup(func() { cancel(); _ = transport.Close() })
	if err := transport.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	client := &UpstreamClient{name: "fixture", transport: transport}
	m := &UpstreamManager{defaultUp: client.name, clients: map[string]*UpstreamClient{client.name: client}}
	go m.readLoop(ctx, client)
	return m, client
}

// Keep this fixture and test buildable on the baseline. Comparing the WIRE
// lines from the two revisions checks actual HTTP status and exact body bytes
// (by digest), independently of how either revision decodes the response.
func TestUpstreamResultReplyWire(t *testing.T) {
	for _, path := range []string{"json", "streamable-sse", "legacy-sse"} {
		for _, tc := range resultReplyFixtures(path) {
			if path == "legacy-sse" && tc.name == "cut-before-blank" {
				// Legacy drops this event; the typed test checks the absent reply.
				continue
			}
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				m, _ := resultReplyUpstream(t, path, tc)
				_, proxy := newStreamableHandler(t, 1000)
				proxy.SetUpstreamRouter(nil)
				proxy.upstream = m
				handler := NewSSEServer(proxy, ":0").Handler()
				sid := mustInitSessionHandler(t, handler, "")
				status, _, body := streamablePostHandler(t, handler, "/mcp", sid, "", map[string]any{
					"id": 42, "jsonrpc": "2.0", "method": "resources/list",
				})
				if status != http.StatusOK {
					t.Fatalf("status %d, want 200", status)
				}
				var resp Response
				if err := json.Unmarshal([]byte(body), &resp); err != nil || string(resp.ID) != "42" {
					t.Fatalf("invalid serialized response: %v", err)
				}
				if tc.name == "at-cap" || tc.name == "over-cap" {
					want := tc.body[strings.Index(tc.body, `"result":`)+len(`"result":`) : 10*1024*1024-1]
					if string(resp.Result) != want {
						t.Fatal("cap changed the delivered result")
					}
				}
				t.Logf("WIRE %s/%s %d %d %x", path, tc.name, status, len(body), sha256.Sum256([]byte(body)))
			})
		}
	}
}

func callResultReply(t *testing.T, path string, tc resultReplyFixture) (*Response, error) {
	t.Helper()
	m, client := resultReplyUpstream(t, path, tc)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	// A streamable POST's context must outlive receipt of its framed reply.
	t.Cleanup(cancel)
	timeout := 4 * time.Second
	if path == "legacy-sse" && tc.name == "cut-before-blank" {
		timeout = 100 * time.Millisecond
	}
	resp, err := m.sendRequest(ctx, client, MethodToolsCall, nil, timeout)
	if err != nil && resp != nil {
		return nil, fmt.Errorf("reply and transport error: %w", err)
	}
	return resp, err
}
