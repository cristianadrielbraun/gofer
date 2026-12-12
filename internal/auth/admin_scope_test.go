package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/directory"
)

// scopedAdministratorFixture is an administrator, "administrator", with a
// session, and two mail users: alex.rowe in the Field team group and
// jo.marin in the Office group.
func scopedAdministratorFixture(t *testing.T) (*Manager, *Session) {
	t.Helper()
	now := time.Date(2026, time.December, 4, 18, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, secureTokenGenerator{})
	insertActiveUser(t, manager, "administrator", true, now)
	insertPolicyTestTOTP(t, manager, "administrator", now)
	insertActiveUser(t, manager, "alex.rowe", false, now)
	insertActiveUser(t, manager, "jo.marin", false, now)
	for _, statement := range []string{
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-field', 'Field team', 'field team', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-office', 'Office', 'office', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'alex.rowe', CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-office', 'jo.marin', CURRENT_TIMESTAMP)`,
	} {
		if _, err := manager.db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	return manager, createPolicyAdministratorSession(t, manager)
}

// limitAdministrator gives "administrator" role, over the groups given,
// or everyone when there are none.
func limitAdministrator(t *testing.T, manager *Manager, role authz.Role, groups ...string) {
	t.Helper()
	scope := authz.ScopeEveryone
	if len(groups) > 0 {
		scope = authz.ScopeGroups
	}
	if _, err := manager.db.Write().Exec(`UPDATE admin_role_assignments SET role = ?, scope = ? WHERE user_id = 'administrator'`, string(role), string(scope)); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.db.Write().Exec(`DELETE FROM admin_role_scope_groups WHERE user_id = 'administrator'`); err != nil {
		t.Fatal(err)
	}
	for _, group := range groups {
		if _, err := manager.db.Write().Exec(`INSERT INTO admin_role_scope_groups (user_id, group_id) VALUES ('administrator', ?)`, group); err != nil {
			t.Fatal(err)
		}
	}
}

// An administrator limited to some groups sees, counts and changes only
// the people in them, and anyone else looks like someone who doesn't
// exist.
func TestScopedAdministratorReachesOnlyTheirGroupsPeople(t *testing.T) {
	manager, session := scopedAdministratorFixture(t)
	ctx := t.Context()
	limitAdministrator(t, manager, authz.RoleUserAdmin, "g-field")

	page, err := manager.ListAdministratorUserPage(ctx, "administrator", session.ID, AdministratorUserQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Counts.Total != 1 || page.Matching != 1 || len(page.Users) != 1 || page.Users[0].ID != "alex.rowe" {
		t.Fatalf("scoped list = %d counted, %d matching, %+v", page.Counts.Total, page.Matching, page.Users)
	}
	if exported, err := manager.ExportAdministratorUsers(ctx, "administrator", session.ID, AdministratorUserQuery{}); err != nil || len(exported) != 1 || exported[0].ID != "alex.rowe" {
		t.Fatalf("scoped export = %+v, %v", exported, err)
	}
	if _, err := manager.GetAdministratorUser(ctx, "administrator", session.ID, "jo.marin"); !errors.Is(err, ErrAdministratorUserNotFound) {
		t.Fatalf("someone outside the scope's page = %v", err)
	}
	if _, err := manager.GetAdministratorUser(ctx, "administrator", session.ID, "alex.rowe"); err != nil {
		t.Fatalf("someone in the scope's page = %v", err)
	}
	if _, err := manager.ListAdministratorUserSessions(ctx, "administrator", session.ID, "jo.marin"); !errors.Is(err, ErrAdministratorUserNotFound) {
		t.Fatalf("sessions of someone outside the scope = %v", err)
	}
	if _, err := manager.PoliciesOfPerson(ctx, "administrator", "jo.marin"); !errors.Is(err, ErrAdministratorUserNotFound) {
		t.Fatalf("policies of someone outside the scope = %v", err)
	}

	if _, err := manager.SignOutAdministratorUser(ctx, SignOutAdministratorUserOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, TargetUserID: "jo.marin",
	}); !errors.Is(err, ErrAdministratorUserSignOutTargetInvalid) {
		t.Fatalf("signing out someone outside the scope = %v", err)
	}
	if _, err := manager.SetAdministratorUserStatus(ctx, SetAdministratorUserStatusOptions{ActorUserID: "administrator", ActorSessionID: session.ID, TargetUserID: "jo.marin", Status: UserStatusDisabled}); !errors.Is(err, ErrAdministratorUserStatusTargetInvalid) {
		t.Fatalf("disabling someone outside the scope = %v", err)
	}
	if _, err := manager.SetAdministratorUserStatus(ctx, SetAdministratorUserStatusOptions{ActorUserID: "administrator", ActorSessionID: session.ID, TargetUserID: "alex.rowe", Status: UserStatusDisabled}); err != nil {
		t.Fatalf("disabling someone in the scope = %v", err)
	}
	if err := manager.RequirePasswordChange(ctx, RequirePasswordChangeOptions{
		UserID: "jo.marin", CreatedBy: "administrator", ActorSessionID: session.ID,
	}); !errors.Is(err, ErrEnrollmentTokenTargetInvalid) {
		t.Fatalf("requiring a password change outside the scope = %v", err)
	}

	// Once its last group is deleted, the scope reaches no one.
	if _, err := manager.db.Write().Exec(`DELETE FROM directory_groups WHERE id = 'g-field'`); err != nil {
		t.Fatal(err)
	}
	if page, err := manager.ListAdministratorUserPage(ctx, "administrator", session.ID, AdministratorUserQuery{}); err != nil || page.Counts.Total != 0 || len(page.Users) != 0 {
		t.Fatalf("a scope with no groups = %+v, %v", page, err)
	}
}

// An administrator limited to some groups sees only those groups, and
// changes who is in them only among their own people.
func TestScopedAdministratorChangesOnlyTheirGroups(t *testing.T) {
	manager, session := scopedAdministratorFixture(t)
	ctx := t.Context()
	limitAdministrator(t, manager, authz.RoleUserAdmin, "g-field")

	groups, err := manager.ListGroups(ctx, "administrator")
	if err != nil || len(groups) != 1 || groups[0].ID != "g-field" {
		t.Fatalf("scoped groups = %+v, %v", groups, err)
	}
	if _, err := manager.GetGroup(ctx, "administrator", "g-office"); !errors.Is(err, directory.ErrNotFound) {
		t.Fatalf("a group outside the scope = %v", err)
	}
	if theirs, err := manager.GroupsOfUsers(ctx, "administrator", []string{"alex.rowe", "jo.marin"}); err != nil || len(theirs["jo.marin"]) != 0 || len(theirs["alex.rowe"]) != 1 {
		t.Fatalf("groups of people = %+v, %v", theirs, err)
	}
	if _, err := manager.AddGroupMembers(ctx, ChangeGroupMembersOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, GroupID: "g-office", UserIDs: []string{"alex.rowe"},
	}); !errors.Is(err, directory.ErrNotFound) {
		t.Fatalf("adding to a group outside the scope = %v", err)
	}
	if _, err := manager.AddGroupMembers(ctx, ChangeGroupMembersOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, GroupID: "g-field", UserIDs: []string{"jo.marin"},
	}); !errors.Is(err, ErrGroupMemberInvalid) {
		t.Fatalf("adding someone outside the scope = %v", err)
	}
	if _, err := manager.RemoveGroupMembers(ctx, ChangeGroupMembersOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, GroupID: "g-field", UserIDs: []string{"alex.rowe"},
	}); err != nil {
		t.Fatalf("taking someone in the scope out of their group = %v", err)
	}

	// Whole-instance permissions need a scope of everyone, whatever the role.
	limitAdministrator(t, manager, authz.RoleAuditor, "g-field")
	if err := authz.Require(ctx, manager.db.Read(), "administrator", authz.SecurityRead); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("a scoped auditor reading mail security = %v", err)
	}
	limitAdministrator(t, manager, authz.RoleAuditor)
	if err := authz.Require(ctx, manager.db.Read(), "administrator", authz.SecurityRead); err != nil {
		t.Fatalf("an auditor over everyone reading mail security = %v", err)
	}
}

