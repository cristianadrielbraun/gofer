package handler

import (
	"database/sql"
	"testing"
)

// giveAdministratorsRoles makes every administrator without a role a super
// administrator, as setup and invitations do, for fixtures that insert
// administrators directly.
func giveAdministratorsRoles(t testing.TB, db *sql.DB) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `
		INSERT INTO admin_role_assignments (user_id, role, scope, updated_at)
		SELECT id, 'super_admin', 'everyone', CURRENT_TIMESTAMP FROM users
		WHERE user_type = 'management'
		  AND NOT EXISTS (SELECT 1 FROM admin_role_assignments a WHERE a.user_id = users.id)`); err != nil {
		t.Fatalf("give administrators their role: %v", err)
	}
}
