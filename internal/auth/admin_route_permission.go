package auth

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// CheckAdministratorPermission returns the role of the administrator with
// actorUserID, and authz.ErrForbidden when it doesn't include permission.
// It's for the console's pages and actions, before they start: it doesn't
// ask for a recent verification, which the changes themselves ask for. A
// refusal is noted for the audit log (see WithDeniedAttempts).
func (m *Manager) CheckAdministratorPermission(ctx context.Context, actorUserID, actorSessionID string, permission authz.Permission) (authz.Role, error) {
	actorUserID = strings.TrimSpace(actorUserID)
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", fmt.Errorf("begin administrator permission check: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	role, err := authz.ActiveRole(ctx, tx, actorUserID)
	if err != nil {
		return "", fmt.Errorf("read administrator role: %w", err)
	}
	if err := authz.Require(ctx, tx, actorUserID, permission); err != nil {
		noteDeniedAttempt(ctx, actorUserID, strings.TrimSpace(actorSessionID), permission, err)
		return role, err
	}
	return role, nil
}
