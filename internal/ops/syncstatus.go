package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
)

const peerProbeTimeout = 5 * time.Second

// SyncStatuser serves GET /ops/sync-status.
type SyncStatuser struct {
	meta    *meta.Store
	nodeID  string
	enabled bool
	psk     string
	peers   []config.PeerConfig
	token   string
	log     *slog.Logger
	client  *http.Client
}

// NewSyncStatuser builds the sync-status ops handler.
func NewSyncStatuser(store *meta.Store, cfg *config.Config, log *slog.Logger) *SyncStatuser {
	if log == nil {
		log = slog.Default()
	}
	return &SyncStatuser{
		meta:    store,
		nodeID:  cfg.Node.ID,
		enabled: cfg.Cluster.IsEnabled(),
		psk:     strings.TrimSpace(cfg.Cluster.SyncPSK),
		peers:   append([]config.PeerConfig(nil), cfg.Cluster.Peers...),
		token:   cfg.Ops.Token,
		log:     log,
		client: &http.Client{
			Timeout: peerProbeTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// PeerSyncStatus is one configured peer's lag snapshot.
type PeerSyncStatus struct {
	ID        string `json:"id"`
	SyncURL   string `json:"sync_url"`
	Cursor    int64  `json:"cursor"`
	PeerHead  int64  `json:"peer_head,omitempty"`
	Lag       int64  `json:"lag"`
	Reachable bool   `json:"reachable"`
	Error     string `json:"error,omitempty"`
}

// SyncStatusReport is the JSON body for GET /ops/sync-status.
type SyncStatusReport struct {
	NodeID    string           `json:"node_id"`
	Mode      string           `json:"mode"` // standalone | cluster
	LocalHead int64            `json:"local_head"`
	InSync    bool             `json:"in_sync"`
	Peers     []PeerSyncStatus `json:"peers"`
}

// Handle is GET /ops/sync-status.
func (s *SyncStatuser) Handle(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if ok, code, msg := Authorize(req, s.token); !ok {
		http.Error(w, msg, code)
		return
	}
	report, err := s.Build(req.Context())
	if err != nil {
		s.log.Error("sync-status", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(report)
}

// Build assembles the sync-status report (probes peers when clustered).
func (s *SyncStatuser) Build(ctx context.Context) (SyncStatusReport, error) {
	_, localHead, err := s.meta.EventsSince(ctx, 0, 1)
	if err != nil {
		return SyncStatusReport{}, err
	}

	rep := SyncStatusReport{
		NodeID:    s.nodeID,
		Mode:      "standalone",
		LocalHead: localHead,
		InSync:    true,
		Peers:     []PeerSyncStatus{},
	}
	if !s.enabled || len(s.peers) == 0 {
		return rep, nil
	}
	rep.Mode = "cluster"
	rep.InSync = true
	for _, p := range s.peers {
		ps := s.probePeer(ctx, p)
		if !ps.Reachable || ps.Lag > 0 {
			rep.InSync = false
		}
		rep.Peers = append(rep.Peers, ps)
	}
	return rep, nil
}

func (s *SyncStatuser) probePeer(ctx context.Context, peer config.PeerConfig) PeerSyncStatus {
	base := strings.TrimRight(strings.TrimSpace(peer.SyncURL), "/")
	out := PeerSyncStatus{
		ID:      peer.ID,
		SyncURL: base,
	}
	cursor, err := s.meta.GetCursor(ctx, peer.ID)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Cursor = cursor
	if base == "" {
		out.Error = "empty sync_url"
		return out
	}
	if s.psk == "" {
		out.Error = "sync_psk not configured"
		return out
	}

	u := fmt.Sprintf("%s/sync/changes?since=%d&limit=1", base, cursor)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	req.Header.Set("X-NeoCDN-PSK", s.psk)

	res, err := s.client.Do(req)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		out.Error = fmt.Sprintf("http %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
		return out
	}
	var page struct {
		Head int64 `json:"head"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		out.Error = "bad json: " + err.Error()
		return out
	}
	out.Reachable = true
	out.PeerHead = page.Head
	if page.Head > cursor {
		out.Lag = page.Head - cursor
	}
	return out
}
