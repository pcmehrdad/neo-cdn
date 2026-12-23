// Package syncsrv handles the inter-node sync listener (PSK auth).
package syncsrv

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/storage"
	"github.com/pcmehrdad/neo-cdn/internal/version"
)

// Handler owns the sync-port HTTP routes.
type Handler struct {
	cfg     *config.Config
	log     *slog.Logger
	engine  *Engine
	meta    *meta.Store
	blobs   *storage.FSStore
	started time.Time
}

// New builds a sync handler backed by an Engine.
func New(cfg *config.Config, log *slog.Logger, engine *Engine, store *meta.Store, blobs *storage.FSStore) *Handler {
	return &Handler{
		cfg: cfg, log: log, engine: engine, meta: store, blobs: blobs,
		started: time.Now().UTC(),
	}
}

// Routes returns the chi router for the sync port.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)

	r.Get("/health", h.health)

	r.Group(func(r chi.Router) {
		r.Use(h.requirePSK)
		r.Get("/sync/changes", h.changes)
		r.Get("/sync/blob", h.blob)
		r.Post("/sync/apply", h.apply)
	})

	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	})
	return r
}

func (h *Handler) requirePSK(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		psk := strings.TrimSpace(h.cfg.Cluster.SyncPSK)
		if psk == "" {
			http.Error(w, "sync psk not configured", http.StatusServiceUnavailable)
			return
		}
		got := strings.TrimSpace(r.Header.Get(pskHeader))
		if subtle.ConstantTimeCompare([]byte(got), []byte(psk)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":   "ok",
		"service":  "neocdn-sync",
		"version":  version.Version,
		"node_id":  h.cfg.Node.ID,
		"peers":    len(h.cfg.Cluster.Peers),
		"uptime_s": int(time.Since(h.started).Seconds()),
	})
}

func (h *Handler) changes(w http.ResponseWriter, r *http.Request) {
	since, limit := parseSinceLimit(r)
	events, head, err := h.meta.EventsSince(r.Context(), since, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	hasMore := false
	if len(events) > 0 {
		last := events[len(events)-1].Seq
		hasMore = last < head
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(changesResponse{
		Events: events, Head: head, HasMore: hasMore,
	})
}

func (h *Handler) blob(w http.ResponseWriter, r *http.Request) {
	bucket := r.URL.Query().Get("bucket")
	key := r.URL.Query().Get("key")
	if bucket == "" || key == "" {
		http.Error(w, "bucket and key required", http.StatusBadRequest)
		return
	}
	// Only serve blobs for live (non-tombstoned) objects.
	obj, err := h.meta.GetAlive(r.Context(), bucket, key)
	if err != nil {
		if errors.Is(err, meta.ErrNotFound) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	f, size, err := h.blobs.Open(r.Context(), bucket, key)
	if err != nil {
		http.Error(w, "blob missing", http.StatusNotFound)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", obj.ContentType)
	w.Header().Set("ETag", `"`+obj.ETag+`"`)
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	_, _ = io.Copy(w, f)
}

// sameSyncTarget compares two sync base URLs ignoring trailing slashes.
func sameSyncTarget(configured, claimed string) bool {
	if configured == "" || claimed == "" {
		return false
	}
	return strings.TrimRight(configured, "/") == strings.TrimRight(claimed, "/")
}

func (h *Handler) apply(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	var req applyRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.Event.EventID == "" {
		http.Error(w, "event required", http.StatusBadRequest)
		return
	}
	// source_url decides where we fetch blobs from, with the PSK attached, so it
	// is only ever honoured when it names a peer we already trust. An arbitrary
	// URL here would turn this endpoint into an SSRF probe that also hands the
	// shared secret to whatever host it reaches.
	src := ""
	for _, p := range h.cfg.Cluster.Peers {
		if sameSyncTarget(p.SyncURL, req.SourceURL) {
			src = p.SyncURL
			break
		}
	}
	if src == "" {
		if req.SourceURL != "" {
			h.log.Warn("sync apply: ignoring source_url that matches no configured peer",
				"source_url", req.SourceURL, "origin_node", req.Event.OriginNode)
		}
		// Fall back to the origin node's configured peer URL.
		for _, p := range h.cfg.Cluster.Peers {
			if p.ID == req.Event.OriginNode {
				src = p.SyncURL
				break
			}
		}
	}
	if err := h.engine.ApplyEvent(r.Context(), req.Event, src); err != nil {
		h.log.Warn("sync apply failed", "event_id", req.Event.EventID, "err", err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
}
