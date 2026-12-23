package fsutil_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/fsutil"
)

func TestMkdirAllCreatesNested(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "bucket", "a", "b", "c")
	if err := fsutil.MkdirAll(target, root, true); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(target)
	if err != nil || !st.IsDir() {
		t.Fatalf("stat: %v %#v", err, st)
	}
}

func TestMkdirAllIdempotentExisting(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "already")
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.MkdirAll(target, root, true); err != nil {
		t.Fatal(err)
	}
}

func TestSyncParentToggle(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "x")
	if err := os.WriteFile(f, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.SyncParent(f, false); err != nil {
		t.Fatal(err)
	}
	if err := fsutil.SyncParent(f, true); err != nil {
		t.Fatal(err)
	}
}
