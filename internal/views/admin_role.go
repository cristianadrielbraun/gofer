package views

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/authz"
)

type adminRoleKey struct{}

// WithAdminRole carries the signed-in administrator's role to the pages,
// so they offer only what the role allows.
func WithAdminRole(ctx context.Context, role authz.Role) context.Context {
	return context.WithValue(ctx, adminRoleKey{}, role)
}

// AdminCan reports whether the signed-in administrator's role includes
// permission. Without a role in ctx, as when the console isn't using roles,
// every page offers everything: the server checks each change regardless,
// so this only decides what to show.
func AdminCan(ctx context.Context, permission authz.Permission) bool {
	role, ok := ctx.Value(adminRoleKey{}).(authz.Role)
	if !ok {
		return true
	}
	return authz.RoleAllows(role, permission)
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
