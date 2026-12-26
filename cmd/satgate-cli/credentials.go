package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func readTokenFile(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || len(data) > limit {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// Request headers that say nothing secret. Every other header a request
// carries counts as a credential, so a new one is covered without a change here.
var plainHeaders = map[string]bool{
	"Accept": true, "Accept-Encoding": true, "Content-Length": true, "Content-Type": true,
	"User-Agent": true, "X-Satgate-Tenant": true, "X-Tenant-Id": true,
}

// printableAddress is a gateway address without what may be secret in it: the
// user name and password, and a query.
func printableAddress(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return "(address cannot be read)"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String()
}

var errAddress = errors.New("the gateway address cannot be read")

// gatewayAddress puts the path of a request behind the configured address and
// keeps the query that address may have.
func gatewayAddress(configured, path string) string {
	configured, query, found := strings.Cut(configured, "?")
	address := strings.TrimRight(configured, "/") + path
	if found {
		address += "?" + query
	}
	return address
}

// send makes the request and follows no redirect: what the request carries
// goes to the configured gateway only. A timeout of zero is none.
//
// Go's own error quotes the whole address, with the user name in it, and may
// quote what a server sent. The error returned here holds only the scheme and
// host that were configured and a reason that comes from the network, not from
// the server.
func send(req *http.Request, timeout time.Duration) (*http.Response, error) {
	if req.URL.Host == "" {
		return nil, errAddress
	}
	client := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err == nil {
		return resp, nil
	}
	reason := errors.New("the request could not be completed")
	var failed *url.Error
	if errors.As(err, &failed) {
		var network net.Error
		var certificate *tls.CertificateVerificationError
		if errors.As(failed.Err, &network) || errors.As(failed.Err, &certificate) ||
			errors.Is(failed.Err, http.ErrSchemeMismatch) || errors.Is(failed.Err, io.EOF) {
			reason = failed.Err
		}
	}
	return nil, fmt.Errorf("%s %s://%s: %w", req.Method, req.URL.Scheme, req.URL.Host, reason)
}

// sentCredentials lists what the request behind an answer carried that can
// prove who sent it: its headers, and the user name, password and query of its
// address.
func sentCredentials(resp *http.Response) []string {
	if resp == nil || resp.Request == nil {
		return nil
	}
	var sent []string
	req := resp.Request
	for name, values := range req.Header {
		if plainHeaders[http.CanonicalHeaderKey(name)] {
			continue
		}
		for _, value := range values {
			sent = append(sent, value)
			if _, credential, ok := strings.Cut(value, " "); ok {
				sent = append(sent, strings.TrimSpace(credential))
			}
		}
	}
	if req.URL == nil {
		return sent
	}
	if req.URL.User != nil {
		password, _ := req.URL.User.Password()
		sent = append(sent, req.URL.User.Username(), password) // net/http put both into Authorization, read above
	}
	for _, part := range strings.FieldsFunc(req.URL.RawQuery, func(r rune) bool { return r == '&' || r == ';' }) {
		name, value, _ := strings.Cut(part, "=")
		if value == "" {
			value = name // a token alone, without a name
		}
		sent = append(sent, value)
		if plain, err := url.QueryUnescape(value); err == nil {
			sent = append(sent, plain)
		}
	}
	return sent
}

// secretFilter returns a function that replaces a text which holds a credential
// the request carried, or one of the given secrets from its body.
func secretFilter(resp *http.Response, inBody ...string) func(string) string {
	var forms []string
	for _, secret := range append(sentCredentials(resp), inBody...) {
		// The padding at the end of a token can be spelled in several ways.
		if secret = strings.TrimRight(secret, "="); secret != "" {
			for _, form := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
				forms = append(forms, strings.ToLower(form))
			}
		}
	}
	return func(text string) string {
		for _, form := range forms {
			if strings.Contains(strings.ToLower(text), form) {
				return "[removed]"
			}
		}
		return text
	}
}

// withoutSecrets returns a server's JSON answer as text that can be printed:
// every name and text in it goes through secretFilter. An answer that is not
// JSON gives "".
func withoutSecrets(resp *http.Response, body []byte, inBody ...string) string {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var answer any
	if decoder.Decode(&answer) != nil {
		return ""
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ""
	}
	clean := secretFilter(resp, inBody...)
	var walk func(any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case string:
			return clean(x)
		case json.Number:
			if text := clean(x.String()); text != x.String() {
				return text
			}
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		case map[string]any:
			out := make(map[string]any, len(x))
			for name, value := range x {
				out[clean(name)] = walk(value)
			}
			return out
		}
		return v
	}
	var text strings.Builder
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(walk(answer)) != nil {
		return ""
	}
	return strings.TrimSpace(text.String())
}

func withoutTokenEnv(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if !strings.EqualFold(key, "SATGATE_TOKEN") {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func (p *wrapProxy) childURL(address string, authenticate bool) (string, error) {
	u := url.URL{Scheme: "http", Host: address}
	if authenticate {
		var secret [32]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return "", err
		}
		password := hex.EncodeToString(secret[:])
		u.User = url.UserPassword("wrap", password)
		p.proxyAuth = base64.StdEncoding.EncodeToString([]byte("wrap:" + password))
	}
	return u.String(), nil
}

func (p *wrapProxy) checkProxyAuth(w http.ResponseWriter, r *http.Request) bool {
	if p.proxyAuth != "" {
		scheme, credential, _ := strings.Cut(r.Header.Get("Proxy-Authorization"), " ")
		if !strings.EqualFold(scheme, "Basic") || subtle.ConstantTimeCompare([]byte(credential), []byte(p.proxyAuth)) != 1 {
			w.Header().Set("Proxy-Authenticate", `Basic realm="wrap"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return false
		}
	}
	return true
}
