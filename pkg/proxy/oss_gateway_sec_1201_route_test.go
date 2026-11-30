package proxy

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/satgate-io/satgate/pkg/config"
)

// promotedRouteWriteHook is nil in production. These tests set it so the
// first install pauses after the append and before the route-table unlock.

func TestSameNamePromotionWaitsForTheInstallLock(t *testing.T) {
	gw := newTestGateway(t, &config.Config{
		Server: config.ServerConfig{Listen: ":8080"},
		Admin:  config.AdminConfig{Token: "admin-secret"},
	})
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	promotedRouteWriteHook = func() {
		first := false
		once.Do(func() { first = true })
		if !first {
			return
		}
		close(entered)
		<-release
	}
	t.Cleanup(func() { promotedRouteWriteHook = nil })

	const name = "shared-route"
	first := &agentPolicy{ID: "pol_a", Name: name, Kind: "public", PathPrefix: "/a/"}
	second := &agentPolicy{ID: "pol_b", Name: name, Kind: "public", PathPrefix: "/b/"}

	err1 := make(chan error, 1)
	go func() { err1 <- gw.installPromotedPolicy(first) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first install did not pause inside the write section")
	}

	err2 := make(chan error, 1)
	go func() { err2 <- gw.installPromotedPolicy(second) }()
	select {
	case err := <-err2:
		t.Fatalf("second install returned during the pause: err=%v routesNamed=%d", err, countRoutesNamed(gw, name))
	case <-time.After(300 * time.Millisecond):
	}

	close(release)
	var got1, got2 error
	select {
	case got1 = <-err1:
	case <-time.After(5 * time.Second):
		t.Fatal("first install did not return after release")
	}
	select {
	case got2 = <-err2:
	case <-time.After(5 * time.Second):
		t.Fatal("second install did not return after release")
	}
	if (got1 == nil) == (got2 == nil) {
		t.Fatalf("want one success and one errRouteNameInUse, got %v and %v", got1, got2)
	}
	if got1 != nil && got1 != errRouteNameInUse {
		t.Fatalf("first error = %v, want nil or errRouteNameInUse", got1)
	}
	if got2 != nil && got2 != errRouteNameInUse {
		t.Fatalf("second error = %v, want nil or errRouteNameInUse", got2)
	}
	if n := countRoutesNamed(gw, name); n != 1 {
		t.Fatalf("route table has %d routes named %q, want 1", n, name)
	}
}

func TestRouteReadWaitsForTheInstallLock(t *testing.T) {
	gw := newTestGateway(t, &config.Config{
		Server: config.ServerConfig{Listen: ":8080"},
		Admin:  config.AdminConfig{Token: "admin-secret"},
		Routes: []config.Route{{
			Name:     "existing",
			Match:    config.RouteMatch{PathPrefix: "/existing/"},
			Upstream: "backend",
			Policy:   config.RoutePolicy{Kind: "public"},
		}},
		Upstreams: map[string]config.Upstream{
			"backend": {URL: "http://127.0.0.1:1"},
		},
	})
	entered := make(chan struct{})
	release := make(chan struct{})
	promotedRouteWriteHook = func() {
		close(entered)
		<-release
	}
	t.Cleanup(func() { promotedRouteWriteHook = nil })

	const name = "promoted-route"
	go func() {
		_ = gw.installPromotedPolicy(&agentPolicy{
			ID: "pol_read", Name: name, Kind: "public", PathPrefix: "/promoted/",
		})
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("install did not pause inside the write section")
	}

	found := make(chan *config.Route, 1)
	go func() {
		found <- gw.matchRoute(httptest.NewRequest(http.MethodGet, "/promoted/x", nil))
	}()
	select {
	case route := <-found:
		got := ""
		if route != nil {
			got = route.Name
		}
		t.Fatalf("matchRoute returned during the pause: name=%q", got)
	case <-time.After(300 * time.Millisecond):
	}

	close(release)
	select {
	case route := <-found:
		if route == nil || route.Name != name {
			got := ""
			if route != nil {
				got = route.Name
			}
			t.Fatalf("matchRoute after install: name=%q, want %q", got, name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("matchRoute did not return after install")
	}
}
