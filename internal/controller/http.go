package controller

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/simonferquel/sbx-gha/internal/metrics"
	"github.com/simonferquel/sbx-gha/internal/scaler"
)

const (
	httpReadHeaderTimeout = 5 * time.Second
	httpReadTimeout       = 10 * time.Second
	httpIdleTimeout       = 60 * time.Second
	httpShutdownTimeout   = 5 * time.Second
)

// Listening reports whether the pool has an open message session with its listener running.
func (s *supervisor) Listening() bool { return s.listening.Load() }

// Stats returns the pool's snapshot, which is empty until the pool is created.
func (s *supervisor) Stats() scaler.PoolStats {
	if pool := s.livePool.Load(); pool != nil {
		return pool.Stats()
	}
	return scaler.PoolStats{}
}

// listenerLogger gives the scaleset listener the logger only at debug level: it logs at info on every long poll.
func (s *supervisor) listenerLogger(ctx context.Context) *slog.Logger {
	if s.deps.Logger.Enabled(ctx, slog.LevelDebug) {
		return s.logger
	}
	return nil
}

// serveHTTP serves the health and metrics endpoints on listener and returns the function that shuts the server down.
func serveHTTP(listener net.Listener, supervisors []*supervisor, registry *metrics.Registry, logger *slog.Logger) (shutdown func()) {
	if listener == nil {
		return func() {}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeText(w, http.StatusOK, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		var notListening []string
		for _, s := range supervisors {
			if !s.Listening() {
				notListening = append(notListening, s.pool.Name)
			}
		}
		if len(notListening) == 0 {
			writeText(w, http.StatusOK, "ok\n")
			return
		}
		writeText(w, http.StatusServiceUnavailable, strings.Join(notListening, "\n")+"\n")
	})
	mux.Handle("GET /metrics", registry.Handler())

	server := &http.Server{Handler: mux, ReadHeaderTimeout: httpReadHeaderTimeout, ReadTimeout: httpReadTimeout, IdleTimeout: httpIdleTimeout}
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			logger.Error("HTTP server stopped", "error", err)
		}
	}()
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			logger.Warn("HTTP server did not shut down in time", "error", err)
		}
		<-served
	}
}

func writeText(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
