package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// This file can also run unmodified on the pre-flag base via a Go overlay.
func TestUpstreamResultJSONReadBoundary(t *testing.T) {
	const limit = 10 * 1024 * 1024
	const prefix = `{"jsonrpc":"2.0","id":1,"result":"`
	const suffix = `"}`
	atCap := prefix + strings.Repeat("x", limit-len(prefix)-len(suffix)) + suffix
	underCap := atCap[:len(atCap)-len(suffix)-1] + suffix
	for _, contentType := range []string{"application/json", "application/octet-stream"} {
		for _, tc := range []struct {
			name, body, delivered string
			length, stall, flag   bool
		}{
			{name: "at-cap-stalled", body: atCap, delivered: atCap, stall: true},
			{name: "at-cap-content-length", body: atCap, delivered: atCap, length: true, flag: true},
			{name: "at-cap-chunked-closed", body: atCap, delivered: atCap},
			{name: "over-cap", body: atCap + "!", delivered: atCap},
			{name: "under-cap", body: underCap, delivered: underCap, flag: true},
		} {
			t.Run(strings.TrimPrefix(contentType, "application/")+"/"+tc.name, func(t *testing.T) {
				startedHold, endedHold, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", contentType)
					if tc.length {
						w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)))
					} else {
						w.(http.Flusher).Flush() // force chunked framing
					}
					if tc.stall {
						close(startedHold)
						defer close(endedHold)
					}
					_, _ = io.WriteString(w, tc.body)
					if tc.stall {
						w.(http.Flusher).Flush()
						// Do not end the hold on request cancellation. The test
						// must observe delivery before the peer closes its reply.
						select {
						case <-time.After(5 * time.Second):
						case <-release:
						}
					}
				}))
				defer srv.Close()
				defer close(release)
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				transport := NewStreamableHTTPTransport(srv.URL, nil, false, true)
				if err := transport.Connect(ctx); err != nil {
					t.Fatal(err)
				}
				defer transport.Close()
				client := &UpstreamClient{name: "fixture", transport: transport}
				m := &UpstreamManager{defaultUp: client.name, clients: map[string]*UpstreamClient{client.name: client}}
				go m.readLoop(ctx, client)

				start := time.Now()
				resp, err := m.sendRequest(ctx, client, MethodToolsCall, nil, 7*time.Second)
				elapsed := time.Since(start)
				if tc.stall {
					t.Logf("STALLED %s delivered=%t elapsed=%v", contentType, resp != nil, elapsed)
					// The upstream holds its reply open for 5s after the last
					// byte. Delivery must not wait for that close. Reading 10 MiB
					// under -race on a loaded CI runner takes over 1s, so the
					// bound sits between that and the hold; the endedHold check
					// below is the exact test of "before the peer closes".
					if elapsed >= 3*time.Second {
						t.Errorf("stalled reply took %v; want under 3s (the upstream holds 5s)", elapsed)
					}
					select {
					case <-startedHold:
					default:
						t.Error("upstream did not start holding the reply")
					}
					select {
					case <-endedHold:
						t.Error("upstream stopped holding the reply before delivery")
					default:
					}
				}
				if err != nil || resp == nil {
					t.Fatalf("missing upstream reply: %v", err)
				}
				// Only the original baseline lacks the flag. It still runs
				// the same timing and full delivered-byte assertions.
				if flag := reflect.ValueOf(resp).Elem().FieldByName("UpstreamResultOnlyV2"); flag.IsValid() && flag.Bool() != tc.flag {
					t.Errorf("result-only provenance = %t, want %t", flag.Bool(), tc.flag)
				}
				got, err := json.Marshal(resp)
				if err != nil || !bytes.Equal(got, []byte(tc.delivered)) {
					t.Fatalf("delivered bytes differ: got %d bytes, want %d, marshal error: %v", len(got), len(tc.delivered), err)
				}
				t.Logf("BOUNDARY %s/%s %d %x", contentType, tc.name, len(got), sha256.Sum256(got))
			})
		}
	}
}
