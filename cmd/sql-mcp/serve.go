package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/longkeyy/sqlx-mcp-server/internal/config"
)

const (
	shutdownTimeout   = 10 * time.Second
	readHeaderTimeout = 10 * time.Second
)

// runServe starts the HTTP server: the management UI and API, and the MCP
// routes for every configured and managed database instance.
//
// Databases are opened lazily on the first tool call that targets them, so an
// unreachable database never prevents startup. /healthz reports liveness only.
func runServe(ctx context.Context, cfg *config.AppConfig, logger *log.Logger) int {
	return runManagedServe(ctx, cfg, logger)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// healthzHandler is a liveness probe: it reports that the process is serving
// HTTP, independent of how many database instances are reachable.
func healthzHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write([]byte("{\"status\":\"ok\"}\n"))
	}
}

// streamShutdown cancels every GET request still in flight when shutdown
// begins. That ends the long-lived streams (legacy SSE and the Streamable HTTP
// notification stream), whose handlers return only when their request context
// is done; without it http.Server.Shutdown would wait out the grace period for
// every connected client. A short GET caught by it, such as a metadata read,
// fails instead of finishing. Other methods, including the POSTs that carry
// tool calls, keep their own context and may finish within the grace period.
type streamShutdown struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func newStreamShutdown() *streamShutdown {
	ctx, cancel := context.WithCancel(context.Background())
	return &streamShutdown{ctx: ctx, cancel: cancel}
}

func (s *streamShutdown) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(s.ctx, cancel)
		defer stop()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *streamShutdown) end() {
	s.cancel()
}

// serveHTTP runs the server until ctx is cancelled (SIGINT/SIGTERM) or the
// listener fails, then drains in-flight requests within grace and
// force-closes anything still open.
func serveHTTP(ctx context.Context, srv *http.Server, listener net.Listener, logger *log.Logger, grace time.Duration) int {
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Printf("Server error: %v", err)
			return exitRuntime
		}
		return exitOK
	case <-ctx.Done():
		logger.Printf("Shutdown requested; draining connections (up to %s)", grace)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Requests still running after the grace period are cut off so the
		// process can exit; the shutdown itself was requested, so exit 0.
		logger.Printf("Forcing close of remaining connections: %v", err)
		_ = srv.Close()
	}
	<-serveErr
	logger.Printf("Server stopped")
	return exitOK
}
