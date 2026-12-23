// Package ratelimit provides per-IP token-bucket limits for the serve port.
package ratelimit

import (
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/pcmehrdad/neo-cdn/internal/config"
)

// idleTTL is how long an unused per-IP bucket is kept. A limiter that has been
// idle this long has refilled completely, so dropping it changes nothing.
const idleTTL = 10 * time.Minute

// entry is one per-IP bucket plus the time it was last touched.
type entry struct {
	lim  *rate.Limiter
	seen time.Time
}

// Limiter enforces general and transform-miss limits.
type Limiter struct {
	mu       sync.Mutex
	general  map[string]*entry
	xform    map[string]*entry
	serveRPS float64
	xformRPS float64
	trusted  []*net.IPNet
	nextGC   time.Time
}

// New builds a limiter from config.
func New(cfg *config.Config) *Limiter {
	var nets []*net.IPNet
	for _, cidr := range cfg.Server.TrustedProxies {
		_, n, err := net.ParseCIDR(cidr)
		if err == nil {
			nets = append(nets, n)
		}
	}
	serve := cfg.RateLimit.ServeRPSPerIP
	if serve <= 0 {
		serve = 60
	}
	xform := cfg.RateLimit.TransformMissRPSPerIP
	if xform <= 0 {
		xform = 5
	}
	return &Limiter{
		general:  map[string]*entry{},
		xform:    map[string]*entry{},
		serveRPS: serve,
		xformRPS: xform,
		trusted:  nets,
	}
}

// ClientIP extracts the client IP, honoring X-Forwarded-For only from trusted proxies.
//
// XFF is client, proxy1, …, proxyN (left = original client, right = most recent
// hop). A client can prepend spoofed addresses, so we walk right→left and skip
// hops that are themselves trusted proxies; the first non-trusted address is
// the client. Taking parts[0] would let anyone defeat per-IP rate limits.
func (l *Limiter) ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil || !l.isTrusted(ip) {
		return host
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := splitComma(xff)
		for i := len(parts) - 1; i >= 0; i-- {
			p := net.ParseIP(parts[i])
			if p == nil {
				continue
			}
			if !l.isTrusted(p) {
				return parts[i]
			}
		}
		// Entire chain is trusted (or unparseable): fall back to the peer we
		// already authenticated as a proxy, not the leftmost spoofable entry.
		return host
	}
	if xri := trimSpace(r.Header.Get("X-Real-IP")); xri != "" {
		return xri
	}
	return host
}

func (l *Limiter) isTrusted(ip net.IP) bool {
	for _, n := range l.trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func splitComma(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			part := trimSpace(s[start:i])
			if part != "" {
				out = append(out, part)
			}
			start = i + 1
		}
	}
	return out
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}

func (l *Limiter) get(m map[string]*entry, ip string, rps float64) *rate.Limiter {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	e, ok := m[ip]
	if !ok {
		e = &entry{lim: rate.NewLimiter(rate.Limit(rps), int(rps)+1)}
		m[ip] = e
	}
	e.seen = now
	l.sweepLocked(now)
	return e.lim
}

// sweepLocked drops idle buckets. Without it these maps only ever grow, and a
// public listener sees effectively unbounded distinct source addresses — the
// limiter itself becomes the memory-exhaustion vector.
func (l *Limiter) sweepLocked(now time.Time) {
	if now.Before(l.nextGC) {
		return
	}
	l.nextGC = now.Add(time.Minute)
	for _, m := range []map[string]*entry{l.general, l.xform} {
		for ip, e := range m {
			if now.Sub(e.seen) > idleTTL {
				delete(m, ip)
			}
		}
	}
}

// AllowGeneral returns false if the general serve budget is exhausted.
func (l *Limiter) AllowGeneral(ip string) bool {
	return l.get(l.general, ip, l.serveRPS).Allow()
}

// AllowTransformMiss returns false if the transform-miss budget is exhausted.
func (l *Limiter) AllowTransformMiss(ip string) bool {
	return l.get(l.xform, ip, l.xformRPS).Allow()
}

// Tracked reports how many per-IP buckets are currently held (for tests/metrics).
func (l *Limiter) Tracked() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.general) + len(l.xform)
}
