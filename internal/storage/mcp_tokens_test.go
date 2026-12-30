package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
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

	if err := db.RevokeMCPToken(ctx, "someone-else", token.ID, nil); err == nil {
		t.Fatal("another user revoked the token")
	}
	if err := db.RevokeMCPToken(ctx, "default", token.ID, nil); err != nil {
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
	tokens := approveMCPTestApp(t, db, client, "default", []string{"mail.read"}, mailboxes, now)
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
		`DROP TABLE mcp_oauth_spent_refresh`,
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
		`INSERT INTO mcp_oauth_grants (id, client_id, user_id, auth_version, refresh_hash, refresh_expires_at) VALUES ('g1', 'c1', 'alex', 1, 'refresh-hash-1', CURRENT_TIMESTAMP)`,
		`INSERT INTO mcp_oauth_codes (code_hash, client_id, user_id, redirect_uri, code_challenge, expires_at, auth_version) VALUES ('code-hash-1', 'c1', 'alex', 'https://notes.example.com/callback', 'challenge', CURRENT_TIMESTAMP, 1)`,
		`INSERT INTO mcp_tokens (id, user_id, name, token_hash, auth_version) VALUES ('t1', 'alex', 'Laptop', 'token-hash-1', 1)`,
		`INSERT INTO mcp_tokens (id, user_id, token_hash, kind, client_id, grant_id, auth_version) VALUES ('t2', 'alex', 'token-hash-2', 'oauth', 'c1', 'g1', 1)`,
		`INSERT INTO mcp_oauth_spent_refresh (refresh_hash, grant_id, spent_at) VALUES ('refresh-hash-0', 'g1', CURRENT_TIMESTAMP)`,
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
	if count("mcp_tokens") != 2 || count("mcp_oauth_grants") != 1 || count("mcp_oauth_codes") != 1 || count("mcp_oauth_clients") != 1 || count("mcp_oauth_spent_refresh") != 1 {
		t.Fatal("a second run lost what was added")
	}
	exec(`DELETE FROM users WHERE id = 'alex'`)
	if count("mcp_tokens") != 0 || count("mcp_oauth_grants") != 0 || count("mcp_oauth_codes") != 0 || count("mcp_oauth_spent_refresh") != 0 {
		t.Fatal("a deleted user's tokens, grants or codes stayed")
	}
}

// approveMCPTestApp goes through the steps a user's approval takes: a code,
// then the code traded for a grant.
func approveMCPTestApp(t *testing.T, db *DB, client OAuthClient, userID string, scopes, mailboxes []string, at time.Time) OAuthTokens {
	t.Helper()
	secret, err := db.CreateOAuthCode(t.Context(), OAuthCode{ClientID: client.ID, UserID: userID, RedirectURI: client.RedirectURIs[0], Scopes: scopes, CodeChallenge: "challenge", Mailboxes: mailboxes}, nil)
	if err != nil {
		t.Fatal(err)
	}
	code, err := db.ConsumeOAuthCode(t.Context(), secret, client.ID, at)
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := db.CreateOAuthGrantFromCode(t.Context(), client, code, at)
	if err != nil {
		t.Fatal(err)
	}
	return tokens
}

