package host_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/defos-ai/commander/apps/adapters/mcp/tests/fixtures"
	"github.com/defos-ai/commander/framework/id"
)

func TestMCPHealthChecksDatabaseWithoutReadingOperations(t *testing.T) {
	args := fixtures.HTTPHostArgs(t)
	database := fixtures.HTTPHostDatabase(t, args)
	server := fixtures.StartHTTPHost(t, args)
	unreadable := filepath.Join(database, "operations", id.OperationID()+".json")
	if err := os.WriteFile(unreadable, []byte("not an operation"), 0o600); err != nil {
		t.Fatal(err)
	}

	status, body := server.Get(t, "/healthz")

	if status != http.StatusOK || body != "{\"status\":\"ok\"}\n" {
		t.Fatalf("health with an undecodable operation = %d %q; the check must not read operations", status, body)
	}

	if err := os.RemoveAll(database); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(database, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	status, body = server.Get(t, "/healthz")

	if status != http.StatusServiceUnavailable || body != "{\"status\":\"unavailable\"}\n" {
		t.Fatalf("health with an unreadable database = %d %q", status, body)
	}
}
