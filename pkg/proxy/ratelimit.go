package proxy

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// maxAdminLimiterKeys is the most distinct keys the admin limiter keeps.
// A new key is refused once the map is full; an existing key still updates.
const maxAdminLimiterKeys = 4096

// rateLimiter implements a simple in-memory token bucket rate limiter
// keyed by IP address. Designed for admin API protection.
type rateLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*bucket
	rate      int           // requests per window
	window    time.Duration // sliding window size
	cleanup   time.Duration // how often to purge expired entries
	lastPurge time.Time
}

type bucket struct {
	tokens []time.Time // timestamps of recent requests
}

// newRateLimiter creates a rate limiter. rate=0 means unlimited.
func newRateLimiter(requestsPerMinute int) *rateLimiter {
	return &rateLimiter{
		buckets:   make(map[string]*bucket),
		rate:      requestsPerMinute,
		window:    time.Minute,
		cleanup:   5 * time.Minute,
		lastPurge: time.Now(),
	}
}

// allow checks if a request from the given key should be allowed.
// Returns true if allowed, false if rate limited.
func (rl *rateLimiter) allow(key string) bool {
	if rl.rate <= 0 {
		return true // unlimited
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-rl.window)

	// Periodic cleanup of stale entries
	if now.Sub(rl.lastPurge) > rl.cleanup {
		for k, b := range rl.buckets {
			b.prune(cutoff)
			if len(b.tokens) == 0 {
				delete(rl.buckets, k)
			}
		}
		rl.lastPurge = now
	}

	b, ok := rl.buckets[key]
	if !ok {
		if len(rl.buckets) >= maxAdminLimiterKeys {
			return false
		}
		b = &bucket{}
		rl.buckets[key] = b
	}

	// Prune old tokens
	b.prune(cutoff)

	if len(b.tokens) >= rl.rate {
		return false
	}

	b.tokens = append(b.tokens, now)
	return true
}

// prune removes timestamps older than cutoff
func (b *bucket) prune(cutoff time.Time) {
	i := 0
	for i < len(b.tokens) && b.tokens[i].Before(cutoff) {
		i++
	}
	if i > 0 {
		b.tokens = b.tokens[i:]
	}
}

// extractIP gets the client IP from trusted sources only.
// Fly-Client-IP is honored only when the TCP peer in RemoteAddr is inside
// trustedCIDRs (AdminConfig.TrustedProxyCIDRs). An empty list ignores the
// header and uses RemoteAddr.
func extractIP(r *http.Request, trustedCIDRs []string) string {
	if flyIP := strings.TrimSpace(r.Header.Get("Fly-Client-IP")); flyIP != "" && peerInTrustedCIDRs(r.RemoteAddr, trustedCIDRs) {
		return flyIP
	}

	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// peerInTrustedCIDRs reports whether the TCP peer is inside one of cidrs.
// An empty list matches nothing. A bare IP is treated as a single host.
func peerInTrustedCIDRs(remoteAddr string, cidrs []string) bool {
	if len(cidrs) == 0 {
		return false
	}
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, raw := range cidrs {
		c := strings.TrimSpace(raw)
		if c == "" {
			continue
		}
		if _, network, err := net.ParseCIDR(c); err == nil {
			if network.Contains(ip) {
				return true
			}
			continue
		}
		if one := net.ParseIP(c); one != nil && one.Equal(ip) {
			return true
		}
	}
	return false
}
