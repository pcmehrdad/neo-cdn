// Package s3 serves the management API listener (S3-compatible).
package s3

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/object"
	"github.com/pcmehrdad/neo-cdn/internal/ops"
	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
	"github.com/pcmehrdad/neo-cdn/internal/version"
)

type authCtxKey struct{}

// Handler owns the api-port HTTP routes.
type Handler struct {
	cfg        *config.Config
	log        *slog.Logger
	objects    *object.Service
	meta       *meta.Store
	creds      CredStore
	resync     *ops.Resyncer
	syncStatus *ops.SyncStatuser
	started    time.Time
}

// New builds an API handler.
func New(cfg *config.Config, log *slog.Logger, store *meta.Store, objects *object.Service, resync *ops.Resyncer, syncStatus *ops.SyncStatuser) *Handler {
	return &Handler{
		cfg:        cfg,
		log:        log,
		objects:    objects,
		meta:       store,
		creds:      NewCredStore(cfg.S3.Credentials),
		resync:     resync,
		syncStatus: syncStatus,
		started:    time.Now().UTC(),
	}
}

// Routes returns the chi router for the api port.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)

	r.Get("/health", h.health)
	r.Get("/api/health", h.health)

	// Localhost-only ops (no RealIP — do not trust X-Forwarded-For).
	if h.resync != nil {
		r.Post("/ops/fs-resync", h.resync.HandleFSResync)
	}
	if h.syncStatus != nil {
		r.Get("/ops/sync-status", h.syncStatus.Handle)
	}

	r.Group(func(r chi.Router) {
		// No middleware.RealIP here either: nothing on this port needs a
		// client-reported address, and mutating RemoteAddr only weakens the
		// loopback check used by /ops/*.
		r.Use(h.requireSigV4)
		r.Get("/", h.listBuckets)
		r.Put("/{bucket}", h.createBucket)
		r.Head("/{bucket}", h.headBucket)
		r.Delete("/{bucket}", h.deleteBucket)
		r.Get("/{bucket}", h.listOrGetBucket)
		r.Put("/{bucket}/*", h.putObject)
		r.Get("/{bucket}/*", h.getObject)
		r.Head("/{bucket}/*", h.headObject)
		r.Delete("/{bucket}/*", h.deleteObject)
		r.Post("/{bucket}/*", h.postObject)
	})

	return r
}

