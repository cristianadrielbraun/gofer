package views

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/authz"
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
