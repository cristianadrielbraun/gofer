package storage

import (
	"database/sql"
	"fmt"
)

// adminRoleTablesSQL holds each administrator's role, and the groups their
// role is limited to when it doesn't cover everyone. One role per
// administrator; the role is a key that internal/authz defines.
const adminRoleTablesSQL = `
CREATE TABLE IF NOT EXISTS admin_role_assignments (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    role TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT 'everyone' CHECK (scope IN ('everyone', 'groups')),
    updated_at DATETIME NOT NULL,
    updated_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS admin_role_scope_groups (
    user_id TEXT NOT NULL REFERENCES admin_role_assignments(user_id) ON DELETE CASCADE,
    group_id TEXT NOT NULL REFERENCES directory_groups(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, group_id)
);
CREATE INDEX IF NOT EXISTS admin_role_scope_groups_group ON admin_role_scope_groups(group_id);
`

// backfillSuperAdministratorsSQL makes every administrator without a role a
// super administrator for everyone, which is what every administrator could
// do before roles existed.
const backfillSuperAdministratorsSQL = `
INSERT INTO admin_role_assignments (user_id, role, scope, updated_at, updated_by)
SELECT id, 'super_admin', 'everyone', CURRENT_TIMESTAMP, ''
FROM users
WHERE user_type = 'management'
  AND NOT EXISTS (SELECT 1 FROM admin_role_assignments assignment WHERE assignment.user_id = users.id)
`

// migrateV158ToV159 adds administrator roles. Every administrator there is
// becomes a super administrator, so nothing changes for them.
func migrateV158ToV159(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 159 {
		return nil
	}
	if _, err := tx.Exec(adminRoleTablesSQL); err != nil {
		return fmt.Errorf("create the administrator roles: %w", err)
	}
	// Some very old databases kept no kinds of people, and so have no
	// administrators to keep.
	var hasKinds bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('users') WHERE name = 'user_type')`).Scan(&hasKinds); err != nil {
		return err
	}
	if hasKinds {
		if _, err := tx.Exec(backfillSuperAdministratorsSQL); err != nil {
			return fmt.Errorf("make the administrators super administrators: %w", err)
		}
	}
	if err := markSchemaVersion(tx, 159); err != nil {
		return err
	}
	return tx.Commit()
}
