// Package authz decides what an administrator may do. Every check that an
// administrative change makes goes through here. Each administrator has one
// role, and the role decides which permissions they have.
//
// It reads the central tables with plain SQL and imports nothing of Gofer's,
// so auth can call it inside its own transactions.
package authz

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Permission names one thing an administrator may do.
type Permission string

const (
	// UsersRead lists people and their sign-in state.
	UsersRead Permission = "users.read"
	// UsersInvite creates, rotates and revokes invitations.
	UsersInvite Permission = "users.invite"
	// UsersAccess enables and disables people, and signs them out.
	UsersAccess Permission = "users.access"
	// UsersCredentials issues password-reset tokens and requires password
	// changes.
	UsersCredentials Permission = "users.credentials"
	// UsersMFAPolicy requires or clears two-step sign-in for one person.
	UsersMFAPolicy Permission = "users.mfa_policy"
	// UsersDelete deletes people and their local data.
	UsersDelete Permission = "users.delete"
	// UsersExport downloads the people list.
	UsersExport Permission = "users.export"
	// GroupsRead lists groups and who is in them.
	GroupsRead Permission = "groups.read"
	// GroupsManage creates, renames and deletes groups, and changes who is
	// in them.
	GroupsManage Permission = "groups.manage"
	// GroupsMembers adds people to groups and takes them out.
	GroupsMembers Permission = "groups.members"
	// PoliciesRead shows the policies and the settings they decide.
	PoliciesRead Permission = "policies.read"
	// PoliciesManage creates, renames, orders and deletes policies, assigns
	// them, and changes their settings outside the security category.
	PoliciesManage Permission = "policies.manage"
	// PoliciesManageSecurity changes security settings on a policy, and
	// assigns a policy that sets any, since that changes how people sign
	// in and what their mailboxes may reach.
	PoliciesManageSecurity Permission = "policies.manage_security"
	// InstancePolicy changes instance-wide sign-in rules.
	InstancePolicy Permission = "instance.policy"
	// SecurityRead shows mail security settings.
	SecurityRead Permission = "security.read"
	// SecurityChange changes mail security: exceptions, proxies and the
	// allowed mail lists.
	SecurityChange Permission = "security.change"
	// ActivityRead shows sign-in and security activity.
	ActivityRead Permission = "activity.read"
	// ActivityRetention sets how long activity is kept.
	ActivityRetention Permission = "activity.retention"
	// ActivityExport downloads the administration audit log.
	ActivityExport Permission = "activity.export"
	// AdminsRead shows the administrators and their roles.
	AdminsRead Permission = "admins.read"
	// AdminsManage invites administrators, changes their roles and
	// disables them.
	AdminsManage Permission = "admins.manage"
	// DiagnosticsRead shows the system diagnostics pages.
	DiagnosticsRead Permission = "diagnostics.read"
	// DiagnosticsOperate runs the diagnostics pages' rechecks and
	// backfills.
	DiagnosticsOperate Permission = "diagnostics.operate"
	// OverviewRead shows the console's Overview.
	OverviewRead Permission = "overview.read"
)

// Spec describes a permission.
type Spec struct {
	// StepUp says using the permission needs a session that verified
	// recently with a passkey or authenticator app.
	StepUp bool
}

var catalog = map[Permission]Spec{
	UsersRead:              {},
	UsersInvite:            {StepUp: true},
	UsersAccess:            {StepUp: true},
	UsersCredentials:       {StepUp: true},
	UsersMFAPolicy:         {StepUp: true},
	UsersDelete:            {StepUp: true},
	UsersExport:            {StepUp: true},
	GroupsRead:             {},
	GroupsManage:           {StepUp: true},
	GroupsMembers:          {StepUp: true},
	PoliciesRead:           {},
	PoliciesManage:         {StepUp: true},
	PoliciesManageSecurity: {StepUp: true},
	InstancePolicy:         {StepUp: true},
	SecurityRead:           {},
	SecurityChange:         {StepUp: true},
	ActivityRead:           {StepUp: true},
	ActivityRetention:      {StepUp: true},
	ActivityExport:         {StepUp: true},
	DiagnosticsRead:        {},
	DiagnosticsOperate:     {},
	OverviewRead:           {},
	AdminsRead:             {},
	AdminsManage:           {StepUp: true},
}

// Role is what an administrator is allowed to do, as a whole. Each
// administrator has exactly one.
type Role string

const (
	// RoleSuperAdmin may do everything, and is the only role that manages
	// administrators.
	RoleSuperAdmin Role = "super_admin"
	// RoleSecurityAdmin looks after sign-in and mail security, policies and
	// activity, and people's credentials and two-factor requirements.
	RoleSecurityAdmin Role = "security_admin"
	// RoleUserAdmin looks after people and groups.
	RoleUserAdmin Role = "user_admin"
	// RoleHelpDesk helps people get back in: resets passwords, signs out
	// sessions, disables and enables.
	RoleHelpDesk Role = "help_desk"
	// RoleAuditor sees everything and changes nothing, and may export the
	// activity.
	RoleAuditor Role = "auditor"
	// RoleOperator looks after the diagnostics pages.
	RoleOperator Role = "operator"
)

