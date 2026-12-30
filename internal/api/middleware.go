package api

import (
	"log/slog"
	"net/http"
	"time"
	"uuid"
)

// RequestID is the response header that names a request in the log.
const RequestID = "X-Request-Id"

// Protect wraps every route that a browser can reach: it numbers and logs requests, refuses changes that another
// site's page asks for, and keeps answers out of caches and frames. The log names the route, never the path or
// the query, because those name private repositories and carry sign-in codes.
func Protect(next http.Handler, contentSecurityPolicy string, log *slog.Logger) http.Handler {
	next = http.NewCrossOriginProtection().Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, id := time.Now(), uuid.New().String()
		h := w.Header()
		h.Set(RequestID, id)
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Content-Type-Options", "nosniff")
		seen := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(seen, r)
		log.InfoContext(r.Context(), "request", "id", id, "method", r.Method, "route", r.Pattern,
			"status", seen.status, "ms", time.Since(start).Milliseconds())
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(status int) {
	s.status = status
	s.ResponseWriter.WriteHeader(status)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }
