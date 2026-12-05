package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/directory"
)

// A Super administrator changes another administrator's role, limited to
// groups only when the role can be, and the change is recorded once.
func TestSetAdministratorRoleChangesAnotherAdministrator(t *testing.T) {
	manager, session := scopedAdministratorFixture(t)
	ctx := t.Context()
	now := time.Date(2026, time.December, 4, 18, 0, 0, 0, time.UTC)
	insertActiveUser(t, manager, "sam.ortiz", true, now)
	insertPolicyTestTOTP(t, manager, "sam.ortiz", now)
	change := func(target string, role authz.Role, groups ...string) error {
		return manager.SetAdministratorRole(ctx, SetAdministratorRoleOptions{
			ActorUserID: "administrator", ActorSessionID: session.ID, TargetUserID: target, Role: role, GroupIDs: groups,
		})
	}

	if err := change("sam.ortiz", authz.RoleHelpDesk, "g-field", "g-field", " "); err != nil {
		t.Fatalf("change role = %v", err)
	}
	roles, err := manager.AdministratorRoles(ctx, "administrator")
	if err != nil {
		t.Fatal(err)
	}
	sam := roles["sam.ortiz"]
	if sam.Role != authz.RoleHelpDesk || sam.Scope != authz.ScopeGroups || len(sam.Groups) != 1 || sam.Groups[0].Name != "Field team" {
		t.Fatalf("changed role = %+v", sam)
	}
	if roles["administrator"].Role != authz.RoleSuperAdmin || roles["administrator"].Scope != authz.ScopeEveryone {
		t.Fatalf("the actor's own role = %+v", roles["administrator"])
	}
	records := auditRecords(t, manager)
	last := records[len(records)-1]
	if last.Action != "user.administrator_role_changed" || last.Target.ID != "sam.ortiz" ||
		last.Changes["role"].From != "super_admin" || last.Changes["role"].To != "help_desk" {
		t.Fatalf("recorded change = %+v", last)
	}
	// The same role again changes nothing and records nothing.
	if err := change("sam.ortiz", authz.RoleHelpDesk, "g-field"); err != nil {
		t.Fatal(err)
	}
	if again := auditRecords(t, manager); len(again) != len(records) {
		t.Fatalf("an unchanged role was recorded: %+v", again[len(again)-1])
	}
	// Back to everyone clears the groups.
	if err := change("sam.ortiz", authz.RoleHelpDesk); err != nil {
		t.Fatal(err)
	}
	if roles, _ := manager.AdministratorRoles(ctx, "administrator"); roles["sam.ortiz"].Scope != authz.ScopeEveryone || len(roles["sam.ortiz"].Groups) != 0 {
		t.Fatalf("role for everyone = %+v", roles["sam.ortiz"])
	}

	for _, refused := range []struct {
		name   string
		target string
		role   authz.Role
		groups []string
		want   error
	}{
		{"their own role", "administrator", authz.RoleAuditor, nil, ErrAdministratorRoleTargetInvalid},
		{"a mail user", "alex.rowe", authz.RoleAuditor, nil, ErrAdministratorRoleTargetInvalid},
		{"someone who doesn't exist", "nobody", authz.RoleAuditor, nil, ErrAdministratorRoleTargetInvalid},
		{"an unknown role", "sam.ortiz", authz.Role("owner"), nil, ErrAdministratorRoleInvalid},
		{"a role for everyone limited to groups", "sam.ortiz", authz.RoleOperator, []string{"g-field"}, ErrAdministratorRoleNotScopable},
		{"a group that doesn't exist", "sam.ortiz", authz.RoleAuditor, []string{"g-gone"}, directory.ErrNotFound},
	} {
		if err := change(refused.target, refused.role, refused.groups...); !errors.Is(err, refused.want) {
			t.Errorf("%s = %v, want %v", refused.name, err, refused.want)
		}
	}
	if roles, _ := manager.AdministratorRoles(ctx, "administrator"); roles["sam.ortiz"].Role != authz.RoleHelpDesk || roles["administrator"].Role != authz.RoleSuperAdmin {
		t.Fatalf("a refused change still changed roles: %+v", roles)
	}

	// Only a Super administrator manages administrators.
	limitAdministrator(t, manager, authz.RoleSecurityAdmin)
	if err := change("sam.ortiz", authz.RoleSuperAdmin); err == nil {
		t.Fatal("a Security administrator changed a role")
	}
	if _, err := manager.AdministratorRoles(ctx, "alex.rowe"); err == nil {
		t.Fatal("a mail user read administrators' roles")
	}
}

// An administrator is invited with a role and its groups, a Super
// administrator when none is chosen, and a role that can't be limited
// refuses groups without leaving the invitation behind.
func TestAdministratorInvitationGivesTheChosenRole(t *testing.T) {
	manager, session := scopedAdministratorFixture(t)
	ctx := t.Context()
	invite := func(username string, role authz.Role, groups ...string) (*AdministratorUserInvitation, error) {
		return manager.CreateAdministratorInvitation(ctx, CreateAdministratorUserInvitationOptions{
			ActorUserID: "administrator", ActorSessionID: session.ID, Name: username, Username: username, Role: role, RoleGroupIDs: groups,
		})
	}
	helpDesk, err := invite("riley.chen", authz.RoleHelpDesk, "g-office")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := invite("odile.marsh", "")
	if err != nil {
		t.Fatal(err)
	}
	roles, err := manager.AdministratorRoles(ctx, "administrator")
	if err != nil {
		t.Fatal(err)
	}
	if got := roles[helpDesk.User.ID]; got.Role != authz.RoleHelpDesk || len(got.Groups) != 1 || got.Groups[0].ID != "g-office" {
		t.Fatalf("invited help desk = %+v", got)
	}
	if got := roles[plain.User.ID]; got.Role != authz.RoleSuperAdmin || got.Scope != authz.ScopeEveryone {
		t.Fatalf("invited without a role = %+v", got)
	}
	records := auditRecords(t, manager)
	if first := records[len(records)-2]; first.Action != "user.administrator_invited" || first.Changes["role"].To != "help_desk" {
		t.Fatalf("recorded invitation = %+v", first)
	}

	if _, err := invite("kim.lowe", authz.RoleOperator, "g-office"); !errors.Is(err, ErrAdministratorRoleNotScopable) {
		t.Fatalf("operator limited to groups = %v", err)
	}
	var left int
	if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM users WHERE username = 'kim.lowe'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("a refused invitation left %d people behind, %v", left, err)
	}
}
