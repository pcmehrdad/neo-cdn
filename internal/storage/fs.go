// Package storage provides filesystem blob storage under data_dir/{bucket}/{key}.
package storage

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pcmehrdad/neo-cdn/internal/fsutil"
	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
)

// FSStore stores object bytes on the local filesystem.
type FSStore struct {
	root      string
	fsyncDirs bool // fsync directories after mkdir/rename/unlink (default true)
}

// NewFSStore creates a blob store rooted at dataDir with parent-dir fsync enabled.
func NewFSStore(dataDir string) (*FSStore, error) {
	root, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	return &FSStore{root: root, fsyncDirs: true}, nil
}

// SetFsyncDirs controls durable directory updates after mkdir/rename/unlink.
// Default is true so a power loss cannot lose directory entries while SQLite
// metadata survives. Disable only when benchmarks require it.
func (s *FSStore) SetFsyncDirs(v bool) { s.fsyncDirs = v }

// Root returns the absolute data directory.
func (s *FSStore) Root() string { return s.root }

// blobPath resolves bucket/key to an absolute path under root/bucket.
// Filenames may contain ".." as characters (e.g. dif..jpg). Exact ".." segments
// and any path that would leave the bucket directory are rejected.
func (s *FSStore) blobPath(bucket, key string) (string, error) {
	if pathutil.IsReservedBucket(bucket) {
		return "", fmt.Errorf("reserved bucket")
	}
	bucketRoot := filepath.Join(s.root, bucket)
	full := filepath.Join(bucketRoot, filepath.FromSlash(key))
	rel, err := filepath.Rel(bucketRoot, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", pathutil.ErrInvalidKey
	}
	// Extra guard: must still live under data root.
	relRoot, err := filepath.Rel(s.root, full)
	if err != nil || relRoot == ".." || strings.HasPrefix(relRoot, ".."+string(filepath.Separator)) {
		return "", pathutil.ErrInvalidKey
	}
	return full, nil
}

// PutResult is returned after a successful write.
type PutResult struct {
	ETag string // MD5 hex (S3 single-part style)
	Size int64
	Path string
}

// Put streams r to a temp file under the bucket, then atomically renames.
func (s *FSStore) Put(_ context.Context, bucket, key string, r io.Reader) (PutResult, error) {
	var zero PutResult
	dest, err := s.blobPath(bucket, key)
	if err != nil {
		return zero, err
	}
	if err := fsutil.MkdirAll(filepath.Dir(dest), s.root, s.fsyncDirs); err != nil {
		return zero, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".tmp-*")
	if err != nil {
		return zero, err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	h := md5.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		return zero, err
	}
	if err := tmp.Sync(); err != nil {
		return zero, err
	}
	if err := tmp.Close(); err != nil {
		return zero, err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return zero, err
	}
	cleanup = false
	if err := fsutil.SyncParent(dest, s.fsyncDirs); err != nil {
		return zero, err
	}
	return PutResult{
		ETag: hex.EncodeToString(h.Sum(nil)),
		Size: n,
		Path: dest,
	}, nil
}

// Open opens a blob for reading.
func (s *FSStore) Open(_ context.Context, bucket, key string) (*os.File, int64, error) {
	path, err := s.blobPath(bucket, key)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

// Delete removes a blob if present (idempotent).
func (s *FSStore) Delete(_ context.Context, bucket, key string) error {
	path, err := s.blobPath(bucket, key)
	if err != nil {
		return err
	}
	parent := filepath.Dir(path)
	removed := true
	err = os.Remove(path)
	if os.IsNotExist(err) {
		removed = false
		err = nil
	} else if err != nil {
		return err
	}
	if removed && s.fsyncDirs {
		if err := fsutil.SyncDir(parent); err != nil {
			return err
		}
	}
	// Prune empty dirs up to bucket root; fsync each parent after a successful remove.
	bucketRoot := filepath.Join(s.root, bucket)
	dir := parent
	for dir != bucketRoot && strings.HasPrefix(dir, bucketRoot) {
		grand := filepath.Dir(dir)
		if err := os.Remove(dir); err != nil {
			break
		}
		if s.fsyncDirs {
			if err := fsutil.SyncDir(grand); err != nil {
				return err
			}
		}
		dir = grand
	}
	return nil
}

// Exists reports whether the blob file exists.
func (s *FSStore) Exists(_ context.Context, bucket, key string) (bool, error) {
	path, err := s.blobPath(bucket, key)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}
