// Package object coordinates blob storage and metadata for CDN objects.
package object

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/cache"
	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/keylock"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
	"github.com/pcmehrdad/neo-cdn/internal/storage"
)

// Service is the domain service for object CRUD.
type Service struct {
	cfg      *config.Config
	blobs    *storage.FSStore
	meta     *meta.Store
	cache    *cache.Store
	log      *slog.Logger
	announce func(meta.SyncEvent)
	locks    *keylock.Locker
}

// New builds an ObjectService.
func New(cfg *config.Config, blobs *storage.FSStore, store *meta.Store, c *cache.Store, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	return &Service{
		cfg: cfg, blobs: blobs, meta: store, cache: c, log: log,
		locks: keylock.New(),
	}
}

// SetLocks shares a per-object Locker with the sync engine so local writes and
// inbound replication cannot interleave between the blob and metadata writes.
func (s *Service) SetLocks(l *keylock.Locker) {
	if l != nil {
		s.locks = l
	}
}

// Locks exposes the per-object Locker for wiring into the sync engine.
func (s *Service) Locks() *keylock.Locker { return s.locks }

// SetAnnounce registers a callback invoked after successful local Put/Delete sync events.
func (s *Service) SetAnnounce(fn func(meta.SyncEvent)) {
	s.announce = fn
}

func (s *Service) fireAnnounce(ev meta.SyncEvent) {
	if s.announce != nil && ev.EventID != "" {
		s.announce(ev)
	}
}

// PutOpts controls a put.
type PutOpts struct {
	ContentType string
}

// PutResult is returned to the API layer.
type PutResult struct {
	Bucket      string
	Key         string
	ETag        string
	Size        int64
	ContentType string
}

// Put normalizes the key, writes the blob, and upserts metadata.
func (s *Service) Put(ctx context.Context, bucket, rawKey string, r io.Reader, opts PutOpts) (PutResult, error) {
	var zero PutResult
	bucket, err := pathutil.CleanBucket(bucket)
	if err != nil {
		return zero, err
	}
	key, err := pathutil.NormalizeIncoming(rawKey, s.cfg.S3.StripPrefixes)
	if err != nil {
		return zero, err
	}
	if opts.ContentType == "" {
		opts.ContentType = "application/octet-stream"
	}

	if err := s.meta.EnsureBucket(ctx, bucket); err != nil {
		return zero, err
	}

	// Blob write and metadata write must land together; an inbound sync event
	// for the same key would otherwise slip between them.
	unlock := s.locks.Lock(keylock.ObjectKey(bucket, key))
	defer unlock()

	pr, err := s.blobs.Put(ctx, bucket, key, r)
	if err != nil {
		return zero, err
	}

	now := time.Now().UnixMilli()
	obj := meta.ObjectMeta{
		Bucket:       bucket,
		Key:          key,
		ETag:         pr.ETag,
		Size:         pr.Size,
		ContentType:  opts.ContentType,
		UpdatedAt:    now,
		OriginNodeID: s.meta.NodeID(),
	}
	ev, err := s.meta.UpsertObject(ctx, obj)
	if err != nil {
		_ = s.blobs.Delete(ctx, bucket, key)
		return zero, err
	}
	_ = s.cache.Invalidate(bucket, key)
	s.fireAnnounce(ev)

	return PutResult{
		Bucket: bucket, Key: key, ETag: pr.ETag, Size: pr.Size, ContentType: opts.ContentType,
	}, nil
}

// Get opens a live object for reading (applies S3 strip prefixes).
func (s *Service) Get(ctx context.Context, bucket, rawKey string) (meta.ObjectMeta, *os.File, error) {
	bucket, err := pathutil.CleanBucket(bucket)
	if err != nil {
		return meta.ObjectMeta{}, nil, err
	}
	key, err := pathutil.NormalizeIncoming(rawKey, s.cfg.S3.StripPrefixes)
	if err != nil {
		return meta.ObjectMeta{}, nil, err
	}
	return s.openAlive(ctx, bucket, key)
}

// OpenPublic opens a live object by canonical public key (no S3 strip prefixes).
func (s *Service) OpenPublic(ctx context.Context, bucket, key string) (meta.ObjectMeta, *os.File, error) {
	bucket, err := pathutil.CleanBucket(bucket)
	if err != nil {
		return meta.ObjectMeta{}, nil, err
	}
	key, err = pathutil.Canonicalize(key)
	if err != nil {
		return meta.ObjectMeta{}, nil, err
	}
	return s.openAlive(ctx, bucket, key)
}

