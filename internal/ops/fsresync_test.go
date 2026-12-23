package ops_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/cache"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/ops"
)

func TestFSResyncAddUpdateDeleteScoped(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-a")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	bucket := "mybucket"
	_ = store.EnsureBucket(ctx, bucket)
	bucketDir := filepath.Join(dir, bucket, "2024", "07")
	if err := os.MkdirAll(bucketDir, 0o755); err != nil {
		t.Fatal(err)
	}

	write := func(rel, body string) string {
		p := filepath.Join(dir, bucket, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := md5.Sum([]byte(body))
		return hex.EncodeToString(sum[:])
	}

	etagA := write("2024/07/a.jpg", "aaa")
	_ = write("2024/07/b.jpg", "bbb")
	_ = write("2024/08/c.jpg", "ccc") // outside prefix

	var announced int
	rs := ops.NewResyncer(dir, store, cache.New(dir), func(ev meta.SyncEvent) { announced++ }, nil, ops.Options{})

	res, err := rs.Run(ctx, bucket, "2024/07/")
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || res.Deleted != 0 {
		t.Fatalf("first pass: %+v", res)
	}
	if announced != 2 {
		t.Fatalf("announce=%d", announced)
	}

	alive, err := store.GetAlive(ctx, bucket, "2024/07/a.jpg")
	if err != nil || alive.ETag != etagA {
		t.Fatalf("a.jpg meta: %+v err=%v", alive, err)
	}
	// Outside scope not imported
	if _, err := store.GetAlive(ctx, bucket, "2024/08/c.jpg"); err != meta.ErrNotFound {
		t.Fatalf("c.jpg should not be in scope: %v", err)
	}

	// Unchanged skip
	announced = 0
	res, err = rs.Run(ctx, bucket, "2024/07/")
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped != 2 || res.Added != 0 || res.Updated != 0 {
		t.Fatalf("skip pass: %+v", res)
	}
	if announced != 0 {
		t.Fatalf("no announce on skip, got %d", announced)
	}

	// Change a.jpg
	newETag := write("2024/07/a.jpg", "AAA-changed")
	_ = os.Remove(filepath.Join(dir, bucket, "2024", "07", "b.jpg"))

	announced = 0
	res, err = rs.Run(ctx, bucket, "2024/07/")
	if err != nil {
		t.Fatal(err)
	}
	if res.Updated != 1 || res.Deleted != 1 || res.Skipped != 0 {
		t.Fatalf("update/delete: %+v", res)
	}
	alive, _ = store.GetAlive(ctx, bucket, "2024/07/a.jpg")
	if alive.ETag != newETag {
		t.Fatalf("etag %s want %s", alive.ETag, newETag)
	}
	if _, err := store.GetAlive(ctx, bucket, "2024/07/b.jpg"); err != meta.ErrNotFound {
		t.Fatal("b.jpg should be tombstoned")
	}
	// Outside scope still untouched
	if _, err := store.GetAlive(ctx, bucket, "2024/08/c.jpg"); err != meta.ErrNotFound {
		t.Fatal("c.jpg still out of scope")
	}
}

func TestFSResyncHTTPLocalhostAndBusy(t *testing.T) {
	dir := t.TempDir()
	store, _ := meta.Open(filepath.Join(dir, "meta.db"), "node-a")
	defer store.Close()
	rs := ops.NewResyncer(dir, store, cache.New(dir), nil, nil, ops.Options{})

	req := httptest.NewRequest(http.MethodPost, "/ops/fs-resync?bucket=bad", nil)
	req.RemoteAddr = "8.8.8.8:1234"
	rr := httptest.NewRecorder()
	rs.HandleFSResync(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("want 403 got %d", rr.Code)
	}

	// prefix without bucket
	req = httptest.NewRequest(http.MethodPost, "/ops/fs-resync?prefix=2024/", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	rr = httptest.NewRecorder()
	rs.HandleFSResync(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("want 400 got %d body=%s", rr.Code, rr.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "/ops/fs-resync", nil)
	req.RemoteAddr = "127.0.0.1:9999"
	rr = httptest.NewRecorder()
	rs.HandleFSResync(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200 got %d %s", rr.Code, rr.Body.String())
	}
	var res ops.Result
	_ = json.NewDecoder(bytes.NewReader(rr.Body.Bytes())).Decode(&res)
}

func TestFSResyncPrefixDoesNotMatchSibling(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-a")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bucket := "mybucket"
	_ = store.EnsureBucket(ctx, bucket)

	write := func(rel, body string) {
		p := filepath.Join(dir, bucket, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		_ = os.WriteFile(p, []byte(body), 0o644)
	}
	write("2024/07/a.jpg", "a")
	write("2024/070/b.jpg", "b")

	rs := ops.NewResyncer(dir, store, cache.New(dir), nil, nil, ops.Options{})
	// Import sibling first (full), then scoped delete must not tombstone 2024/070
	if _, err := rs.Run(ctx, bucket, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.GetAlive(ctx, bucket, "2024/070/b.jpg"); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(dir, bucket, "2024", "07", "a.jpg"))
	res, err := rs.Run(ctx, bucket, "2024/07")
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 {
		t.Fatalf("deleted=%d want 1 (%+v)", res.Deleted, res)
	}
	if _, err := store.GetAlive(ctx, bucket, "2024/070/b.jpg"); err != nil {
		t.Fatalf("sibling must survive scoped resync: %v", err)
	}
}

func TestFSResyncOpsToken(t *testing.T) {
	dir := t.TempDir()
	store, _ := meta.Open(filepath.Join(dir, "meta.db"), "node-a")
	defer store.Close()
	rs := ops.NewResyncer(dir, store, cache.New(dir), nil, nil, ops.Options{OpsToken: "secret-ops"})

	req := httptest.NewRequest(http.MethodPost, "/ops/fs-resync", nil)
	req.RemoteAddr = "127.0.0.1:1"
	rr := httptest.NewRecorder()
	rs.HandleFSResync(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 got %d", rr.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/ops/fs-resync", nil)
	req.RemoteAddr = "127.0.0.1:1"
	req.Header.Set("X-NeoCDN-Ops-Token", "secret-ops")
	rr = httptest.NewRecorder()
	rs.HandleFSResync(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("want 200 got %d %s", rr.Code, rr.Body.String())
	}
}
