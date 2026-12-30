// Package health serves liveness and readiness. Readiness names the failing dependency but never the
// underlying error, because the endpoint is public and driver errors carry hostnames and user names.
package health

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Check reports whether one dependency is usable.
type Check func(context.Context) error

// Handler serves /healthz and /readyz.
func Handler(checks map[string]Check, timeout time.Duration, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		write(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		status, results := http.StatusOK, run(ctx, checks, log)
		overall := "ok"
		for _, state := range results {
			if state != "ok" {
				status, overall = http.StatusServiceUnavailable, "unavailable"
			}
		}
		write(w, status, map[string]any{"status": overall, "checks": results})
	})
	return mux
}

func run(ctx context.Context, checks map[string]Check, log *slog.Logger) map[string]string {
	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		results = make(map[string]string, len(checks))
	)
	for name, check := range checks {
		wg.Go(func() {
			state := "ok"
			if err := check(ctx); err != nil {
				state = "unavailable"
				log.WarnContext(ctx, "readiness check failed", "check", name, "error", err)
			}
			mu.Lock()
			results[name] = state
			mu.Unlock()
		})
	}
	wg.Wait()
	return results
}

func write(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
