package authz_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestCatalogDescribesEveryPermission(t *testing.T) {
	permissions := authz.All()
	if len(permissions) == 0 {
		t.Fatal("empty permission catalog")
	}
	for index, permission := range permissions {
		if _, ok := authz.Lookup(permission); !ok {
			t.Errorf("%s has no description", permission)
		}
		if index > 0 && permissions[index-1] >= permission {
			t.Errorf("All() is not sorted at %s", permission)
		}
	}
	// Reading is open to administrators; every change needs a recent
	// verification, as it did before the catalog existed.
	for permission, stepUp := range map[authz.Permission]bool{
		authz.UsersRead: false, authz.SecurityRead: false, authz.DiagnosticsRead: false,
		authz.AdminsRead: false, authz.OverviewRead: false, authz.DiagnosticsOperate: false, authz.GroupsMembers: true,
		authz.UsersInvite: true, authz.UsersAccess: true, authz.UsersCredentials: true,
		authz.UsersMFAPolicy: true, authz.UsersDelete: true, authz.UsersExport: true, authz.InstancePolicy: true,
		authz.SecurityChange: true, authz.ActivityRead: true, authz.ActivityRetention: true, authz.ActivityExport: true, authz.AdminsManage: true,
	} {
		if got := authz.NeedsStepUp(permission); got != stepUp {
			t.Errorf("NeedsStepUp(%s) = %v, want %v", permission, got, stepUp)
		}
	}
	if !authz.NeedsStepUp("users.unknown") {
		t.Error("an unknown permission must fail closed")
	}
}

func TestRequireAllowsWhatTheAdministratorsRoleAllows(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC()
	for _, person := range []struct {
		id, status, kind string
		admin            int
		role             authz.Role
	}{
		{"head-admin", "active", "management", 1, authz.RoleSuperAdmin},
		{"ana-security", "active", "management", 1, authz.RoleSecurityAdmin},
		{"ben-users", "active", "management", 1, authz.RoleUserAdmin},
		{"cleo-desk", "active", "management", 1, authz.RoleHelpDesk},
		{"dev-audit", "active", "management", 1, authz.RoleAuditor},
		{"eli-ops", "active", "management", 1, authz.RoleOperator},
		{"resting-admin", "disabled", "management", 1, authz.RoleSuperAdmin},
		{"roleless-admin", "active", "management", 1, ""},
		{"reader", "active", "webmail", 0, ""},
	} {
		if _, err := db.Write().ExecContext(t.Context(), `
			INSERT INTO users (id, username, username_normalized, name, status, user_type, is_admin, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			person.id, person.id, person.id, person.id, person.status, person.kind, person.admin, now, now,
		); err != nil {
			t.Fatal(err)
		}
		if person.role != "" {
			if _, err := db.Write().ExecContext(t.Context(), `
				INSERT INTO admin_role_assignments (user_id, role, scope, updated_at) VALUES (?, ?, 'everyone', ?)`,
				person.id, string(person.role), now,
			); err != nil {
				t.Fatal(err)
			}
		}
	}
	ctx := context.Background()
	// What each role may do, spelled out, so a change to a role shows up
	// here as a decision and not as a side effect.
	allowed := map[string][]authz.Permission{
		"head-admin": authz.All(),
		"ana-security": {
			authz.ActivityExport, authz.ActivityRead, authz.ActivityRetention, authz.AdminsRead,
			authz.DiagnosticsRead, authz.GroupsRead, authz.InstancePolicy, authz.OverviewRead,
			authz.PoliciesManage, authz.PoliciesManageSecurity, authz.PoliciesRead,
			authz.SecurityChange, authz.SecurityRead,
			authz.UsersAccess, authz.UsersCredentials, authz.UsersMFAPolicy, authz.UsersRead,
		},
		"ben-users": {
			authz.ActivityRead, authz.GroupsManage, authz.GroupsMembers, authz.GroupsRead, authz.OverviewRead, authz.PoliciesRead,
			authz.UsersAccess, authz.UsersCredentials, authz.UsersDelete, authz.UsersExport, authz.UsersInvite,
			authz.UsersMFAPolicy, authz.UsersRead,
		},
		"cleo-desk": {authz.ActivityRead, authz.GroupsRead, authz.OverviewRead, authz.UsersAccess, authz.UsersCredentials, authz.UsersRead},
		"dev-audit": {
			authz.ActivityExport, authz.ActivityRead, authz.AdminsRead, authz.DiagnosticsRead, authz.GroupsRead,
			authz.OverviewRead, authz.PoliciesRead, authz.SecurityRead, authz.UsersRead,
		},
		"eli-ops":        {authz.ActivityRead, authz.DiagnosticsOperate, authz.DiagnosticsRead, authz.OverviewRead},
		"resting-admin":  nil,
		"roleless-admin": nil,
		"reader":         nil,
		"nobody":         nil,
		"":               nil,
	}
	for id, permissions := range allowed {
		granted := map[authz.Permission]bool{}
		for _, permission := range permissions {
			granted[permission] = true
		}
		for _, permission := range authz.All() {
			err := authz.Require(ctx, db.Read(), id, permission)
			if granted[permission] && err != nil {
				t.Errorf("%q refused %s: %v", id, permission, err)
			}
			if !granted[permission] && !errors.Is(err, authz.ErrForbidden) {
				t.Errorf("Require(%q, %s) = %v, want ErrForbidden", id, permission, err)
			}
		}
	}
	// Only super administrators manage administrators.
	for _, role := range authz.Roles() {
		if authz.RoleAllows(role, authz.AdminsManage) != (role == authz.RoleSuperAdmin) {
			t.Errorf("%s and admins.manage = %v", role, authz.RoleAllows(role, authz.AdminsManage))
		}
	}
	if authz.ValidRole("owner") || authz.RoleAllows("owner", authz.UsersRead) || authz.RoleAllows(authz.RoleSuperAdmin, "users.unknown") {
		t.Error("an unknown role or permission must allow nothing")
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := authz.Require(ctx, tx, "head-admin", authz.UsersDelete); err != nil {
		t.Fatalf("Require inside a transaction: %v", err)
	}
	if err := authz.Require(ctx, tx, "head-admin", "users.unknown"); err == nil || errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("unknown permission = %v, want a programming error", err)
	}
}