// A change to how the user signs in (a password change or reset, which
// raises auth_version) ends the tokens and apps made before it, as it ends
// sessions; what is made afterwards works.
func TestMCPAccessEndsWhenSignInChanges(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	now := time.Now().UTC()
	_, personal, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: "Laptop", Scopes: []string{"mail.read"}})
	if err != nil {
		t.Fatal(err)
	}
	client, err := db.RegisterOAuthClient(ctx, "Notes app", []string{"https://notes.example.com/callback"})
	if err != nil {
		t.Fatal(err)
	}
	app := approveMCPTestApp(t, db, client, "default", []string{"mail.read"}, nil, now)
	// A code given before the change but traded in after it.
	pending, err := db.CreateOAuthCode(ctx, OAuthCode{ClientID: client.ID, UserID: "default", RedirectURI: client.RedirectURIs[0], Scopes: []string{"mail.read"}, CodeChallenge: "challenge"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Write().ExecContext(ctx, `UPDATE users SET auth_version = auth_version + 1 WHERE id = 'default'`); err != nil {
		t.Fatal(err)
	}

	for name, secret := range map[string]string{"personal token": personal, "app token": app.AccessToken} {
		if _, err := db.VerifyMCPToken(ctx, secret, now); !errors.Is(err, ErrMCPTokenInvalid) {
			t.Fatalf("%s after the change: %v, want ErrMCPTokenInvalid", name, err)
		}
	}
	if _, err := db.RefreshOAuthGrant(ctx, app.RefreshToken, client.ID, now); !errors.Is(err, ErrOAuthInvalidGrant) {
		t.Fatalf("refresh after the change: %v, want ErrOAuthInvalidGrant", err)
	}
	code, err := db.ConsumeOAuthCode(ctx, pending, client.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	late, err := db.CreateOAuthGrantFromCode(ctx, client, code, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.VerifyMCPToken(ctx, late.AccessToken, now); !errors.Is(err, ErrMCPTokenInvalid) {
		t.Fatalf("app approved before the change: %v, want ErrMCPTokenInvalid", err)
	}
	if grants, err := db.ListOAuthGrants(ctx, "default"); err != nil || len(grants) != 0 {
		t.Fatalf("apps listed after the change = %+v, %v", grants, err)
	}
	tokens, err := db.ListMCPTokens(ctx, "default")
	if err != nil || len(tokens) == 0 {
		t.Fatalf("tokens = %+v, %v", tokens, err)
	}
	for _, token := range tokens {
		if !token.SignedOut || token.Active(now) {
			t.Fatalf("token %q listed as still working: %+v", token.Name, token)
		}
	}

	_, fresh, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: "Desktop", Scopes: []string{"mail.read"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.VerifyMCPToken(ctx, fresh, now); err != nil {
		t.Fatalf("token made after the change: %v", err)
	}
	again := approveMCPTestApp(t, db, client, "default", []string{"mail.read"}, nil, now)
	if _, err := db.RefreshOAuthGrant(ctx, again.RefreshToken, client.ID, now.Add(time.Minute)); err != nil {
		t.Fatalf("app approved after the change: %v", err)
	}
}

// A change to AI access and its record in sign-in activity are kept or lost
// together: when recording fails, the token isn't made, stays working, and
// the app stays allowed.
func TestMCPAccessChangeUndoneWhenNotRecorded(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	recorded := 0
	record := func(ctx context.Context, tx *sql.Tx) error { recorded++; return nil }
	failing := func(ctx context.Context, tx *sql.Tx) error { return errors.New("disk full") }

	if _, _, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: "Laptop", Scopes: []string{"mail.read"}, Audit: failing}); err == nil {
		t.Fatal("token made without its record")
	}
	if tokens, _ := db.ListMCPTokens(ctx, "default"); len(tokens) != 0 {
		t.Fatalf("tokens = %+v", tokens)
	}
	token, secret, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: "Laptop", Scopes: []string{"mail.read"}, Audit: record})
	if err != nil || recorded != 1 {
		t.Fatalf("make = %v, recorded %d", err, recorded)
	}
	if err := db.RevokeMCPToken(ctx, "default", token.ID, failing); err == nil {
		t.Fatal("token revoked without its record")
	}
	if _, err := db.VerifyMCPToken(ctx, secret, time.Now().UTC()); err != nil {
		t.Fatalf("token stopped working: %v", err)
	}
	if err := db.RevokeMCPToken(ctx, "default", token.ID, record); err != nil || recorded != 2 {
		t.Fatalf("revoke = %v, recorded %d", err, recorded)
	}
	if err := db.RevokeMCPToken(ctx, "default", token.ID, record); !errors.Is(err, sql.ErrNoRows) || recorded != 2 {
		t.Fatalf("revoke again = %v, recorded %d", err, recorded)
	}

	client, err := db.RegisterOAuthClient(ctx, "Claude", []string{"https://claude.example/callback"})
	if err != nil {
		t.Fatal(err)
	}
	code := OAuthCode{ClientID: client.ID, UserID: "default", RedirectURI: client.RedirectURIs[0], Scopes: []string{"mail.read"}, CodeChallenge: "challenge"}
	if _, err := db.CreateOAuthCode(ctx, code, failing); err == nil {
		t.Fatal("app allowed without its record")
	}
	var codes int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_oauth_codes`).Scan(&codes); err != nil || codes != 0 {
		t.Fatalf("codes = %d, %v", codes, err)
	}
	approveMCPTestApp(t, db, client, "default", []string{"mail.read"}, nil, time.Now().UTC())
	grants, err := db.ListOAuthGrants(ctx, "default")
	if err != nil || len(grants) != 1 {
		t.Fatalf("grants = %+v, %v", grants, err)
	}
	grant := grants[0].ID
	if err := db.RevokeOAuthGrant(ctx, "default", grant, failing); err == nil {
		t.Fatal("app revoked without its record")
	}
	if grants, _ := db.ListOAuthGrants(ctx, "default"); len(grants) != 1 {
		t.Fatalf("grants = %+v", grants)
	}
	if err := db.RevokeOAuthGrant(ctx, "default", grant, record); err != nil || recorded != 3 {
		t.Fatalf("revoke app = %v, recorded %d", err, recorded)
	}
	if err := db.RevokeOAuthGrant(ctx, "default", grant, record); !errors.Is(err, sql.ErrNoRows) || recorded != 3 {
		t.Fatalf("revoke app again = %v, recorded %d", err, recorded)
	}
}

// Apps that registered a day ago and that nobody allowed are forgotten,
// with codes long expired; apps someone allowed, and new ones, stay.
func TestPruneOAuthClients(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	now := time.Now().UTC()
	register := func(name string) OAuthClient {
		t.Helper()
		client, err := db.RegisterOAuthClient(ctx, name, []string{"https://notes.example/callback"})
		if err != nil {
			t.Fatal(err)
		}
		return client
	}
	abandoned, allowed, fresh := register("Abandoned"), register("Allowed"), register("Fresh")
	approveMCPTestApp(t, db, allowed, "default", []string{"mail.read"}, nil, now)
	pending, err := db.CreateOAuthCode(ctx, OAuthCode{ClientID: allowed.ID, UserID: "default", RedirectURI: allowed.RedirectURIs[0], Scopes: []string{"mail.read"}, CodeChallenge: "challenge"}, nil)
	if err != nil || pending == "" {
		t.Fatal(err)
	}
	old := now.Add(-OAuthUnusedClientLifetime - time.Hour)
	for _, exec := range []struct {
		query string
		args  []any
	}{
		{`UPDATE mcp_oauth_clients SET created_at = ? WHERE id IN (?, ?)`, []any{old, abandoned.ID, allowed.ID}},
		{`UPDATE mcp_oauth_codes SET expires_at = ?`, []any{old}},
	} {
		if _, err := db.Write().ExecContext(ctx, exec.query, exec.args...); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := db.PruneOAuthClients(ctx, now); err != nil || n != 1 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	for client, kept := range map[string]bool{abandoned.ID: false, allowed.ID: true, fresh.ID: true} {
		if _, err := db.GetOAuthClient(ctx, client); (err == nil) != kept {
			t.Errorf("client %s: kept %v, want %v", client, err == nil, kept)
		}
	}
	var codes int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_oauth_codes`).Scan(&codes); err != nil || codes != 0 {
		t.Fatalf("codes = %d, %v", codes, err)
	}
	if grants, _ := db.ListOAuthGrants(ctx, "default"); len(grants) != 1 {
		t.Fatalf("grants = %+v", grants)
	}
}

