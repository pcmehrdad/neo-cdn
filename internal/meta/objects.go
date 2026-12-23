package meta

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Sentinel errors.
var (
	ErrNotFound       = errors.New("not found")
	ErrBucketExists   = errors.New("bucket exists")
	ErrBucketNotEmpty = errors.New("bucket not empty")
)

// ObjectMeta is a row in the objects table.
type ObjectMeta struct {
	Bucket        string
	Key           string
	ETag          string
	Size          int64
	ContentType   string
	UpdatedAt     int64 // unix ms
	OriginNodeID  string
	Deleted       bool
	DeletedAt     sql.NullInt64
	DeletedNodeID sql.NullString
}

// EnsureBucket inserts the bucket if missing.
func (s *Store) EnsureBucket(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO buckets(name, created_at) VALUES(?, ?)`,
		name, time.Now().UnixMilli(),
	)
	return err
}

// CreateBucket creates a bucket; returns ErrBucketExists if present.
func (s *Store) CreateBucket(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO buckets(name, created_at) VALUES(?, ?)`,
		name, time.Now().UnixMilli(),
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrBucketExists
	}
	return nil
}

// BucketExists reports whether a bucket row exists.
func (s *Store) BucketExists(ctx context.Context, name string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM buckets WHERE name = ?`, name).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// ListBuckets returns all bucket names ordered.
func (s *Store) ListBuckets(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM buckets ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// DeleteBucket removes an empty bucket.
func (s *Store) DeleteBucket(ctx context.Context, name string) error {
	var alive int
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM objects WHERE bucket = ? AND deleted = 0`, name,
	).Scan(&alive)
	if err != nil {
		return err
	}
	if alive > 0 {
		return ErrBucketNotEmpty
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM buckets WHERE name = ?`, name)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpsertObject writes/replaces a live object and appends a sync event in one tx.
func (s *Store) UpsertObject(ctx context.Context, obj ObjectMeta) (SyncEvent, error) {
	var zero SyncEvent
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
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
`, obj.Bucket, obj.Key, obj.ETag, obj.Size, obj.ContentType, obj.UpdatedAt, obj.OriginNodeID)
	if err != nil {
		return zero, err
	}
	ev, err := s.appendEventTx(ctx, tx, "PUT", obj.Bucket, obj.Key, obj.ToPayload())
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return ev, nil
}

