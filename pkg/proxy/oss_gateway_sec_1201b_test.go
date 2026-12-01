package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/satgate-io/satgate/pkg/config"
)

// TestExtractIPIgnoresUntrustedFlyClientIP keys the admin limiter by the TCP
// peer when TrustedProxyCIDRs is empty, and by Fly-Client-IP only when that
// peer is inside the list.
func TestExtractIPIgnoresUntrustedFlyClientIP(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()

	newGW := func(cidrs []string) *Gateway {
		t.Helper()
		cfg := &config.Config{
			Server: config.ServerConfig{Listen: ":8080"},
			Admin: config.AdminConfig{
				Token:              "admin-secret",
				RateLimitPerMinute: 1,
				TrustedProxyCIDRs:  cidrs,
				CORSAllowedOrigins: []string{"https://example.com"},
			},
			Cloud: &config.CloudConfig{SSRF: &config.CloudSSRFConfig{AllowPrivateIPs: true}},
			Upstreams: map[string]config.Upstream{
				"backend": {URL: upstream.URL, Timeout: 10 * time.Second},
			},
			Routes: []config.Route{{
				Name:     "test-route",
				Match:    config.RouteMatch{PathPrefix: "/api/"},
				Upstream: "backend",
				Policy:   config.RoutePolicy{Kind: "public"},
			}},
		}
		return newTestGateway(t, cfg)
	}
	status := func(gw *Gateway, remote, fly string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/governance/reset", nil)
		req.RemoteAddr = remote
		if fly != "" {
			req.Header.Set("Fly-Client-IP", fly)
		}
		w := httptest.NewRecorder()
		gw.ServeHTTP(w, req)
		return w.Code
	}

	t.Run("empty list", func(t *testing.T) {
		gw := newGW(nil)
		if code := status(gw, "203.0.113.8:1234", "198.51.100.7"); code == http.StatusTooManyRequests {
			t.Fatalf("first request limited: %d", code)
		}
		// Same TCP peer, a different Fly-Client-IP. Empty list keys by the peer.
		if code := status(gw, "203.0.113.8:9999", "192.0.2.55"); code != http.StatusTooManyRequests {
			t.Fatalf("second request from 203.0.113.8 status %d, want 429 (keyed by peer, not Fly-Client-IP)", code)
		}
		// The header value is not a key when the peer is untrusted.
		if code := status(gw, "198.51.100.7:9", ""); code == http.StatusTooManyRequests {
			t.Fatalf("request from 198.51.100.7 was limited; limiter used Fly-Client-IP")
		}
	})

	t.Run("peer trusted", func(t *testing.T) {
		gw := newGW([]string{"203.0.113.8/32"})
		if code := status(gw, "203.0.113.8:1234", "198.51.100.7"); code == http.StatusTooManyRequests {
			t.Fatalf("first request limited: %d", code)
		}
		// Header is the key, so a later request from that address is the same bucket.
		if code := status(gw, "198.51.100.7:9", ""); code != http.StatusTooManyRequests {
			t.Fatalf("request from Fly-Client-IP status %d, want 429", code)
		}
		// A new header from the same trusted peer is a new key.
		if code := status(gw, "203.0.113.8:9999", "192.0.2.55"); code == http.StatusTooManyRequests {
			t.Fatalf("new Fly-Client-IP from a trusted peer was limited")
		}
	})
}

// TestAdminLimiterCapsKeys refuses a new key once the bucket map holds 4096
// keys. An existing key is still updated.
func TestAdminLimiterCapsKeys(t *testing.T) {
	rl := newRateLimiter(2)
	for i := 0; i < 4096; i++ {
		if !rl.allow(fmt.Sprintf("ip-%d", i)) {
			t.Fatalf("key %d refused before the cap", i)
		}
	}
	allowed := rl.allow("ip-new")
	rl.mu.Lock()
	n := len(rl.buckets)
	rl.mu.Unlock()
	if allowed || n != 4096 {
		t.Fatalf("4097th new key allowed=%v map length %d, want refused and 4096", allowed, n)
	}
	if !rl.allow("ip-0") {
		t.Fatal("existing key was refused while the map is full")
	}
}

// TestChargebackPolicyNotForwarded: chargeback, and observe after it loads as
// chargeback, return 501 and do not call the upstream.
func TestChargebackPolicyNotForwarded(t *testing.T) {
	for _, kind := range []string{"chargeback", "observe"} {
		t.Run(kind, func(t *testing.T) {
			var hits int
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits++
				w.WriteHeader(http.StatusOK)
			}))
			defer upstream.Close()
			loaded := config.NormalizePolicyKind(kind)
			gw, cfg := newTestGatewayWithUpstream(t, upstream, loaded)
			if cfg.Routes[0].Policy.Kind != "chargeback" {
				t.Fatalf("kind %q loaded as %q, want chargeback", kind, cfg.Routes[0].Policy.Kind)
			}
			req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
			w := httptest.NewRecorder()
			gw.ServeHTTP(w, req)
			if w.Code != http.StatusNotImplemented {
				t.Fatalf("status %d body %q, want 501", w.Code, w.Body.String())
			}
			if hits != 0 {
				t.Fatalf("upstream called %d times", hits)
			}
			if !strings.Contains(w.Body.String(), "Policy 'chargeback' not supported in OSS") {
				t.Fatalf("body %q", w.Body.String())
			}
		})
	}
}

// TestCapabilityValidateRequiresAdmin refuses a validate call that has no
// admin token, and does not return a caveat from the token in the body.
func TestCapabilityValidateRequiresAdmin(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()
	gw, _ := newTestGatewayWithUpstream(t, upstream, "public")
	mac, err := gw.macaroonSvc.Mint("lane-1201b-caveat", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	token := gw.macaroonSvc.Encode(mac)
	req := httptest.NewRequest(http.MethodPost, "/api/capability/validate", strings.NewReader(`{"token":"`+token+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	gw.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status %d body %s, want 401", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "lane-1201b-caveat") {
		t.Fatalf("body contains a caveat from the token: %s", w.Body.String())
	}
}

// TestGovernanceResetRequiresAdmin refuses a reset call that has no admin token.
func TestGovernanceResetRequiresAdmin(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer upstream.Close()
	gw, _ := newTestGatewayWithUpstream(t, upstream, "public")
	req := httptest.NewRequest(http.MethodPost, "/api/governance/reset", nil)
	w := httptest.NewRecorder()
	gw.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", w.Code)
	}
}

// TestDemoRouteNameProxiesUnlessEnabled forwards a route named api-micro when
// the demo flag is off (the zero value).
func TestDemoRouteNameProxiesUnlessEnabled(t *testing.T) {
	var hits int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"from":"upstream"}`))
	}))
	defer upstream.Close()
	cfg := &config.Config{
		Server: config.ServerConfig{Listen: ":8080"},
		Upstreams: map[string]config.Upstream{
			"backend": {URL: upstream.URL},
		},
		Routes: []config.Route{{
			Name:     "api-micro",
			Match:    config.RouteMatch{PathPrefix: "/api/"},
			Upstream: "backend",
			Policy:   config.RoutePolicy{Kind: "public"},
		}},
	}
	gw := newTestGateway(t, cfg)
	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	w := httptest.NewRecorder()
	gw.ServeHTTP(w, req)
	if hits != 1 {
		t.Fatalf("upstream calls %d, want 1", hits)
	}
	if strings.Contains(w.Body.String(), "Micro-payment verified") {
		t.Fatalf("mock body returned: %s", w.Body.String())
	}
}
