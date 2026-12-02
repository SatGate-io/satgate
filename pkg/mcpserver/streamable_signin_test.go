package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
)

// The in-process fixture can expire or revoke the exact bearer that opened a
// session, without a sleep, persistent credentials, or any network calls.
type streamSignInAuth struct {
	failures map[string]error
}

func (a *streamSignInAuth) Verify(_ context.Context, bearer string) (*TokenInfo, error) {
	err, known := a.failures[bearer]
	if !known {
		return nil, errors.New("malformed token")
	}
	if err != nil {
		return nil, err
	}
	return &TokenInfo{Scope: "*"}, nil
}

type streamSignInRequest struct {
	name, verb string
	body       any
	wantResult string
}

func streamSignInMethods() []streamSignInRequest {
	return []streamSignInRequest{
		{"tools_list", http.MethodPost, toolsListBody(), `"echo"`},
		{"tools_call", http.MethodPost, toolCallBody(2, "echo"), `"text":"ok"`},
		{"delete", http.MethodDelete, nil, ""},
	}
}

func (call streamSignInRequest) send(t *testing.T, h http.Handler, sid, bearer string) (int, http.Header, string) {
	t.Helper()
	if call.verb == http.MethodPost {
		return streamablePostHandler(t, h, "/mcp", sid, bearer, call.body)
	}
	r := httptest.NewRequest(call.verb, "/mcp", nil)
	if sid != "" {
		r.Header.Set(headerMCPSessionID, sid)
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Result().Header, w.Body.String()
}

func assertStreamInitializeRefusal(t *testing.T, h http.Handler, call streamSignInRequest, sid, bearer, wantBody string) {
	t.Helper()
	initStatus, initHdr, initBody := streamablePostHandler(t, h, "/mcp", "", bearer, initializeBody(protocolVersion20250326))
	if initStatus != http.StatusUnauthorized || !slices.Equal(initHdr.Values("WWW-Authenticate"), []string{wantChallenge}) || initBody != wantBody {
		t.Fatalf("initialize did not return the existing sign-in refusal (status %d)", initStatus)
	}
	status, hdr, body := call.send(t, h, sid, bearer)
	if status != initStatus || !slices.Equal(hdr.Values("WWW-Authenticate"), initHdr.Values("WWW-Authenticate")) || body != initBody {
		t.Fatalf("sign-in refusal differs from initialize: status %d, want %d; challenge matches: %t; body matches: %t",
			status, initStatus, slices.Equal(hdr.Values("WWW-Authenticate"), initHdr.Values("WWW-Authenticate")), body == initBody)
	}
	if hdr.Get(headerMCPSessionID) != "" || initHdr.Get(headerMCPSessionID) != "" {
		t.Fatal("refusal returned a session ID")
	}
}

const streamSignInRevokedBody = `{"code":"TOKEN_REVOKED","error":"token_revoked","message":"This credential has been revoked."}` + "\n"

func TestStreamableSignInBeforeMissingSession(t *testing.T) {
	s, p := newHeaderModeStreamable(t, WithOAuthChallenge(testMetadataURL))
	valid, malformed, expired, revoked := strconv.Itoa(1), strconv.Itoa(2), strconv.Itoa(3), strconv.Itoa(4)
	p.SetAuthenticator(&streamSignInAuth{failures: map[string]error{
		valid: nil, expired: errors.New("token expired"), revoked: errors.New("token revoked"),
	}})
	for _, call := range streamSignInMethods() {
		t.Run(call.name, func(t *testing.T) {
			for _, tc := range []struct{ name, bearer, body string }{
				{"missing", "", "authentication required\n"},
				{"malformed", malformed, "authentication failed\n"},
				{"expired", expired, "authentication failed\n"},
				{"revoked", revoked, streamSignInRevokedBody},
			} {
				t.Run(tc.name, func(t *testing.T) {
					assertStreamInitializeRefusal(t, s.Handler(), call, "", tc.bearer, tc.body)
				})
			}
			t.Run("valid", func(t *testing.T) {
				status, hdr, body := call.send(t, s.Handler(), "", valid)
				if status != http.StatusBadRequest || body != "Mcp-Session-Id required\n" || len(hdr.Values("WWW-Authenticate")) != 0 {
					t.Fatalf("valid bearer without a session: status %d, want the existing missing-session refusal", status)
				}
			})
		})
	}
	if streamSessionCount(s) != 0 || streamableForwardCount(p) != 0 {
		t.Fatal("a refused request created a session or reached the upstream")
	}
}

func TestStreamableSignInAfterInitialize(t *testing.T) {
	for _, call := range streamSignInMethods() {
		t.Run(call.name, func(t *testing.T) {
			s, p := newHeaderModeStreamable(t, WithOAuthChallenge(testMetadataURL))
			bearer := strconv.Itoa(1)
			auth := &streamSignInAuth{failures: map[string]error{bearer: nil}}
			p.SetAuthenticator(auth)
			h := s.Handler()
			sid := mustInitSessionHandler(t, h, bearer)
			const unknown = "mcp-unknown"

			for _, tc := range []struct{ name, body, verifierError string }{
				{"expired", "authentication failed\n", "token expired"},
				{"revoked", streamSignInRevokedBody, "token revoked"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					auth.failures[bearer] = errors.New(tc.verifierError)
					assertStreamInitializeRefusal(t, h, call, sid, bearer, tc.body)
					assertStreamInitializeRefusal(t, h, call, unknown, bearer, tc.body)
				})
			}
			if streamSessionCount(s) != 1 || streamableForwardCount(p) != 0 {
				t.Fatal("refused requests changed the session count or reached the upstream")
			}
			auth.failures[bearer] = nil
			if status, _, body := call.send(t, h, unknown, bearer); status != http.StatusNotFound || body != "session not found\n" {
				t.Fatalf("valid bearer with unknown session: status %d, want the existing 404", status)
			}
			// DELETE does not resume an idle-expired id; POST still does.
			idle := mustInitSessionHandler(t, h, bearer)
			if call.verb == http.MethodDelete {
				// Join the idle-close worker, including its log write, before leaving the fixture.
				synctest.Test(t, func(t *testing.T) {
					s.expireStreamableSession(idle)
					status, _, body := call.send(t, h, idle, bearer)
					if status != http.StatusNotFound || body != "session not found\n" {
						t.Fatalf("valid DELETE with expired session: status %d, want the existing 404", status)
					}
				})
			} else {
				synctest.Test(t, func(t *testing.T) {
					s.expireStreamableSession(idle)
					status, hdr, body := call.send(t, h, idle, bearer)
					assertStreamSignInResult(t, call, idle, status, hdr, body)
				})
			}
			status, hdr, body := call.send(t, h, sid, bearer)
			assertStreamSignInResult(t, call, sid, status, hdr, body)
			if call.verb == http.MethodDelete {
				if status, _, body := call.send(t, h, sid, bearer); status != http.StatusNotFound || body != "session not found\n" {
					t.Fatal("valid DELETE did not remove the session")
				}
			}
		})
	}
}

func assertStreamSignInResult(t *testing.T, call streamSignInRequest, sid string, status int, hdr http.Header, body string) {
	t.Helper()
	if status != http.StatusOK || hdr.Get(headerMCPSessionID) != sid {
		t.Fatalf("valid bearer with issued session ID: status %d or missing bound session header", status)
	}
	if call.verb == http.MethodDelete {
		if body != "" {
			t.Fatal("valid DELETE unexpectedly returned a body")
		}
		return
	}
	var resp Response
	if err := json.Unmarshal([]byte(body), &resp); err != nil || resp.Error != nil || !strings.Contains(string(resp.Result), call.wantResult) {
		t.Fatal("valid POST did not return the expected JSON-RPC result")
	}
}
