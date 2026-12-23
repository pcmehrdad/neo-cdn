// Package meta provides the SQLite-backed metadata store for NeoCDN objects.
package meta

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // pure-Go SQLite driver
)

// Store is a SQLite-backed metadata store.
type Store struct {
	db     *sql.DB
	nodeID string
	path   string
}

const schema = `
CREATE TABLE IF NOT EXISTS buckets (
    name       TEXT PRIMARY KEY,
    created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS objects (
    bucket          TEXT    NOT NULL,
    key             TEXT    NOT NULL,
    etag            TEXT    NOT NULL DEFAULT '',
    size            INTEGER NOT NULL DEFAULT 0,
    content_type    TEXT    NOT NULL DEFAULT 'application/octet-stream',
    updated_at      INTEGER NOT NULL DEFAULT 0,
    origin_node_id  TEXT    NOT NULL DEFAULT '',
    deleted         INTEGER NOT NULL DEFAULT 0,
    deleted_at      INTEGER,
    deleted_node_id TEXT,
    PRIMARY KEY (bucket, key)
);
CREATE INDEX IF NOT EXISTS idx_objects_bucket_prefix ON objects(bucket, key);
CREATE INDEX IF NOT EXISTS idx_objects_alive ON objects(bucket, key) WHERE deleted = 0;

-- Sync scaffolding (used from Phase 5); created empty in Phase 1.
CREATE TABLE IF NOT EXISTS sync_events (
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    event_id     TEXT    NOT NULL UNIQUE,
    origin_node  TEXT    NOT NULL,
    bucket       TEXT    NOT NULL,
    object_key   TEXT    NOT NULL,
    op_type      TEXT    NOT NULL,
    event_time   INTEGER NOT NULL,
    payload_json TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sync_events_entity ON sync_events(bucket, object_key);

CREATE TABLE IF NOT EXISTS applied_events (
    event_id    TEXT PRIMARY KEY,
    origin_node TEXT    NOT NULL,
    applied_at  INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sync_cursors (
    peer_node  TEXT PRIMARY KEY,
    last_seq   INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL
);

-- Multipart uploads in progress. Rows live only between CreateMultipartUpload
-- and Complete/Abort; completing writes a normal row into objects.
CREATE TABLE IF NOT EXISTS multipart_uploads (
    upload_id    TEXT PRIMARY KEY,
    bucket       TEXT    NOT NULL,
    object_key   TEXT    NOT NULL,
    content_type TEXT    NOT NULL DEFAULT 'application/octet-stream',
    created_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_multipart_uploads_bucket ON multipart_uploads(bucket, object_key);

CREATE TABLE IF NOT EXISTS multipart_parts (
    upload_id   TEXT    NOT NULL,
    part_number INTEGER NOT NULL,
    etag        TEXT    NOT NULL,
    size        INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL,
    PRIMARY KEY (upload_id, part_number)
);
`

// Open opens (or creates) the SQLite database at path and applies the schema.
func Open(path, nodeID string) (*Store, error) {
	if nodeID == "" {
		return nil, fmt.Errorf("nodeID is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("mkdir for db: %w", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000; PRAGMA foreign_keys=ON;`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("set pragmas: %w", err)
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}
	return &Store{db: db, nodeID: nodeID, path: path}, nil
}

// Ping verifies the database connection.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// NodeID returns this node's id stamped on local writes.
func (s *Store) NodeID() string { return s.nodeID }

// Path returns the database file path.
func (s *Store) Path() string { return s.path }

// Close closes the underlying database.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB exposes the raw *sql.DB for later packages (Phase 2+). Prefer typed methods.
func (s *Store) DB() *sql.DB { return s.db }