// roles lists every role in the order people see them, with what each may
// do. RoleSuperAdmin has every permission and isn't listed here.
var roles = []struct {
	role        Role
	permissions []Permission
}{
	{RoleSuperAdmin, nil},
	{RoleSecurityAdmin, append(readPermissions(),
		PoliciesManage, PoliciesManageSecurity, SecurityChange, InstancePolicy,
		ActivityRetention, ActivityExport, UsersMFAPolicy, UsersCredentials, UsersAccess,
	)},
	{RoleUserAdmin, []Permission{
		UsersRead, UsersInvite, UsersAccess, UsersCredentials, UsersMFAPolicy, UsersDelete, UsersExport,
		GroupsRead, GroupsManage, GroupsMembers, PoliciesRead, ActivityRead, OverviewRead,
	}},
	{RoleHelpDesk, []Permission{UsersRead, UsersCredentials, UsersAccess, GroupsRead, ActivityRead, OverviewRead}},
	{RoleAuditor, append(readPermissions(), ActivityExport)},
	{RoleOperator, []Permission{DiagnosticsRead, DiagnosticsOperate, ActivityRead, OverviewRead}},
}

// readPermissions is every permission that only shows something.
func readPermissions() []Permission {
	return []Permission{
		UsersRead, GroupsRead, PoliciesRead, SecurityRead, ActivityRead, AdminsRead, DiagnosticsRead, OverviewRead,
	}
}

// Roles lists every role, in the order people see them.
func Roles() []Role {
	list := make([]Role, 0, len(roles))
	for _, entry := range roles {
		list = append(list, entry.role)
	}
	return list
}

// ValidRole reports whether role is one of the built-in roles.
func ValidRole(role Role) bool {
	for _, entry := range roles {
		if entry.role == role {
			return true
		}
	}
	return false
}

// RoleAllows reports whether role includes permission. An unknown role or
// permission allows nothing.
func RoleAllows(role Role, permission Permission) bool {
	if _, ok := catalog[permission]; !ok {
		return false
	}
	if role == RoleSuperAdmin {
		return true
	}
	for _, entry := range roles {
		if entry.role != role {
			continue
		}
		for _, allowed := range entry.permissions {
			if allowed == permission {
				return true
			}
		}
	}
	return false
}

// RolePermissions lists what role may do, sorted.
func RolePermissions(role Role) []Permission {
	var list []Permission
	for _, permission := range All() {
		if RoleAllows(role, permission) {
			list = append(list, permission)
		}
	}
	return list
}

// ErrForbidden means the person may not use the permission.
var ErrForbidden = errors.New("active administrator required")

// Lookup returns permission's description, and whether it exists.
func Lookup(permission Permission) (Spec, bool) {
	spec, ok := catalog[permission]
	return spec, ok
}

// NeedsStepUp reports whether permission needs a recently verified
// session. Unknown permissions do, so a mistake fails closed.
func NeedsStepUp(permission Permission) bool {
	spec, ok := catalog[permission]
	return !ok || spec.StepUp
}

// All lists every permission, sorted.
func All() []Permission {
	permissions := make([]Permission, 0, len(catalog))
	for permission := range catalog {
		permissions = append(permissions, permission)
	}
	sort.Slice(permissions, func(i, j int) bool { return permissions[i] < permissions[j] })
	return permissions
}

// Querier is what Require reads with: a transaction or a database.
type Querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Require checks that the person with userID may use permission: they must
// be an active management administrator whose role includes it, and whose
// scope is everyone when the permission acts on the whole instance. Inside a
// transaction, pass the transaction, so the answer holds for the change it
// guards. An administrator without a role may do nothing, so a mistake fails
// closed.
func Require(ctx context.Context, q Querier, userID string, permission Permission) error {
	if _, ok := catalog[permission]; !ok {
		return fmt.Errorf("authz: unknown permission %q", permission)
	}
	role, err := ActiveRole(ctx, q, userID)
	if err != nil {
		return fmt.Errorf("authz: check %s for administrator: %w", permission, err)
	}
	if !RoleAllows(role, permission) {
		return ErrForbidden
	}
	if everyoneOnly[permission] {
		scope, err := ActiveScope(ctx, q, userID)
		if err != nil {
			return fmt.Errorf("authz: check %s for administrator: %w", permission, err)
		}
		if scope != ScopeEveryone {
			return ErrForbidden
		}
	}
	return nil
}

// everyoneOnly are the permissions that act on the whole instance rather
// than on people, so an administrator limited to some groups can't use
// them, whatever their role.
var everyoneOnly = map[Permission]bool{
	SecurityRead: true, SecurityChange: true, InstancePolicy: true,
	PoliciesManage: true, PoliciesManageSecurity: true,
	AdminsRead: true, AdminsManage: true, ActivityRetention: true,
	DiagnosticsRead: true, DiagnosticsOperate: true, GroupsManage: true,
}

