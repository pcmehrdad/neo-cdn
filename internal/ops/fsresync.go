// Package ops provides localhost-only operator endpoints (fs-resync, etc.).
package ops

import (
	"context"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/cache"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
)

const opsTokenHeader = "X-NeoCDN-Ops-Token"

// ErrBusy is returned when a resync is already running.
var ErrBusy = errors.New("fs-resync already running")

// Result is the JSON summary returned by fs-resync.
type Result struct {
	Bucket  string `json:"bucket,omitempty"`
	Prefix  string `json:"prefix,omitempty"`
	Added   int    `json:"added"`
	Updated int    `json:"updated"`
	Deleted int    `json:"deleted"`
	Skipped int    `json:"skipped"`
	Buckets int    `json:"buckets_scanned"`
}

// Resyncer reconciles on-disk blobs under data_dir with SQLite and emits sync events.
type Resyncer struct {
	dataDir  string
	meta     *meta.Store
	cache    *cache.Store
	announce func(meta.SyncEvent)
	log      *slog.Logger
	opsToken string

	mu      sync.Mutex
	running bool
}

// Options configures ops auth for the resyncer.
type Options struct {
	OpsToken string
}

// NewResyncer builds a filesystem resyncer.
func NewResyncer(dataDir string, store *meta.Store, c *cache.Store, announce func(meta.SyncEvent), log *slog.Logger, opts Options) *Resyncer {
	if log == nil {
		log = slog.Default()
	}
	return &Resyncer{
		dataDir: dataDir, meta: store, cache: c, announce: announce, log: log,
		opsToken: strings.TrimSpace(opts.OpsToken),
	}
}

// Run performs a scoped or full disk→DB reconcile. Disk wins within scope.
func (r *Resyncer) Run(ctx context.Context, bucket, prefix string) (Result, error) {
	var zero Result
	if prefix != "" && bucket == "" {
		return zero, fmt.Errorf("prefix requires bucket")
	}
	if bucket != "" {
		var err error
		bucket, err = pathutil.CleanBucket(bucket)
		if err != nil {
			return zero, err
		}
	}
	prefix, err := normalizeResyncPrefix(r.dataDir, bucket, prefix)
	if err != nil {
		return zero, err
	}

	r.mu.Lock()
	if r.running {
		r.mu.Unlock()
		return zero, ErrBusy
	}
	r.running = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
	}()

	res := Result{Bucket: bucket, Prefix: prefix}
	if bucket != "" {
		n, err := r.resyncBucket(ctx, bucket, prefix, &res)
		if err != nil {
			return res, err
		}
		res.Buckets = n
		return res, nil
	}

	names, err := r.allBucketNames(ctx)
	if err != nil {
		return res, err
	}
	for _, name := range names {
		if pathutil.IsReservedBucket(name) {
			continue
		}
		if _, err := pathutil.CleanBucket(name); err != nil {
			r.log.Warn("fs-resync skip invalid bucket dir", "name", name, "err", err)
			continue
		}
		if _, err := r.resyncBucket(ctx, name, "", &res); err != nil {
			return res, err
		}
		res.Buckets++
	}
	return res, nil
}

func normalizeResyncPrefix(dataDir, bucket, prefix string) (string, error) {
	prefix = strings.TrimLeft(strings.TrimSpace(prefix), "/")
	if prefix == "" {
		return "", nil
	}
	wantSlash := strings.HasSuffix(prefix, "/")
	p := strings.TrimSuffix(prefix, "/")
	canon, err := pathutil.Canonicalize(p)
	if err != nil {
		return "", fmt.Errorf("invalid prefix: %w", err)
	}
	// Directory prefixes always get a trailing slash so "2024/07" does not match "2024/070".
	if wantSlash {
		return canon + "/", nil
	}
	if bucket != "" {
		cand := filepath.Join(dataDir, bucket, filepath.FromSlash(canon))
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return canon + "/", nil
		}
	}
	return canon, nil
}

func (r *Resyncer) allBucketNames(ctx context.Context) ([]string, error) {
	seen := map[string]struct{}{}
	dbBuckets, err := r.meta.ListBuckets(ctx)
	if err != nil {
		return nil, err
	}
	for _, b := range dbBuckets {
		seen[b] = struct{}{}
	}
	entries, err := os.ReadDir(r.dataDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if pathutil.IsReservedBucket(name) {
			continue
		}
		if _, err := pathutil.CleanBucket(name); err != nil {
			continue
		}
		seen[name] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for b := range seen {
		out = append(out, b)
	}
	return out, nil
}

func (r *Resyncer) resyncBucket(ctx context.Context, bucket, prefix string, res *Result) (int, error) {
	if err := r.meta.EnsureBucket(ctx, bucket); err != nil {
		return 0, err
	}

	onDisk, err := r.scanDisk(bucket, prefix)
	if err != nil {
		return 0, err
	}

	// LIKE prefix% may over-match (2024/07 → 2024/070); filter with keyMatchesPrefix.
	listPref := prefix
	dbObjs, err := r.meta.ListAllAlive(ctx, bucket, listPref)
	if err != nil {
		return 0, err
	}

	diskSet := make(map[string]diskFile, len(onDisk))
	for _, f := range onDisk {
		diskSet[f.Key] = f
	}

	for _, f := range onDisk {
		if err := r.upsertFromDisk(ctx, bucket, f, res); err != nil {
			return 1, err
		}
	}

	for _, o := range dbObjs {
		if _, ok := diskSet[o.Key]; ok {
			continue
		}
		if prefix != "" && !keyMatchesPrefix(o.Key, prefix) {
			continue
		}
		if err := r.tombstoneMissing(ctx, bucket, o.Key, res); err != nil {
			return 1, err
		}
	}
	return 1, nil
}

type diskFile struct {
	Key  string
	Path string
	Size int64
}

func (r *Resyncer) scanDisk(bucket, prefix string) ([]diskFile, error) {
	root := filepath.Join(r.dataDir, bucket)
	start := root
	if prefix != "" {
		start = filepath.Join(root, filepath.FromSlash(strings.TrimSuffix(prefix, "/")))
		// If prefix looks like a file path that exists as a file, include just that file.
		if st, err := os.Stat(start); err == nil && !st.IsDir() {
			rel, err := filepath.Rel(root, start)
			if err != nil {
				return nil, err
			}
			key := filepath.ToSlash(rel)
			return []diskFile{{Key: key, Path: start, Size: st.Size()}}, nil
		}
	}
	if _, err := os.Stat(start); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}

	var out []diskFile
	err := filepath.WalkDir(start, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".neocdn" || name == ".cache" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		// Only skip if a path segment is exactly ".." (Canonicalize already enforces this for API).
		for _, seg := range strings.Split(key, "/") {
			if seg == ".." {
				return nil
			}
		}
		if prefix != "" && !keyMatchesPrefix(key, prefix) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out = append(out, diskFile{Key: key, Path: path, Size: info.Size()})
		return nil
	})
	return out, err
}

