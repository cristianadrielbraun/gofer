package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// OAuth 2.1 for the MCP server: the clients that registered themselves
// (RFC 7591), the one-use codes the authorization step gives them, and the
// grants a user approved. A grant holds a refresh token, turned over on each
// use, and the access tokens issued under it are MCP tokens of kind "oauth"
// (mcp_tokens.go). Only hashes of codes and tokens are kept.

var (
	// ErrOAuthInvalidGrant is a code or refresh token that is unknown,
	// used, expired, revoked, or presented by another client.
	ErrOAuthInvalidGrant = errors.New("invalid grant")
	// ErrOAuthRefreshReused is a refresh token presented again after it was
	// replaced: someone copied it, so its grant has been ended. It is also
	// an ErrOAuthInvalidGrant.
	ErrOAuthRefreshReused = fmt.Errorf("%w: a replaced refresh token came again", ErrOAuthInvalidGrant)
	// ErrOAuthUnknownClient is a client_id never registered.
	ErrOAuthUnknownClient = errors.New("unknown client")
)

// OAuth lifetimes.
const (
	OAuthCodeLifetime    = 10 * time.Minute
	OAuthAccessLifetime  = time.Hour
	OAuthRefreshLifetime = 90 * 24 * time.Hour
	// OAuthUnusedClientLifetime is how long a registered app nobody
	// allowed is kept, and a used or expired code, for telling a code used
	// twice from an unknown one.
	OAuthUnusedClientLifetime = 24 * time.Hour
)

// OAuthClient is a client that registered itself.
type OAuthClient struct {
	ID           string
	Name         string
	RedirectURIs []string
}

