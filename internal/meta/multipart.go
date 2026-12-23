package meta

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// MultipartUpload is an in-progress multipart upload.
type MultipartUpload struct {
	UploadID    string
	Bucket      string
	Key         string
	ContentType string
	CreatedAt   int64
}

// MultipartPart is one uploaded part.
type MultipartPart struct {
	PartNumber int
	ETag       string
	Size       int64
	UpdatedAt  int64
}

// CreateMultipartUpload records a new upload.
func (s *Store) CreateMultipartUpload(ctx context.Context, u MultipartUpload) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO multipart_uploads(upload_id, bucket, object_key, content_type, created_at)
VALUES(?, ?, ?, ?, ?)
`, u.UploadID, u.Bucket, u.Key, u.ContentType, u.CreatedAt)
	return err
}

// GetMultipartUpload looks up an upload by id.
func (s *Store) GetMultipartUpload(ctx context.Context, uploadID string) (MultipartUpload, error) {
	var u MultipartUpload
	err := s.db.QueryRowContext(ctx, `
SELECT upload_id, bucket, object_key, content_type, created_at
FROM multipart_uploads WHERE upload_id = ?
`, uploadID).Scan(&u.UploadID, &u.Bucket, &u.Key, &u.ContentType, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// DeleteMultipartUpload removes the upload and all of its part rows.
func (s *Store) DeleteMultipartUpload(ctx context.Context, uploadID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM multipart_parts WHERE upload_id = ?`, uploadID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM multipart_uploads WHERE upload_id = ?`, uploadID); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertMultipartPart records an uploaded part, replacing any earlier upload of
// the same part number (S3 allows a part to be re-sent).
func (s *Store) UpsertMultipartPart(ctx context.Context, uploadID string, p MultipartPart) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO multipart_parts(upload_id, part_number, etag, size, updated_at)
VALUES(?, ?, ?, ?, ?)
ON CONFLICT(upload_id, part_number) DO UPDATE SET
  etag=excluded.etag, size=excluded.size, updated_at=excluded.updated_at
`, uploadID, p.PartNumber, p.ETag, p.Size, time.Now().UnixMilli())
	return err
}

// ListMultipartParts returns the parts of an upload ordered by part number.
func (s *Store) ListMultipartParts(ctx context.Context, uploadID string) ([]MultipartPart, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT part_number, etag, size, updated_at
FROM multipart_parts WHERE upload_id = ? ORDER BY part_number ASC
`, uploadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MultipartPart
	for rows.Next() {
		var p MultipartPart
		if err := rows.Scan(&p.PartNumber, &p.ETag, &p.Size, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ListMultipartUploads returns in-progress uploads for a bucket, optionally
// filtered by key prefix, ordered by key.
func (s *Store) ListMultipartUploads(ctx context.Context, bucket, prefix string) ([]MultipartUpload, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT upload_id, bucket, object_key, content_type, created_at
FROM multipart_uploads
WHERE bucket = ? AND object_key LIKE ? ESCAPE '\'
ORDER BY object_key ASC, created_at ASC
`, bucket, likePrefix(prefix))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MultipartUpload
	for rows.Next() {
		var u MultipartUpload
		if err := rows.Scan(&u.UploadID, &u.Bucket, &u.Key, &u.ContentType, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// StaleMultipartUploads returns uploads created before the cutoff, for cleanup.
func (s *Store) StaleMultipartUploads(ctx context.Context, olderThan int64) ([]MultipartUpload, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT upload_id, bucket, object_key, content_type, created_at
FROM multipart_uploads WHERE created_at < ?
`, olderThan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MultipartUpload
	for rows.Next() {
		var u MultipartUpload
		if err := rows.Scan(&u.UploadID, &u.Bucket, &u.Key, &u.ContentType, &u.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
