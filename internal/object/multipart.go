package object

import (
	"context"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/google/uuid"

	"github.com/pcmehrdad/neo-cdn/internal/keylock"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
)

// MaxParts is the S3 ceiling on parts per upload.
const MaxParts = 10000

// CompletedPart is one entry of a CompleteMultipartUpload request.
type CompletedPart struct {
	PartNumber int
	ETag       string
}

// PartInfo describes a staged part.
type PartInfo struct {
	PartNumber   int
	ETag         string
	Size         int64
	LastModified int64
}

// CreateMultipartUpload registers an upload and returns its id plus the
// normalized key the object will land on.
func (s *Service) CreateMultipartUpload(ctx context.Context, bucket, rawKey string, opts PutOpts) (uploadID, key string, err error) {
	bucket, err = pathutil.CleanBucket(bucket)
	if err != nil {
		return "", "", err
	}
	key, err = pathutil.NormalizeIncoming(rawKey, s.cfg.S3.StripPrefixes)
	if err != nil {
		return "", "", err
	}
	if opts.ContentType == "" {
		opts.ContentType = "application/octet-stream"
	}
	if err := s.meta.EnsureBucket(ctx, bucket); err != nil {
		return "", "", err
	}
	// uuid without dashes would also be fine; the storage layer accepts [A-Za-z0-9-].
	id := uuid.New().String()
	up := meta.MultipartUpload{
		UploadID: id, Bucket: bucket, Key: key,
		ContentType: opts.ContentType, CreatedAt: time.Now().UnixMilli(),
	}
	if err := s.meta.CreateMultipartUpload(ctx, up); err != nil {
		return "", "", err
	}
	return id, key, nil
}

// lookupUpload fetches an upload and verifies it belongs to the bucket/key the
// caller named, so an upload id cannot be redirected onto a different object.
func (s *Service) lookupUpload(ctx context.Context, bucket, rawKey, uploadID string) (meta.MultipartUpload, error) {
	var zero meta.MultipartUpload
	cleanBucket, err := pathutil.CleanBucket(bucket)
	if err != nil {
		return zero, err
	}
	key, err := pathutil.NormalizeIncoming(rawKey, s.cfg.S3.StripPrefixes)
	if err != nil {
		return zero, err
	}
	up, err := s.meta.GetMultipartUpload(ctx, uploadID)
	if err != nil {
		return zero, err
	}
	if up.Bucket != cleanBucket || up.Key != key {
		return zero, meta.ErrNotFound
	}
	return up, nil
}

// UploadPart stages one part. Parts may arrive in any order and may be resent.
func (s *Service) UploadPart(ctx context.Context, bucket, rawKey, uploadID string, partNumber int, r io.Reader) (etag string, err error) {
	if partNumber < 1 || partNumber > MaxParts {
		return "", fmt.Errorf("%w: part number must be 1..%d", pathutil.ErrInvalidKey, MaxParts)
	}
	up, err := s.lookupUpload(ctx, bucket, rawKey, uploadID)
	if err != nil {
		return "", err
	}
	pr, err := s.blobs.PutPart(ctx, up.UploadID, partNumber, r)
	if err != nil {
		return "", err
	}
	if err := s.meta.UpsertMultipartPart(ctx, up.UploadID, meta.MultipartPart{
		PartNumber: partNumber, ETag: pr.ETag, Size: pr.Size,
	}); err != nil {
		return "", err
	}
	return pr.ETag, nil
}

// ListParts returns the parts staged so far.
func (s *Service) ListParts(ctx context.Context, bucket, rawKey, uploadID string) ([]PartInfo, error) {
	up, err := s.lookupUpload(ctx, bucket, rawKey, uploadID)
	if err != nil {
		return nil, err
	}
	parts, err := s.meta.ListMultipartParts(ctx, up.UploadID)
	if err != nil {
		return nil, err
	}
	out := make([]PartInfo, 0, len(parts))
	for _, p := range parts {
		out = append(out, PartInfo{
			PartNumber: p.PartNumber, ETag: p.ETag, Size: p.Size, LastModified: p.UpdatedAt,
		})
	}
	return out, nil
}

// ListMultipartUploads lists in-progress uploads for a bucket.
func (s *Service) ListMultipartUploads(ctx context.Context, bucket, prefix string) ([]meta.MultipartUpload, error) {
	bucket, err := pathutil.CleanBucket(bucket)
	if err != nil {
		return nil, err
	}
	return s.meta.ListMultipartUploads(ctx, bucket, stringsTrimLeftSlash(prefix))
}

// AbortMultipartUpload discards staged parts and the upload record.
func (s *Service) AbortMultipartUpload(ctx context.Context, bucket, rawKey, uploadID string) error {
	up, err := s.lookupUpload(ctx, bucket, rawKey, uploadID)
	if err != nil {
		return err
	}
	if err := s.blobs.DiscardUpload(up.UploadID); err != nil {
		s.log.Warn("discard multipart parts", "upload_id", up.UploadID, "err", err)
	}
	return s.meta.DeleteMultipartUpload(ctx, up.UploadID)
}

