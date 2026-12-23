// Package server wires HTTP listeners and graceful shutdown.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/pcmehrdad/neo-cdn/internal/config"
)

// NamedServer pairs a name with an http.Server for logging/shutdown.
type NamedServer struct {
	Name string
	Srv  *http.Server
}

// Run starts all servers and blocks until ctx is cancelled, then shuts down gracefully.
func Run(ctx context.Context, log *slog.Logger, cfg *config.Config, servers []NamedServer) error {
	errCh := make(chan error, len(servers))
	var wg sync.WaitGroup

	for _, ns := range servers {
		ns := ns
		wg.Add(1)
		go func() {
			defer wg.Done()
			log.Info("listening", "server", ns.Name, "addr", ns.Srv.Addr)
			if err := ns.Srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("%s: %w", ns.Name, err)
			}
		}()
	}

	select {
	case <-ctx.Done():
		log.Info("shutdown signal received")
	case err := <-errCh:
		log.Error("server failed", "err", err)
		// fall through to shutdown others
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
	defer cancel()

	var shutdownErr error
	for _, ns := range servers {
		if err := ns.Srv.Shutdown(shutdownCtx); err != nil {
			log.Error("shutdown failed", "server", ns.Name, "err", err)
			shutdownErr = err
		} else {
			log.Info("stopped", "server", ns.Name)
		}
	}
	wg.Wait()

	// drain non-blocking
	select {
	case err := <-errCh:
		if shutdownErr == nil {
			shutdownErr = err
		}
	default:
	}
	return shutdownErr
}

// Addr returns host:port for a port string (binds all interfaces).
func Addr(port string) string {
	return ":" + port
}

// IdleTimeout is a sensible default for CDN streaming later.
func IdleTimeout() time.Duration { return 120 * time.Second }

// NewHTTPServer builds a listener with the configured timeouts applied.
// ReadHeaderTimeout is always set — without it, trickled headers hold
// connections open forever. Read/WriteTimeout stay off unless configured,
// because they would also cap legitimate large uploads and downloads.
func NewHTTPServer(cfg *config.Config, port string, h http.Handler) *http.Server {
	readHeader := cfg.Server.ReadHeaderTimeout
	if readHeader <= 0 {
		readHeader = 10 * time.Second
	}
	maxHeader := cfg.Server.MaxHeaderBytes
	if maxHeader <= 0 {
		maxHeader = 1 << 20
	}
	return &http.Server{
		Addr:              Addr(port),
		Handler:           h,
		IdleTimeout:       IdleTimeout(),
		ReadHeaderTimeout: readHeader,
		ReadTimeout:       cfg.Server.ReadTimeout,
		WriteTimeout:      cfg.Server.WriteTimeout,
		MaxHeaderBytes:    maxHeader,
	}
}
