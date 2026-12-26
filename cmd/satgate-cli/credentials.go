package main

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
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

// withoutSecrets returns a server's JSON answer as text that can be printed:
// a name or a text in it that holds one of the secrets is replaced. An answer
// that is not JSON gives "".
func withoutSecrets(body []byte, secrets ...string) string {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var answer any
	if decoder.Decode(&answer) != nil {
		return ""
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ""
	}
	var forms []string
	for _, secret := range secrets {
		// The padding at the end of a token can be spelled in several ways.
		if secret = strings.TrimRight(secret, "="); secret != "" {
			for _, form := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
				forms = append(forms, strings.ToLower(form))
			}
		}
	}
	clean := func(text string) string {
		for _, form := range forms {
			if strings.Contains(strings.ToLower(text), form) {
				return "[removed]"
			}
		}
		return text
	}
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
