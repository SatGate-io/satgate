package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

const leasePing = `{"jsonrpc":"2.0","id":23,"method":"ping"}`

func leaseTestContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func awaitLeaseSignal(t *testing.T, ctx context.Context, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("did not observe %s: %v", what, ctx.Err())
	}
}

// TestTransportLeaseHelper runs an echo helper in a subprocess of the test.
func TestTransportLeaseHelper(t *testing.T) {
	if os.Getenv("MCP_TEST_LEASE_HELPER") != "1" {
		return
	}
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		var req Request
		if json.Unmarshal(scan.Bytes(), &req) != nil {
			os.Exit(2)
		}
		fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{}}\n", req.ID)
	}
	os.Exit(0)
}

func leaseStdioConfig(t *testing.T) UpstreamConfig {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return UpstreamConfig{Transport: "stdio", Command: []string{exe, "-test.run=^TestTransportLeaseHelper$"},
		Env: map[string]string{"MCP_TEST_LEASE_HELPER": "1", "GORACE": "atexit_sleep_ms=0"}}
}

type leaseHTTPFixture struct {
	gets, posts, deletes atomic.Int64
	getSeen              chan struct{}
	started, cancelled   chan struct{}
}

func newLeaseHTTP(t *testing.T, sse, stall bool) (UpstreamConfig, *leaseHTTPFixture) {
	t.Helper()
	f := &leaseHTTPFixture{getSeen: make(chan struct{}, 1), started: make(chan struct{}, 1), cancelled: make(chan struct{}, 1)}
	replies := make(chan []byte, 8)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer fixture-token" {
			t.Error("request lost its configured header")
		}
		switch r.Method {
		case http.MethodGet:
			f.gets.Add(1)
			select {
			case f.getSeen <- struct{}{}:
			default:
			}
			if !sse {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: endpoint\ndata: /mcp\n\n")
			w.(http.Flusher).Flush()
			for {
				select {
				case body := <-replies:
					fmt.Fprintf(w, "event: message\ndata: %s\n\n", body)
					w.(http.Flusher).Flush()
				case <-r.Context().Done():
					return
				case <-release:
					return
				}
			}
		case http.MethodPost:
			f.posts.Add(1)
			var req Request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if stall && req.Method == MethodToolsCall {
				f.started <- struct{}{}
				if sse {
					w.WriteHeader(http.StatusAccepted)
					return // frame accepted, but no reply will arrive on the stream
				}
				select {
				case <-r.Context().Done():
					f.cancelled <- struct{}{}
				case <-release:
				}
				return
			}
			if len(req.ID) == 0 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			result := `{}`
			if req.Method == MethodToolsList {
				result = `{"tools":[{"name":"read_item","inputSchema":{"type":"object"}}]}`
			}
			body := fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, result)
			if sse {
				select {
				case replies <- body:
				case <-r.Context().Done():
				case <-release:
				}
				w.WriteHeader(http.StatusAccepted)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "fixture-session")
			w.Write(body)
		case http.MethodDelete:
			f.deletes.Add(1)
			if got := r.Header.Get("Mcp-Session-Id"); got != "fixture-session" {
				t.Errorf("closing session = %q", got)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request method %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(func() { close(release); server.Close() })
	kind := "http"
	if sse {
		kind = "sse"
	}
	return UpstreamConfig{Transport: kind, URL: server.URL + "/mcp", Headers: map[string]string{"Authorization": "Bearer fixture-token"}}, f
}

func leaseConnect(t *testing.T, ctx context.Context, m *UpstreamManager, cfg UpstreamConfig) *UpstreamClient {
	t.Helper()
	c, err := m.connect(ctx, "fixture", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.shutdown() })
	return c
}

func leaseRoundTrip(t *testing.T, ctx context.Context, tr Transport) {
	t.Helper()
	if err := tr.WriteMessage(ctx, json.RawMessage(leasePing)); err != nil {
		t.Fatal(err)
	}
	body, err := tr.ReadMessage(ctx)
	var resp Response
	if err != nil || json.Unmarshal(body, &resp) != nil || string(resp.ID) != "23" || string(resp.Result) != "{}" || resp.Error != nil {
		t.Fatalf("ping reply = %s, %v", body, err)
	}
}

