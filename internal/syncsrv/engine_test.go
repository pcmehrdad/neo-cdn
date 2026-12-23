package syncsrv

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/pcmehrdad/neo-cdn/internal/storage"
)

func TestPushApplyAndLWW(t *testing.T) {
	ctx := context.Background()
	psk := "test-psk"

	dirA := t.TempDir()
	dirB := t.TempDir()

	storeA, err := meta.Open(filepath.Join(dirA, "meta.db"), "node-a")
	if err != nil {
		t.Fatal(err)
	}
	defer storeA.Close()
	storeB, err := meta.Open(filepath.Join(dirB, "meta.db"), "node-b")
	if err != nil {
		t.Fatal(err)
	}
	defer storeB.Close()

	blobsA, err := storage.NewFSStore(dirA)
	if err != nil {
		t.Fatal(err)
	}
	blobsB, err := storage.NewFSStore(dirB)
	if err != nil {
		t.Fatal(err)
	}

	cfgA := &config.Config{
		Node: config.NodeConfig{ID: "node-a"},
		Cluster: config.ClusterConfig{
			SyncPSK: psk, PullInterval: time.Hour,
		},
	}
	cfgB := &config.Config{
		Node: config.NodeConfig{ID: "node-b"},
		Cluster: config.ClusterConfig{
			SyncPSK: psk, PullInterval: time.Hour,
			Peers: []config.PeerConfig{{ID: "node-a", SyncURL: ""}},
		},
	}

	engA := NewEngine(cfgA, storeA, blobsA, cache.New(dirA), slog.Default(), nil)
	engB := NewEngine(cfgB, storeB, blobsB, cache.New(dirB), slog.Default(), nil)

	srvA := httptest.NewServer(New(cfgA, slog.Default(), engA, storeA, blobsA).Routes())
	defer srvA.Close()
	cfgA.Cluster.AdvertiseURL = srvA.URL
	cfgB.Cluster.Peers[0].SyncURL = srvA.URL

	srvB := httptest.NewServer(New(cfgB, slog.Default(), engB, storeB, blobsB).Routes())
	defer srvB.Close()
	cfgA.Cluster.Peers = []config.PeerConfig{{ID: "node-b", SyncURL: srvB.URL}}

	_ = storeA.EnsureBucket(ctx, "mybucket")
	body := []byte("hello-sync")
	pr, err := blobsA.Put(ctx, "mybucket", "x/y.txt", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	ev, err := storeA.UpsertObject(ctx, meta.ObjectMeta{
		Bucket: "mybucket", Key: "x/y.txt", ETag: pr.ETag, Size: pr.Size,
		ContentType: "text/plain", UpdatedAt: 1000, OriginNodeID: "node-a",
	})
	if err != nil {
		t.Fatal(err)
	}

	engA.Announce(ev)
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, err := storeB.GetAlive(ctx, "mybucket", "x/y.txt")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("object not replicated: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Let push goroutine finish MarkApplied before further writes on B.
	time.Sleep(50 * time.Millisecond)

	f, _, err := blobsB.Open(ctx, "mybucket", "x/y.txt")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	_ = f.Close()
	if !bytes.Equal(got, body) {
		t.Fatalf("blob mismatch: %q", got)
	}

	newer := meta.ObjectMeta{
		Bucket: "mybucket", Key: "x/y.txt", ETag: "abc", Size: 3,
		ContentType: "text/plain", UpdatedAt: 2000, OriginNodeID: "node-b",
	}
	if _, err := storeB.UpsertObjectRemote(ctx, newer); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(meta.ObjectPayload{
		Bucket: "mybucket", Key: "x/y.txt", ETag: "old", Size: 1,
		ContentType: "text/plain", UpdatedAt: 1000, OriginNodeID: "node-a",
	})
	oldEv := meta.SyncEvent{
		EventID: "old-event", OriginNode: "node-a", Bucket: "mybucket", ObjectKey: "x/y.txt",
		OpType: "PUT", EventTime: 1000, Payload: payload,
	}
	if err := engB.ApplyEvent(ctx, oldEv, srvA.URL); err != nil {
		t.Fatal(err)
	}
	cur, err := storeB.GetAlive(ctx, "mybucket", "x/y.txt")
	if err != nil {
		t.Fatal(err)
	}
	if cur.UpdatedAt != 2000 || cur.OriginNodeID != "node-b" {
		t.Fatalf("LWW loser applied: %+v", cur)
	}

	delEv, err := storeA.Tombstone(ctx, "mybucket", "x/y.txt", 3000, "node-a")
	if err != nil {
		t.Fatal(err)
	}
	_ = blobsA.Delete(ctx, "mybucket", "x/y.txt")
	engA.Announce(delEv)
	deadline = time.Now().Add(3 * time.Second)
	for {
		_, err := storeB.GetAlive(ctx, "mybucket", "x/y.txt")
		if err == meta.ErrNotFound {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("delete did not propagate")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPullReconcile(t *testing.T) {
	ctx := context.Background()
	psk := "pull-psk"
	dirA := t.TempDir()
	dirB := t.TempDir()

	storeA, err := meta.Open(filepath.Join(dirA, "meta.db"), "node-a")
	if err != nil {
		t.Fatal(err)
	}
	defer storeA.Close()
	storeB, err := meta.Open(filepath.Join(dirB, "meta.db"), "node-b")
	if err != nil {
		t.Fatal(err)
	}
	defer storeB.Close()
	blobsA, _ := storage.NewFSStore(dirA)
	blobsB, _ := storage.NewFSStore(dirB)

	cfgA := &config.Config{
		Node:    config.NodeConfig{ID: "node-a"},
		Cluster: config.ClusterConfig{SyncPSK: psk},
	}
	engA := NewEngine(cfgA, storeA, blobsA, cache.New(dirA), slog.Default(), nil)
	srvA := httptest.NewServer(New(cfgA, slog.Default(), engA, storeA, blobsA).Routes())
	defer srvA.Close()

	cfgB := &config.Config{
		Node: config.NodeConfig{ID: "node-b"},
		Cluster: config.ClusterConfig{
			SyncPSK: psk, PullInterval: time.Hour,
			Peers: []config.PeerConfig{{ID: "node-a", SyncURL: srvA.URL}},
		},
	}
	engB := NewEngine(cfgB, storeB, blobsB, cache.New(dirB), slog.Default(), nil)

	_ = storeA.EnsureBucket(ctx, "mybucket")
	pr, err := blobsA.Put(ctx, "mybucket", "pull.txt", bytes.NewReader([]byte("via-pull")))
	if err != nil {
		t.Fatal(err)
	}
	_, err = storeA.UpsertObject(ctx, meta.ObjectMeta{
		Bucket: "mybucket", Key: "pull.txt", ETag: pr.ETag, Size: pr.Size,
		ContentType: "text/plain", UpdatedAt: 50, OriginNodeID: "node-a",
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := engB.pullPeer(ctx, cfgB.Cluster.Peers[0]); err != nil {
		t.Fatal(err)
	}
	m, err := storeB.GetAlive(ctx, "mybucket", "pull.txt")
	if err != nil {
		t.Fatal(err)
	}
	if m.Size != pr.Size {
		t.Fatalf("size %d", m.Size)
	}
}

func TestPSKRequired(t *testing.T) {
	dir := t.TempDir()
	store, _ := meta.Open(filepath.Join(dir, "meta.db"), "node-a")
	defer store.Close()
	blobs, _ := storage.NewFSStore(dir)
	cfg := &config.Config{
		Node:    config.NodeConfig{ID: "node-a"},
		Cluster: config.ClusterConfig{SyncPSK: "secret"},
	}
	eng := NewEngine(cfg, store, blobs, cache.New(dir), slog.Default(), nil)
	srv := httptest.NewServer(New(cfg, slog.Default(), eng, store, blobs).Routes())
	defer srv.Close()

	res, err := http.Get(srv.URL + "/sync/changes?since=0")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", res.StatusCode)
	}
}

func TestFetchRejectsETagMismatch(t *testing.T) {
	ctx := context.Background()
	psk := "test-psk"
	dir := t.TempDir()
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-b")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	blobs, err := storage.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sync/blob" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not-the-real-blob"))
	}))
	defer bad.Close()

	cfg := &config.Config{
		Node: config.NodeConfig{ID: "node-b"},
		Cluster: config.ClusterConfig{
			SyncPSK: psk, PullInterval: time.Hour,
			Peers: []config.PeerConfig{{ID: "node-a", SyncURL: bad.URL}},
		},
	}
	eng := NewEngine(cfg, store, blobs, cache.New(dir), slog.Default(), nil)

	payload, err := json.Marshal(meta.ObjectPayload{
		Bucket: "mybucket", Key: "corrupt.txt",
		ETag: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Size: 4, ContentType: "text/plain",
		UpdatedAt: time.Now().UnixMilli(), OriginNodeID: "node-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	ev := meta.SyncEvent{
		EventID: "evt-bad-etag", OriginNode: "node-a", OpType: "PUT",
		Bucket: "mybucket", ObjectKey: "corrupt.txt",
		EventTime: time.Now().UnixMilli(), Payload: payload,
	}
	if err := eng.ApplyEvent(ctx, ev, bad.URL); err == nil {
		t.Fatal("expected etag mismatch error")
	}
	ok, err := blobs.Exists(ctx, "mybucket", "corrupt.txt")
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("mismatched blob must be deleted, not left on disk")
	}
	known, err := store.EventKnown(ctx, ev.EventID)
	if err != nil {
		t.Fatal(err)
	}
	if known {
		t.Fatal("failed fetch must not mark event applied")
	}
}
