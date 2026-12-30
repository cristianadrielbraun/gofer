package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// MCPTokenPrefix starts every personal access token for the MCP server, so a
// leaked one is easy to recognize and scan for.
const MCPTokenPrefix = "gofer_mcp_"

// mcpTokenHintLength is how many of a token's last characters are kept to
// tell it apart, as for API tokens.
const mcpTokenHintLength = 4

// ErrMCPTokenInvalid is a token that is unknown, revoked or expired.
var ErrMCPTokenInvalid = errors.New("invalid MCP token")

// MCPToken is a token an AI client signs in to the MCP server with. Only its
// hash is stored; the token itself is shown once, when it is made.
type MCPToken struct {
	ID     string
	UserID string
	Name   string
	// Hint is the token's last characters, to tell it from others.
	Hint     string
	Scopes   []string
	ClientID string
	// GrantID is the OAuth grant the token belongs to, "" for a personal
	// token.
	GrantID string
	// Mailboxes are the mailboxes the token may reach (MCP mailbox keys);
	// none means every mailbox, those added later included.
	Mailboxes []string
	// Kind is "personal" for one made in Settings, "oauth" for one an OAuth
	// client was given.
	Kind       string
	CreatedAt  time.Time
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
	// SignedOut is a token made before the user's password was changed or
	// reset, which ended it as it ended the user's sessions.
	SignedOut bool
}

// Active reports whether the token can still be used at.
func (t MCPToken) Active(at time.Time) bool {
	return t.RevokedAt == nil && !t.SignedOut && (t.ExpiresAt == nil || at.Before(*t.ExpiresAt))
}

// mcpTablesSQL holds what the MCP server keeps: tokens AI clients sign in
// with, and for OAuth the clients that registered themselves, their one-use
// codes and the grants a user approved (mcp_oauth.go). Only hashes of
// tokens, codes and refresh tokens are stored. schema.sql has the same.
const mcpTablesSQL = `
CREATE TABLE IF NOT EXISTS mcp_tokens (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name TEXT NOT NULL DEFAULT '',
    token_hash TEXT NOT NULL UNIQUE,
    -- The token's last characters, to tell tokens apart.
    hint TEXT NOT NULL DEFAULT '',
    scopes TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL DEFAULT 'personal' CHECK (kind IN ('personal', 'oauth')),
    client_id TEXT NOT NULL DEFAULT '',
    -- The OAuth grant an access token was issued under; '' for a personal token.
    grant_id TEXT NOT NULL DEFAULT '',
    -- The mailboxes the token may reach, one key a line; '' for all.
    mailboxes TEXT NOT NULL DEFAULT '',
    -- The user's auth_version when the token was made: a password change
    -- or reset raises it and so ends the token, as it ends sessions.
    auth_version INTEGER NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at DATETIME,
    last_used_at DATETIME,
    revoked_at DATETIME
);
CREATE INDEX IF NOT EXISTS idx_mcp_tokens_user ON mcp_tokens(user_id, created_at);
CREATE INDEX IF NOT EXISTS idx_mcp_tokens_grant ON mcp_tokens(grant_id) WHERE grant_id != '';
CREATE TABLE IF NOT EXISTS mcp_oauth_clients (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL DEFAULT '',
    redirect_uris TEXT NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS mcp_oauth_codes (
    code_hash TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES mcp_oauth_clients(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    redirect_uri TEXT NOT NULL,
    scopes TEXT NOT NULL DEFAULT '',
    code_challenge TEXT NOT NULL,
    resource TEXT NOT NULL DEFAULT '',
    expires_at DATETIME NOT NULL,
    used_at DATETIME,
    -- The grant the code was traded for, revoked if the code comes again.
    grant_id TEXT NOT NULL DEFAULT '',
    mailboxes TEXT NOT NULL DEFAULT '',
    auth_version INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS mcp_oauth_grants (
    id TEXT PRIMARY KEY,
    client_id TEXT NOT NULL REFERENCES mcp_oauth_clients(id) ON DELETE CASCADE,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scopes TEXT NOT NULL DEFAULT '',
    -- The mailboxes the user let it reach, one key a line; '' for all.
    mailboxes TEXT NOT NULL DEFAULT '',
    auth_version INTEGER NOT NULL,
    refresh_hash TEXT NOT NULL UNIQUE,
    refresh_expires_at DATETIME NOT NULL,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at DATETIME,
    revoked_at DATETIME
);
CREATE INDEX IF NOT EXISTS idx_mcp_oauth_grants_user ON mcp_oauth_grants(user_id, created_at);
-- Refresh tokens a grant has replaced. One presented again was copied, so
-- the grant ends (RFC 9700 section 4.14.2).
CREATE TABLE IF NOT EXISTS mcp_oauth_spent_refresh (
    refresh_hash TEXT PRIMARY KEY,
    grant_id TEXT NOT NULL REFERENCES mcp_oauth_grants(id) ON DELETE CASCADE,
    spent_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mcp_oauth_spent_refresh_grant ON mcp_oauth_spent_refresh(grant_id);
`