// Tombstone marks an object deleted, removes meaning at blob layer separately.
func (s *Store) Tombstone(ctx context.Context, bucket, key string, deletedAt int64, nodeID string) (SyncEvent, error) {
	var zero SyncEvent
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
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
`, bucket, key, deletedAt, nodeID, deletedAt, nodeID)
	if err != nil {
		return zero, err
	}
	payload := ObjectPayload{
		Bucket: bucket, Key: key, Deleted: true,
		UpdatedAt: deletedAt, OriginNodeID: nodeID,
		DeletedAt: deletedAt, DeletedNodeID: nodeID,
	}
	ev, err := s.appendEventTx(ctx, tx, "DELETE", bucket, key, payload)
	if err != nil {
		return zero, err
	}
	if err := tx.Commit(); err != nil {
		return zero, err
	}
	return ev, nil
}

// GetAlive returns a non-deleted object.
func (s *Store) GetAlive(ctx context.Context, bucket, key string) (ObjectMeta, error) {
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
	if o.Deleted {
		return o, ErrNotFound
	}
	return o, nil
}

// ListQuery parameters for ListObjectsV2.
type ListQuery struct {
	Bucket            string
	Prefix            string
	Delimiter         string
	ContinuationToken string
	StartAfter        string
	MaxKeys           int
}

// ListResult is a page of list results.
type ListResult struct {
	Objects               []ObjectMeta
	CommonPrefixes        []string
	IsTruncated           bool
	NextContinuationToken string
	KeyCount              int
}

// ListAllAlive returns all non-deleted objects for bucket matching prefix (paginated internally).
func (s *Store) ListAllAlive(ctx context.Context, bucket, prefix string) ([]ObjectMeta, error) {
	var out []ObjectMeta
	token := ""
	for {
		page, err := s.ListAlive(ctx, ListQuery{
			Bucket: bucket, Prefix: prefix, MaxKeys: 1000, ContinuationToken: token,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Objects...)
		if !page.IsTruncated || page.NextContinuationToken == "" {
			return out, nil
		}
		token = page.NextContinuationToken
	}
}

// ListAlive lists non-deleted objects with optional delimiter grouping.
func (s *Store) ListAlive(ctx context.Context, q ListQuery) (ListResult, error) {
	if q.MaxKeys <= 0 {
		q.MaxKeys = 1000
	}
	if q.MaxKeys > 1000 {
		q.MaxKeys = 1000
	}

	start := q.ContinuationToken
	if start == "" {
		start = q.StartAfter
	}
	if q.Delimiter == "" {
		return s.listFlat(ctx, q, start)
	}
	return s.listGrouped(ctx, q, start)
}

// listFlat returns keys in order with no delimiter grouping.
func (s *Store) listFlat(ctx context.Context, q ListQuery, start string) (ListResult, error) {
	var out ListResult
	all, err := s.scanKeys(ctx, q.Bucket, q.Prefix, start, q.MaxKeys+1) // one extra detects truncation
	if err != nil {
		return out, err
	}
	if len(all) > q.MaxKeys {
		out.IsTruncated = true
		all = all[:q.MaxKeys]
		out.NextContinuationToken = all[len(all)-1].Key
	}
	out.Objects = all
	out.KeyCount = len(all)
	return out, nil
}

// listGrouped rolls keys up into common prefixes at the delimiter.
//
// Grouping collapses many rows into one result, so a single bounded scan cannot
// decide truncation: a page of 1000 rows may yield one CommonPrefix while
// thousands of later keys go unreported. This scans in batches until it has
// MaxKeys grouped results, and jumps the cursor past each rolled-up group so a
// prefix is never emitted twice across pages.
func (s *Store) listGrouped(ctx context.Context, q ListQuery, start string) (ListResult, error) {
	const batch = 1000
	var out ListResult
	seenPrefix := map[string]struct{}{}
	cursor := start

	for len(out.Objects)+len(out.CommonPrefixes) < q.MaxKeys {
		rows, err := s.scanKeys(ctx, q.Bucket, q.Prefix, cursor, batch)
		if err != nil {
			return ListResult{}, err
		}
		if len(rows) == 0 {
			out.KeyCount = len(out.Objects) + len(out.CommonPrefixes)
			return out, nil // source exhausted: not truncated
		}
		for _, o := range rows {
			cursor = o.Key
			rest := stringsTrimPrefix(o.Key, q.Prefix)
			idx := indexByte(rest, q.Delimiter[0])
			if idx < 0 {
				out.Objects = append(out.Objects, o)
			} else {
				cp := q.Prefix + rest[:idx+1]
				if _, ok := seenPrefix[cp]; ok {
					continue
				}
				seenPrefix[cp] = struct{}{}
				out.CommonPrefixes = append(out.CommonPrefixes, cp)
				// Skip the rest of this group so the next batch starts after it.
				last, err := s.maxKeyUnder(ctx, q.Bucket, cp)
				if err != nil {
					return ListResult{}, err
				}
				if last > cursor {
					cursor = last
				}
			}
			if len(out.Objects)+len(out.CommonPrefixes) >= q.MaxKeys {
				break
			}
		}
	}

	// Truncated only if a key genuinely remains after everything consumed.
	more, err := s.scanKeys(ctx, q.Bucket, q.Prefix, cursor, 1)
	if err != nil {
		return ListResult{}, err
	}
	if len(more) > 0 {
		out.IsTruncated = true
		out.NextContinuationToken = cursor
	}
	out.KeyCount = len(out.Objects) + len(out.CommonPrefixes)
	return out, nil
}

// scanKeys reads up to limit alive keys after `after`, in key order.
func (s *Store) scanKeys(ctx context.Context, bucket, prefix, after string, limit int) ([]ObjectMeta, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT key, etag, size, content_type, updated_at, origin_node_id
FROM objects
WHERE bucket = ? AND deleted = 0 AND key LIKE ? ESCAPE '\' AND key > ?
ORDER BY key ASC
LIMIT ?
`, bucket, likePrefix(prefix), after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []ObjectMeta
	for rows.Next() {
		var o ObjectMeta
		o.Bucket = bucket
		if err := rows.Scan(&o.Key, &o.ETag, &o.Size, &o.ContentType, &o.UpdatedAt, &o.OriginNodeID); err != nil {
			return nil, err
		}
		all = append(all, o)
	}
	return all, rows.Err()
}

// maxKeyUnder returns the greatest alive key sharing the given prefix.
func (s *Store) maxKeyUnder(ctx context.Context, bucket, prefix string) (string, error) {
	var k sql.NullString
	err := s.db.QueryRowContext(ctx, `
SELECT MAX(key) FROM objects WHERE bucket = ? AND deleted = 0 AND key LIKE ? ESCAPE '\'
`, bucket, likePrefix(prefix)).Scan(&k)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return k.String, nil
}

func stringsTrimPrefix(s, prefix string) string {
	if len(prefix) > 0 && len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):]
	}
	return s
}

func indexByte(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// likePrefix escapes LIKE wildcards so prefix is matched literally, then appends %.
func likePrefix(prefix string) string {
	var b strings.Builder
	b.Grow(len(prefix) + 1)
	for _, r := range prefix {
		switch r {
		case '\\', '%', '_':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('%')
	return b.String()
}
