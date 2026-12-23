package syncsrv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/cache"
	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/keylock"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/storage"
)

const (
	pskHeader     = "X-NeoCDN-PSK"
	defaultPull   = 30 * time.Second
	httpTimeout   = 60 * time.Second
	changesLimit  = 200
	maxApplyFails = 5 // skip poison event after this many consecutive apply failures
	pushWorkers   = 4
	pushQueueSize = 1024
)

// Engine coordinates push notifications and periodic pull reconcile.
type Engine struct {
	cfg     *config.Config
	meta    *meta.Store
	blobs   *storage.FSStore
	cache   *cache.Store
	log     *slog.Logger
	client  *http.Client
	mu      sync.Mutex
	started bool
	// applyFails tracks consecutive ApplyEvent failures per event_id (poison skip).
	applyFails map[string]int
	// locks serializes writes per object; shared with the local object service.
	locks *keylock.Locker
	// pushQueue feeds a bounded worker pool that announces events to peers.
	pushQueue chan meta.SyncEvent
	pushOnce  sync.Once
}

// NewEngine builds a sync engine. locks must be the same Locker the local
// object service uses, so local writes and inbound events cannot interleave.
func NewEngine(cfg *config.Config, store *meta.Store, blobs *storage.FSStore, c *cache.Store, log *slog.Logger, locks *keylock.Locker) *Engine {
	if log == nil {
		log = slog.Default()
	}
	if locks == nil {
		locks = keylock.New()
	}
	return &Engine{
		cfg: cfg, meta: store, blobs: blobs, cache: c, log: log,
		client: &http.Client{
			Timeout: httpTimeout,
			// Never follow redirects: Go forwards custom headers such as the
			// PSK to the new host, so one redirecting peer could harvest it.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		applyFails: make(map[string]int),
		locks:      locks,
		pushQueue:  make(chan meta.SyncEvent, pushQueueSize),
	}
}

func (e *Engine) syncActive() bool {
	return e.cfg.Cluster.IsEnabled() && e.cfg.Cluster.SyncPSK != "" && len(e.cfg.Cluster.Peers) > 0
}

// Announce is called after a local Put/Delete commits. Best-effort push to peers.
//
// Events are handed to a fixed worker pool rather than a goroutine each: a bulk
// operation such as an fs-resync over a large bucket emits one event per object,
// and spawning an unbounded number of concurrent HTTP pushes would exhaust
// sockets and memory. Overflow is dropped — the periodic pull loop reconciles
// anything a push misses, which is what it is there for.
func (e *Engine) Announce(ev meta.SyncEvent) {
	if !e.syncActive() {
		return
	}
	e.startPushWorkers()
	select {
	case e.pushQueue <- ev:
	default:
		e.log.Debug("sync push queue full; leaving event to the pull loop", "event_id", ev.EventID)
	}
}

// startPushWorkers spins up the push pool once.
func (e *Engine) startPushWorkers() {
	e.pushOnce.Do(func() {
		for i := 0; i < pushWorkers; i++ {
			go func() {
				for ev := range e.pushQueue {
					e.pushEvent(context.Background(), ev)
				}
			}()
		}
	})
}

func (e *Engine) pushEvent(ctx context.Context, ev meta.SyncEvent) {
	body, err := json.Marshal(applyRequest{
		Event:     ev,
		SourceURL: strings.TrimRight(e.cfg.Cluster.AdvertiseURL, "/"),
	})
	if err != nil {
		e.log.Warn("sync push marshal", "err", err)
		return
	}
	psk := strings.TrimSpace(e.cfg.Cluster.SyncPSK)
	for _, peer := range e.cfg.Cluster.Peers {
		if peer.ID == e.cfg.Node.ID {
			continue
		}
		u := strings.TrimRight(peer.SyncURL, "/") + "/sync/apply"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(pskHeader, psk)
		res, err := e.client.Do(req)
		if err != nil {
			e.log.Debug("sync push failed", "peer", peer.ID, "err", err)
			continue
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if res.StatusCode >= 300 {
			e.log.Debug("sync push status", "peer", peer.ID, "status", res.StatusCode)
		}
	}
}

// StartPullLoop runs periodic reconcile until ctx is done.
func (e *Engine) StartPullLoop(ctx context.Context) {
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return
	}
	e.started = true
	e.mu.Unlock()

	if !e.syncActive() {
		e.log.Info("sync pull disabled (standalone or no peers/psk)")
		return
	}
	interval := e.cfg.Cluster.PullInterval
	if interval <= 0 {
		interval = defaultPull
	}
	e.log.Info("sync pull loop started", "interval", interval.String(), "peers", len(e.cfg.Cluster.Peers))

	// Initial pull soon after start.
	e.pullAll(ctx)

	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.pullAll(ctx)
		}
	}
}

func (e *Engine) pullAll(ctx context.Context) {
	for _, peer := range e.cfg.Cluster.Peers {
		if peer.ID == e.cfg.Node.ID {
			continue
		}
		if err := e.pullPeer(ctx, peer); err != nil {
			e.log.Debug("sync pull peer", "peer", peer.ID, "err", err)
		}
	}
}

