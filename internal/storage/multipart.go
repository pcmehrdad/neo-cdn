package storage

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/pcmehrdad/neo-cdn/internal/fsutil"
)

// Parts are staged under data_dir/.neocdn/multipart/{uploadID}/ and only move
// into the bucket tree once the upload is completed, so a half-finished
// multipart upload is never visible as an object.
const multipartDir = "multipart"

// ErrInvalidUploadID rejects upload ids that could escape the staging area.
var ErrInvalidUploadID = fmt.Errorf("invalid upload id")

func (s *FSStore) multipartRoot() string {
	return filepath.Join(s.root, ".neocdn", multipartDir)
}

// validUploadID allows only the charset our generated ids use, so an id from a
// request can never contain a path separator or "..".
func validUploadID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func (s *FSStore) uploadDir(uploadID string) (string, error) {
	if !validUploadID(uploadID) {
		return "", ErrInvalidUploadID
	}
	return filepath.Join(s.multipartRoot(), uploadID), nil
}

func (s *FSStore) partPath(uploadID string, partNumber int) (string, error) {
	if partNumber < 1 || partNumber > 10000 {
		return "", fmt.Errorf("part number out of range")
	}
	dir, err := s.uploadDir(uploadID)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, strconv.Itoa(partNumber)+".part"), nil
}

// PutPart streams one part into the staging area and returns its MD5 and size.
func (s *FSStore) PutPart(_ context.Context, uploadID string, partNumber int, r io.Reader) (PutResult, error) {
	var zero PutResult
	dest, err := s.partPath(uploadID, partNumber)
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
	return PutResult{ETag: hex.EncodeToString(h.Sum(nil)), Size: n, Path: dest}, nil
}

// AssembleParts concatenates the given parts in order into the final object and
// returns the MD5 of the assembled bytes. The result is written to a temp file
// and renamed, so a failure part-way through leaves the existing object intact.
func (s *FSStore) AssembleParts(_ context.Context, bucket, key, uploadID string, partNumbers []int) (PutResult, error) {
	var zero PutResult
	if len(partNumbers) == 0 {
		return zero, fmt.Errorf("no parts to assemble")
	}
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
	w := io.MultiWriter(tmp, h)
	var total int64
	for _, n := range partNumbers {
		p, err := s.partPath(uploadID, n)
		if err != nil {
			return zero, err
		}
		f, err := os.Open(p)
		if err != nil {
			if os.IsNotExist(err) {
				return zero, fmt.Errorf("part %d missing", n)
			}
			return zero, err
		}
		written, err := io.Copy(w, f)
		_ = f.Close()
		if err != nil {
			return zero, err
		}
		total += written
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
	return PutResult{ETag: hex.EncodeToString(h.Sum(nil)), Size: total, Path: dest}, nil
}

// DiscardUpload removes all staged parts for an upload (idempotent).
func (s *FSStore) DiscardUpload(uploadID string) error {
	dir, err := s.uploadDir(uploadID)
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// PartExists reports whether a staged part is present on disk.
func (s *FSStore) PartExists(uploadID string, partNumber int) (bool, error) {
	p, err := s.partPath(uploadID, partNumber)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(p); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
