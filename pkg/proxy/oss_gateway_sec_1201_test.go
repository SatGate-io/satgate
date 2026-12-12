package proxy

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/satgate-io/satgate/pkg/config"
	"github.com/satgate-io/satgate/pkg/lightning"
)

func TestL402IssuedPriceStillServesSameRoute(t *testing.T) {
	up := okUpstream(t)
	cfg := newTwoTierL402Config(up.URL)
	gw := newTestGateway(t, cfg)
	paid := payL402At(t, gw, "/cheap/x")
	caveats := strings.Join(challengeCaveats(t, gw, paid.macaroon), "\n")
	if !strings.Contains(caveats, "invoice_amount_sats = 10") || !strings.Contains(caveats, "price_sats = 10") {
		t.Fatalf("issued proof missing the invoice-amount caveat:\n%s", caveats)
	}

	cfg.Routes[0].Policy.PriceSats = 20
	if code := useL402(t, gw, "/cheap/x", paid.authorization()); code != http.StatusOK {
		t.Fatalf("proof issued at 10 sats on its own route after the price became 20: want 200, got %d", code)
	}
}

func TestL402ProofStaysOnItsRoute(t *testing.T) {
	up := okUpstream(t)
	cfg := newTwoTierL402Config(up.URL)
	gw := newTestGateway(t, cfg)
	paid := payL402At(t, gw, "/cheap/x")

	for _, price := range []int64{10, 20, 1000} {
		cfg.Routes[1].Policy.PriceSats = price
		if code := useL402(t, gw, "/dear/x", paid.authorization()); code != http.StatusPaymentRequired {
			t.Fatalf("proof on a different route at %d sats: want 402, got %d", price, code)
		}
	}
	if code := useL402(t, gw, "/cheap/x", paid.authorization()); code != http.StatusOK {
		t.Fatalf("proof on its own route after refusals elsewhere: want 200, got %d", code)
	}
}

func refusedDialURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	return "http://" + addr
}

func TestL402ProofNotConsumedBeforeUpstreamWrite(t *testing.T) {
	cfg := newTwoTierL402Config(refusedDialURL(t))
	cfg.Routes = cfg.Routes[:1]
	gw := newTestGateway(t, cfg)
	store := newCountingReplayStore()
	gw.l402Seen = store
	paid := payL402At(t, gw, "/cheap/x")

	if code := useL402(t, gw, "/cheap/x", paid.authorization()); code != http.StatusBadGateway {
		t.Fatalf("dial refused: want 502, got %d", code)
	}
	if store.Calls() != 0 {
		t.Fatalf("proof was consumed before the upstream write (%d Consume calls)", store.Calls())
	}
	if code := useL402(t, gw, "/cheap/x", paid.authorization()); code != http.StatusBadGateway {
		t.Fatalf("same proof after a refused dial: want 502 (reached the upstream again), got %d", code)
	}
}

func TestL402ProofStaysUsedAfterUpstreamWrite(t *testing.T) {
	var hits int
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(up.Close)

	cfg := newTwoTierL402Config(up.URL)
	cfg.Routes = cfg.Routes[:1]
	gw := newTestGateway(t, cfg)
	paid := payL402At(t, gw, "/cheap/x")

	if code := useL402(t, gw, "/cheap/x", paid.authorization()); code != http.StatusBadGateway {
		t.Fatalf("upstream 502: want 502, got %d", code)
	}
	if code := useL402(t, gw, "/cheap/x", paid.authorization()); code == http.StatusOK {
		t.Fatal("proof was accepted again after the request was written")
	}
	mu.Lock()
	got := hits
	mu.Unlock()
	if got != 1 {
		t.Fatalf("upstream hits = %d, want 1 (proof stayed consumed)", got)
	}
}

type recordingCheckPayment struct {
	mu    sync.Mutex
	calls int
	paid  bool
}

func (p *recordingCheckPayment) CreateInvoice(int64, string) (*lightning.Invoice, error) {
	return nil, errRouteNameInUse
}
func (p *recordingCheckPayment) CheckPayment(string) (bool, error) {
	p.mu.Lock()
	p.calls++
	paid := p.paid
	p.mu.Unlock()
	return paid, nil
}
func (p *recordingCheckPayment) GetBalance() (int64, error) { return 0, nil }
func (p *recordingCheckPayment) GetInfo() (*lightning.NodeInfo, error) {
	return &lightning.NodeInfo{}, nil
}
func (p *recordingCheckPayment) ncalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func TestCheckPaymentHexAndLimiter(t *testing.T) {
	gw := newTestGateway(t, &config.Config{
		Server: config.ServerConfig{Listen: ":8080"},
		Admin:  config.AdminConfig{Token: "admin-secret"},
	})
	gw.adminLimiter = newRateLimiter(1)
	stub := &recordingCheckPayment{}
	gw.lightning = stub

	path := "/check-payment/" + strings.Repeat("z", 64)
	first := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, path, nil)
	req1.RemoteAddr = "192.0.2.1:1234"
	gw.ServeHTTP(first, req1)
	if first.Code != http.StatusBadRequest {
		t.Fatalf("first status %d, want 400; stub calls %d body %s", first.Code, stub.ncalls(), first.Body.String())
	}
	if stub.ncalls() != 0 {
		t.Fatalf("provider CheckPayment calls = %d, want 0", stub.ncalls())
	}

	second := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, path, nil)
	req2.RemoteAddr = "192.0.2.1:1234"
	gw.ServeHTTP(second, req2)
	if second.Code != http.StatusTooManyRequests {
		t.Fatalf("second status %d, want 429; body %s", second.Code, second.Body.String())
	}
	if stub.ncalls() != 0 {
		t.Fatalf("provider CheckPayment calls after both requests = %d, want 0", stub.ncalls())
	}
}

// Control: a 64-hex hash still returns the provider's paid bool.
func TestCheckPaymentValidHexReturnsPaid(t *testing.T) {
	gw := newTestGateway(t, &config.Config{
		Server: config.ServerConfig{Listen: ":8080"},
		Admin:  config.AdminConfig{Token: "admin-secret"},
	})
	stub := &recordingCheckPayment{paid: true}
	gw.lightning = stub

	hash := strings.Repeat("ab", 32)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/check-payment/"+hash, nil)
	gw.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"paid":true`) {
		t.Fatalf("body %s, want the provider's paid bool", rec.Body.String())
	}
	if stub.ncalls() != 1 {
		t.Fatalf("provider CheckPayment calls = %d, want 1", stub.ncalls())
	}
}
