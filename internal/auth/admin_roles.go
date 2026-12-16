package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/directory"
)

// Errors from changing an administrator's role.
var (
	// ErrAdministratorRoleTargetInvalid: only another administrator, not
	// being deleted, has a role to change.
	ErrAdministratorRoleTargetInvalid = errors.New("administrator role target is invalid")
	// ErrAdministratorRoleInvalid: the role isn't one of the six.
	ErrAdministratorRoleInvalid = errors.New("the administrator role is invalid")
	// ErrAdministratorRoleNotScopable: the role looks after the whole
	// instance, so it can't be limited to some groups.
	ErrAdministratorRoleNotScopable = errors.New("this administrator role is for everyone only")
)

// AdministratorRole is an administrator's role, over everyone or over the
// people in Groups.
type AdministratorRole struct {
	Role   authz.Role
	Scope  authz.Scope
	Groups []GroupRef
}

// assignAdministratorRole gives the administrator with userID role, for
// everyone, replacing any role they had. by is who decided it, or "" for
// Gofer itself.
func assignAdministratorRole(ctx context.Context, tx *sql.Tx, userID string, role authz.Role, by string, now time.Time) error {
	return setAdministratorRoleTx(ctx, tx, userID, role, nil, by, now)
}

// setAdministratorRoleTx gives the administrator with userID role, over
// the people in groupIDs, or everyone when there are none, replacing what
// they had. A role that looks after the whole instance can't be limited to
// groups, and a group that doesn't exist is directory.ErrNotFound.
func setAdministratorRoleTx(ctx context.Context, tx *sql.Tx, userID string, role authz.Role, groupIDs []string, by string, now time.Time) error {
	if !authz.ValidRole(role) {
		return ErrAdministratorRoleInvalid
	}
	groupIDs = uniqueNonEmpty(groupIDs)
	scope := authz.ScopeEveryone
	if len(groupIDs) > 0 {
		if !authz.RoleScopable(role) {
			return ErrAdministratorRoleNotScopable
		}
		scope = authz.ScopeGroups
	}
	for _, groupID := range groupIDs {
		if _, err := directory.Get(ctx, tx, groupID); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO admin_role_assignments (user_id, role, scope, updated_at, updated_by)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET
			role = excluded.role, scope = excluded.scope,
			updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		userID, string(role), string(scope), now.UTC(), by,
	); err != nil {
		return fmt.Errorf("assign administrator role: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM admin_role_scope_groups WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("clear administrator scope: %w", err)
	}
	for _, groupID := range groupIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO admin_role_scope_groups (user_id, group_id) VALUES (?, ?)`, userID, groupID); err != nil {
			return fmt.Errorf("limit administrator to a group: %w", err)
		}
	}
	return nil
}

// uniqueNonEmpty is values without blanks or repeats, in order.
func uniqueNonEmpty(values []string) []string {
	seen := map[string]bool{}
	var unique []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			unique = append(unique, value)
		}
	}
	return unique
}

// readAdministratorRole is the role of the administrator with userID, with
// their groups by name, or a zero AdministratorRole when they have none.
func readAdministratorRole(ctx context.Context, tx *sql.Tx, userID string) (AdministratorRole, error) {
	roles, err := readAdministratorRoles(ctx, tx, userID)
	return roles[userID], err
}

// readAdministratorRoles reads every administrator's role, or only
// userID's when it's given.
func readAdministratorRoles(ctx context.Context, tx *sql.Tx, userID string) (map[string]AdministratorRole, error) {
	roles := map[string]AdministratorRole{}
	rows, err := tx.QueryContext(ctx, `
		SELECT assignment.user_id, assignment.role, assignment.scope, COALESCE(g.id, ''), COALESCE(g.name, '')
		FROM admin_role_assignments assignment
		LEFT JOIN admin_role_scope_groups chosen ON chosen.user_id = assignment.user_id
		LEFT JOIN directory_groups g ON g.id = chosen.group_id
		WHERE ? = '' OR assignment.user_id = ?
		ORDER BY assignment.user_id, g.name_normalized, g.id`, userID, userID)
	if err != nil {
		return nil, fmt.Errorf("read administrator roles: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, role, scope, groupID, groupName string
		if err := rows.Scan(&id, &role, &scope, &groupID, &groupName); err != nil {
			return nil, fmt.Errorf("read an administrator role: %w", err)
		}
		found := roles[id]
		found.Role, found.Scope = authz.Role(role), authz.Scope(scope)
		if groupID != "" {
			found.Groups = append(found.Groups, GroupRef{ID: groupID, Name: groupName})
		}
		roles[id] = found
	}
	return roles, rows.Err()
}

// AdministratorRoles returns every administrator's role and the groups it's
// limited to, by user ID, to an administrator who may see administrators.
func (m *Manager) AdministratorRoles(ctx context.Context, actorUserID string) (map[string]AdministratorRole, error) {
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin administrator roles: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := authz.Require(ctx, tx, strings.TrimSpace(actorUserID), authz.AdminsRead); err != nil {
		return nil, err
	}
	return readAdministratorRoles(ctx, tx, "")
}

// SetAdministratorRoleOptions changes another administrator's role, over
// the people in GroupIDs, or everyone when there are none.
type SetAdministratorRoleOptions struct {
	ActorUserID    string
	ActorSessionID string
	TargetUserID   string
	Role           authz.Role
	GroupIDs       []string
}

// SetAdministratorRole changes another administrator's role and whose
// people it covers, for a Super administrator whose session verified
// recently. Nobody changes their own role, and the last active Super
// administrator who can sign in stays one (ErrLastActiveAdmin). A change
// that changes nothing isn't recorded.
func (m *Manager) SetAdministratorRole(ctx context.Context, options SetAdministratorRoleOptions) error {
	actorUserID := strings.TrimSpace(options.ActorUserID)
	actorSessionID := strings.TrimSpace(options.ActorSessionID)
	targetUserID := strings.TrimSpace(options.TargetUserID)
	if actorUserID == "" {
		return ErrAdministratorRequired
	}
	if actorSessionID == "" {
		return ErrRecentStepUpRequired
	}
	now := m.clock.Now().UTC()
	return m.runSecurityTransition(ctx, SecurityTransitionPolicyChange, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now); err != nil {
			return err
		}
		if targetUserID == "" || targetUserID == actorUserID {
			return ErrAdministratorRoleTargetInvalid
		}
		var username string
		var deletionPending int
		err := tx.QueryRowContext(ctx, `
			SELECT username, deletion_pending FROM users
			WHERE id = ? AND user_type = 'management' AND is_admin = 1`, targetUserID).Scan(&username, &deletionPending)
		if errors.Is(err, sql.ErrNoRows) || deletionPending != 0 {
			return ErrAdministratorRoleTargetInvalid
		}
		if err != nil {
			return fmt.Errorf("read administrator role target: %w", err)
		}
		if options.Role == authz.RoleSuperAdmin {
			if service, err := isServiceAccount(ctx, tx, targetUserID); err != nil {
				return err
			} else if service {
				return ErrServiceAccountRoleInvalid
			}
		}
		before, err := readAdministratorRole(ctx, tx, targetUserID)
		if err != nil {
			return err
		}
		if before.Role == authz.RoleSuperAdmin && options.Role != authz.RoleSuperAdmin {
			if err := requireAnotherSuperAdministrator(ctx, tx, targetUserID); err != nil {
				return err
			}
		}
		if err := setAdministratorRoleTx(ctx, tx, targetUserID, options.Role, options.GroupIDs, actorUserID, now); err != nil {
			return err
		}
		after, err := readAdministratorRole(ctx, tx, targetUserID)
		if err != nil {
			return err
		}
		changes := map[string]audit.Change{}
		if before.Role != after.Role {
			changes["role"] = audit.Change{From: string(before.Role), To: string(after.Role)}
		}
		if from, to := groupNames(before.Groups), groupNames(after.Groups); strings.Join(from, "\x00") != strings.Join(to, "\x00") {
			changes["groups"] = audit.Change{From: from, To: to}
		}
		if len(changes) == 0 {
			return nil
		}
		return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action:  "user.administrator_role_changed",
			Target:  audit.Target{Kind: auditTargetUser, ID: targetUserID, Label: username},
			Changes: changes,
		})
	})
}

// groupNames is groups by name, or an empty list for none.
func groupNames(groups []GroupRef) []string {
	names := make([]string, len(groups))
	for i, group := range groups {
		names[i] = group.Name
	}
	return names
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
