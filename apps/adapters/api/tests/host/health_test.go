package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	hostfixtures "github.com/defos-ai/commander/apps/adapters/api/tests/fixtures/host"
)

func TestAPIReadinessChecksDatabaseWithoutReadingMissions(t *testing.T) {
	fixture := hostfixtures.New(t)
	database := filepath.Join(fixture.Root, "database")
	server := hostfixtures.Start(t, fixture.LocalArgs())
	if err := os.WriteFile(filepath.Join(database, "missions.json"), []byte("not a mission catalog"), 0o600); err != nil {
		t.Fatal(err)
	}

	ready := server.Request(t, http.MethodGet, "/readyz")

	if ready.Status != http.StatusOK || ready.Body != "{\"status\":\"ok\"}\n" {
		t.Fatalf("readiness with an undecodable mission catalog = %+v; the check must not read missions", ready)
	}

	if err := os.RemoveAll(database); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(database, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	ready = server.Request(t, http.MethodGet, "/readyz")
	live := server.Request(t, http.MethodGet, "/healthz")

	if ready.Status != http.StatusServiceUnavailable || ready.Body != "{\"status\":\"unavailable\"}\n" {
		t.Fatalf("readiness with an unreadable database = %+v", ready)
	}
	if live.Status != http.StatusOK {
		t.Fatalf("liveness must not depend on the database: %+v", live)
	}
}
