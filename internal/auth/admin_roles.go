package auth

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// assignAdministratorRole gives the administrator with userID role, for
// everyone, replacing any role they had. by is who decided it, or "" for
// Gofer itself.
func assignAdministratorRole(ctx context.Context, tx *sql.Tx, userID string, role authz.Role, by string, now time.Time) error {
	if !authz.ValidRole(role) {
		return fmt.Errorf("unknown administrator role %q", role)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO admin_role_assignments (user_id, role, scope, updated_at, updated_by)
		VALUES (?, ?, 'everyone', ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			role = excluded.role, scope = excluded.scope,
			updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		userID, string(role), now.UTC(), by,
	); err != nil {
		return fmt.Errorf("assign administrator role: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM admin_role_scope_groups WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("clear administrator scope: %w", err)
	}
	return nil
}

// requireAnotherSuperAdministrator refuses with ErrLastActiveAdmin when
// the administrator with userID is a super administrator and no other
// active one could still sign in, since only a super administrator can
// manage administrators. An administrator who hasn't set up two-factor
// authentication yet can't sign in, so they don't count.
func requireAnotherSuperAdministrator(ctx context.Context, tx *sql.Tx, userID string) error {
	var role string
	err := tx.QueryRowContext(ctx, `SELECT role FROM admin_role_assignments WHERE user_id = ?`, userID).Scan(&role)
	if err == sql.ErrNoRows || (err == nil && authz.Role(role) != authz.RoleSuperAdmin) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read administrator role: %w", err)
	}
	var others int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM users
		JOIN admin_role_assignments assignment ON assignment.user_id = users.id AND assignment.role = ?
		WHERE users.id != ? AND users.user_type = 'management' AND users.is_admin = 1 AND users.status = 'active'
		  AND EXISTS (SELECT 1 FROM totp_credentials t WHERE t.user_id = users.id AND t.enabled = 1 AND t.revoked_at IS NULL)`,
		string(authz.RoleSuperAdmin), userID,
	).Scan(&others); err != nil {
		return fmt.Errorf("count other active super administrators: %w", err)
	}
	if others == 0 {
		return ErrLastActiveAdmin
	}
	return nil
}