func (h *Handler) requireSigV4(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, err := VerifySigV4(r, h.cfg.S3.Region, h.creds)
		if err != nil {
			h.log.Debug("sigv4 failed", "err", err, "path", r.URL.Path)
			writeS3Error(w, r, http.StatusForbidden, "SignatureDoesNotMatch", err.Error())
			return
		}
		bucket := chi.URLParam(r, "bucket")
		if bucket != "" {
			if name, cerr := pathutil.CleanBucket(bucket); cerr == nil {
				bucket = name
			}
			if !h.creds.AllowsBucket(auth.AccessKey, bucket) {
				h.log.Debug("bucket denied", "access_key", auth.AccessKey, "bucket", bucket)
				writeS3Error(w, r, http.StatusForbidden, "AccessDenied", "access key not allowed for this bucket")
				return
			}
		}
		ctx := context.WithValue(r.Context(), authCtxKey{}, auth)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func authFrom(ctx context.Context) *AuthResult {
	v, _ := ctx.Value(authCtxKey{}).(*AuthResult)
	return v
}

func (h *Handler) health(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	status := "ok"
	code := http.StatusOK
	if err := h.meta.Ping(ctx); err != nil {
		status = "degraded"
		code = http.StatusServiceUnavailable
		h.log.Error("health meta ping", "err", err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":   status,
		"service":  "neocdn-api",
		"version":  version.Version,
		"node_id":  h.cfg.Node.ID,
		"uptime_s": int(time.Since(h.started).Seconds()),
	})
}

func (h *Handler) objectKey(r *http.Request) string {
	// chi wildcard: path after /{bucket}/
	p := chi.URLParam(r, "*")
	return strings.TrimPrefix(p, "/")
}

func (h *Handler) putObject(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	key := h.objectKey(r)
	if key == "" {
		writeS3Error(w, r, http.StatusBadRequest, "InvalidArgument", "empty key")
		return
	}
	// PUT with partNumber+uploadId is UploadPart, not a whole-object write.
	if q := r.URL.Query(); q.Get("uploadId") != "" && q.Get("partNumber") != "" {
		h.uploadPart(w, r)
		return
	}
	body := http.MaxBytesReader(w, r.Body, h.objects.MaxBody())
	ct := r.Header.Get("Content-Type")
	res, err := h.objects.Put(r.Context(), bucket, key, body, object.PutOpts{ContentType: ct})
	if err != nil {
		h.mapObjectErr(w, r, err)
		return
	}
	w.Header().Set("ETag", strconv.Quote(res.ETag))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) getObject(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	key := h.objectKey(r)
	if r.URL.Query().Get("uploadId") != "" {
		h.listParts(w, r)
		return
	}
	m, f, err := h.objects.Get(r.Context(), bucket, key)
	if err != nil {
		h.mapObjectErr(w, r, err)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", m.ContentType)
	w.Header().Set("ETag", strconv.Quote(m.ETag))
	// ServeContent derives Content-Length from the file itself and adds Range
	// support. Taking the length from metadata instead would produce a truncated
	// or hung response whenever the row and the blob disagree.
	http.ServeContent(w, r, key, time.UnixMilli(m.UpdatedAt).UTC(), f)
}

func (h *Handler) headObject(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	key := h.objectKey(r)
	m, err := h.objects.Head(r.Context(), bucket, key)
	if err != nil {
		h.mapObjectErr(w, r, err)
		return
	}
	w.Header().Set("Content-Type", m.ContentType)
	w.Header().Set("ETag", strconv.Quote(m.ETag))
	w.Header().Set("Last-Modified", time.UnixMilli(m.UpdatedAt).UTC().Format(http.TimeFormat))
	w.Header().Set("Content-Length", strconv.FormatInt(m.Size, 10))
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) deleteObject(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	key := h.objectKey(r)
	if r.URL.Query().Get("uploadId") != "" {
		h.abortMultipartUpload(w, r)
		return
	}
	if err := h.objects.Delete(r.Context(), bucket, key); err != nil {
		h.mapObjectErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) listOrGetBucket(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("uploads") {
		h.listMultipartUploads(w, r)
		return
	}
	// ListObjectsV2 uses list-type=2
	if r.URL.Query().Get("list-type") == "2" || r.URL.Query().Has("prefix") || r.URL.Query().Has("delimiter") || r.URL.Query().Has("continuation-token") {
		h.listObjectsV2(w, r)
		return
	}
	// legacy list-type absent: still list (AWS CLI uses list-type=2)
	h.listObjectsV2(w, r)
}

func (h *Handler) listObjectsV2(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	q := r.URL.Query()
	maxKeys := 1000
	if v := q.Get("max-keys"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			maxKeys = n
		}
	}
	res, err := h.objects.List(r.Context(), meta.ListQuery{
		Bucket:            bucket,
		Prefix:            q.Get("prefix"),
		Delimiter:         q.Get("delimiter"),
		ContinuationToken: q.Get("continuation-token"),
		StartAfter:        q.Get("start-after"),
		MaxKeys:           maxKeys,
	})
	if err != nil {
		if object.IsNotFound(err) {
			writeS3Error(w, r, http.StatusNotFound, "NoSuchBucket", "bucket not found")
			return
		}
		h.mapObjectErr(w, r, err)
		return
	}

	type content struct {
		Key          string `xml:"Key"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
		Size         int64  `xml:"Size"`
		StorageClass string `xml:"StorageClass"`
	}
	type commonPrefix struct {
		Prefix string `xml:"Prefix"`
	}
	type listBucketResult struct {
		XMLName               xml.Name       `xml:"ListBucketResult"`
		Xmlns                 string         `xml:"xmlns,attr"`
		Name                  string         `xml:"Name"`
		Prefix                string         `xml:"Prefix"`
		Delimiter             string         `xml:"Delimiter,omitempty"`
		MaxKeys               int            `xml:"MaxKeys"`
		KeyCount              int            `xml:"KeyCount"`
		IsTruncated           bool           `xml:"IsTruncated"`
		ContinuationToken     string         `xml:"ContinuationToken,omitempty"`
		NextContinuationToken string         `xml:"NextContinuationToken,omitempty"`
		StartAfter            string         `xml:"StartAfter,omitempty"`
		Contents              []content      `xml:"Contents"`
		CommonPrefixes        []commonPrefix `xml:"CommonPrefixes"`
	}

	out := listBucketResult{
		Xmlns:                 "http://s3.amazonaws.com/doc/2006-03-01/",
		Name:                  bucket,
		Prefix:                q.Get("prefix"),
		Delimiter:             q.Get("delimiter"),
		MaxKeys:               maxKeys,
		KeyCount:              res.KeyCount,
		IsTruncated:           res.IsTruncated,
		ContinuationToken:     q.Get("continuation-token"),
		NextContinuationToken: res.NextContinuationToken,
		StartAfter:            q.Get("start-after"),
	}
	for _, o := range res.Objects {
		out.Contents = append(out.Contents, content{
			Key:          o.Key,
			LastModified: time.UnixMilli(o.UpdatedAt).UTC().Format(time.RFC3339),
			ETag:         strconv.Quote(o.ETag),
			Size:         o.Size,
			StorageClass: "STANDARD",
		})
	}
	for _, p := range res.CommonPrefixes {
		out.CommonPrefixes = append(out.CommonPrefixes, commonPrefix{Prefix: p})
	}
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(out)
}

func (h *Handler) listBuckets(w http.ResponseWriter, r *http.Request) {
	names, err := h.objects.ListBuckets(r.Context())
	if err != nil {
		writeS3Error(w, r, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	auth := authFrom(r.Context())
	if auth != nil {
		allowed, unrestricted := h.creds.AllowedBuckets(auth.AccessKey)
		if !unrestricted {
			allow := map[string]struct{}{}
			for _, b := range allowed {
				allow[b] = struct{}{}
			}
			filtered := names[:0]
			for _, n := range names {
				if _, ok := allow[n]; ok {
					filtered = append(filtered, n)
				}
			}
			names = filtered
		}
	}
	type bucketXML struct {
		Name         string `xml:"Name"`
		CreationDate string `xml:"CreationDate"`
	}
	type listAll struct {
		XMLName xml.Name    `xml:"ListAllMyBucketsResult"`
		Xmlns   string      `xml:"xmlns,attr"`
		Buckets []bucketXML `xml:"Buckets>Bucket"`
	}
	out := listAll{Xmlns: "http://s3.amazonaws.com/doc/2006-03-01/"}
	now := time.Now().UTC().Format(time.RFC3339)
	for _, n := range names {
		out.Buckets = append(out.Buckets, bucketXML{Name: n, CreationDate: now})
	}
	w.Header().Set("Content-Type", "application/xml")
	_ = xml.NewEncoder(w).Encode(out)
}

func (h *Handler) createBucket(w http.ResponseWriter, r *http.Request) {
	bucket := chi.URLParam(r, "bucket")
	// Distinguish PutObject to "" — CreateBucket only when path is exactly /bucket
	err := h.objects.CreateBucket(r.Context(), bucket)
	if errors.Is(err, meta.ErrBucketExists) {
		writeS3Error(w, r, http.StatusConflict, "BucketAlreadyOwnedByYou", "bucket exists")
		return
	}
	if err != nil {
		h.mapObjectErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) headBucket(w http.ResponseWriter, r *http.Request) {
	if err := h.objects.HeadBucket(r.Context(), chi.URLParam(r, "bucket")); err != nil {
		if object.IsNotFound(err) {
			writeS3Error(w, r, http.StatusNotFound, "NoSuchBucket", "bucket not found")
			return
		}
		h.mapObjectErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (h *Handler) deleteBucket(w http.ResponseWriter, r *http.Request) {
	err := h.objects.DeleteBucket(r.Context(), chi.URLParam(r, "bucket"))
	if errors.Is(err, meta.ErrBucketNotEmpty) {
		writeS3Error(w, r, http.StatusConflict, "BucketNotEmpty", "bucket not empty")
		return
	}
	if err != nil {
		h.mapObjectErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) mapObjectErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, meta.ErrNotFound):
		writeS3Error(w, r, http.StatusNotFound, "NoSuchKey", "not found")
	case errors.Is(err, pathutil.ErrInvalidKey):
		writeS3Error(w, r, http.StatusBadRequest, "InvalidArgument", err.Error())
	case errors.Is(err, meta.ErrBucketExists):
		writeS3Error(w, r, http.StatusConflict, "BucketAlreadyOwnedByYou", "bucket exists")
	case errors.Is(err, ErrPayloadHashMismatch):
		writeS3Error(w, r, http.StatusBadRequest, "XAmzContentSHA256Mismatch", err.Error())
	default:
		// MaxBytesError
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeS3Error(w, r, http.StatusBadRequest, "EntityTooLarge", "payload too large")
			return
		}
		h.log.Error("s3 op", "err", err)
		writeS3Error(w, r, http.StatusInternalServerError, "InternalError", "internal error")
	}
}
