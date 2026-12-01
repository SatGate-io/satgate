package proxy

import (
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/satgate-io/satgate/pkg/config"
)

// Round 2 corrections for paid-proof handling. The names below are new at
// 8231515135a6244e602e368e87a169e81335a236.

func doL402(gw *Gateway, path, authorization string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	gw.ServeHTTP(rec, req)
	return rec
}

// isUsedProofChallenge reports the 402 a used proof gets: a fresh L402
// challenge, not the demo body and not a proxied response.
func isUsedProofChallenge(rec *httptest.ResponseRecorder) bool {
	if rec.Code != http.StatusPaymentRequired {
		return false
	}
	if !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "L402 ") {
		return false
	}
	body := rec.Body.String()
	return strings.Contains(body, `"error":"payment_required"`) && !strings.Contains(body, `"tier"`)
}

func demoTier(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	tier, _ := body["tier"].(string)
	return tier
}

func swapUpstream(t *testing.T, gw *Gateway, name, rawURL string) {
	t.Helper()
	p, err := gw.createProxy(rawURL, nil)
	if err != nil {
		t.Fatalf("createProxy: %v", err)
	}
	gw.proxyMu.Lock()
	gw.proxies[name] = p
	gw.proxyMu.Unlock()
}

func TestL402ProofNotSpentOnTLSHandshakeFailure(t *testing.T) {
	bad := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("untrusted TLS upstream received an HTTP request")
	}))
	t.Cleanup(bad.Close)

	cfg := newTwoTierL402Config(bad.URL)
	cfg.Routes = cfg.Routes[:1]
	gw := newTestGateway(t, cfg)
	paid := payL402At(t, gw, "/cheap/x")
	store := newCountingReplayStore()
	gw.l402Seen = store

	first := doL402(gw, "/cheap/x", paid.authorization())
	if first.Code != http.StatusBadGateway {
		t.Fatalf("untrusted TLS upstream: want 502, got %d", first.Code)
	}
	if store.Calls() != 0 {
		t.Errorf("proof was consumed on a failed TLS handshake (%d Consume calls)", store.Calls())
	}

	good := okUpstream(t)
	swapUpstream(t, gw, "backend", good.URL)
	second := doL402(gw, "/cheap/x", paid.authorization())
	if second.Code != http.StatusOK {
		t.Fatalf("same proof on a working upstream after a failed handshake: want 200, got %d", second.Code)
	}
	third := doL402(gw, "/cheap/x", paid.authorization())
	if !isUsedProofChallenge(third) {
		t.Fatalf("proof after that successful use: want used-proof 402, got %d", third.Code)
	}
}

func TestL402ProofSpentAfterTLSHandshakeBeforeWrite(t *testing.T) {
	var hits atomic.Int64
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(up.Close)

	cfg := newTwoTierL402Config(up.URL)
	cfg.Routes = cfg.Routes[:1]
	gw := newTestGateway(t, cfg)
	trustUpstreamCert(t, gw, "backend", up.Certificate())

	paid := payL402At(t, gw, "/cheap/x")
	first := doL402(gw, "/cheap/x", paid.authorization())
	if first.Code != http.StatusOK {
		t.Fatalf("trusted TLS upstream: want 200, got %d", first.Code)
	}
	second := doL402(gw, "/cheap/x", paid.authorization())
	if !isUsedProofChallenge(second) {
		t.Fatalf("same proof after a successful TLS request: want used-proof 402, got %d", second.Code)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream requests = %d, want 1", got)
	}
}

// trustUpstreamCert makes the gateway's upstream transport trust cert.
// The production transport verifies certificates; a test server's cert is
// not in the system pool.
func trustUpstreamCert(t *testing.T, gw *Gateway, name string, cert *x509.Certificate) {
	t.Helper()
	if cert == nil {
		t.Fatal("nil upstream certificate")
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	gw.proxyMu.Lock()
	defer gw.proxyMu.Unlock()
	p := gw.proxies[name]
	if p == nil {
		t.Fatalf("no proxy %q", name)
	}
	ut, ok := p.Transport.(*upstreamTransport)
	if !ok {
		t.Fatalf("%s transport is %T", name, p.Transport)
	}
	base, ok := ut.base.(*http.Transport)
	if !ok || base.TLSClientConfig == nil {
		t.Fatalf("%s base transport is %T", name, ut.base)
	}
	base.TLSClientConfig.RootCAs = pool
}

func TestL402DemoRouteSpendsProofOnce(t *testing.T) {
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(up.Close)

	cfg := demoPaidConfig(up.URL)
	gw := newTestGateway(t, cfg)
	paid := payL402At(t, gw, "/api/basic/x")

	first := doL402(gw, "/api/basic/x", paid.authorization())
	if first.Code != http.StatusOK {
		t.Fatalf("first paid demo request: want 200, got %d", first.Code)
	}
	if tier := demoTier(t, first); tier != "basic" {
		t.Fatalf("first demo tier = %q, want basic", tier)
	}
	second := doL402(gw, "/api/basic/x", paid.authorization())
	if !isUsedProofChallenge(second) {
		t.Fatalf("second request with the same proof: want used-proof 402, got %d", second.Code)
	}
	third := doL402(gw, "/api/basic/x", paid.authorization())
	if !isUsedProofChallenge(third) {
		t.Fatalf("third request with the same proof: want used-proof 402, got %d", third.Code)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("demo route contacted the upstream %d times, want 0", got)
	}
}

func TestFreeDemoRouteServesWithoutProof(t *testing.T) {
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(up.Close)

	cfg := demoPaidConfig(up.URL)
	cfg.Routes[0].Policy = config.RoutePolicy{Kind: "public"}
	gw := newTestGateway(t, cfg)

	rec := doL402(gw, "/api/basic/x", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("free demo route without a proof: want 200, got %d", rec.Code)
	}
	if tier := demoTier(t, rec); tier != "basic" {
		t.Fatalf("free demo tier = %q, want basic", tier)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("free demo route contacted the upstream %d times, want 0", got)
	}
}

func demoPaidConfig(upstreamURL string) *config.Config {
	return &config.Config{
		Server: config.ServerConfig{Listen: ":8080", DemoRouteNames: true},
		Admin:  config.AdminConfig{Token: "admin-secret"},
		Upstreams: map[string]config.Upstream{
			"backend": {URL: upstreamURL},
		},
		Routes: []config.Route{
			{
				Name:     "api-basic",
				Match:    config.RouteMatch{PathPrefix: "/api/basic"},
				Upstream: "backend",
				Policy:   config.RoutePolicy{Kind: "l402", PriceSats: 10},
			},
		},
	}
}
