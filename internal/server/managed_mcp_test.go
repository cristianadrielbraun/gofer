package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/handler"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const managedMCPInitialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

// A managed Gofer serves its MCP server through every middleware, and a
// token works once a policy gives its user AI access: until then it is
// refused, as on a server upgraded from before AI access was offered there.
func TestManagedApplicationServesMCPWhenAPolicyAllowsIt(t *testing.T) {
	managedTestEnvironment(t)
	app, err := newManagedApplication(t.Context(), filepath.Join(t.TempDir(), "central.db"), 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})
	central := app.storage.central
	const userID = "5c1f0e7a-0000-4000-8000-000000000001"
	if _, err := central.Write().Exec(`INSERT INTO users (id, username, username_normalized, name, user_type) VALUES (?, 'alex', 'alex', 'Alex', 'webmail')`, userID); err != nil {
		t.Fatal(err)
	}
	_, secret, err := central.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: userID, Name: "Assistant", Scopes: []string{handler.MCPScopeAccounts}})
	if err != nil {
		t.Fatal(err)
	}
	if response := mcpRequestTo(app, "127.0.0.1:8090", "", managedMCPInitialize); response.Code != http.StatusUnauthorized || !strings.Contains(response.Header().Get("WWW-Authenticate"), "resource_metadata=") {
		t.Fatal("MCP server without a token", response.Code, response.Header())
	}
	if response := mcpRequestTo(app, "127.0.0.1:8090", secret, managedMCPInitialize); response.Code != http.StatusUnauthorized {
		t.Fatal("token while no policy allows AI access", response.Code, response.Body.String())
	}

	tx, err := central.Write().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := allowAIAccess(t.Context(), tx); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if response := mcpRequestTo(app, "127.0.0.1:8090", secret, managedMCPInitialize); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"serverInfo"`) {
		t.Fatal("token once a policy allows AI access", response.Code, response.Body.String())
	}
	// A tool runs through the managed routes: the user's own store has no
	// mailbox yet, and the route's refusal comes back as the tool's error.
	const syncAccounts = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sync_accounts","arguments":{}}}`
	if response := mcpRequestTo(app, "127.0.0.1:8090", secret, syncAccounts); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"isError":true`) ||
		!strings.Contains(response.Body.String(), "Connect an email account before syncing mail.") {
		t.Fatal("sync_accounts", response.Code, response.Body.String())
	}
}

// allowAIAccess turns AI access on in the Default policy.
func allowAIAccess(ctx context.Context, tx *sql.Tx) error {
	current, err := policy.Get(ctx, tx, policy.DefaultID)
	if err != nil {
		return err
	}
	_, err = policy.SetValues(ctx, tx, policy.DefaultID, current.Version, []policy.ValueChange{{Key: policy.AIAccess.Key, JSON: json.RawMessage(`true`)}}, "", time.Now())
	return err
}