func TestTransportLeaseOptional(t *testing.T) {
	for _, kind := range []string{"stdio", "sse", "http"} {
		t.Run(kind, func(t *testing.T) {
			var cfg UpstreamConfig
			var fixture *leaseHTTPFixture
			if kind == "stdio" {
				cfg = leaseStdioConfig(t)
			} else {
				cfg, fixture = newLeaseHTTP(t, kind == "sse", false)
			}
			ctx := leaseTestContext(t)
			c := leaseConnect(t, ctx, NewUpstreamManager(nil, nil, "", true), cfg)
			leaseRoundTrip(t, ctx, c.transport)
			if fixture != nil {
				awaitLeaseSignal(t, ctx, fixture.getSeen, "upstream GET")
			}
			if err := c.shutdown(); err != nil {
				t.Fatal(err)
			}
			if fixture != nil && fixture.posts.Load() != 1 {
				t.Fatalf("POSTs = %d, want one", fixture.posts.Load())
			}
			if kind == "http" && fixture.deletes.Load() != 1 {
				t.Fatalf("session DELETEs = %d, want one", fixture.deletes.Load())
			}
		})
	}
}

func TestTransportLeaseRejectsWriteToRunningHelper(t *testing.T) {
	ctx := leaseTestContext(t)
	c := leaseConnect(t, ctx, NewUpstreamManager(nil, nil, "", false), leaseStdioConfig(t))
	tr := c.transport.(*ProcessTransport)
	leaseRoundTrip(t, ctx, tr)
	// Keep this helper running so a closed pipe cannot mask a missing lease check.
	lease, end := context.WithCancel(ctx)
	end()
	tr.transportEpoch = transportEpoch{ctx: lease}
	if err := tr.WriteMessage(ctx, json.RawMessage(leasePing)); !errors.Is(err, context.Canceled) {
		t.Fatalf("write under ended lease: %v", err)
	}
	tr.transportEpoch = transportEpoch{}
	leaseRoundTrip(t, ctx, tr)
}

func TestTransportLeaseEndsHelper(t *testing.T) {
	ctx := leaseTestContext(t)
	lease, end := context.WithCancel(ctx)
	defer end()
	m := NewUpstreamManager(nil, nil, "", false)
	m.SetTransportEpoch(lease, nil)
	c := leaseConnect(t, ctx, m, leaseStdioConfig(t))
	tr := c.transport.(*ProcessTransport)
	leaseRoundTrip(t, ctx, tr)
	end()
	// Do not close stdin first: the helper must exit while its pipe is still open.
	if raw, err := tr.ReadMessage(ctx); !errors.Is(err, io.EOF) {
		t.Fatalf("expected helper to exit on lease end; read %s, %v", raw, err)
	}
	var exit *exec.ExitError
	if err := c.shutdown(); !errors.As(err, &exit) {
		t.Fatalf("expected a terminated helper, got %v", err)
	}
}

func TestTransportLeaseStopsHTTPRequests(t *testing.T) {
	for _, kind := range []string{"sse", "http"} {
		t.Run(kind, func(t *testing.T) {
			cfg, f := newLeaseHTTP(t, kind == "sse", false)
			ctx := leaseTestContext(t)
			lease, end := context.WithCancel(ctx)
			defer end()
			m := NewUpstreamManager(nil, nil, "", true)
			m.SetTransportEpoch(lease, nil)
			c := leaseConnect(t, ctx, m, cfg)
			leaseRoundTrip(t, ctx, c.transport)
			awaitLeaseSignal(t, ctx, f.getSeen, "upstream GET")
			end()
			if err := c.transport.WriteMessage(ctx, json.RawMessage(leasePing)); !errors.Is(err, context.Canceled) {
				t.Errorf("POST after lease end: %v", err)
			}
			if next, err := m.connect(ctx, "next", cfg); !errors.Is(err, context.Canceled) || next != nil {
				if next != nil {
					_ = next.shutdown()
				}
				t.Errorf("new client under ended lease: client present = %t, err = %v", next != nil, err)
			}
			if err := c.shutdown(); err != nil {
				t.Fatal(err)
			}
			if get, post, del := f.gets.Load(), f.posts.Load(), f.deletes.Load(); get != 1 || post != 1 || del != 0 {
				t.Fatalf("requests: GET=%d POST=%d DELETE=%d, want 1/1/0", get, post, del)
			}
		})
	}
}

