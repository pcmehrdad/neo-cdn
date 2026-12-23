package ops

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
)

func TestSyncStatusStandalone(t *testing.T) {
	dir := t.TempDir()
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := &config.Config{
		Node: config.NodeConfig{ID: "node-a"},
		Ops:  config.OpsConfig{Token: "tok"},
		Cluster: config.ClusterConfig{
			Peers: nil,
		},
	}
	h := NewSyncStatuser(store, cfg, nil)

	req := httptest.NewRequest(http.MethodGet, "/ops/sync-status", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("X-NeoCDN-Ops-Token", "tok")
	rr := httptest.NewRecorder()
	h.Handle(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body.String())
	}
	var rep SyncStatusReport
	if err := json.NewDecoder(rr.Body).Decode(&rep); err != nil {
		t.Fatal(err)
	}
	if rep.Mode != "standalone" || !rep.InSync || len(rep.Peers) != 0 {
		t.Fatalf("unexpected report: %+v", rep)
	}
	if rep.NodeID != "node-a" {
		t.Fatalf("node_id: %q", rep.NodeID)
	}
}

func TestSyncStatusRequiresTokenAndLoopback(t *testing.T) {
	dir := t.TempDir()
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	cfg := &config.Config{
		Node: config.NodeConfig{ID: "node-a"},
		Ops:  config.OpsConfig{Token: "secret"},
	}
	h := NewSyncStatuser(store, cfg, nil)

	req := httptest.NewRequest(http.MethodGet, "/ops/sync-status", nil)
	req.RemoteAddr = "10.0.0.5:9"
	rr := httptest.NewRecorder()
	h.Handle(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d", rr.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/ops/sync-status", nil)
	req.RemoteAddr = "127.0.0.1:9"
	rr = httptest.NewRecorder()
	h.Handle(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d", rr.Code)
	}
}

func TestSyncStatusClusterLag(t *testing.T) {
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-NeoCDN-PSK") != "psk" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"events": []any{}, "head": int64(42), "has_more": false})
	}))
	t.Cleanup(peer.Close)

	dir := t.TempDir()
	store, err := meta.Open(filepath.Join(dir, "meta.db"), "node-a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SetCursor(context.Background(), "node-b", 40); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Node: config.NodeConfig{ID: "node-a"},
		Ops:  config.OpsConfig{Token: "tok"},
		Cluster: config.ClusterConfig{
			SyncPSK: "psk",
			Peers: []config.PeerConfig{
				{ID: "node-b", SyncURL: peer.URL},
			},
		},
	}
	h := NewSyncStatuser(store, cfg, nil)
	rep, err := h.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != "cluster" || rep.InSync {
		t.Fatalf("want cluster not in_sync: %+v", rep)
	}
	if len(rep.Peers) != 1 || !rep.Peers[0].Reachable || rep.Peers[0].Lag != 2 {
		t.Fatalf("peer: %+v", rep.Peers)
	}
	if rep.Peers[0].Cursor != 40 || rep.Peers[0].PeerHead != 42 {
		t.Fatalf("cursor/head: %+v", rep.Peers[0])
	}
}
