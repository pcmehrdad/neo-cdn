package serve_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/cache"
	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/object"
	"github.com/pcmehrdad/neo-cdn/internal/serve"
	"github.com/pcmehrdad/neo-cdn/internal/storage"
	"github.com/pcmehrdad/neo-cdn/internal/version"
)

func testEnv(t *testing.T) (*config.Config, *object.Service, *cache.Store) {
	t.Helper()
	dir := t.TempDir()
	cfg := &config.Config{
		Node: config.NodeConfig{ID: "node-1", Name: "t"},
		Server: config.ServerConfig{
			MaxUploadSize: 1 << 20, ShutdownTimeout: time.Second,
			APIPort: "1", ServePort: "2", SyncPort: "3",
		},
		Storage: config.StorageConfig{DataDir: dir},
		S3: config.S3Config{
			Region: "us-east-1", DefaultBucket: "mybucket",
			Credentials: []config.S3Credential{{AccessKey: "a", SecretKey: "b"}},
		},
		Routes: []config.RouteConfig{
			{Host: "cdn.example.com", BasePath: "/myfiles/", Bucket: "mybucket"},
		},
		Transforms: config.TransformsConfig{
			Enabled: true, MaxWidth: 4096, MaxHeight: 4096, MaxPixels: 20_000_000,
			QualityMin: 40, QualityMax: 90, AllowUpscale: false,
			AllowedFit:         []string{"cover", "contain", "inside"},
			AllowedSourceTypes: []string{"image/jpeg", "image/png", "image/webp", "image/gif"},
		},
		Caching:   config.CachingConfig{OriginalsMaxAgeSeconds: 3600, DerivativesMaxAgeSeconds: 7200},
		RateLimit: config.RateLimitConfig{ServeRPSPerIP: 1000, TransformMissRPSPerIP: 1000},
		Log:       config.LogConfig{Level: "error", Format: "text"},
	}
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	blobs, err := storage.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	deriv := cache.New(dir)
	svc := object.New(cfg, blobs, store, deriv, slog.Default())
	if err := svc.EnsureDefaultBucket(t.Context()); err != nil {
		t.Fatal(err)
	}
	return cfg, svc, deriv
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 100, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestTransformCacheHit(t *testing.T) {
	cfg, svc, deriv := testEnv(t)
	body := jpegBytes(t, 400, 200)
	if _, err := svc.Put(t.Context(), "mybucket", "2024/pic.jpg", bytes.NewReader(body), object.PutOpts{ContentType: "image/jpeg"}); err != nil {
		t.Fatal(err)
	}
	h := serve.New(cfg, slog.Default(), svc, deriv)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/myfiles/2024/pic.jpg?w=100&h=100", nil)
	req.Host = "cdn.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("X-NeoCDN-Cache") != "MISS" {
		t.Fatalf("miss status=%d cache=%q", resp.StatusCode, resp.Header.Get("X-NeoCDN-Cache"))
	}
	out, _, err := image.Decode(bytes.NewReader(b1))
	if err != nil {
		t.Fatal(err)
	}
	if out.Bounds().Dx() != 100 || out.Bounds().Dy() != 100 {
		t.Fatalf("size %v", out.Bounds())
	}

	req2, _ := http.NewRequest(http.MethodGet, srv.URL+"/myfiles/2024/pic.jpg?w=100&h=100", nil)
	req2.Host = "cdn.example.com"
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != 200 || resp2.Header.Get("X-NeoCDN-Cache") != "HIT" {
		t.Fatalf("hit status=%d cache=%q", resp2.StatusCode, resp2.Header.Get("X-NeoCDN-Cache"))
	}
}

func TestHealthReportsVersion(t *testing.T) {
	cfg, svc, deriv := testEnv(t)
	h := serve.New(cfg, slog.Default(), svc, deriv)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || body["version"] != version.Version {
		t.Fatalf("status=%d version=%v want %s", resp.StatusCode, body["version"], version.Version)
	}
}

func TestNonImageIgnoresTransform(t *testing.T) {
	cfg, svc, deriv := testEnv(t)
	if _, err := svc.Put(t.Context(), "mybucket", "2024/a.txt", bytes.NewReader([]byte("hello")), object.PutOpts{ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	h := serve.New(cfg, slog.Default(), svc, deriv)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/myfiles/2024/a.txt?w=100", nil)
	req.Host = "cdn.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(got) != "hello" {
		t.Fatalf("status=%d body=%q", resp.StatusCode, got)
	}
}

func TestBadTransformParams(t *testing.T) {
	cfg, svc, deriv := testEnv(t)
	body := jpegBytes(t, 50, 50)
	if _, err := svc.Put(t.Context(), "mybucket", "2024/x.jpg", bytes.NewReader(body), object.PutOpts{ContentType: "image/jpeg"}); err != nil {
		t.Fatal(err)
	}
	h := serve.New(cfg, slog.Default(), svc, deriv)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/myfiles/2024/x.jpg?w=99999", nil)
	req.Host = "cdn.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}

func TestInvalidateOnOverwrite(t *testing.T) {
	cfg, svc, deriv := testEnv(t)
	b1 := jpegBytes(t, 200, 200)
	if _, err := svc.Put(t.Context(), "mybucket", "2024/logo.jpg", bytes.NewReader(b1), object.PutOpts{ContentType: "image/jpeg"}); err != nil {
		t.Fatal(err)
	}
	h := serve.New(cfg, slog.Default(), svc, deriv)
	srv := httptest.NewServer(h.Routes())
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/myfiles/2024/logo.jpg?w=50", nil)
	req.Host = "cdn.example.com"
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.Header.Get("X-NeoCDN-Cache") != "MISS" {
		t.Fatal("expected miss")
	}

	b2 := jpegBytes(t, 180, 180)
	if _, err := svc.Put(t.Context(), "mybucket", "2024/logo.jpg", bytes.NewReader(b2), object.PutOpts{ContentType: "image/jpeg"}); err != nil {
		t.Fatal(err)
	}
	req2, _ := http.NewRequest(http.MethodGet, srv.URL+"/myfiles/2024/logo.jpg?w=50", nil)
	req2.Host = "cdn.example.com"
	resp2, _ := http.DefaultClient.Do(req2)
	resp2.Body.Close()
	if resp2.Header.Get("X-NeoCDN-Cache") != "MISS" {
		t.Fatalf("expected miss after overwrite, got %q status=%d", resp2.Header.Get("X-NeoCDN-Cache"), resp2.StatusCode)
	}
}