func (s *Service) openAlive(ctx context.Context, bucket, key string) (meta.ObjectMeta, *os.File, error) {
	m, err := s.meta.GetAlive(ctx, bucket, key)
	if err != nil {
		return meta.ObjectMeta{}, nil, err
	}
	f, _, err := s.blobs.Open(ctx, bucket, key)
	if err != nil {
		if os.IsNotExist(err) {
			return meta.ObjectMeta{}, nil, meta.ErrNotFound
		}
		return meta.ObjectMeta{}, nil, err
	}
	return m, f, nil
}

// Head returns metadata for a live object.
func (s *Service) Head(ctx context.Context, bucket, rawKey string) (meta.ObjectMeta, error) {
	bucket, err := pathutil.CleanBucket(bucket)
	if err != nil {
		return meta.ObjectMeta{}, err
	}
	key, err := pathutil.NormalizeIncoming(rawKey, s.cfg.S3.StripPrefixes)
	if err != nil {
		return meta.ObjectMeta{}, err
	}
	return s.meta.GetAlive(ctx, bucket, key)
}

// Delete tombstones metadata and removes the blob.
// Announce runs after a successful tombstone even if blob delete fails, so peers still learn the delete.
func (s *Service) Delete(ctx context.Context, bucket, rawKey string) error {
	bucket, err := pathutil.CleanBucket(bucket)
	if err != nil {
		return err
	}
	key, err := pathutil.NormalizeIncoming(rawKey, s.cfg.S3.StripPrefixes)
	if err != nil {
		return err
	}
	unlock := s.locks.Lock(keylock.ObjectKey(bucket, key))
	defer unlock()

	now := time.Now().UnixMilli()
	ev, err := s.meta.Tombstone(ctx, bucket, key, now, s.meta.NodeID())
	if err != nil {
		return err
	}
	_ = s.cache.Invalidate(bucket, key)
	s.fireAnnounce(ev)
	if err := s.blobs.Delete(ctx, bucket, key); err != nil {
		s.log.Warn("blob delete after tombstone", "bucket", bucket, "key", key, "err", err)
		// Tombstone + announce already committed; local orphan blob is healable via fs-resync.
	}
	return nil
}

// List proxies to metadata.
func (s *Service) List(ctx context.Context, q meta.ListQuery) (meta.ListResult, error) {
	var err error
	q.Bucket, err = pathutil.CleanBucket(q.Bucket)
	if err != nil {
		return meta.ListResult{}, err
	}
	exists, err := s.meta.BucketExists(ctx, q.Bucket)
	if err != nil {
		return meta.ListResult{}, err
	}
	if !exists {
		return meta.ListResult{}, meta.ErrNotFound
	}
	if q.Prefix != "" {
		// prefix is not a full key; only light sanitize
		q.Prefix = stringsTrimLeftSlash(q.Prefix)
	}
	return s.meta.ListAlive(ctx, q)
}

func stringsTrimLeftSlash(s string) string {
	for len(s) > 0 && s[0] == '/' {
		s = s[1:]
	}
	return s
}

// CreateBucket creates a bucket.
func (s *Service) CreateBucket(ctx context.Context, name string) error {
	name, err := pathutil.CleanBucket(name)
	if err != nil {
		return err
	}
	return s.meta.CreateBucket(ctx, name)
}

// HeadBucket checks bucket existence.
func (s *Service) HeadBucket(ctx context.Context, name string) error {
	name, err := pathutil.CleanBucket(name)
	if err != nil {
		return err
	}
	ok, err := s.meta.BucketExists(ctx, name)
	if err != nil {
		return err
	}
	if !ok {
		return meta.ErrNotFound
	}
	return nil
}

// ListBuckets lists bucket names.
func (s *Service) ListBuckets(ctx context.Context) ([]string, error) {
	return s.meta.ListBuckets(ctx)
}

// DeleteBucket deletes an empty bucket.
func (s *Service) DeleteBucket(ctx context.Context, name string) error {
	name, err := pathutil.CleanBucket(name)
	if err != nil {
		return err
	}
	return s.meta.DeleteBucket(ctx, name)
}

// ErrInvalidPart means a completed part list does not match what was staged.
var ErrInvalidPart = errors.New("invalid part")

// IsNotFound reports meta.ErrNotFound.
func IsNotFound(err error) bool {
	return errors.Is(err, meta.ErrNotFound)
}

// MaxBody returns configured max upload size.
func (s *Service) MaxBody() int64 {
	return s.cfg.Server.MaxUploadSize
}

// EnsureDefaultBucket ensures the configured default bucket exists at startup.
func (s *Service) EnsureDefaultBucket(ctx context.Context) error {
	b := s.cfg.S3.DefaultBucket
	if b == "" {
		return fmt.Errorf("default bucket empty")
	}
	return s.meta.EnsureBucket(ctx, b)
}