// PruneOAuthClients forgets apps that registered more than
// OAuthUnusedClientLifetime before at and that nobody ever allowed, with
// their codes, and codes that expired that long before. Anyone may
// register an app, so the ones never used would otherwise pile up.
func (db *DB) PruneOAuthClients(ctx context.Context, at time.Time) (int64, error) {
	cutoff := at.UTC().Add(-OAuthUnusedClientLifetime)
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		DELETE FROM mcp_oauth_clients
		WHERE created_at < ? AND NOT EXISTS (SELECT 1 FROM mcp_oauth_grants g WHERE g.client_id = mcp_oauth_clients.id)`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("forget unused OAuth clients: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_oauth_codes WHERE expires_at < ?`, cutoff); err != nil {
		return 0, fmt.Errorf("forget old OAuth codes: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// RegisterOAuthClient records a new public client (it has no secret; PKCE
// proves it instead).
func (db *DB) RegisterOAuthClient(ctx context.Context, name string, redirectURIs []string) (OAuthClient, error) {
	client := OAuthClient{ID: "gofer-client-" + uuid.NewString(), Name: strings.TrimSpace(name), RedirectURIs: redirectURIs}
	if len(client.Name) > 100 {
		client.Name = client.Name[:100]
	}
	_, err := db.Write().ExecContext(ctx, `INSERT INTO mcp_oauth_clients (id, name, redirect_uris) VALUES (?, ?, ?)`,
		client.ID, client.Name, strings.Join(redirectURIs, "\n"))
	return client, err
}

// OAuthRedirectPlace is where an app's redirect address leads, to show
// and compare: its host for http and https, without the port, which a
// program on the device changes each time, and its scheme, such as
// "cursor:", for an app's own. An address that can't be read is "".
func OAuthRedirectPlace(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" {
		return ""
	}
	if u.Scheme == "http" || u.Scheme == "https" {
		return strings.ToLower(u.Hostname())
	}
	return strings.ToLower(u.Scheme) + ":"
}

// OAuthPlaceAllowedBefore reports whether userID has allowed an app that
// returns to place (OAuthRedirectPlace) before, even one since revoked.
// Apps register again for each connection, so its place, not its ID, tells
// a known app from a new one.
func (db *DB) OAuthPlaceAllowedBefore(ctx context.Context, userID, place string) (bool, error) {
	if place == "" {
		return false, nil
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT DISTINCT c.redirect_uris FROM mcp_oauth_grants g JOIN mcp_oauth_clients c ON c.id = g.client_id
		WHERE g.user_id = ?`, userID)
	if err != nil {
		return false, fmt.Errorf("list allowed apps: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var uris string
		if err := rows.Scan(&uris); err != nil {
			return false, err
		}
		for _, uri := range strings.Split(uris, "\n") {
			if OAuthRedirectPlace(uri) == place {
				return true, nil
			}
		}
	}
	return false, rows.Err()
}

// GetOAuthClient returns a registered client, or ErrOAuthUnknownClient.
func (db *DB) GetOAuthClient(ctx context.Context, id string) (OAuthClient, error) {
	var client OAuthClient
	var uris string
	err := db.Read().QueryRowContext(ctx, `SELECT id, name, redirect_uris FROM mcp_oauth_clients WHERE id = ?`, id).Scan(&client.ID, &client.Name, &uris)
	if errors.Is(err, sql.ErrNoRows) {
		return client, ErrOAuthUnknownClient
	}
	client.RedirectURIs = strings.Split(uris, "\n")
	return client, err
}

// OAuthCode is what an authorization code stands for.
type OAuthCode struct {
	ClientID      string
	UserID        string
	RedirectURI   string
	Scopes        []string
	CodeChallenge string
	Resource      string
	// Mailboxes the user let the client reach; none for all.
	Mailboxes []string
	// AuthVersion is the user's auth_version when they approved the
	// client; the grant keeps it, so a password change in between ends it.
	AuthVersion int64
	// secret is the code's text once it was consumed.
	secret string
}

// CreateOAuthCode stores a new one-use code, given when the person allows
// an app, and returns its text; audit records that they allowed it.
func (db *DB) CreateOAuthCode(ctx context.Context, code OAuthCode, audit MCPAccessAudit) (string, error) {
	secret, err := NewMCPTokenSecret()
	if err != nil {
		return "", err
	}
	secret = "gofer_code_" + strings.TrimPrefix(secret, MCPTokenPrefix)
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
		INSERT INTO mcp_oauth_codes (code_hash, client_id, user_id, redirect_uri, scopes, code_challenge, resource, expires_at, mailboxes, auth_version)
		SELECT ?, ?, id, ?, ?, ?, ?, ?, ?, auth_version FROM users WHERE id = ?`,
		HashMCPToken(secret), code.ClientID, code.RedirectURI, strings.Join(code.Scopes, " "), code.CodeChallenge, code.Resource,
		time.Now().UTC().Add(OAuthCodeLifetime), joinMailboxKeys(code.Mailboxes), code.UserID)
	if err != nil {
		return "", err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return "", fmt.Errorf("save OAuth code: unknown user %q", code.UserID)
	}
	if audit != nil {
		if err := audit(ctx, tx); err != nil {
			return "", fmt.Errorf("record OAuth code: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("save OAuth code: %w", err)
	}
	return secret, nil
}

// ConsumeOAuthCode uses up a code presented by clientID. A code used twice
// revokes what its first use gave, as RFC 6749 section 4.1.2 asks.
func (db *DB) ConsumeOAuthCode(ctx context.Context, secret, clientID string, at time.Time) (OAuthCode, error) {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return OAuthCode{}, err
	}
	defer tx.Rollback()
	var code OAuthCode
	var scopes, grantID, mailboxes string
	var expires time.Time
	var used sql.NullTime
	err = tx.QueryRowContext(ctx, `
		SELECT client_id, user_id, redirect_uri, scopes, code_challenge, resource, expires_at, used_at, grant_id, mailboxes, auth_version
		FROM mcp_oauth_codes WHERE code_hash = ?`, HashMCPToken(secret)).
		Scan(&code.ClientID, &code.UserID, &code.RedirectURI, &scopes, &code.CodeChallenge, &code.Resource, &expires, &used, &grantID, &mailboxes, &code.AuthVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthCode{}, ErrOAuthInvalidGrant
	}
	if err != nil {
		return OAuthCode{}, err
	}
	if used.Valid {
		if grantID != "" {
			_, _ = tx.ExecContext(ctx, `UPDATE mcp_oauth_grants SET revoked_at = CURRENT_TIMESTAMP WHERE id = ? AND revoked_at IS NULL`, grantID)
			_, _ = tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = CURRENT_TIMESTAMP WHERE grant_id = ? AND revoked_at IS NULL`, grantID)
		}
		_ = tx.Commit()
		return OAuthCode{}, ErrOAuthInvalidGrant
	}
	if code.ClientID != clientID || !at.Before(expires) {
		return OAuthCode{}, ErrOAuthInvalidGrant
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_oauth_codes SET used_at = ? WHERE code_hash = ?`, at.UTC(), HashMCPToken(secret)); err != nil {
		return OAuthCode{}, err
	}
	code.Scopes = strings.Fields(scopes)
	code.Mailboxes = splitMailboxKeys(mailboxes)
	code.secret = secret
	// Old codes go once they can no longer be used.
	_, _ = tx.ExecContext(ctx, `DELETE FROM mcp_oauth_codes WHERE expires_at < ?`, at.UTC().Add(-time.Hour))
	return code, tx.Commit()
}

// OAuthTokens are what the token endpoint answers.
type OAuthTokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
	Scopes       []string
	GrantID      string
}

func (db *DB) issueOAuthAccess(ctx context.Context, grantID, clientID, clientName, userID string, scopes, mailboxes []string, authVersion int64, at time.Time) (string, error) {
	expires := at.UTC().Add(OAuthAccessLifetime)
	_, secret, err := db.CreateMCPToken(ctx, MCPTokenInput{UserID: userID, Name: clientName, Scopes: scopes, Mailboxes: mailboxes, Kind: "oauth", ClientID: clientID, GrantID: grantID, AuthVersion: authVersion, ExpiresAt: &expires})
	return secret, err
}

// CreateOAuthGrantFromCode records the grant a consumed code is traded for,
// and remembers it on the code, so that the code coming again revokes it.
func (db *DB) CreateOAuthGrantFromCode(ctx context.Context, client OAuthClient, code OAuthCode, at time.Time) (OAuthTokens, error) {
	tokens, err := db.createOAuthGrant(ctx, client, code.UserID, code.Scopes, code.Mailboxes, code.AuthVersion, at)
	if err != nil {
		return tokens, err
	}
	if code.secret != "" {
		_, _ = db.Write().ExecContext(ctx, `UPDATE mcp_oauth_codes SET grant_id = ? WHERE code_hash = ?`, tokens.GrantID, HashMCPToken(code.secret))
	}
	return tokens, nil
}

// createOAuthGrant records a user's approval, given under authVersion, and
// issues its first tokens.
func (db *DB) createOAuthGrant(ctx context.Context, client OAuthClient, userID string, scopes, mailboxes []string, authVersion int64, at time.Time) (OAuthTokens, error) {
	refresh, err := NewMCPTokenSecret()
	if err != nil {
		return OAuthTokens{}, err
	}
	refresh = "gofer_refresh_" + strings.TrimPrefix(refresh, MCPTokenPrefix)
	grantID := uuid.NewString()
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO mcp_oauth_grants (id, client_id, user_id, scopes, mailboxes, auth_version, refresh_hash, refresh_expires_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		grantID, client.ID, userID, strings.Join(scopes, " "), joinMailboxKeys(mailboxes), authVersion, HashMCPToken(refresh), at.UTC().Add(OAuthRefreshLifetime), at.UTC()); err != nil {
		return OAuthTokens{}, err
	}
	access, err := db.issueOAuthAccess(ctx, grantID, client.ID, client.Name, userID, scopes, mailboxes, authVersion, at)
	if err != nil {
		return OAuthTokens{}, err
	}
	return OAuthTokens{AccessToken: access, RefreshToken: refresh, ExpiresIn: int(OAuthAccessLifetime.Seconds()), Scopes: scopes, GrantID: grantID}, nil
}

// RefreshOAuthGrant trades a refresh token for a new access token and a new
// refresh token; the old refresh token stops working. A grant given before
// the user's password was last changed or reset is ErrOAuthInvalidGrant.
func (db *DB) RefreshOAuthGrant(ctx context.Context, refresh, clientID string, at time.Time) (OAuthTokens, error) {
	hash := HashMCPToken(refresh)
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return OAuthTokens{}, err
	}
	defer tx.Rollback()
	var grantID, userID, scopes, mailboxes string
	var authVersion int64
	var signedOut bool
	var expires time.Time
	var revoked sql.NullTime
	err = tx.QueryRowContext(ctx, `
		SELECT g.id, g.user_id, g.scopes, g.mailboxes, g.auth_version, g.auth_version != u.auth_version, g.refresh_expires_at, g.revoked_at
		FROM mcp_oauth_grants g JOIN users u ON u.id = g.user_id
		WHERE g.refresh_hash = ? AND g.client_id = ?`, hash, clientID).Scan(&grantID, &userID, &scopes, &mailboxes, &authVersion, &signedOut, &expires, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthTokens{}, db.endGrantOfSpentRefresh(ctx, tx, hash, clientID, at)
	}
	if err != nil {
		return OAuthTokens{}, err
	}
	if revoked.Valid || signedOut || !at.Before(expires) {
		return OAuthTokens{}, ErrOAuthInvalidGrant
	}
	client, err := db.GetOAuthClient(ctx, clientID)
	if err != nil {
		return OAuthTokens{}, err
	}
	next, err := NewMCPTokenSecret()
	if err != nil {
		return OAuthTokens{}, err
	}
	next = "gofer_refresh_" + strings.TrimPrefix(next, MCPTokenPrefix)
	result, err := tx.ExecContext(ctx, `
		UPDATE mcp_oauth_grants SET refresh_hash = ?, refresh_expires_at = ?, last_used_at = ?
		WHERE id = ? AND refresh_hash = ? AND revoked_at IS NULL`,
		HashMCPToken(next), at.UTC().Add(OAuthRefreshLifetime), at.UTC(), grantID, hash)
	if err != nil {
		return OAuthTokens{}, err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return OAuthTokens{}, ErrOAuthInvalidGrant
	}
	// The replaced token is remembered while it could still have worked,
	// so a copy of it is caught.
	if _, err := tx.ExecContext(ctx, `INSERT INTO mcp_oauth_spent_refresh (refresh_hash, grant_id, spent_at) VALUES (?, ?, ?)`, hash, grantID, at.UTC()); err != nil {
		return OAuthTokens{}, fmt.Errorf("remember the replaced refresh token: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM mcp_oauth_spent_refresh WHERE grant_id = ? AND spent_at < ?`, grantID, at.UTC().Add(-OAuthRefreshLifetime)); err != nil {
		return OAuthTokens{}, fmt.Errorf("forget old refresh tokens: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return OAuthTokens{}, err
	}
	list := strings.Fields(scopes)
	access, err := db.issueOAuthAccess(ctx, grantID, client.ID, client.Name, userID, list, splitMailboxKeys(mailboxes), authVersion, at)
	if err != nil {
		return OAuthTokens{}, err
	}
	// Access tokens of the grant that have expired go.
	_, _ = db.Write().ExecContext(ctx, `DELETE FROM mcp_tokens WHERE grant_id = ? AND expires_at < ?`, grantID, at.UTC().Add(-24*time.Hour))
	return OAuthTokens{AccessToken: access, RefreshToken: next, ExpiresIn: int(OAuthAccessLifetime.Seconds()), Scopes: list, GrantID: grantID}, nil
}

// endGrantOfSpentRefresh handles a refresh token that is no grant's current
// one. One the grant already replaced was copied, by whoever presents it now
// or by whoever presented it first, so the grant and its access tokens end
// and the result is ErrOAuthRefreshReused. Any other is ErrOAuthInvalidGrant.
func (db *DB) endGrantOfSpentRefresh(ctx context.Context, tx *sql.Tx, hash, clientID string, at time.Time) error {
	var grantID string
	err := tx.QueryRowContext(ctx, `
		SELECT s.grant_id FROM mcp_oauth_spent_refresh s JOIN mcp_oauth_grants g ON g.id = s.grant_id
		WHERE s.refresh_hash = ? AND g.client_id = ?`, hash, clientID).Scan(&grantID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrOAuthInvalidGrant
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_oauth_grants SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, at.UTC(), grantID); err != nil {
		return fmt.Errorf("end the grant of a reused refresh token: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = ? WHERE grant_id = ? AND revoked_at IS NULL`, at.UTC(), grantID); err != nil {
		return fmt.Errorf("end the grant of a reused refresh token: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return ErrOAuthRefreshReused
}

// RevokeOAuthToken ends the grant an access or refresh token belongs to, as
// presented by clientID (RFC 7009). An unknown token is not an error.
func (db *DB) RevokeOAuthToken(ctx context.Context, token, clientID string) error {
	hash := HashMCPToken(token)
	var grantID string
	err := db.Read().QueryRowContext(ctx, `SELECT id FROM mcp_oauth_grants WHERE refresh_hash = ? AND client_id = ?`, hash, clientID).Scan(&grantID)
	if errors.Is(err, sql.ErrNoRows) {
		err = db.Read().QueryRowContext(ctx, `SELECT grant_id FROM mcp_tokens WHERE token_hash = ? AND client_id = ? AND grant_id != ''`, hash, clientID).Scan(&grantID)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return db.revokeOAuthGrant(ctx, grantID)
}

func (db *DB) revokeOAuthGrant(ctx context.Context, grantID string) error {
	if _, err := db.Write().ExecContext(ctx, `UPDATE mcp_oauth_grants SET revoked_at = CURRENT_TIMESTAMP WHERE id = ? AND revoked_at IS NULL`, grantID); err != nil {
		return err
	}
	_, err := db.Write().ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = CURRENT_TIMESTAMP WHERE grant_id = ? AND revoked_at IS NULL`, grantID)
	return err
}

// OAuthGrant is an app a user let in.
type OAuthGrant struct {
	ID         string
	ClientName string
	Scopes     []string
	Mailboxes  []string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// ListOAuthGrants returns the user's apps still let in, newest first:
// not those revoked, expired, or given before the user's password was last
// changed or reset.
func (db *DB) ListOAuthGrants(ctx context.Context, userID string) ([]OAuthGrant, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT g.id, c.name, g.scopes, g.mailboxes, g.created_at,
		       (SELECT MAX(t.last_used_at) FROM mcp_tokens t WHERE t.grant_id = g.id)
		FROM mcp_oauth_grants g JOIN mcp_oauth_clients c ON c.id = g.client_id JOIN users u ON u.id = g.user_id
		WHERE g.user_id = ? AND g.revoked_at IS NULL AND g.refresh_expires_at > ? AND g.auth_version = u.auth_version
		ORDER BY g.created_at DESC`, userID, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OAuthGrant
	for rows.Next() {
		var g OAuthGrant
		var scopes, mailboxes string
		var used sql.NullString
		if err := rows.Scan(&g.ID, &g.ClientName, &scopes, &mailboxes, &g.CreatedAt, &used); err != nil {
			return nil, err
		}
		g.Scopes = strings.Fields(scopes)
		g.Mailboxes = splitMailboxKeys(mailboxes)
		if used.Valid {
			for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999-07:00", "2006-01-02 15:04:05"} {
				if t, err := time.Parse(layout, used.String); err == nil {
					g.LastUsedAt = &t
					break
				}
			}
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// RevokeOAuthGrant ends one of the user's grants and the tokens it gave,
// recorded by audit. A grant that isn't theirs, or is already revoked, is
// sql.ErrNoRows, and nothing is recorded.
func (db *DB) RevokeOAuthGrant(ctx context.Context, userID, grantID string, audit MCPAccessAudit) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE mcp_oauth_grants SET revoked_at = CURRENT_TIMESTAMP WHERE id = ? AND user_id = ? AND revoked_at IS NULL`, grantID, userID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = CURRENT_TIMESTAMP WHERE grant_id = ? AND revoked_at IS NULL`, grantID); err != nil {
		return err
	}
	if audit != nil {
		if err := audit(ctx, tx); err != nil {
			return fmt.Errorf("record OAuth grant revoke: %w", err)
		}
	}
	return tx.Commit()
}