// Who is in a group that a policy gives security settings decides how they
// sign in, so changing it takes managing security policies too.
func TestProtectedGroupMembersTakeManagingSecurityPolicies(t *testing.T) {
	manager, session := scopedAdministratorFixture(t)
	ctx := t.Context()
	for _, statement := range []string{
		`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-strict', 'Strict', 'strict', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-strict', 'auth.password_min_length', '14', CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-strict', 'group', 'g-field', CURRENT_TIMESTAMP)`,
	} {
		if _, err := manager.db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	limitAdministrator(t, manager, authz.RoleUserAdmin)
	if _, err := manager.AddGroupMembers(ctx, ChangeGroupMembersOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, GroupID: "g-field", UserIDs: []string{"jo.marin"},
	}); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("a user administrator adding to a protected group = %v", err)
	}
	if _, err := manager.CreateAdministratorUserInvitation(ctx, CreateAdministratorUserInvitationOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, Name: "Sam Lee", Username: "sam.lee", GroupID: "g-field",
	}); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("a user administrator inviting into a protected group = %v", err)
	}
	if _, err := manager.AddGroupMembers(ctx, ChangeGroupMembersOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, GroupID: "g-office", UserIDs: []string{"alex.rowe"},
	}); err != nil {
		t.Fatalf("a user administrator adding to an ordinary group = %v", err)
	}
}

