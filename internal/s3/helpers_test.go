package s3_test

import (
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/cache"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/object"
	"github.com/pcmehrdad/neo-cdn/internal/s3"
	"github.com/pcmehrdad/neo-cdn/internal/storage"
)

// testServer spins up an api-port handler backed by a temp data dir.
func testServer(t *testing.T) *httptest.Server {
	t.Helper()
	dir := t.TempDir()
	cfg := testConfig(dir)
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	blobs, err := storage.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	svc := object.New(cfg, blobs, store, cache.New(dir), slog.Default())
	if err := svc.EnsureDefaultBucket(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s3.New(cfg, slog.Default(), store, svc, nil, nil).Routes())
	t.Cleanup(srv.Close)
	return srv
}