// migrateV163ToV164 adds the MCP server's tables. Nothing existing changes.
func migrateV163ToV164(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 164 {
		return nil
	}
	if _, err := tx.Exec(mcpTablesSQL); err != nil {
		return fmt.Errorf("create the MCP tables: %w", err)
	}
	if err := markSchemaVersion(tx, 164); err != nil {
		return err
	}
	return tx.Commit()
}

// HashMCPToken is how a token is stored and looked up.
func HashMCPToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// NewMCPTokenSecret makes the text of a new token.
func NewMCPTokenSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return MCPTokenPrefix + base64.RawURLEncoding.EncodeToString(buf), nil
}

// MCPAccessAudit records a change a person made to their AI access, in the
// transaction that makes it, so the change and its record are kept or lost
// together. A nil one records nothing.
type MCPAccessAudit func(ctx context.Context, tx *sql.Tx) error

// MCPTokenInput describes a token to make.
type MCPTokenInput struct {
	UserID    string
	Name      string
	Scopes    []string
	Kind      string
	ClientID  string
	ExpiresAt *time.Time
	GrantID   string
	Mailboxes []string
	// AuthVersion is the user's auth_version the token belongs to; 0 takes
	// the current one. An OAuth access token takes its grant's.
	AuthVersion int64
	// Secret is the token's text; one is made when it is empty.
	Secret string
	// Audit records that the person made it; nil for tokens made for apps.
	Audit MCPAccessAudit
}

// MCPTokenKeptAfterEnd is how long a token that was revoked or expired stays
// in the user's list, greyed out, before it is left out and then deleted.
// Sign-in activity keeps the record that it was made and revoked.
const MCPTokenKeptAfterEnd = 30 * 24 * time.Hour

// pruneEndedMCPTokens deletes userID's tokens that ended more than
// MCPTokenKeptAfterEnd before at. A token the user's sign-out ended has no
// end time of its own, so it is marked revoked at at, and goes 30 days
// later. It runs when the user makes or revokes a token, not on reads.
func pruneEndedMCPTokens(ctx context.Context, tx *sql.Tx, userID string, at time.Time) error {
	at = at.UTC()
	if _, err := tx.ExecContext(ctx, `
		UPDATE mcp_tokens SET revoked_at = ?
		WHERE user_id = ? AND revoked_at IS NULL AND auth_version != (SELECT auth_version FROM users WHERE id = ?)`, at, userID, userID); err != nil {
		return fmt.Errorf("mark signed-out MCP tokens: %w", err)
	}
	cutoff := at.Add(-MCPTokenKeptAfterEnd)
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM mcp_tokens
		WHERE user_id = ? AND (revoked_at < ? OR expires_at < ?)`, userID, cutoff, cutoff); err != nil {
		return fmt.Errorf("delete old MCP tokens: %w", err)
	}
	return nil
}

// CreateMCPToken stores a new token and returns it with its text, which is
// not kept and cannot be read again. Making a personal token also deletes
// the user's tokens that ended long ago (pruneEndedMCPTokens); the ones
// made for apps on each refresh leave that alone. An unknown user is an
// error.
func (db *DB) CreateMCPToken(ctx context.Context, in MCPTokenInput) (MCPToken, string, error) {
	if strings.TrimSpace(in.UserID) == "" {
		return MCPToken{}, "", fmt.Errorf("a token needs a user")
	}
	secret := in.Secret
	if secret == "" {
		var err error
		if secret, err = NewMCPTokenSecret(); err != nil {
			return MCPToken{}, "", err
		}
	}
	kind := in.Kind
	if kind == "" {
		kind = "personal"
	}
	token := MCPToken{
		ID: uuid.NewString(), UserID: in.UserID, Name: strings.TrimSpace(in.Name), Hint: secret[max(len(secret)-mcpTokenHintLength, 0):], Scopes: in.Scopes,
		Kind: kind, ClientID: in.ClientID, GrantID: in.GrantID, Mailboxes: in.Mailboxes, CreatedAt: time.Now().UTC(), ExpiresAt: in.ExpiresAt,
	}
	var expires any
	if in.ExpiresAt != nil {
		expires = in.ExpiresAt.UTC()
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return MCPToken{}, "", err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO mcp_tokens (id, user_id, name, token_hash, hint, scopes, kind, client_id, grant_id, mailboxes, auth_version, created_at, expires_at)
		SELECT ?, id, ?, ?, ?, ?, ?, ?, ?, ?, CASE WHEN ? > 0 THEN ? ELSE auth_version END, ?, ? FROM users WHERE id = ?`,
		token.ID, token.Name, HashMCPToken(secret), token.Hint, strings.Join(in.Scopes, " "), kind, in.ClientID, in.GrantID, joinMailboxKeys(in.Mailboxes),
		in.AuthVersion, in.AuthVersion, token.CreatedAt, expires, token.UserID)
	if err != nil {
		return MCPToken{}, "", fmt.Errorf("save MCP token: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return MCPToken{}, "", fmt.Errorf("save MCP token: unknown user %q", token.UserID)
	}
	if in.Audit != nil {
		if err := in.Audit(ctx, tx); err != nil {
			return MCPToken{}, "", fmt.Errorf("record MCP token: %w", err)
		}
	}
	if kind == "personal" {
		if err := pruneEndedMCPTokens(ctx, tx, token.UserID, token.CreatedAt); err != nil {
			return MCPToken{}, "", err
		}
	}
	if err := tx.Commit(); err != nil {
		return MCPToken{}, "", fmt.Errorf("save MCP token: %w", err)
	}
	return token, secret, nil
}

