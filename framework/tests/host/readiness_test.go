package host_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/defos-ai/commander/framework/host"
)

func TestReadinessReportsCheckOutcomeWithoutErrorDetails(t *testing.T) {
	for _, scenario := range []struct {
		name   string
		check  host.ReadinessCheck
		status int
		body   string
	}{
		{"database reachable", func(context.Context) error { return nil }, http.StatusOK, "{\"status\":\"ok\"}\n"},
		{"database unreachable", func(context.Context) error { return errors.New("server db.internal:27017 refused") }, http.StatusServiceUnavailable, "{\"status\":\"unavailable\"}\n"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			response := httptest.NewRecorder()

			host.ReadinessHandler(scenario.check).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))

			if response.Code != scenario.status || response.Body.String() != scenario.body {
				t.Fatalf("readiness = %d %q, want %d %q", response.Code, response.Body.String(), scenario.status, scenario.body)
			}
			if response.Header().Get("Content-Type") != "application/json" || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("readiness headers: %v", response.Header())
			}
		})
	}
}

func TestReadinessCutsOffHangingCheck(t *testing.T) {
	observed := make(chan error, 1)
	hanging := func(ctx context.Context) error {
		<-ctx.Done()
		observed <- ctx.Err()
		return ctx.Err()
	}
	response := httptest.NewRecorder()
	started := time.Now()

	host.ReadinessHandler(hanging).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	elapsed := time.Since(started)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("hanging check answered %d", response.Code)
	}
	if elapsed < host.ReadinessTimeout || elapsed > host.ReadinessTimeout+time.Second {
		t.Fatalf("hanging check answered after %s, want about %s", elapsed, host.ReadinessTimeout)
	}
	if err := <-observed; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("check context ended with %v, want deadline", err)
	}
}
