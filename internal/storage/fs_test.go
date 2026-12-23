package storage_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/storage"
)

func TestPutAllowsDoubleDotInFilename(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	body := []byte("img")
	pr, err := store.Put(ctx, "mybucket", "2021/10/dif..jpg", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("Put dif..jpg: %v", err)
	}
	if pr.Size != int64(len(body)) {
		t.Fatalf("size %d", pr.Size)
	}
	f, _, err := store.Open(ctx, "mybucket", "2021/10/dif..jpg")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// Traversal still blocked
	_, err = store.Put(ctx, "mybucket", "../outside", bytes.NewReader(body))
	if err == nil {
		t.Fatal("expected reject for ../outside")
	}
}

func TestPutWithFsyncDirsDisabled(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	store.SetFsyncDirs(false)
	if _, err := store.Put(context.Background(), "b", "k.bin", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteIdempotent(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := store.Put(ctx, "b", "p/q.txt", strings.NewReader("z")); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "b", "p/q.txt"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, "b", "p/q.txt"); err != nil {
		t.Fatal(err)
	}
	ok, err := store.Exists(ctx, "b", "p/q.txt")
	if err != nil || ok {
		t.Fatalf("exists=%v err=%v", ok, err)
	}
}

func TestBlobStaysUnderRoot(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, err = store.Put(ctx, "mybucket", "ok/file.txt", strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "mybucket", "ok", "file.txt")
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}
