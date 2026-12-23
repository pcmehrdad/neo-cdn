package ratelimit_test

import (
	"net/http"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/ratelimit"
)

func TestClientIPIgnoresSpoofedLeftmostXFF(t *testing.T) {
	lim := ratelimit.New(&config.Config{
		Server: config.ServerConfig{
			TrustedProxies: []string{"10.0.0.0/8"},
		},
	})
	r := &http.Request{
		RemoteAddr: "10.0.0.1:443",
		Header:     http.Header{},
	}
	// Attacker prepends a fake client; the proxy appends the real peer it saw.
	r.Header.Set("X-Forwarded-For", "198.51.100.1, 203.0.113.50")
	got := lim.ClientIP(r)
	if got != "203.0.113.50" {
		t.Fatalf("ClientIP=%q, want real client 203.0.113.50 (not spoofed leftmost)", got)
	}
}

func TestClientIPSkipsTrustedHopsFromRight(t *testing.T) {
	lim := ratelimit.New(&config.Config{
		Server: config.ServerConfig{
			TrustedProxies: []string{"10.0.0.0/8", "192.168.0.0/16"},
		},
	})
	r := &http.Request{
		RemoteAddr: "10.0.0.2:443",
		Header:     http.Header{},
	}
	// client, edge-proxy(trusted), ingress(trusted)
	r.Header.Set("X-Forwarded-For", "198.51.100.9, 192.168.1.5, 10.0.0.9")
	got := lim.ClientIP(r)
	if got != "198.51.100.9" {
		t.Fatalf("ClientIP=%q, want 198.51.100.9", got)
	}
}

func TestClientIPWithoutTrustedProxyIgnoresXFF(t *testing.T) {
	lim := ratelimit.New(&config.Config{})
	r := &http.Request{
		RemoteAddr: "203.0.113.9:1234",
		Header:     http.Header{},
	}
	r.Header.Set("X-Forwarded-For", "198.51.100.1")
	got := lim.ClientIP(r)
	if got != "203.0.113.9" {
		t.Fatalf("ClientIP=%q, want RemoteAddr host", got)
	}
}
