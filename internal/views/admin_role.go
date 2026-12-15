package views

import (
	"context"
	"strings"

	"github.com/cristianadrielbraun/gofer/components/combobox"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

type adminRoleKey struct{}

// WithAdminGrant carries the signed-in administrator's role and scope to
// the pages, so they offer only what those allow.
func WithAdminGrant(ctx context.Context, grant authz.Grant) context.Context {
	return context.WithValue(ctx, adminRoleKey{}, grant)
}

// AdminCan reports whether the signed-in administrator's role and scope
// allow permission. Without a role in ctx, as when the console isn't using roles,
// every page offers everything: the server checks each change regardless,
// so this only decides what to show.
func AdminCan(ctx context.Context, permission authz.Permission) bool {
	grant, ok := ctx.Value(adminRoleKey{}).(authz.Grant)
	if !ok {
		return true
	}
	return grant.Allows(permission)
}

// AdminScopedToGroups reports whether the signed-in administrator is
// limited to the people in some groups.
func AdminScopedToGroups(ctx context.Context) bool {
	grant, ok := ctx.Value(adminRoleKey{}).(authz.Grant)
	return ok && grant.Scope != authz.ScopeEveryone
}

// AdminUserActionPermission is what an administrator needs to start action
// on one person. Acting on another administrator also needs
// admins.manage.
func AdminUserActionPermission(action AdminUserAction) authz.Permission {
	switch action {
	case AdminUserActionMFAPolicy:
		return authz.UsersMFAPolicy
	case AdminUserActionCredentialReset, AdminUserActionRequiredChange:
		return authz.UsersCredentials
	case AdminUserActionDeletion:
		return authz.UsersDelete
	case AdminUserActionInvitationRevoke, AdminUserActionInvitationRotate:
		return authz.UsersInvite
	case AdminUserActionRole:
		return authz.AdminsManage
	default:
		return authz.UsersAccess
	}
}

// PathFor is action's address for this person when the signed-in
// administrator may start it, and "" otherwise.
func (user AdminUserData) PathFor(ctx context.Context, action AdminUserAction) string {
	if !AdminCan(ctx, AdminUserActionPermission(action)) || (user.administrator() && !AdminCan(ctx, authz.AdminsManage)) {
		return ""
	}
	return user.Path(action)
}

// AdminRoleData is an administrator's role, by its key, and the groups it's
// limited to; none means everyone.
type AdminRoleData struct {
	Role   string
	Groups []AdminGroupRef
}

// adminRoleName is a role's name as people see it.
func adminRoleName(ctx context.Context, role string) string {
	return i18n.T(ctx, "admin.role."+role)
}

// adminRoleScopable reports whether role can be limited to some groups.
func adminRoleScopable(role string) bool {
	return authz.RoleScopable(authz.Role(role))
}

// adminRoleGroupIDs are the IDs of role's groups.
func adminRoleGroupIDs(role AdminRoleData) []string {
	ids := make([]string, len(role.Groups))
	for i, group := range role.Groups {
		ids[i] = group.ID
	}
	return ids
}

// adminRoleGroupItems are the names the groups field of a role shows for
// its chips: the groups it lists, and the role's own when one isn't listed.
func adminRoleGroupItems(groups []AdminGroupRef, role AdminRoleData) []combobox.ItemData {
	items := make([]combobox.ItemData, 0, len(groups)+len(role.Groups))
	listed := map[string]bool{}
	for _, group := range append(append([]AdminGroupRef{}, groups...), role.Groups...) {
		if listed[group.ID] {
			continue
		}
		listed[group.ID] = true
		items = append(items, combobox.ItemData{Value: group.ID, Label: group.Name})
	}
	return items
}

// adminRoleGroupNames are role's groups by name, separated for reading.
func adminRoleGroupNames(role AdminRoleData) string {
	names := make([]string, len(role.Groups))
	for i, group := range role.Groups {
		names[i] = group.Name
	}
	return strings.Join(names, ", ")
}

// adminRoleWhose says whose people role covers: everyone, or the people in
// its groups.
func adminRoleWhose(ctx context.Context, role AdminRoleData) string {
	if len(role.Groups) == 0 {
		return i18n.T(ctx, "admin.role.everyone")
	}
	return i18n.T(ctx, "admin.role.in_groups", "groups", adminRoleGroupNames(role))
}
