package meta_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/meta"
)

func TestOpenAppliesSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "meta.db")
	store, err := meta.Open(path, "node-1")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()

	if err := store.Ping(context.Background()); err != nil {
		t.Fatalf("ping: %v", err)
	}

	var name string
	err = store.DB().QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='objects'`).Scan(&name)
	if err != nil || name != "objects" {
		t.Fatalf("objects table missing: %v", err)
	}
}
