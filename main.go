package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/cache"
	"github.com/pcmehrdad/neo-cdn/internal/config"
	"github.com/pcmehrdad/neo-cdn/internal/meta"
	"github.com/pcmehrdad/neo-cdn/internal/object"
	"github.com/pcmehrdad/neo-cdn/internal/ops"
	"github.com/pcmehrdad/neo-cdn/internal/s3"
	"github.com/pcmehrdad/neo-cdn/internal/serve"
	"github.com/pcmehrdad/neo-cdn/internal/server"
	"github.com/pcmehrdad/neo-cdn/internal/storage"
	"github.com/pcmehrdad/neo-cdn/internal/syncsrv"
	"github.com/pcmehrdad/neo-cdn/internal/version"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v") {
		fmt.Printf("neo-cdn version %s, commit %s, built %s\n", version.Version, version.Commit, version.BuildDate)
		return
	}
	if err := run(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "fatal: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "configs/config.yaml", "path to the YAML config file")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	log := newLogger(cfg.Log.Level, cfg.Log.Format)
	slog.SetDefault(log)

	mode := "standalone"
	if cfg.Cluster.IsEnabled() {
		mode = "cluster"
	}
	log.Info("starting NeoCDN node",
		"version", version.Version,
		"commit", version.Commit,
		"node_id", cfg.Node.ID,
		"node_name", cfg.Node.Name,
		"mode", mode,
	)
	if cfg.Ops.Token == "" {
		log.Warn("ops.token is empty — /ops/* allowed from localhost without a token (set ops.token in production)")
	}

	if err := cfg.EnsureDataDirs(); err != nil {
		return fmt.Errorf("data dirs: %w", err)
	}

	store, err := meta.Open(cfg.Metadata.DBPath, cfg.Node.ID)
	if err != nil {
		return fmt.Errorf("init metadata: %w", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Error("closing metadata store", "err", err)
		}
	}()

	blobs, err := storage.NewFSStore(cfg.Storage.DataDir)
	if err != nil {
		return fmt.Errorf("init storage: %w", err)
	}
	fsyncDirs := cfg.Storage.WantFsyncDirs()
	blobs.SetFsyncDirs(fsyncDirs)
	deriv := cache.New(cfg.Storage.DataDir)
	deriv.SetFsyncDirs(fsyncDirs)
	objects := object.New(cfg, blobs, store, deriv, log)
	if err := objects.EnsureDefaultBucket(context.Background()); err != nil {
		return fmt.Errorf("ensure default bucket: %w", err)
	}

	syncEngine := syncsrv.NewEngine(cfg, store, blobs, deriv, log, objects.Locks())
	objects.SetAnnounce(syncEngine.Announce)

	resync := ops.NewResyncer(cfg.Storage.DataDir, store, deriv, syncEngine.Announce, log, ops.Options{
		OpsToken: cfg.Ops.Token,
	})
	syncStatus := ops.NewSyncStatuser(store, cfg, log)

	log.Info("stores ready", "data_dir", cfg.Storage.DataDir, "db", cfg.Metadata.DBPath)

	apiHandler := s3.New(cfg, log, store, objects, resync, syncStatus)
	serveHandler := serve.New(cfg, log, objects, deriv)

	apiSrv := server.NewHTTPServer(cfg, cfg.Server.APIPort, apiHandler.Routes())
	serveSrv := server.NewHTTPServer(cfg, cfg.Server.ServePort, serveHandler.Routes())

	servers := []server.NamedServer{
		{Name: "api", Srv: apiSrv},
		{Name: "serve", Srv: serveSrv},
	}

	if cfg.Cluster.IsEnabled() {
		syncHandler := syncsrv.New(cfg, log, syncEngine, store, blobs)
		syncSrv := server.NewHTTPServer(cfg, cfg.Server.SyncPort, syncHandler.Routes())
		servers = append(servers, server.NamedServer{Name: "sync", Srv: syncSrv})
	} else {
		log.Info("standalone mode: sync port not started")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go syncEngine.StartPullLoop(ctx)
	go purgeStaleUploads(ctx, objects, log)

	return server.Run(ctx, log, cfg, servers)
}

const (
	// multipartTTL is how long an untouched multipart upload is kept before its
	// staged parts are reclaimed. Clients that abort cleanly free their parts
	// immediately; this only catches uploads abandoned mid-flight, which would
	// otherwise occupy disk forever.
	multipartTTL   = 24 * time.Hour
	multipartSweep = time.Hour
)

// purgeStaleUploads reclaims abandoned multipart uploads until ctx is done.
func purgeStaleUploads(ctx context.Context, objects *object.Service, log *slog.Logger) {
	t := time.NewTicker(multipartSweep)
	defer t.Stop()
	for {
		if n, err := objects.PurgeStaleUploads(ctx, multipartTTL); err != nil {
			log.Warn("purge stale multipart uploads", "err", err)
		} else if n > 0 {
			log.Info("reclaimed abandoned multipart uploads", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func newLogger(level, format string) *slog.Logger {
	var lv slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: lv}
	var h slog.Handler
	if strings.EqualFold(format, "json") {
		h = slog.NewJSONHandler(os.Stdout, opts)
	} else {
		h = slog.NewTextHandler(os.Stdout, opts)
	}
	return slog.New(h)
}
