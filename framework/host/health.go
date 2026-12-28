package host

import (
	"context"
	"io"
	"net/http"
	"time"
)

// ReadinessTimeout bounds one readiness check, so a hanging database fails the
// probe instead of holding the request.
const ReadinessTimeout = 2 * time.Second

// ReadinessCheck reports whether a host can reach its metadata database. Hosts
// select a cheap provider check, never a record listing: orchestrators call it
// every few seconds.
type ReadinessCheck func(context.Context) error

// ReadinessHandler answers 200 {"status":"ok"} when check succeeds within
// ReadinessTimeout and 503 {"status":"unavailable"} otherwise. Error details
// stay out of the response.
func ReadinessHandler(check ReadinessCheck) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), ReadinessTimeout)
		defer cancel()
		if err := check(ctx); err != nil {
			WriteHealth(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		WriteHealth(w, http.StatusOK, "ok")
	})
}

// WriteHealth writes an uncached {"status":value} JSON probe response.
func WriteHealth(w http.ResponseWriter, status int, value string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, "{\"status\":\""+value+"\"}\n")
}