func TestTransportLeaseCancellationKeepsOutcomeUnknown(t *testing.T) {
	for _, kind := range []string{"sse", "http"} {
		t.Run(kind, func(t *testing.T) {
			cfg, f := newLeaseHTTP(t, kind == "sse", true)
			ctx := leaseTestContext(t)
			lease, end := context.WithCancel(ctx)
			defer end()
			p := leaseProxy(t, cfg)
			p.upstream.SetTransportEpoch(lease, nil)
			if err := p.upstream.Start(ctx); err != nil {
				t.Fatal(err)
			}
			callCtx, record := withDispatchRecord(ctx)
			type answer struct {
				resp *Response
				err  error
			}
			answers := make(chan answer, 1)
			go func() {
				resp, err := p.handleRequest(callCtx, leaseRequest(MethodToolsCall, `{"name":"read_item","arguments":{}}`))
				answers <- answer{resp, err}
			}()
			awaitLeaseSignal(t, ctx, f.started, "tool call on the upstream")
			end()
			if kind == "http" {
				awaitLeaseSignal(t, ctx, f.cancelled, "upstream request cancellation")
			}
			select {
			case got := <-answers:
				if got.err != nil || got.resp == nil || got.resp.Error == nil || got.resp.Error.Code != CodeUpstreamError {
					t.Fatalf("interrupted call answer = %+v (%v)", got.resp, got.err)
				}
				outcome := recordedGateOutcome(record)
				if !record.sent.Load() || !errors.Is(record.err, context.Canceled) || !outcome.Unknown || outcome.Succeeded {
					t.Fatalf("already-sent call classified as %+v, err=%v", outcome, record.err)
				}
			case <-ctx.Done():
				t.Fatal("tool call did not finish on lease end")
			}
		})
	}
}

type leaseWriteSignal struct {
	Transport
	written chan struct{}
}

func (w leaseWriteSignal) WriteMessage(ctx context.Context, _ json.RawMessage) error {
	NoteDispatched(ctx)
	close(w.written)
	return nil
}

func TestTransportLeaseCancelsReplyWait(t *testing.T) {
	ctx := leaseTestContext(t)
	lease, end := context.WithCancel(ctx)
	defer end()
	written := make(chan struct{})
	c := &UpstreamClient{transport: leaseWriteSignal{written: written}, epoch: transportEpoch{ctx: lease}}
	m := NewUpstreamManager(nil, nil, "", false)
	ctx, record := withDispatchRecord(ctx)
	result := make(chan GateOutcome, 1)
	go func() {
		resp, err := m.sendRequest(ctx, c, MethodToolsCall, nil, time.Minute)
		record.recordForward(resp, err)
		result <- recordedGateOutcome(record)
	}()
	awaitLeaseSignal(t, ctx, written, "frame write")
	end()
	select {
	case outcome := <-result:
		if !errors.Is(record.err, context.Canceled) || !outcome.Unknown || outcome.Succeeded {
			t.Fatalf("reply wait ended with %+v, err=%v", outcome, record.err)
		}
	case <-ctx.Done():
		t.Fatal("reply wait did not end when the lease ended")
	}
}

func TestTransportLeaseSourceReplacesClient(t *testing.T) {
	cfg, f := newLeaseHTTP(t, false, false)
	ctx := leaseTestContext(t)
	first, endFirst := context.WithCancel(ctx)
	defer endFirst()
	second, endSecond := context.WithCancel(ctx)
	defer endSecond()
	var renewed atomic.Bool
	source := func() (context.Context, error) {
		if renewed.Load() {
			return second, nil
		}
		return first, nil
	}
	p := leaseProxy(t, cfg)
	m := p.upstream
	m.SetTransportEpochSource(source, nil)
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	old := m.clients["fixture"]
	m.mu.Unlock()
	if old == nil {
		t.Fatal("no initial client")
	}
	if resp, err := m.ForwardRequest(ctx, MethodPing, nil, time.Second); err != nil || resp.Error != nil {
		t.Fatalf("first client: %+v, %v", resp, err)
	}
	endFirst()
	awaitLeaseSignal(t, ctx, old.done(), "old client shutdown")
	leaseEventually(t, ctx, func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.clients["fixture"] == nil && m.lastRetry.Load() == 0
	}, "old client removal")
	before := f.posts.Load()
	renewed.Store(true)
	if resp, err := m.ForwardRequest(ctx, MethodPing, nil, time.Second); err == nil || resp != nil {
		t.Fatalf("discovery-triggering request must not be replayed: %+v, %v", resp, err)
	}
	leaseEventually(t, ctx, m.hasDefaultUpstream, "replacement client")
	if resp, err := m.ForwardRequest(ctx, MethodPing, nil, time.Second); err != nil || resp.Error != nil {
		t.Fatalf("replacement client: %+v, %v", resp, err)
	}
	m.mu.Lock()
	next := m.clients["fixture"]
	m.mu.Unlock()
	if next == old || next.epoch.ctx != second || !errors.Is(old.epoch.check(), context.Canceled) {
		t.Fatal("renewal did not use a separate lease and client")
	}
	if got := f.posts.Load() - before; got != 4 {
		t.Fatalf("replacement sent %d POSTs, want three setup frames and one ping", got)
	}
}

func leaseEventually(t *testing.T, ctx context.Context, ok func() bool, what string) {
	t.Helper()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("did not observe %s: %v", what, ctx.Err())
		}
	}
}

func leaseProxy(t *testing.T, cfg UpstreamConfig) *Proxy {
	t.Helper()
	p, err := New(&Config{
		Auth: AuthConfig{Mode: "none"}, Budget: BudgetConfig{Limit: 50},
		Tools: ToolsConfig{DefaultCost: 2}, Enforcement: EnforcementConfig{Mode: "control"},
		DefaultUpstream: "fixture", Upstreams: map[string]UpstreamConfig{"fixture": cfg}, AllowPrivateUpstreams: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.upstream.Close() })
	return p
}

func leaseRequest(method, params string) *Request {
	return &Request{JSONRPC: "2.0", ID: json.RawMessage(`1`), Method: method, Params: json.RawMessage(params)}
}

func TestTransportLeaseGuardPrecedesDiscoverySpendAndFrames(t *testing.T) {
	cfg, f := newLeaseHTTP(t, false, false)
	ctx := leaseTestContext(t)
	p := leaseProxy(t, cfg)
	var leases atomic.Int64
	var available atomic.Bool
	withdrawn := errors.New("host withdrew the lease")
	p.upstream.SetTransportEpochSource(func() (context.Context, error) {
		leases.Add(1)
		return ctx, nil
	}, func() error {
		if !available.Load() {
			return withdrawn
		}
		return nil
	})
	if err := p.upstream.Start(ctx); err != nil {
		t.Fatal(err)
	}
	available.Store(true) // the manager could now discover the service
	refuse := true
	checks := 0
	p.SetBrokerCallGuard(func(req *Request) error {
		checks++
		if refuse && req.Method != MethodSatGateBudget {
			return withdrawn
		}
		return nil
	})
	tool := leaseRequest(MethodToolsCall, `{"name":"read_item","arguments":{}}`)
	forward := leaseRequest("resources/list", `{}`)
	budget := p.budget.(*InMemoryBudgetEnforcer)
	for _, req := range []*Request{tool, forward} {
		resp, err := p.handleRequest(ctx, req)
		if err != nil || resp == nil || resp.Error == nil || resp.Error.Message != withdrawn.Error() {
			t.Errorf("%s was not refused by the host: %+v, %v", req.Method, resp, err)
		}
	}
	if p.upstream.retrying.Load() || leases.Load() != 0 || f.gets.Load() != 0 || f.posts.Load() != 0 || len(budget.SpendLog()) != 0 {
		t.Fatal("refused requests started discovery, spent, or sent a frame")
	}
	if resp, err := p.handleRequest(ctx, leaseRequest(MethodSatGateBudget, `{}`)); err != nil || resp == nil || resp.Error != nil || len(resp.Result) == 0 {
		t.Fatalf("host-allowed local budget tool: %+v, %v", resp, err)
	}
	if checks != 3 || leases.Load() != 0 || len(budget.SpendLog()) != 0 || p.upstream.retrying.Load() {
		t.Fatal("local budget read did not stay on the local path")
	}
	// Exercise the same paths with the host allowing them so the zero-count
	// assertions above cannot pass just because the fixture cannot route.
	refuse = false
	_, _ = p.handleRequest(ctx, forward)
	leaseEventually(t, ctx, p.upstream.hasDefaultUpstream, "discovery for an allowed request")
	if resp, err := p.handleRequest(ctx, tool); err != nil || resp == nil || resp.Error != nil {
		t.Fatalf("allowed upstream call: %+v, %v", resp, err)
	}
	if leases.Load() != 1 || f.posts.Load() != 4 || len(budget.SpendLog()) != 1 {
		t.Fatalf("allowed path: leases=%d POSTs=%d spends=%d", leases.Load(), f.posts.Load(), len(budget.SpendLog()))
	}
}