// mcpTokenColumns are read from mcp_tokens t joined to its user u; the
// last one tells a token the user's sign-out ended.
const mcpTokenColumns = `t.id, t.user_id, t.name, t.hint, t.scopes, t.kind, t.client_id, t.grant_id, t.mailboxes, t.created_at, t.expires_at, t.last_used_at, t.revoked_at, t.auth_version != u.auth_version`

func scanMCPToken(scan func(...any) error) (MCPToken, error) {
	var t MCPToken
	var scopes, mailboxes string
	var expires, used, revoked sql.NullTime
	if err := scan(&t.ID, &t.UserID, &t.Name, &t.Hint, &scopes, &t.Kind, &t.ClientID, &t.GrantID, &mailboxes, &t.CreatedAt, &expires, &used, &revoked, &t.SignedOut); err != nil {
		return t, err
	}
	t.Scopes = strings.Fields(scopes)
	t.Mailboxes = splitMailboxKeys(mailboxes)
	if expires.Valid {
		t.ExpiresAt = &expires.Time
	}
	if used.Valid {
		t.LastUsedAt = &used.Time
	}
	if revoked.Valid {
		t.RevokedAt = &revoked.Time
	}
	return t, nil
}

// VerifyMCPToken returns the active token with this text, and notes that it
// was used. A token that is unknown, revoked or expired, made before the
// user's password was last changed or reset, or whose OAuth grant was
// revoked, is ErrMCPTokenInvalid.
func (db *DB) VerifyMCPToken(ctx context.Context, secret string, at time.Time) (MCPToken, error) {
	if !strings.HasPrefix(secret, MCPTokenPrefix) {
		return MCPToken{}, ErrMCPTokenInvalid
	}
	t, err := scanMCPToken(db.Read().QueryRowContext(ctx, `SELECT `+mcpTokenColumns+` FROM mcp_tokens t JOIN users u ON u.id = t.user_id WHERE t.token_hash = ?`, HashMCPToken(secret)).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return MCPToken{}, ErrMCPTokenInvalid
	}
	if err != nil {
		return MCPToken{}, err
	}
	if !t.Active(at) {
		return MCPToken{}, ErrMCPTokenInvalid
	}
	if t.GrantID != "" {
		var revoked int
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM mcp_oauth_grants WHERE id = ? AND revoked_at IS NULL`, t.GrantID).Scan(&revoked); err != nil || revoked == 0 {
			return MCPToken{}, ErrMCPTokenInvalid
		}
	}
	// Recorded at most once a minute, so a busy client does not write on
	// every call.
	if t.LastUsedAt == nil || at.Sub(*t.LastUsedAt) > time.Minute {
		_, _ = db.Write().ExecContext(ctx, `UPDATE mcp_tokens SET last_used_at = ? WHERE id = ?`, at.UTC(), t.ID)
	}
	return t, nil
}

// ListMCPTokens returns the user's tokens, newest first, revoked and
// expired ones too until MCPTokenKeptAfterEnd has passed.
func (db *DB) ListMCPTokens(ctx context.Context, userID string) ([]MCPToken, error) {
	cutoff := time.Now().UTC().Add(-MCPTokenKeptAfterEnd)
	rows, err := db.Read().QueryContext(ctx, `SELECT `+mcpTokenColumns+` FROM mcp_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.user_id = ? AND NOT (COALESCE(t.revoked_at < ?, 0) OR COALESCE(t.expires_at < ?, 0))
		ORDER BY t.created_at DESC, t.id`, userID, cutoff, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPToken
	for rows.Next() {
		t, err := scanMCPToken(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeMCPToken stops one of the user's tokens from working, recorded by
// audit, and deletes those that ended long ago (pruneEndedMCPTokens). A
// token that isn't theirs, or is already revoked, is sql.ErrNoRows, and
// nothing is recorded or deleted.
func (db *DB) RevokeMCPToken(ctx context.Context, userID, id string, audit MCPAccessAudit) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UTC()
	result, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`, now, id, userID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if err := pruneEndedMCPTokens(ctx, tx, userID, now); err != nil {
		return err
	}
	if audit != nil {
		if err := audit(ctx, tx); err != nil {
			return fmt.Errorf("record MCP token revoke: %w", err)
		}
	}
	return tx.Commit()
}

// MCPTokenChange is what a token's owner may change about it.
type MCPTokenChange struct {
	Name      string
	Scopes    []string
	Mailboxes []string // as MCPToken.Mailboxes: none means every mailbox
	// Audit records that the person changed it.
	Audit MCPAccessAudit
}

// personalMCPToken reads, in tx, one of the tokens the user made in Settings.
// Any other is sql.ErrNoRows.
func personalMCPToken(ctx context.Context, tx *sql.Tx, userID, id string) (MCPToken, error) {
	return scanMCPToken(tx.QueryRowContext(ctx, `SELECT `+mcpTokenColumns+` FROM mcp_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.id = ? AND t.user_id = ? AND t.kind = 'personal'`, id, userID).Scan)
}

// UpdateMCPToken changes what one of the user's tokens is called, may do and
// reaches. Its text and expiry stay, and what it may do is read on every
// request, so the change counts from the next one. A token that isn't theirs,
// was given to an app, or no longer works is sql.ErrNoRows: an edit can't
// bring one back. A change to what it already is records nothing.
func (db *DB) UpdateMCPToken(ctx context.Context, userID, id string, change MCPTokenChange) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	token, err := personalMCPToken(ctx, tx, userID, id)
	if err != nil {
		return err
	}
	if !token.Active(time.Now().UTC()) {
		return sql.ErrNoRows
	}
	name := strings.TrimSpace(change.Name)
	if name == token.Name && slices.Equal(change.Scopes, token.Scopes) && slices.Equal(change.Mailboxes, token.Mailboxes) {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET name = ?, scopes = ?, mailboxes = ? WHERE id = ?`,
		name, strings.Join(change.Scopes, " "), joinMailboxKeys(change.Mailboxes), token.ID); err != nil {
		return fmt.Errorf("change MCP token: %w", err)
	}
	if change.Audit != nil {
		if err := change.Audit(ctx, tx); err != nil {
			return fmt.Errorf("record MCP token change: %w", err)
		}
	}
	return tx.Commit()
}

// RemoveEndedMCPToken deletes one of the user's tokens that no longer works,
// before MCPTokenKeptAfterEnd has passed. Sign-in activity keeps the record
// that it was made and revoked. A token that isn't theirs, was given to an
// app, or still works is sql.ErrNoRows and stays.
func (db *DB) RemoveEndedMCPToken(ctx context.Context, userID, id string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	token, err := personalMCPToken(ctx, tx, userID, id)
	if err != nil {
		return err
	}
	if token.Active(time.Now().UTC()) {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_tokens WHERE id = ?`, token.ID); err != nil {
		return fmt.Errorf("remove MCP token: %w", err)
	}
	return tx.Commit()
}

// Mailbox keys are stored one a line, since a shared mailbox's key holds its
// address and could in principle hold any other separator.
func joinMailboxKeys(keys []string) string { return strings.Join(keys, "\n") }

func splitMailboxKeys(stored string) []string {
	var keys []string
	for _, key := range strings.Split(stored, "\n") {
		if key = strings.TrimSpace(key); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}
