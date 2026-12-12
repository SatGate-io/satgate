package mcpserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"
)

type nonHostedStreamVerifier struct{ calls int }

func (v *nonHostedStreamVerifier) Verify(context.Context, string) (*TokenInfo, error) {
	v.calls++
	return nil, errors.New("malformed token")
}

func newNonHostedSignInFixture(t *testing.T, mode string) (http.Handler, *nonHostedStreamVerifier) {
	t.Helper()
	s, p := newHeaderModeStreamable(t)
	p.config.Auth.Mode = mode
	if mode == "config" {
		p.config.Auth.Token = strconv.Itoa(1)
	}
	verifier := &nonHostedStreamVerifier{}
	p.SetAuthenticator(verifier)
	return s.Handler(), verifier
}

func assertNonHostedStreamResponse(t *testing.T, status int, header http.Header, body string, wantStatus int, wantBody string) {
	t.Helper()
	wantHeader := http.Header{
		"Content-Type":           {"text/plain; charset=utf-8"},
		"X-Content-Type-Options": {"nosniff"},
	}
	if status != wantStatus || body != wantBody || !reflect.DeepEqual(header, wantHeader) {
		t.Fatalf("status %d, want %d; body matches: %t; headers match: %t", status, wantStatus, body == wantBody, reflect.DeepEqual(header, wantHeader))
	}
}

// Port of the review's OSS probe, with all response headers pinned and
// malformed bearers covered even when verifier errors would be soft.
func TestStreamableNonHostedMissingSessionParity(t *testing.T) {
	for _, mode := range []string{"header", "config", "none", "metadata"} {
		t.Run(mode, func(t *testing.T) {
			h, verifier := newNonHostedSignInFixture(t, mode)
			for _, tc := range []struct{ name, bearer string }{
				{"missing", ""},
				{"malformed", strconv.Itoa(2)},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Run("tools_list", func(t *testing.T) {
						status, header, body := streamablePostHandler(t, h, "/mcp", "", tc.bearer, toolsListBody())
						assertNonHostedStreamResponse(t, status, header, body, http.StatusBadRequest, "Mcp-Session-Id required\n")
					})
					t.Run("delete", func(t *testing.T) {
						r := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
						if tc.bearer != "" {
							r.Header.Set("Authorization", "Bearer "+tc.bearer)
						}
						w := httptest.NewRecorder()
						h.ServeHTTP(w, r)
						assertNonHostedStreamResponse(t, w.Code, w.Result().Header, w.Body.String(), http.StatusBadRequest, "Mcp-Session-Id required\n")
					})
				})
			}
			if verifier.calls != 0 {
				t.Error("verified a bearer before requiring a session ID")
			}
		})
	}
}

func TestStreamableNonHostedInitializeAuth(t *testing.T) {
	for _, mode := range []string{"header", "config"} {
		t.Run(mode, func(t *testing.T) {
			h, _ := newNonHostedSignInFixture(t, mode)
			for _, tc := range []struct{ name, bearer, body string }{
				{"missing", "", "authentication required\n"},
				{"malformed", strconv.Itoa(2), "authentication failed\n"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					status, header, body := streamablePostHandler(t, h, "/mcp", "", tc.bearer, initializeBody(protocolVersion20250326))
					assertNonHostedStreamResponse(t, status, header, body, http.StatusUnauthorized, tc.body)
				})
			}
		})
	}
}
