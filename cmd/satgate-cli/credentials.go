package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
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
	r.Header.Del("Proxy-Authorization")
	return true
}
