// Package cache manages the on-disk derivative cache.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pcmehrdad/neo-cdn/internal/fsutil"
)

// Store holds derivatives under data_dir/.cache/{bucket}/{keyHash}/.
type Store struct {
	root      string // data_dir
	fsyncDirs bool
}

// New returns a cache store rooted at dataDir with directory fsync enabled.
func New(dataDir string) *Store {
	return &Store{root: dataDir, fsyncDirs: true}
}

// SetFsyncDirs mirrors storage.fsync_dirs so the config key applies to cache
// writes as well as blob writes.
func (s *Store) SetFsyncDirs(v bool) { s.fsyncDirs = v }

func (s *Store) cacheRoot() string {
	return filepath.Join(s.root, ".cache")
}

func keyHash(bucket, key string) string {
	sum := sha256.Sum256([]byte(bucket + "\x00" + key))
	return hex.EncodeToString(sum[:16])
}

func entryHash(sourceETag, paramKey string) string {
	sum := sha256.Sum256([]byte(sourceETag + "\x00" + paramKey))
	return hex.EncodeToString(sum[:16])
}

func (s *Store) entryPaths(bucket, key, sourceETag, paramKey string) (dataPath, typePath string) {
	base := filepath.Join(s.cacheRoot(), bucket, keyHash(bucket, key), entryHash(sourceETag, paramKey))
	return base + ".bin", base + ".ct"
}

// Get opens a cached derivative if present. Caller must Close the file.
func (s *Store) Get(bucket, key, sourceETag, paramKey string) (f *os.File, contentType string, err error) {
	dataPath, typePath := s.entryPaths(bucket, key, sourceETag, paramKey)
	ctb, err := os.ReadFile(typePath)
	if err != nil {
		return nil, "", err
	}
	f, err = os.Open(dataPath)
	if err != nil {
		return nil, "", err
	}
	return f, strings.TrimSpace(string(ctb)), nil
}

// Put writes derivative bytes and content-type atomically.
func (s *Store) Put(bucket, key, sourceETag, paramKey string, body []byte, contentType string) error {
	dataPath, typePath := s.entryPaths(bucket, key, sourceETag, paramKey)
	stopAt, err := filepath.Abs(s.root)
	if err != nil {
		return err
	}
	if err := fsutil.MkdirAll(filepath.Dir(dataPath), stopAt, s.fsyncDirs); err != nil {
		return err
	}
	rel, err := filepath.Rel(s.cacheRoot(), dataPath)
	if err != nil || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("cache path escape")
	}
	tmp, err := os.CreateTemp(filepath.Dir(dataPath), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(body); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.WriteFile(typePath, []byte(contentType), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dataPath); err != nil {
		return err
	}
	cleanup = false
	return fsutil.SyncParent(dataPath, s.fsyncDirs)
}

// Invalidate removes all cached derivatives for bucket/key.
func (s *Store) Invalidate(bucket, key string) error {
	dir := filepath.Join(s.cacheRoot(), bucket, keyHash(bucket, key))
	_ = os.RemoveAll(dir)
	base := filepath.Join(s.cacheRoot(), bucket)
	_ = os.RemoveAll(filepath.Join(base, filepath.FromSlash(key)))
	_ = os.RemoveAll(filepath.Join(base, strings.ReplaceAll(key, "/", "__")))
	return nil
}
