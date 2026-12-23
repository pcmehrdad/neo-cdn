package meta

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// SyncEvent is one WAL entry for inter-node replication.
type SyncEvent struct {
	Seq        int64           `json:"seq"`
	EventID    string          `json:"event_id"`
	OriginNode string          `json:"origin_node"`
	Bucket     string          `json:"bucket"`
	ObjectKey  string          `json:"object_key"`
	OpType     string          `json:"op_type"` // PUT | DELETE
	EventTime  int64           `json:"event_time"`
	Payload    json.RawMessage `json:"payload"`
}

// ObjectPayload is the JSON body stored in sync_events.payload_json.
type ObjectPayload struct {
	Bucket        string `json:"bucket"`
	Key           string `json:"key"`
	ETag          string `json:"etag"`
	Size          int64  `json:"size"`
	ContentType   string `json:"content_type"`
	UpdatedAt     int64  `json:"updated_at"`
	OriginNodeID  string `json:"origin_node_id"`
	Deleted       bool   `json:"deleted"`
	DeletedAt     int64  `json:"deleted_at,omitempty"`
	DeletedNodeID string `json:"deleted_node_id,omitempty"`
}

// ToPayload converts ObjectMeta to a sync payload.
func (o ObjectMeta) ToPayload() ObjectPayload {
	p := ObjectPayload{
		Bucket:       o.Bucket,
		Key:          o.Key,
		ETag:         o.ETag,
		Size:         o.Size,
		ContentType:  o.ContentType,
		UpdatedAt:    o.UpdatedAt,
		OriginNodeID: o.OriginNodeID,
		Deleted:      o.Deleted,
	}
	if o.DeletedAt.Valid {
		p.DeletedAt = o.DeletedAt.Int64
	}
	if o.DeletedNodeID.Valid {
		p.DeletedNodeID = o.DeletedNodeID.String
	}
	return p
}

// FromPayload builds ObjectMeta from a sync payload.
func FromPayload(p ObjectPayload) ObjectMeta {
	o := ObjectMeta{
		Bucket:       p.Bucket,
		Key:          p.Key,
		ETag:         p.ETag,
		Size:         p.Size,
		ContentType:  p.ContentType,
		UpdatedAt:    p.UpdatedAt,
		OriginNodeID: p.OriginNodeID,
		Deleted:      p.Deleted,
	}
	if p.Deleted {
		o.DeletedAt = sql.NullInt64{Int64: p.DeletedAt, Valid: p.DeletedAt > 0}
		o.DeletedNodeID = sql.NullString{String: p.DeletedNodeID, Valid: p.DeletedNodeID != ""}
	}
	return o
}

// EventsSince returns origin WAL events with seq > since, ordered by seq.
func (s *Store) EventsSince(ctx context.Context, since int64, limit int) ([]SyncEvent, int64, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	var head int64
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM sync_events`).Scan(&head); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT seq, event_id, origin_node, bucket, object_key, op_type, event_time, payload_json
FROM sync_events WHERE seq > ? ORDER BY seq ASC LIMIT ?
`, since, limit)
	if err != nil {
		return nil, head, err
	}
	defer rows.Close()
	var out []SyncEvent
	for rows.Next() {
		var ev SyncEvent
		var payload string
		if err := rows.Scan(&ev.Seq, &ev.EventID, &ev.OriginNode, &ev.Bucket, &ev.ObjectKey, &ev.OpType, &ev.EventTime, &payload); err != nil {
			return nil, head, err
		}
		ev.Payload = json.RawMessage(payload)
		out = append(out, ev)
	}
	return out, head, rows.Err()
}

// GetCursor returns the last applied seq for a peer.
func (s *Store) GetCursor(ctx context.Context, peer string) (int64, error) {
	var seq int64
	err := s.db.QueryRowContext(ctx, `SELECT last_seq FROM sync_cursors WHERE peer_node = ?`, peer).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return seq, err
}

