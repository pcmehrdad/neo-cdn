// Package fsutil provides durable directory helpers (mkdir + parent fsync).
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// MkdirAll creates path like os.MkdirAll. When fsync is true, it fsyncs the
// parent of each newly created directory (up through stopAt) so new directory
// entries survive power loss. stopAt must be an absolute ancestor of path
// (typically the data root); it is never removed and is included in the sync
// walk when a child under it was created.
func MkdirAll(path, stopAt string, fsync bool) error {
	path = filepath.Clean(path)
	stopAt = filepath.Clean(stopAt)

	var missing []string
	cur := path
	for {
		_, err := os.Stat(cur)
		if err == nil {
			break
		}
		if !os.IsNotExist(err) {
			return err
		}
		missing = append(missing, cur)
		if cur == stopAt {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		if !underOrEqual(stopAt, parent) && cur != stopAt {
			// Walked above stopAt; stop collecting.
			break
		}
		cur = parent
	}

	if err := os.MkdirAll(path, 0o755); err != nil {
		return err
	}
	if !fsync || len(missing) == 0 {
		return nil
	}
	// Shallowest new dir first: fsync its parent so the new entry is durable,
	// then deeper parents as MkdirAll created them.
	for i := len(missing) - 1; i >= 0; i-- {
		parent := filepath.Dir(missing[i])
		if err := SyncDir(parent); err != nil {
			return err
		}
	}
	return nil
}

func underOrEqual(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// SyncParent fsyncs the directory containing path when enabled.
func SyncParent(path string, fsync bool) error {
	if !fsync {
		return nil
	}
	return SyncDir(filepath.Dir(path))
}

// SyncDir fsyncs dir so recent renames/creates/unlinks in it are durable.
// On Windows, directory Sync is unsupported and is treated as a no-op.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open dir for sync: %w", err)
	}
	defer d.Close()
	if err := d.Sync(); err != nil {
		if runtime.GOOS == "windows" {
			return nil
		}
		return fmt.Errorf("sync dir %s: %w", dir, err)
	}
	return nil
}