// keyMatchesPrefix treats trailing-/ as a directory boundary.
// Without slash: exact key OR key under prefix/ (not prefix as string prefix of siblings).
func keyMatchesPrefix(key, prefix string) bool {
	if strings.HasSuffix(prefix, "/") {
		return strings.HasPrefix(key, prefix)
	}
	if key == prefix {
		return true
	}
	return strings.HasPrefix(key, prefix+"/")
}

func (r *Resyncer) upsertFromDisk(ctx context.Context, bucket string, f diskFile, res *Result) error {
	cur, err := r.meta.GetAlive(ctx, bucket, f.Key)
	has := err == nil
	if err != nil && !errors.Is(err, meta.ErrNotFound) {
		return err
	}

	ct := contentTypeFor(f.Key, has, cur)

	etag, size, herr := md5File(f.Path)
	if herr != nil {
		return herr
	}
	if has && cur.Size == size && cur.ETag == etag {
		res.Skipped++
		return nil
	}

	return r.writeMeta(ctx, bucket, f.Key, etag, size, ct, !has, res)
}

func contentTypeFor(key string, hasCurrent bool, cur meta.ObjectMeta) string {
	if hasCurrent && cur.ContentType != "" {
		return cur.ContentType
	}
	ext := filepath.Ext(key)
	if ext != "" {
		if ct := mime.TypeByExtension(ext); ct != "" {
			return ct
		}
	}
	return "application/octet-stream"
}

func (r *Resyncer) writeMeta(ctx context.Context, bucket, key, etag string, size int64, ct string, isAdd bool, res *Result) error {
	now := time.Now().UnixMilli()
	obj := meta.ObjectMeta{
		Bucket: bucket, Key: key, ETag: etag, Size: size,
		ContentType: ct, UpdatedAt: now, OriginNodeID: r.meta.NodeID(),
	}
	ev, err := r.meta.UpsertObject(ctx, obj)
	if err != nil {
		return err
	}
	_ = r.cache.Invalidate(bucket, key)
	if r.announce != nil {
		r.announce(ev)
	}
	if isAdd {
		res.Added++
	} else {
		res.Updated++
	}
	return nil
}

func (r *Resyncer) tombstoneMissing(ctx context.Context, bucket, key string, res *Result) error {
	now := time.Now().UnixMilli()
	ev, err := r.meta.Tombstone(ctx, bucket, key, now, r.meta.NodeID())
	if err != nil {
		return err
	}
	_ = r.cache.Invalidate(bucket, key)
	if r.announce != nil {
		r.announce(ev)
	}
	res.Deleted++
	return nil
}

func md5File(path string) (etag string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := md5.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// IsLoopback reports whether the request came from a loopback address.
// Must be used without trusting X-Forwarded-For (register outside RealIP middleware).
func IsLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// AuthorizeOps checks localhost + optional ops token.
func (r *Resyncer) AuthorizeOps(req *http.Request) (ok bool, code int, msg string) {
	return Authorize(req, r.opsToken)
}

// Authorize checks localhost + optional ops token (shared by all /ops/* handlers).
func Authorize(req *http.Request, opsToken string) (ok bool, code int, msg string) {
	if !IsLoopback(req) {
		return false, http.StatusForbidden, "forbidden: localhost only"
	}
	if opsToken == "" {
		return true, 0, ""
	}
	got := strings.TrimSpace(req.Header.Get(opsTokenHeader))
	if got == "" {
		auth := req.Header.Get("Authorization")
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			got = strings.TrimSpace(auth[7:])
		}
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(opsToken)) != 1 {
		return false, http.StatusUnauthorized, "unauthorized: bad or missing ops token"
	}
	return true, 0, ""
}

// HandleFSResync is POST /ops/fs-resync?bucket=&prefix=
func (r *Resyncer) HandleFSResync(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if ok, code, msg := r.AuthorizeOps(req); !ok {
		http.Error(w, msg, code)
		return
	}
	q := req.URL.Query()
	bucket := strings.TrimSpace(q.Get("bucket"))
	prefix := strings.TrimSpace(q.Get("prefix"))

	res, err := r.Run(req.Context(), bucket, prefix)
	if errors.Is(err, ErrBusy) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		r.log.Warn("fs-resync failed", "err", err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}