// SetCursor advances the pull cursor for a peer.
func (s *Store) SetCursor(ctx context.Context, peer string, seq int64) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO sync_cursors(peer_node, last_seq, updated_at) VALUES(?, ?, ?)
ON CONFLICT(peer_node) DO UPDATE SET last_seq = excluded.last_seq, updated_at = excluded.updated_at
`, peer, seq, time.Now().UnixMilli())
	return err
}

// EventKnown reports whether event_id was already applied or originated locally.
func (s *Store) EventKnown(ctx context.Context, eventID string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT 1 FROM applied_events WHERE event_id = ?
UNION ALL
SELECT 1 FROM sync_events WHERE event_id = ?
LIMIT 1
`, eventID, eventID).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// MarkApplied records an inbound event_id.
func (s *Store) MarkApplied(ctx context.Context, eventID, origin string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT OR IGNORE INTO applied_events(event_id, origin_node, applied_at) VALUES(?, ?, ?)
`, eventID, origin, time.Now().UnixMilli())
	return err
}

// GetObject returns any row including tombstones.
func (s *Store) GetObject(ctx context.Context, bucket, key string) (ObjectMeta, error) {
	var o ObjectMeta
	var deleted int
	err := s.db.QueryRowContext(ctx, `
SELECT bucket, key, etag, size, content_type, updated_at, origin_node_id, deleted, deleted_at, deleted_node_id
FROM objects WHERE bucket = ? AND key = ?
`, bucket, key).Scan(
		&o.Bucket, &o.Key, &o.ETag, &o.Size, &o.ContentType, &o.UpdatedAt, &o.OriginNodeID,
		&deleted, &o.DeletedAt, &o.DeletedNodeID,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return o, ErrNotFound
	}
	if err != nil {
		return o, err
	}
	o.Deleted = deleted != 0
	return o, nil
}

// curVersionTime / curVersionNode are the SQL form of ObjectMeta.VersionTuple:
// a tombstone is ordered by its delete stamp, a live row by its update stamp.
const (
	curVersionTime = `(CASE WHEN objects.deleted = 1 THEN COALESCE(objects.deleted_at, objects.updated_at) ELSE objects.updated_at END)`
	curVersionNode = `(CASE WHEN objects.deleted = 1 THEN COALESCE(objects.deleted_node_id, objects.origin_node_id) ELSE objects.origin_node_id END)`
)

// lwwGuard is the DO UPDATE predicate implementing Wins() inside the statement,
// so the comparison and the write are one atomic step. Without it, a concurrent
// applier that read the old row can clobber a newer version it never saw.
const lwwGuard = ` WHERE ? > ` + curVersionTime + ` OR (? = ` + curVersionTime + ` AND ? > ` + curVersionNode + `)`

// UpsertObjectRemote writes object state without appending a local sync event.
// The write is conditional on the incoming version winning LWW; applied reports
// whether the row was actually changed.
func (s *Store) UpsertObjectRemote(ctx context.Context, obj ObjectMeta) (applied bool, err error) {
	res, err := s.db.ExecContext(ctx, `
INSERT INTO objects(bucket, key, etag, size, content_type, updated_at, origin_node_id, deleted, deleted_at, deleted_node_id)
VALUES(?, ?, ?, ?, ?, ?, ?, 0, NULL, NULL)
ON CONFLICT(bucket, key) DO UPDATE SET
  etag=excluded.etag,
  size=excluded.size,
  content_type=excluded.content_type,
  updated_at=excluded.updated_at,
  origin_node_id=excluded.origin_node_id,
  deleted=0,
  deleted_at=NULL,
  deleted_node_id=NULL
`+lwwGuard,
		obj.Bucket, obj.Key, obj.ETag, obj.Size, obj.ContentType, obj.UpdatedAt, obj.OriginNodeID,
		obj.UpdatedAt, obj.UpdatedAt, obj.OriginNodeID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TombstoneRemote writes a tombstone without a local sync event, subject to the
// same LWW guard as UpsertObjectRemote.
func (s *Store) TombstoneRemote(ctx context.Context, obj ObjectMeta) (applied bool, err error) {
	delAt := obj.UpdatedAt
	delNode := obj.OriginNodeID
	if obj.DeletedAt.Valid {
		delAt = obj.DeletedAt.Int64
	}
	if obj.DeletedNodeID.Valid {
		delNode = obj.DeletedNodeID.String
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO objects(bucket, key, etag, size, content_type, updated_at, origin_node_id, deleted, deleted_at, deleted_node_id)
VALUES(?, ?, '', 0, '', ?, ?, 1, ?, ?)
ON CONFLICT(bucket, key) DO UPDATE SET
  deleted=1,
  deleted_at=excluded.deleted_at,
  deleted_node_id=excluded.deleted_node_id,
  updated_at=excluded.updated_at,
  origin_node_id=excluded.origin_node_id,
  etag='',
  size=0
`+lwwGuard,
		obj.Bucket, obj.Key, delAt, delNode, delAt, delNode,
		delAt, delAt, delNode)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *Store) appendEventTx(ctx context.Context, tx *sql.Tx, op, bucket, key string, payload any) (SyncEvent, error) {
	var zero SyncEvent
	b, err := json.Marshal(payload)
	if err != nil {
		return zero, err
	}
	eventID, err := uuid.NewV7()
	if err != nil {
		eventID = uuid.New()
	}
	eventTime := time.Now().UnixMilli()
	res, err := tx.ExecContext(ctx, `
INSERT INTO sync_events(event_id, origin_node, bucket, object_key, op_type, event_time, payload_json)
VALUES(?, ?, ?, ?, ?, ?, ?)
`, eventID.String(), s.nodeID, bucket, key, op, eventTime, string(b))
	if err != nil {
		return zero, fmt.Errorf("append sync event: %w", err)
	}
	seq, err := res.LastInsertId()
	if err != nil {
		return zero, err
	}
	return SyncEvent{
		Seq: seq, EventID: eventID.String(), OriginNode: s.nodeID,
		Bucket: bucket, ObjectKey: key, OpType: op, EventTime: eventTime,
		Payload: json.RawMessage(b),
	}, nil
}