// EveryoneOnly reports whether permission acts on the whole instance, so
// only administrators whose scope is everyone may use it.
func EveryoneOnly(permission Permission) bool {
	return everyoneOnly[permission]
}

// Scope is whose people an administrator's role applies to: everyone, or
// the people in the groups chosen for them.
type Scope string

const (
	ScopeEveryone Scope = "everyone"
	ScopeGroups   Scope = "groups"
)

// ActiveScope returns the scope of the active management administrator
// with userID, or "" when they aren't one or have no role.
func ActiveScope(ctx context.Context, q Querier, userID string) (Scope, error) {
	var scope string
	err := q.QueryRowContext(ctx, `
		SELECT assignment.scope
		FROM users
		JOIN admin_role_assignments assignment ON assignment.user_id = users.id
		WHERE users.id = ? AND users.status = 'active' AND users.user_type = 'management' AND users.is_admin = 1`,
		strings.TrimSpace(userID)).Scan(&scope)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return Scope(scope), nil
}

// PeopleInScope is an SQL condition that holds when the person whose ID is
// in column is someone the administrator bound to :scope_actor may act on:
// anyone, when their scope is everyone, or else someone in one of their
// groups. Administrators are in no group, so a group scope never reaches
// them. Pass ScopeActor(userID) with the query's arguments.
func PeopleInScope(column string) string {
	return `(EXISTS(SELECT 1 FROM admin_role_assignments scope_assignment
			WHERE scope_assignment.user_id = :scope_actor AND scope_assignment.scope = 'everyone')
		OR ` + column + ` IN (SELECT scope_member.user_id FROM directory_group_members scope_member
			JOIN admin_role_scope_groups scope_group ON scope_group.group_id = scope_member.group_id
			WHERE scope_group.user_id = :scope_actor))`
}

// GroupsInScope is, like PeopleInScope, an SQL condition that holds when
// the group whose ID is in column is one the administrator bound to
// :scope_actor may see: any group, when their scope is everyone, or else
// one chosen for them.
func GroupsInScope(column string) string {
	return `(EXISTS(SELECT 1 FROM admin_role_assignments scope_assignment
			WHERE scope_assignment.user_id = :scope_actor AND scope_assignment.scope = 'everyone')
		OR ` + column + ` IN (SELECT scope_group.group_id FROM admin_role_scope_groups scope_group
			WHERE scope_group.user_id = :scope_actor))`
}

// ScopeActor is the argument PeopleInScope and GroupsInScope read.
func ScopeActor(userID string) sql.NamedArg {
	return sql.Named("scope_actor", strings.TrimSpace(userID))
}

// InScope reports whether the administrator with actorUserID may act on
// the person with targetUserID under their scope. Someone who doesn't
// exist is out of scope.
func InScope(ctx context.Context, q Querier, actorUserID, targetUserID string) (bool, error) {
	var in bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = :target AND `+PeopleInScope("users.id")+`)`,
		sql.Named("target", strings.TrimSpace(targetUserID)), ScopeActor(actorUserID)).Scan(&in)
	if err != nil {
		return false, fmt.Errorf("authz: check whether a person is in scope: %w", err)
	}
	return in, nil
}

// GroupInScope reports, like InScope, whether the administrator may see
// the group with groupID.
func GroupInScope(ctx context.Context, q Querier, actorUserID, groupID string) (bool, error) {
	var in bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM directory_groups WHERE id = :group AND `+GroupsInScope("directory_groups.id")+`)`,
		sql.Named("group", strings.TrimSpace(groupID)), ScopeActor(actorUserID)).Scan(&in)
	if err != nil {
		return false, fmt.Errorf("authz: check whether a group is in scope: %w", err)
	}
	return in, nil
}

// RoleScopable reports whether role can be limited to the people in some
// groups. The roles that look after the whole instance are for everyone
// only: Super administrator, Security administrator and Operator.
func RoleScopable(role Role) bool {
	switch role {
	case RoleUserAdmin, RoleHelpDesk, RoleAuditor:
		return true
	}
	return false
}

// Grant is what an administrator may do: their role, over their scope.
type Grant struct {
	Role  Role
	Scope Scope
}

// Allows reports whether grant includes permission, as Require decides.
func (grant Grant) Allows(permission Permission) bool {
	return RoleAllows(grant.Role, permission) && (!everyoneOnly[permission] || grant.Scope == ScopeEveryone)
}

// ActiveRole returns the role of the active management administrator with
// userID, or "" when they aren't one or have no role.
func ActiveRole(ctx context.Context, q Querier, userID string) (Role, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return "", nil
	}
	var role string
	err := q.QueryRowContext(ctx, `
		SELECT assignment.role
		FROM users
		JOIN admin_role_assignments assignment ON assignment.user_id = users.id
		WHERE users.id = ? AND users.status = 'active' AND users.user_type = 'management' AND users.is_admin = 1`,
		userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return Role(role), nil
}
