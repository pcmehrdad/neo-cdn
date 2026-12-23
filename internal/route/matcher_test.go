package route_test

import (
	"errors"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
	"github.com/pcmehrdad/neo-cdn/internal/route"
)

func TestLongestBasePathWins(t *testing.T) {
	m := route.New([]config.RouteConfig{
		{Host: "cdn.example.com", BasePath: "/myfiles/", Bucket: "mybucket"},
		{Host: "cdn.example.com", BasePath: "/myfiles/special/", Bucket: "mybucket"},
	})
	match, ok, err := m.Resolve("cdn.example.com", "/myfiles/special/2024/a.png")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	if match.BasePath != "/myfiles/special/" || match.Key != "2024/a.png" {
		t.Fatalf("got %+v", match)
	}
}

func TestHostPortStripped(t *testing.T) {
	m := route.New([]config.RouteConfig{
		{Host: "localhost", BasePath: "/myfiles/", Bucket: "mybucket"},
	})
	match, ok, err := m.Resolve("localhost:4102", "/myfiles/2024/a.png")
	if err != nil || !ok || match.Key != "2024/a.png" {
		t.Fatalf("got %+v ok=%v err=%v", match, ok, err)
	}
}

func TestTraversalRejected(t *testing.T) {
	m := route.New([]config.RouteConfig{
		{Host: "cdn.example.com", BasePath: "/myfiles/", Bucket: "mybucket"},
	})
	_, ok, err := m.Resolve("cdn.example.com", "/myfiles/../etc/passwd")
	if ok || !errors.Is(err, pathutil.ErrInvalidKey) {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestNoMatch(t *testing.T) {
	m := route.New([]config.RouteConfig{
		{Host: "cdn.example.com", BasePath: "/myfiles/", Bucket: "mybucket"},
	})
	_, ok, err := m.Resolve("other.example.com", "/myfiles/a.png")
	if err != nil || ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestCanonicalRemainder(t *testing.T) {
	m := route.New([]config.RouteConfig{
		{Host: "cdn.example.com", BasePath: "/custom/sample/", Bucket: "mybucket"},
	})
	match, ok, err := m.Resolve("cdn.example.com", "/custom/sample//2024//a.png/")
	if err != nil || !ok || match.Key != "2024/a.png" {
		t.Fatalf("got %+v ok=%v err=%v", match, ok, err)
	}
}
