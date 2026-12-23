package serve_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/serve"
)

// The serve port is public, so per-IP limits must key off the real peer
// address. Any middleware that rewrites RemoteAddr from request headers before
// the limiter runs hands every client an unlimited budget for the cost of one
// header, and also lets them grow the limiter's per-IP map without bound.
func TestRateLimitCannotBeBypassedWithForwardedHeaders(t *testing.T) {
	spoofHeaders := []string{"X-Forwarded-For", "X-Real-IP", "True-Client-IP"}

	for _, header := range spoofHeaders {
		t.Run(header, func(t *testing.T) {
			cfg, svc, deriv := testEnv(t)
			cfg.Server.TrustedProxies = nil // not behind any proxy
			cfg.RateLimit.ServeRPSPerIP = 2
			h := serve.New(cfg, slog.Default(), svc, deriv).Routes()

			blocked := 0
			const attempts = 50
			for i := range attempts {
				r := httptest.NewRequest(http.MethodGet, "http://cdn.example.com/myfiles/x.jpg", nil)
				r.RemoteAddr = "203.0.113.9:1234" // one attacker socket throughout
				r.Header.Set(header, "10.1."+strconv.Itoa(i/250)+"."+strconv.Itoa(i%250))
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code == http.StatusTooManyRequests {
					blocked++
				}
			}
			if blocked == 0 {
				t.Errorf("rate limit fully bypassed by rotating %s: all %d requests passed", header, attempts)
			}
		})
	}
}

// With a trusted proxy configured, the forwarded address is authoritative and
// distinct clients behind it must get independent budgets.
func TestTrustedProxyForwardedIPIsHonoured(t *testing.T) {
	cfg, svc, deriv := testEnv(t)
	cfg.Server.TrustedProxies = []string{"203.0.113.0/24"}
	cfg.RateLimit.ServeRPSPerIP = 2
	h := serve.New(cfg, slog.Default(), svc, deriv).Routes()

	// One forwarded client hammering: must eventually be limited.
	blocked := 0
	for range 50 {
		r := httptest.NewRequest(http.MethodGet, "http://cdn.example.com/myfiles/x.jpg", nil)
		r.RemoteAddr = "203.0.113.9:1234"
		r.Header.Set("X-Forwarded-For", "198.51.100.7")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code == http.StatusTooManyRequests {
			blocked++
		}
	}
	if blocked == 0 {
		t.Error("forwarded client behind a trusted proxy was never rate limited")
	}

	// A different forwarded client should still be served.
	r := httptest.NewRequest(http.MethodGet, "http://cdn.example.com/myfiles/x.jpg", nil)
	r.RemoteAddr = "203.0.113.9:1234"
	r.Header.Set("X-Forwarded-For", "198.51.100.8")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code == http.StatusTooManyRequests {
		t.Error("a second client behind the proxy shares the first client's budget")
	}
}
