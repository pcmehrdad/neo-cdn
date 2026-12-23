// Package serve handles the public CDN listener.
package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/pcmehrdad/neo-cdn/internal/cache"
	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/object"
	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
	"github.com/pcmehrdad/neo-cdn/internal/ratelimit"
	"github.com/pcmehrdad/neo-cdn/internal/route"
	"github.com/pcmehrdad/neo-cdn/internal/transform"
	"github.com/pcmehrdad/neo-cdn/internal/version"
)

// Handler owns the serve-port HTTP routes.
type Handler struct {
	cfg     *config.Config
	log     *slog.Logger
	objects *object.Service
	routes  *route.Matcher
	cache   *cache.Store
	limits  *ratelimit.Limiter
	started time.Time
	// xformSlots caps concurrent decodes. Each in-flight transform holds a full
	// source bitmap plus its scaled copies, so peak memory is set by how many
	// run at once, not by how fast they are requested.
	xformSlots chan struct{}
}

// New builds a public CDN handler.
func New(cfg *config.Config, log *slog.Logger, objects *object.Service, deriv *cache.Store) *Handler {
	slots := runtime.GOMAXPROCS(0)
	if slots < 2 {
		slots = 2
	}
	return &Handler{
		cfg:        cfg,
		log:        log,
		objects:    objects,
		routes:     route.New(cfg.Routes),
		cache:      deriv,
		limits:     ratelimit.New(cfg),
		started:    time.Now().UTC(),
		xformSlots: make(chan struct{}, slots),
	}
}

// acquireTransform reserves a decode slot, waiting until one frees or the
// client disconnects.
func (h *Handler) acquireTransform(ctx context.Context) (release func(), err error) {
	select {
	case h.xformSlots <- struct{}{}:
		return func() { <-h.xformSlots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Routes returns the chi router for the serve port.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	// No middleware.RealIP: it rewrites RemoteAddr from client-supplied headers
	// regardless of trust, which would let anyone spoof their way past the
	// per-IP limits below. Limiter.ClientIP honours XFF only from trusted_proxies.
	r.Use(middleware.Recoverer)
	r.Use(h.rateLimitMiddleware)

	r.Get("/health", h.health)
	r.Get("/.neocdn/health", h.health)

	r.Get("/*", h.serveObject)
	r.Head("/*", h.serveObject)

	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	})
	return r
}

func (h *Handler) rateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || r.URL.Path == "/.neocdn/health" {
			next.ServeHTTP(w, r)
			return
		}
		ip := h.limits.ClientIP(r)
		if !h.limits.AllowGeneral(ip) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":   "ok",
		"service":  "neocdn-serve",
		"version":  version.Version,
		"node_id":  h.cfg.Node.ID,
		"uptime_s": int(time.Since(h.started).Seconds()),
	})
}

func (h *Handler) serveObject(w http.ResponseWriter, r *http.Request) {
	match, ok, err := h.routes.Resolve(r.Host, r.URL.Path)
	if err != nil {
		if errors.Is(err, pathutil.ErrInvalidKey) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		h.log.Error("route resolve", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if !ok {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	params, err := transform.ParseQuery(r.URL.Query(), h.cfg.Transforms)
	if err != nil {
		http.Error(w, "bad transform params", http.StatusBadRequest)
		return
	}

	m, f, err := h.objects.OpenPublic(r.Context(), match.Bucket, match.Key)
	if err != nil {
		if object.IsNotFound(err) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if errors.Is(err, pathutil.ErrInvalidKey) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		h.log.Error("open public object", "err", err, "bucket", match.Bucket, "key", match.Key)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	w.Header().Set("X-NeoCDN-Bucket", match.Bucket)
	w.Header().Set("X-NeoCDN-Key", match.Key)

	wantTransform := params.Raw && h.cfg.Transforms.Enabled &&
		transform.IsTransformableContentType(m.ContentType, h.cfg.Transforms.AllowedSourceTypes)

	if !wantTransform {
		h.serveOriginal(w, r, m, f, match.Key)
		return
	}

	paramKey := params.CacheKeyString()
	if cf, ct, err := h.cache.Get(match.Bucket, match.Key, m.ETag, paramKey); err == nil {
		defer cf.Close()
		w.Header().Set("X-NeoCDN-Cache", "HIT")
		h.serveDerivativeFile(w, r, cf, ct, m.ETag, params)
		return
	}

	ip := h.limits.ClientIP(r)
	if !h.limits.AllowTransformMiss(ip) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "too many transform requests", http.StatusTooManyRequests)
		return
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	release, err := h.acquireTransform(r.Context())
	if err != nil {
		return // client went away while queued
	}
	res, err := transform.Apply(f, m.ContentType, params, h.cfg.Transforms)
	release()
	if err != nil {
		if errors.Is(err, transform.ErrInvalidParams) {
			http.Error(w, "bad transform params", http.StatusBadRequest)
			return
		}
		h.log.Error("transform failed", "err", err, "key", match.Key)
		http.Error(w, "transform failed", http.StatusInternalServerError)
		return
	}
	_ = h.cache.Put(match.Bucket, match.Key, m.ETag, paramKey, res.Body, res.ContentType)
	w.Header().Set("X-NeoCDN-Cache", "MISS")
	h.serveDerivativeBytes(w, r, res.Body, res.ContentType, m.ETag, params)
}

func (h *Handler) serveOriginal(w http.ResponseWriter, r *http.Request, m meta.ObjectMeta, f *os.File, name string) {
	modTime := time.UnixMilli(m.UpdatedAt).UTC()
	w.Header().Set("Content-Type", m.ContentType)
	w.Header().Set("ETag", strconv.Quote(m.ETag))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", h.cacheControl(false))
	http.ServeContent(w, r, name, modTime, f)
}

func (h *Handler) serveDerivativeFile(w http.ResponseWriter, r *http.Request, f *os.File, contentType, sourceETag string, p transform.Params) {
	st, err := f.Stat()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", strconv.Quote(sourceETag+"-"+p.CacheKeyString()))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", h.cacheControl(true))
	http.ServeContent(w, r, "derivative", st.ModTime(), f)
}

func (h *Handler) serveDerivativeBytes(w http.ResponseWriter, r *http.Request, body []byte, contentType, sourceETag string, p transform.Params) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", strconv.Quote(sourceETag+"-"+p.CacheKeyString()))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", h.cacheControl(true))
	http.ServeContent(w, r, "derivative", time.Now().UTC(), bytes.NewReader(body))
}

func (h *Handler) cacheControl(derivative bool) string {
	maxAge := h.cfg.Caching.OriginalsMaxAgeSeconds
	if derivative {
		maxAge = h.cfg.Caching.DerivativesMaxAgeSeconds
	}
	if maxAge <= 0 {
		maxAge = 31536000
	}
	return "public, max-age=" + strconv.Itoa(maxAge)
}
