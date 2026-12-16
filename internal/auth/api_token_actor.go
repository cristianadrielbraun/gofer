package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// A request made with an API token acts as the token's service account,
// with the token's ID on its context (WithAPIToken). Permission checks see
// it there: the token must still be good when the change is made, in the
// change's own transaction, and stands in for the recent verification a
// session would need, since there's no session and the token is the
// credential. The audit log names the token.

type apiTokenKey struct{}

// WithAPIToken returns ctx for changes made with the API token tokenID.
// Only the code that checked the token (AuthenticateAPIToken) should call
// it.
func WithAPIToken(ctx context.Context, tokenID string) context.Context {
	return context.WithValue(ctx, apiTokenKey{}, strings.TrimSpace(tokenID))
}

// apiTokenFrom is the API token a request was made with, or "".
func apiTokenFrom(ctx context.Context) string {
	tokenID, _ := ctx.Value(apiTokenKey{}).(string)
	return tokenID
}

// hasSessionOrToken reports whether a change says how it was asked for:
// from a console session, which may need a recent verification, or with an
// API token. Changes to people refuse one with neither before they start.
func hasSessionOrToken(ctx context.Context, actorSessionID string) bool {
	return actorSessionID != "" || apiTokenFrom(ctx) != ""
}

// requireAPIToken checks, in tx, that the token tokenID still lets the
// service account serviceAccountID act: not revoked or expired, and the
// account still active. Otherwise it's ErrAPITokenInvalid.
func requireAPIToken(ctx context.Context, tx *sql.Tx, serviceAccountID, tokenID string, now time.Time) error {
	var found int
	err := tx.QueryRowContext(ctx, `
		SELECT 1
		FROM api_tokens token
		JOIN service_accounts account ON account.user_id = token.service_account_id
		JOIN users ON users.id = account.user_id
		WHERE token.id = ? AND token.service_account_id = ?
		  AND token.revoked_at IS NULL AND (token.expires_at IS NULL OR token.expires_at > ?)
		  AND users.status = 'active'`, tokenID, serviceAccountID, now).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAPITokenInvalid
	}
	if err != nil {
		return fmt.Errorf("check the API token: %w", err)
	}
	return nil
}