// An administrator limited to some groups invites people into one of
// them, or they'd be out of reach the moment they're invited.
func TestScopedAdministratorInvitesIntoTheirGroups(t *testing.T) {
	manager, session := scopedAdministratorFixture(t)
	ctx := t.Context()
	limitAdministrator(t, manager, authz.RoleUserAdmin, "g-field")
	invite := func(username, group string) (*AdministratorUserInvitation, error) {
		return manager.CreateAdministratorUserInvitation(ctx, CreateAdministratorUserInvitationOptions{
			ActorUserID: "administrator", ActorSessionID: session.ID, Name: "Sam Lee", Username: username, GroupID: group,
		})
	}
	if _, err := invite("sam.lee", ""); !errors.Is(err, ErrInvitationGroupRequired) {
		t.Fatalf("inviting without a group = %v", err)
	}
	if _, err := invite("sam.lee", "g-office"); !errors.Is(err, directory.ErrNotFound) {
		t.Fatalf("inviting into a group outside the scope = %v", err)
	}
	invited, err := invite("sam.lee", "g-field")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.GetAdministratorUser(ctx, "administrator", session.ID, invited.User.ID); err != nil {
		t.Fatalf("the person just invited is out of reach: %v", err)
	}
	// Everyone else may invite without a group, as before.
	limitAdministrator(t, manager, authz.RoleUserAdmin)
	if _, err := invite("kim.ford", ""); err != nil {
		t.Fatalf("inviting without a group over everyone = %v", err)
	}
}

// An administrator limited to some groups reads the activity of their
// people and groups only.
func TestScopedAdministratorReadsOnlyTheirPeoplesActivity(t *testing.T) {
	manager, session := scopedAdministratorFixture(t)
	ctx := t.Context()
	for _, target := range []string{"alex.rowe", "jo.marin"} {
		if _, err := manager.SetAdministratorUserStatus(ctx, SetAdministratorUserStatusOptions{ActorUserID: "administrator", ActorSessionID: session.ID, TargetUserID: target, Status: UserStatusDisabled}); err != nil {
			t.Fatal(err)
		}
	}
	targets := func() map[string]bool {
		t.Helper()
		page, err := manager.ListAdministrationEvents(ctx, "administrator", session.ID, audit.Filter{TargetKind: auditTargetUser}, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]bool{}
		for _, record := range page.Records {
			found[record.Target.ID] = true
		}
		return found
	}
	if all := targets(); !all["alex.rowe"] || !all["jo.marin"] {
		t.Fatalf("over everyone, changes to %v", all)
	}
	limitAdministrator(t, manager, authz.RoleHelpDesk, "g-field")
	if scoped := targets(); !scoped["alex.rowe"] || scoped["jo.marin"] {
		t.Fatalf("limited to Field team, changes to %v", scoped)
	}
	events, err := manager.ListAdministratorSecurityEventPage(ctx, "administrator", session.ID, AdministratorSecurityEventFilterAll, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events.Events {
		if event.SubjectUsername != "alex.rowe" {
			t.Fatalf("limited to Field team, sign-in activity of %q", event.SubjectUsername)
		}
	}
	if _, err := manager.ListAdministratorUserSecurityEvents(ctx, "administrator", session.ID, "jo.marin", 10); !errors.Is(err, ErrAdministratorUserNotFound) {
		t.Fatalf("activity of someone outside the scope = %v", err)
	}
}