// A refresh token presented after its grant replaced it was copied: the
// grant ends, with every token it gave, even when the copy is several
// refreshes old. A token that was never a grant's, or another app's, ends
// nothing.
func TestRefreshTokenUsedAgainEndsItsGrant(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	now := time.Now().UTC()
	client, err := db.RegisterOAuthClient(ctx, "Notes app", []string{"https://notes.example/callback"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.RegisterOAuthClient(ctx, "Other app", []string{"https://other.example/callback"})
	if err != nil {
		t.Fatal(err)
	}
	first := approveMCPTestApp(t, db, client, "default", []string{"mail.read"}, nil, now)
	second, err := db.RefreshOAuthGrant(ctx, first.RefreshToken, client.ID, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	third, err := db.RefreshOAuthGrant(ctx, second.RefreshToken, client.ID, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, try := range []struct{ token, client string }{{"gofer_refresh_never_issued", client.ID}, {first.RefreshToken, other.ID}} {
		if _, err := db.RefreshOAuthGrant(ctx, try.token, try.client, now.Add(3*time.Minute)); !errors.Is(err, ErrOAuthInvalidGrant) || errors.Is(err, ErrOAuthRefreshReused) {
			t.Fatalf("refresh with %q as %s = %v", try.token, try.client, err)
		}
	}
	if _, err := db.VerifyMCPToken(ctx, third.AccessToken, now.Add(3*time.Minute)); err != nil {
		t.Fatalf("the app lost access to a token that was never its own: %v", err)
	}

	if _, err := db.RefreshOAuthGrant(ctx, first.RefreshToken, client.ID, now.Add(4*time.Minute)); !errors.Is(err, ErrOAuthRefreshReused) || !errors.Is(err, ErrOAuthInvalidGrant) {
		t.Fatalf("refresh with a token replaced twice = %v", err)
	}
	if _, err := db.RefreshOAuthGrant(ctx, third.RefreshToken, client.ID, now.Add(5*time.Minute)); !errors.Is(err, ErrOAuthInvalidGrant) {
		t.Fatalf("the current refresh token still works: %v", err)
	}
	for _, access := range []string{first.AccessToken, second.AccessToken, third.AccessToken} {
		if _, err := db.VerifyMCPToken(ctx, access, now.Add(5*time.Minute)); err == nil {
			t.Fatal("an access token of the ended grant still works")
		}
	}
	if grants, _ := db.ListOAuthGrants(ctx, "default"); len(grants) != 0 {
		t.Fatalf("grants = %+v", grants)
	}
}

// A token revoked or expired more than 30 days ago leaves the list, and is
// deleted the next time the user makes or revokes a token. One that ended
// more recently, or still works, stays. A token the user's sign-out ended
// has no end time, so making a token starts its 30 days.
func TestOldEndedMCPTokensLeaveTheList(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	newToken := func(name string) MCPToken {
		t.Helper()
		token, _, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: name, Scopes: []string{"mail.read"}})
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	signedOut := newToken("Signed out")
	if _, err := db.Write().ExecContext(ctx, `UPDATE users SET auth_version = auth_version + 1 WHERE id = 'default'`); err != nil {
		t.Fatal(err)
	}
	oldRevoked, recentRevoked, oldExpired, working := newToken("Old revoked"), newToken("Recently revoked"), newToken("Old expired"), newToken("Working")
	day := 24 * time.Hour
	now := time.Now().UTC()
	for _, exec := range []struct {
		query string
		args  []any
	}{
		{`UPDATE mcp_tokens SET revoked_at = ? WHERE id = ?`, []any{now.Add(-MCPTokenKeptAfterEnd - day), oldRevoked.ID}},
		// Revokes stamped by SQLite's own clock, as an app's are.
		{`UPDATE mcp_tokens SET revoked_at = datetime('now', '-10 days') WHERE id = ?`, []any{recentRevoked.ID}},
		{`UPDATE mcp_tokens SET expires_at = ? WHERE id = ?`, []any{now.Add(-MCPTokenKeptAfterEnd - day), oldExpired.ID}},
	} {
		if _, err := db.Write().ExecContext(ctx, exec.query, exec.args...); err != nil {
			t.Fatal(err)
		}
	}
	names := func() []string {
		t.Helper()
		tokens, err := db.ListMCPTokens(ctx, "default")
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, token := range tokens {
			out = append(out, token.Name)
		}
		slices.Sort(out)
		return out
	}
	stored := func() int {
		t.Helper()
		var n int
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_tokens WHERE user_id = 'default'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	want := []string{"Recently revoked", "Signed out", "Working"}
	if got := names(); !slices.Equal(got, want) || stored() != 5 {
		t.Fatalf("listed %v with %d stored, want %v with 5", got, stored(), want)
	}

	if err := db.RevokeMCPToken(ctx, "default", working.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := names(); !slices.Equal(got, want) || stored() != 3 {
		t.Fatalf("after a revoke: listed %v with %d stored, want %v with 3", got, stored(), want)
	}
	var marked sql.NullTime
	if err := db.Read().QueryRowContext(ctx, `SELECT revoked_at FROM mcp_tokens WHERE id = ?`, signedOut.ID).Scan(&marked); err != nil || !marked.Valid {
		t.Fatalf("the signed-out token has no end time: %v %v", marked, err)
	}

	// 30 days on, the ones that ended then go too, when a token is made.
	if _, err := db.Write().ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = ? WHERE revoked_at IS NOT NULL`, now.Add(-MCPTokenKeptAfterEnd-time.Minute)); err != nil {
		t.Fatal(err)
	}
	newToken("New")
	if got := names(); !slices.Equal(got, []string{"New"}) || stored() != 1 {
		t.Fatalf("30 days on: listed %v with %d stored", got, stored())
	}
}

// Only the owner can change a token, and only while it works; only the owner
// can remove one, and only once it doesn't. Tokens given to apps belong to
// the app's sign-in and take neither.
func TestMCPTokenChangeAndRemove(t *testing.T) {
	ctx := context.Background()
	db := newIdentitiesTestDB(t)
	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	token, secret, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: "Laptop", Scopes: []string{"mail.read"}})
	if err != nil {
		t.Fatal(err)
	}
	expired, _, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: "Old", Scopes: []string{"mail.read"}, ExpiresAt: &past})
	if err != nil {
		t.Fatal(err)
	}
	app, _, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: "default", Name: "App", Kind: "oauth", Scopes: []string{"mail.read"}, ExpiresAt: &past})
	if err != nil {
		t.Fatal(err)
	}
	audits := 0
	change := MCPTokenChange{Name: " Phone ", Scopes: []string{"mail.read", "mail.send"}, Mailboxes: []string{"account:a1"}, Audit: func(context.Context, *sql.Tx) error { audits++; return nil }}
	for _, try := range []struct{ user, id string }{{"someone-else", token.ID}, {"default", expired.ID}, {"default", app.ID}, {"default", "unknown"}} {
		if err := db.UpdateMCPToken(ctx, try.user, try.id, change); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("change %+v = %v", try, err)
		}
	}
	for range 2 { // the second changes nothing
		if err := db.UpdateMCPToken(ctx, "default", token.ID, change); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.VerifyMCPToken(ctx, secret, now)
	if err != nil || got.Name != "Phone" || !slices.Equal(got.Scopes, change.Scopes) || !slices.Equal(got.Mailboxes, change.Mailboxes) || audits != 1 {
		t.Fatalf("changed token = %+v, %v, recorded %d times", got, err, audits)
	}
	// A change that can't be recorded isn't made.
	failing := MCPTokenChange{Name: "Tablet", Scopes: change.Scopes, Audit: func(context.Context, *sql.Tx) error { return errors.New("no room") }}
	if err := db.UpdateMCPToken(ctx, "default", token.ID, failing); err == nil {
		t.Fatal("a change was made without its record")
	}
	if got, _ := db.VerifyMCPToken(ctx, secret, now); got.Name != "Phone" {
		t.Fatalf("name = %q", got.Name)
	}

	for _, try := range []struct{ user, id string }{{"default", token.ID}, {"someone-else", expired.ID}, {"default", app.ID}} {
		if err := db.RemoveEndedMCPToken(ctx, try.user, try.id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("remove %+v = %v", try, err)
		}
	}
	// A password change ends a token without revoking it.
	if _, err := db.Write().Exec(`UPDATE users SET auth_version = auth_version + 1 WHERE id = 'default'`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateMCPToken(ctx, "default", token.ID, failing); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("change after a password change = %v", err)
	}
	for _, id := range []string{token.ID, expired.ID} {
		if err := db.RemoveEndedMCPToken(ctx, "default", id); err != nil {
			t.Fatal(err)
		}
	}
	var left string
	if err := db.Read().QueryRow(`SELECT group_concat(id) FROM mcp_tokens`).Scan(&left); err != nil || left != app.ID {
		t.Fatalf("tokens left = %q, %v", left, err)
	}
}
