package observability

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

const (
	shutdownGrace = 10 * time.Second
	checkTimeout  = 2 * time.Second
)

// Checks maps a dependency name to a probe that returns nil when it is healthy.
type Checks map[string]func(context.Context) error

// OpsServer serves health and metrics on a port separate from any public API.
type OpsServer struct {
	Addr     string
	Checks   Checks
	Registry *prometheus.Registry
}

// Handler returns the ops routes.
func (s *OpsServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/v1/health/", HealthHandlers(s.Checks))
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.Registry, promhttp.HandlerOpts{}))
	return mux
}

// Run serves until ctx is cancelled, then drains in-flight requests.
func (s *OpsServer) Run(ctx context.Context) error {
	return ServeHTTP(ctx, &http.Server{Addr: s.Addr, Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second})
}

// ServeHTTP runs srv until ctx is cancelled, then shuts it down gracefully.
func ServeHTTP(ctx context.Context, srv *http.Server) error {
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// HealthHandlers serves GET /v1/health/live and GET /v1/health/ready.
func HealthHandlers(checks Checks) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health/live", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
	})
	mux.HandleFunc("GET /v1/health/ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), checkTimeout)
		defer cancel()
		if failed := failingChecks(ctx, checks); failed {
			writeUnavailable(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
	})
	return mux
}

// failingChecks runs every check and logs each failure; it reports whether any failed.
func failingChecks(ctx context.Context, checks Checks) bool {
	failed := false
	for name, check := range checks {
		if err := check(ctx); err != nil {
			slog.Error("readiness check failed", "check", name, "error", err)
			failed = true
		}
	}
	return failed
}

func writeUnavailable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":   "about:blank",
		"title":  "Service unavailable",
		"status": http.StatusServiceUnavailable,
		"code":   "unavailable",
	})
}