func (e *Engine) pullPeer(ctx context.Context, peer config.PeerConfig) error {
	since, err := e.meta.GetCursor(ctx, peer.ID)
	if err != nil {
		return err
	}
	base := strings.TrimRight(peer.SyncURL, "/")
	psk := strings.TrimSpace(e.cfg.Cluster.SyncPSK)
	for {
		u := fmt.Sprintf("%s/sync/changes?since=%d&limit=%d", base, since, changesLimit)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set(pskHeader, psk)
		res, err := e.client.Do(req)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
		_ = res.Body.Close()
		if err != nil {
			return err
		}
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("changes status %d: %s", res.StatusCode, truncate(string(body), 200))
		}
		var page changesResponse
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, ev := range page.Events {
			if err := e.ApplyEvent(ctx, ev, base); err != nil {
				e.log.Warn("apply event", "event_id", ev.EventID, "err", err)
				if e.shouldSkipPoison(ev.EventID) {
					e.log.Error("skipping poison sync event after repeated failures",
						"event_id", ev.EventID, "seq", ev.Seq, "err", err)
					_ = e.meta.MarkApplied(ctx, ev.EventID, ev.OriginNode)
					e.clearApplyFails(ev.EventID)
				} else {
					// Stop page; cursor stays before this event so next pull retries.
					return err
				}
			} else {
				e.clearApplyFails(ev.EventID)
			}
			if ev.Seq > since {
				since = ev.Seq
			}
			if err := e.meta.SetCursor(ctx, peer.ID, since); err != nil {
				return err
			}
		}
		if !page.HasMore || len(page.Events) == 0 {
			return nil
		}
	}
}

func (e *Engine) shouldSkipPoison(eventID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.applyFails[eventID]++
	return e.applyFails[eventID] >= maxApplyFails
}

func (e *Engine) clearApplyFails(eventID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.applyFails, eventID)
}

type applyRequest struct {
	Event     meta.SyncEvent `json:"event"`
	SourceURL string         `json:"source_url"`
}

type changesResponse struct {
	Events  []meta.SyncEvent `json:"events"`
	Head    int64            `json:"head"`
	HasMore bool             `json:"has_more"`
}

// ApplyEvent applies one remote sync event using LWW. sourceURL is the peer base for blob fetch.
func (e *Engine) ApplyEvent(ctx context.Context, ev meta.SyncEvent, sourceURL string) error {
	known, err := e.meta.EventKnown(ctx, ev.EventID)
	if err != nil {
		return err
	}
	if known {
		return nil
	}

	incoming, err := meta.ParseEventPayload(ev)
	if err != nil {
		return err
	}

	// Hold the object for the whole read-decide-write sequence. Two events for
	// the same key (a push landing mid-pull, or two peers pushing at once) would
	// otherwise both pass the LWW check and race to write, and the blob fetch
	// could be overwritten by a loser after the winner stored its metadata.
	unlock := e.locks.Lock(keylock.ObjectKey(incoming.Bucket, incoming.Key))
	defer unlock()

	ok, err := e.meta.ShouldApply(ctx, incoming)
	if err != nil {
		return err
	}
	if !ok {
		return e.meta.MarkApplied(ctx, ev.EventID, ev.OriginNode)
	}

	if err := e.meta.EnsureBucket(ctx, incoming.Bucket); err != nil {
		return err
	}

	if incoming.Deleted || ev.OpType == "DELETE" {
		applied, err := e.meta.TombstoneRemote(ctx, incoming)
		if err != nil {
			return err
		}
		// Drop the blob only once the tombstone is durable, so a rejected
		// delete cannot strand a live object without its bytes.
		if applied {
			_ = e.blobs.Delete(ctx, incoming.Bucket, incoming.Key)
		}
	} else {
		if err := e.fetchAndStoreBlob(ctx, sourceURL, incoming); err != nil {
			return err
		}
		if _, err := e.meta.UpsertObjectRemote(ctx, incoming); err != nil {
			return err
		}
	}
	_ = e.cache.Invalidate(incoming.Bucket, incoming.Key)
	return e.meta.MarkApplied(ctx, ev.EventID, ev.OriginNode)
}

func (e *Engine) fetchAndStoreBlob(ctx context.Context, sourceURL string, obj meta.ObjectMeta) error {
	base := strings.TrimRight(sourceURL, "/")
	if base == "" {
		return fmt.Errorf("missing source_url for blob fetch")
	}
	q := url.Values{}
	q.Set("bucket", obj.Bucket)
	q.Set("key", obj.Key)
	u := base + "/sync/blob?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set(pskHeader, strings.TrimSpace(e.cfg.Cluster.SyncPSK))
	res, err := e.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("blob fetch status %d: %s", res.StatusCode, string(b))
	}
	pr, err := e.blobs.Put(ctx, obj.Bucket, obj.Key, res.Body)
	if err != nil {
		return err
	}
	wantETag := strings.Trim(strings.ToLower(obj.ETag), `"`)
	gotETag := strings.ToLower(pr.ETag)
	if wantETag != "" && gotETag != wantETag {
		_ = e.blobs.Delete(ctx, obj.Bucket, obj.Key)
		return fmt.Errorf("blob etag mismatch: got %s want %s", pr.ETag, obj.ETag)
	}
	if obj.Size > 0 && pr.Size != obj.Size {
		_ = e.blobs.Delete(ctx, obj.Bucket, obj.Key)
		return fmt.Errorf("blob size mismatch: got %d want %d", pr.Size, obj.Size)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// parseSinceLimit reads query params for /sync/changes.
func parseSinceLimit(r *http.Request) (since int64, limit int) {
	since, _ = strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = changesLimit
	}
	return since, limit
}
