package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// keyServer answers for every host name and notes what it was asked for.
type keyServer struct {
	*httptest.Server
	mu    sync.Mutex
	asked []string
}

func newKeyServer(t *testing.T, answer http.HandlerFunc) *keyServer {
	s := &keyServer{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked = append(s.asked, "https://"+r.Host+r.URL.String())
		s.mu.Unlock()
		answer(w, r)
	}))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

// addresses gives what was asked for since the last call.
func (s *keyServer) addresses() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	asked := s.asked
	s.asked = nil
	return asked
}

// client is the client of the command, led to this server for every address.
func (s *keyServer) client(trustServer bool) *http.Client {
	c := newClient()
	tr := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, s.Listener.Addr().String())
	}}
	if trustServer {
		roots := s.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
		tr.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: "example.com"} // the name in the test certificate
	}
	c.Transport = tr
	return c
}

// runFetch runs the command with keys from the server.
func runFetch(t *testing.T, client *http.Client, issuer string, receipt, signatures object) (code int, stdout, stderr string) {
	t.Helper()
	dir := t.TempDir()
	r, s := filepath.Join(dir, "receipt.json"), filepath.Join(dir, "signatures.json")
	must(t, os.WriteFile(r, encode(t, receipt), 0o600))
	must(t, os.WriteFile(s, encode(t, signatures), 0o600))
	var out, errOut bytes.Buffer
	code = run([]string{"--issuer", issuer, "--receipt", r, "--signatures", s}, &out, &errOut, client)
	return code, out.String(), errOut.String()
}

func TestKeysFromTheIssuer(t *testing.T) {
	s := aSigner(t)
	server := newKeyServer(t, func(w http.ResponseWriter, _ *http.Request) { w.Write(s.keySet(t)) })
	for _, issuer := range trustedIssuers {
		receipt := s.receipt(t, issuer, "rcpt_fetch")
		code, out, _ := runFetch(t, server.client(true), issuer, receipt, s.signatures(t, receipt))
		if code != exitValid || !strings.Contains(out, "Keys: "+issuer+", from "+issuer+"/.well-known/jwks.json\n") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
		if asked := server.addresses(); !slices.Equal(asked, []string{issuer + "/.well-known/jwks.json"}) {
			t.Fatalf("asked %q", asked)
		}
	}
}

// TestKeysNeverFromTheReceipt has a receipt that is sound by the keys it
// brings and by the keys at the address it names, but not by its issuer's.
func TestKeysNeverFromTheReceipt(t *testing.T) {
	issuer, forger := trustedIssuers[0], otherSigner(t)
	server := newKeyServer(t, func(w http.ResponseWriter, r *http.Request) {
		if "https://"+r.Host == issuer {
			w.Write(aSigner(t).keySet(t))
			return
		}
		w.Write(forger.keySet(t))
	})
	receipt := forger.receipt(t, issuer, "rcpt_forged", set("jwks_url", "https://forger.example"+keysPath))
	code, out, _ := runFetch(t, server.client(true), issuer, receipt, forger.signatures(t, receipt))
	if code != exitNotValid || strings.Contains(out, ": valid") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if asked := server.addresses(); !slices.Equal(asked, []string{issuer + keysPath}) {
		t.Fatalf("asked %q", asked)
	}
	// The issuer's own signatures do not outweigh a foreign key address.
	own := aSigner(t)
	receipt = own.receipt(t, issuer, "rcpt_address", set("jwks_url", "https://forger.example"+keysPath))
	code, out, _ = runFetch(t, server.client(true), issuer, receipt, own.signatures(t, receipt))
	if code != exitNotValid || !strings.Contains(out, "names another address for the keys") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestKeysCannotBeFetched(t *testing.T) {
	s, issuer := aSigner(t), trustedIssuers[1]
	receipt := s.receipt(t, issuer, "rcpt_no-keys")
	signatures := s.signatures(t, receipt)
	keys := s.keySet(t)
	// Every answer but the silent one holds the right keys, so that only the
	// rule under test stands between it and exit 0.
	for name, answer := range map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == keysPath {
				w.Header().Set("Location", "/moved")
				w.WriteHeader(http.StatusFound)
			}
			w.Write(keys)
		},
		"status 500": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write(keys)
		},
		"too much": func(w http.ResponseWriter, _ *http.Request) {
			w.Write(keys)
			w.Write(bytes.Repeat([]byte(" "), maxKeys))
		},
		"silence": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"silence after the keys": func(w http.ResponseWriter, r *http.Request) {
			w.Write(keys)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
	} {
		t.Run(name, func(t *testing.T) {
			server := newKeyServer(t, answer)
			client := server.client(true)
			if strings.HasPrefix(name, "silence") {
				client.Timeout = 300 * time.Millisecond
			}
			expectNoKeys(t, client, issuer, receipt, signatures)
			if asked := server.addresses(); len(asked) != 1 {
				t.Fatalf("asked %q", asked)
			}
		})
	}
	answer := func(w http.ResponseWriter, _ *http.Request) { w.Write(keys) }
	t.Run("certificate of nobody known", func(t *testing.T) {
		expectNoKeys(t, newKeyServer(t, answer).client(false), issuer, receipt, signatures)
	})
	t.Run("no server", func(t *testing.T) {
		server := newKeyServer(t, answer)
		client := server.client(true)
		server.Close()
		expectNoKeys(t, client, issuer, receipt, signatures)
	})
	if limit := newClient().Timeout; limit <= 0 || limit > 30*time.Second {
		t.Fatalf("the time limit is %s", limit)
	}
}

func expectNoKeys(t *testing.T, client *http.Client, issuer string, receipt, signatures object) {
	t.Helper()
	code, out, errOut := runFetch(t, client, issuer, receipt, signatures)
	if code != exitNoKeys || !strings.Contains(errOut, "the keys could not be fetched") {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	if strings.Contains(out, "valid") || strings.Contains(out, "absent") || !strings.Contains(out, "Keys: not used") {
		t.Fatalf("a result without keys:\n%s", out)
	}
}