// CompleteMultipartUpload concatenates the requested parts into the object,
// publishes its metadata, and announces the change to peers.
//
// The client sends the part list it believes it uploaded; each entry is checked
// against what was actually staged, so a mismatched or missing part fails the
// upload rather than silently producing a truncated object.
func (s *Service) CompleteMultipartUpload(ctx context.Context, bucket, rawKey, uploadID string, want []CompletedPart) (PutResult, error) {
	var zero PutResult
	up, err := s.lookupUpload(ctx, bucket, rawKey, uploadID)
	if err != nil {
		return zero, err
	}
	if len(want) == 0 {
		return zero, fmt.Errorf("%w: no parts specified", pathutil.ErrInvalidKey)
	}

	staged, err := s.meta.ListMultipartParts(ctx, up.UploadID)
	if err != nil {
		return zero, err
	}
	byNumber := make(map[int]meta.MultipartPart, len(staged))
	for _, p := range staged {
		byNumber[p.PartNumber] = p
	}

	// S3 requires ascending part numbers; sorting keeps well-behaved clients
	// working while the strictly-increasing check below still rejects dupes.
	sort.Slice(want, func(i, j int) bool { return want[i].PartNumber < want[j].PartNumber })
	numbers := make([]int, 0, len(want))
	prev := 0
	for _, w := range want {
		if w.PartNumber <= prev {
			return zero, fmt.Errorf("%w: part numbers must be ascending and unique", pathutil.ErrInvalidKey)
		}
		prev = w.PartNumber
		got, ok := byNumber[w.PartNumber]
		if !ok {
			return zero, fmt.Errorf("%w: part %d was never uploaded", ErrInvalidPart, w.PartNumber)
		}
		if e := normalizeETag(w.ETag); e != "" && e != got.ETag {
			return zero, fmt.Errorf("%w: part %d etag mismatch", ErrInvalidPart, w.PartNumber)
		}
		numbers = append(numbers, w.PartNumber)
	}

	unlock := s.locks.Lock(keylock.ObjectKey(up.Bucket, up.Key))
	defer unlock()

	pr, err := s.blobs.AssembleParts(ctx, up.Bucket, up.Key, up.UploadID, numbers)
	if err != nil {
		return zero, err
	}

	obj := meta.ObjectMeta{
		Bucket:       up.Bucket,
		Key:          up.Key,
		ETag:         pr.ETag,
		Size:         pr.Size,
		ContentType:  up.ContentType,
		UpdatedAt:    time.Now().UnixMilli(),
		OriginNodeID: s.meta.NodeID(),
	}
	ev, err := s.meta.UpsertObject(ctx, obj)
	if err != nil {
		_ = s.blobs.Delete(ctx, up.Bucket, up.Key)
		return zero, err
	}

	// Staging cleanup is best-effort: the object is already durable, and
	// leftover parts are reclaimed by the stale-upload sweeper.
	if err := s.blobs.DiscardUpload(up.UploadID); err != nil {
		s.log.Warn("discard multipart parts after complete", "upload_id", up.UploadID, "err", err)
	}
	if err := s.meta.DeleteMultipartUpload(ctx, up.UploadID); err != nil {
		s.log.Warn("delete multipart record after complete", "upload_id", up.UploadID, "err", err)
	}

	_ = s.cache.Invalidate(up.Bucket, up.Key)
	s.fireAnnounce(ev)

	return PutResult{
		Bucket: up.Bucket, Key: up.Key, ETag: pr.ETag, Size: pr.Size, ContentType: up.ContentType,
	}, nil
}

// PurgeStaleUploads discards uploads abandoned before the cutoff. Returns the
// number reclaimed.
func (s *Service) PurgeStaleUploads(ctx context.Context, olderThan time.Duration) (int, error) {
	cutoff := time.Now().Add(-olderThan).UnixMilli()
	stale, err := s.meta.StaleMultipartUploads(ctx, cutoff)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, u := range stale {
		if err := s.blobs.DiscardUpload(u.UploadID); err != nil {
			s.log.Warn("purge stale upload parts", "upload_id", u.UploadID, "err", err)
			continue
		}
		if err := s.meta.DeleteMultipartUpload(ctx, u.UploadID); err != nil {
			s.log.Warn("purge stale upload record", "upload_id", u.UploadID, "err", err)
			continue
		}
		n++
	}
	return n, nil
}

// normalizeETag strips the quotes S3 clients wrap ETags in.
func normalizeETag(s string) string {
	s = trimQuotes(s)
	return s
}

func trimQuotes(s string) string {
	for len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	return s
}
