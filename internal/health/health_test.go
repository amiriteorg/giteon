package health

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func get(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestReadiness(t *testing.T) {
	ok := func(context.Context) error { return nil }
	broken := func(context.Context) error { return errors.New("password authentication failed for user giteon") }
	hang := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

	for name, tc := range map[string]struct {
		checks map[string]Check
		status int
	}{
		"all good":   {map[string]Check{"database": ok, "forge": ok}, http.StatusOK},
		"one broken": {map[string]Check{"database": broken, "forge": ok}, http.StatusServiceUnavailable},
		"one hangs":  {map[string]Check{"database": ok, "forge": hang}, http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			h := Handler(tc.checks, 50*time.Millisecond, slog.New(slog.DiscardHandler))
			rec := get(t, h, http.MethodGet, "/readyz")
			if rec.Code != tc.status {
				t.Errorf("status = %d, want %d", rec.Code, tc.status)
			}
			if strings.Contains(rec.Body.String(), "password") {
				t.Errorf("the response leaks the underlying error: %s", rec.Body)
			}
			if live := get(t, h, http.MethodGet, "/healthz"); live.Code != http.StatusOK {
				t.Errorf("liveness = %d; it must not depend on other services", live.Code)
			}
		})
	}
}

func TestMethodNotAllowed(t *testing.T) {
	h := Handler(nil, time.Second, slog.New(slog.DiscardHandler))
	if rec := get(t, h, http.MethodPost, "/healthz"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /healthz = %d, want 405", rec.Code)
	}
}
