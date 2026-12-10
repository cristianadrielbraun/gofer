package storage

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMCPTokenLifecycle(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	now := time.Now().UTC()
	token, secret, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: " Claude ", Scopes: []string{"mail.read", "mail.send"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, MCPTokenPrefix) || token.Name != "Claude" {
		t.Fatalf("token %+v secret %q", token, secret)
	}
	var stored string
	_ = db.Read().QueryRow(`SELECT token_hash FROM mcp_tokens WHERE id = ?`, token.ID).Scan(&stored)
	if stored == secret || stored != HashMCPToken(secret) {
		t.Fatal("the token itself is stored")
	}

	got, err := db.VerifyMCPToken(ctx, secret, now)
	if err != nil || got.ID != token.ID || got.UserID != "default" || strings.Join(got.Scopes, " ") != "mail.read mail.send" {
		t.Fatalf("verify = %+v, %v", got, err)
	}
	for _, bad := range []string{"", "gofer_mcp_wrong", strings.TrimPrefix(secret, MCPTokenPrefix)} {
		if _, err := db.VerifyMCPToken(ctx, bad, now); err != ErrMCPTokenInvalid {
			t.Errorf("verify %q = %v", bad, err)
		}
	}

	past := now.Add(-time.Hour)
	_, expired, _ := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: "old", ExpiresAt: &past})
	if _, err := db.VerifyMCPToken(ctx, expired, now); err != ErrMCPTokenInvalid {
		t.Errorf("expired token = %v", err)
	}

	if err := db.RevokeMCPToken(ctx, "someone-else", token.ID); err == nil {
		t.Fatal("another user revoked the token")
	}
	if err := db.RevokeMCPToken(ctx, "default", token.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.VerifyMCPToken(ctx, secret, now); err != ErrMCPTokenInvalid {
		t.Fatalf("revoked token = %v", err)
	}
	tokens, err := db.ListMCPTokens(ctx, "default")
	if err != nil || len(tokens) != 2 {
		t.Fatalf("tokens = %+v, %v", tokens, err)
	}
}

func TestMCPTokenAndGrantMailboxes(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	now := time.Now().UTC()
	mailboxes := []string{"account:a1", "shared:a1:support@example.com"}

	_, secret, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Scopes: []string{"mail.read"}, Mailboxes: mailboxes})
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.VerifyMCPToken(ctx, secret, now)
	if err != nil || strings.Join(got.Mailboxes, " ") != strings.Join(mailboxes, " ") {
		t.Fatalf("token mailboxes = %v, %v", got.Mailboxes, err)
	}
	_, all, _ := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Scopes: []string{"mail.read"}})
	if got, _ := db.VerifyMCPToken(ctx, all, now); len(got.Mailboxes) != 0 {
		t.Fatalf("unlimited token has mailboxes %v", got.Mailboxes)
	}

	client, err := db.RegisterOAuthClient(ctx, "Claude", []string{"https://claude.example/callback"})
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := db.CreateOAuthGrant(ctx, client, "default", []string{"mail.read"}, mailboxes, now)
	if err != nil {
		t.Fatal(err)
	}
	refreshed, err := db.RefreshOAuthGrant(ctx, tokens.RefreshToken, client.ID, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	// A refreshed access token keeps the grant's mailboxes.
	got, err = db.VerifyMCPToken(ctx, refreshed.AccessToken, now.Add(time.Minute))
	if err != nil || strings.Join(got.Mailboxes, " ") != strings.Join(mailboxes, " ") {
		t.Fatalf("refreshed mailboxes = %v, %v", got.Mailboxes, err)
	}
}

// Schema 164 adds the MCP server's tables to a database without them.
// Running it again keeps what was added since, and a user's tokens, codes
// and grants go with the user.
func TestMigrateV163ToV164AddsMCPTables(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := db.Write().Exec(statement); err != nil {
				t.Fatal(statement, err)
			}
		}
	}
	exec(
		`DROP TABLE mcp_tokens`,
		`DROP TABLE mcp_oauth_codes`,
		`DROP TABLE mcp_oauth_grants`,
		`DROP TABLE mcp_oauth_clients`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (163)`,
		`INSERT INTO users (id, username, username_normalized, status, user_type) VALUES ('alex', 'alex', 'alex', 'active', 'webmail')`,
	)
	if err := migrateV163ToV164(db.Write()); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 164 {
		t.Fatalf("schema version = %d, %v", version, err)
	}
	exec(
		`INSERT INTO mcp_oauth_clients (id, name, redirect_uris) VALUES ('c1', 'Notes app', 'https://notes.example.com/callback')`,
		`INSERT INTO mcp_oauth_grants (id, client_id, user_id, refresh_hash, refresh_expires_at) VALUES ('g1', 'c1', 'alex', 'refresh-hash-1', CURRENT_TIMESTAMP)`,
		`INSERT INTO mcp_oauth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge, expires_at) VALUES ('code-hash-1', 'c1', 'alex', 'https://notes.example.com/callback', 'challenge', CURRENT_TIMESTAMP)`,
		`INSERT INTO mcp_tokens (id, user_id, name, token_hash) VALUES ('t1', 'alex', 'Laptop', 'token-hash-1')`,
		`INSERT INTO mcp_tokens (id, user_id, token_hash, kind, client_id, grant_id) VALUES ('t2', 'alex', 'token-hash-2', 'oauth', 'c1', 'g1')`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (163)`,
	)
	if err := migrateV163ToV164(db.Write()); err != nil {
		t.Fatal(err)
	}
	count := func(table string) int {
		t.Helper()
		var n int
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("mcp_tokens") != 2 || count("mcp_oauth_grants") != 1 || count("mcp_oauth_codes") != 1 || count("mcp_oauth_clients") != 1 {
		t.Fatal("a second run lost what was added")
	}
	exec(`DELETE FROM users WHERE id = 'alex'`)
	if count("mcp_tokens") != 0 || count("mcp_oauth_grants") != 0 || count("mcp_oauth_codes") != 0 {
		t.Fatal("a deleted user's tokens, grants or codes stayed")
	}
}
