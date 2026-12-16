package handler

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// administratorRole is userID's role, scope and groups as stored.
func administratorRole(t *testing.T, db *storage.DB, userID string) (role, scope, groups string) {
	t.Helper()
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT a.role, a.scope, COALESCE(GROUP_CONCAT(g.group_id), '')
		FROM admin_role_assignments a LEFT JOIN admin_role_scope_groups g ON g.user_id = a.user_id
		WHERE a.user_id = ? GROUP BY a.user_id`, userID).Scan(&role, &scope, &groups); err != nil {
		t.Fatalf("read %q's role: %v", userID, err)
	}
	return role, scope, groups
}

// sortedGroups are the group IDs administratorRole lists, in order.
func sortedGroups(groups string) []string {
	ids := strings.Split(groups, ",")
	slices.Sort(ids)
	return ids
}

// The Administrators page shows each administrator's role, changes another
// administrator's role from their menu, never one's own, and invites an
// administrator with a role.
func TestAdministratorsPageChangesRoles(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	for _, statement := range []string{
		`INSERT INTO users (id, username, username_normalized, name, status, auth_version, user_type, is_admin, created_at, updated_at)
			VALUES ('casey-admin', 'casey-admin', 'casey-admin', 'Casey', 'active', 1, 'management', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO admin_role_assignments (user_id, role, scope, updated_at) VALUES ('casey-admin', 'super_admin', 'everyone', CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-crew', 'Crew', 'crew', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-field', 'Field team', 'field team', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}

	page := getSecuritySettingsPath(t, stack, views.AdminAdministratorsPath, sessionCookie)
	body := page.Body.String()
	if page.Code != http.StatusOK || strings.Count(body, `data-admin-administrator-role="super_admin"`) != 2 {
		t.Fatalf("Administrators page = %d, roles shown %d", page.Code, strings.Count(body, `data-admin-administrator-role="super_admin"`))
	}
	// Change role is offered for the other administrator only.
	if !strings.Contains(body, `hx-get="/admin/users/casey-admin/role?`) || strings.Count(body, `/role?list=`) != strings.Count(body, `/admin/users/casey-admin/role?list=`) {
		t.Errorf("Change role is offered for someone other than the other administrator")
	}
	if !strings.Contains(body, `name="admin_role"`) || !strings.Contains(body, `value="g-crew"`) {
		t.Errorf("the invitation dialog has no role fields")
	}

	request, _ := http.NewRequest(http.MethodGet, "/admin/users/casey-admin/role?list="+url.QueryEscape(views.AdminAdministratorsPath), nil)
	dialog := getSecuritySettingsPath(t, stack, request.URL.RequestURI(), sessionCookie)
	if dialog.Code != http.StatusOK || !strings.Contains(dialog.Body.String(), "data-admin-role-form") ||
		!strings.Contains(dialog.Body.String(), "Now: Super administrator · Everyone") {
		t.Fatalf("Change role dialog = %d %q", dialog.Code, dialog.Body.String())
	}

	change := func(values url.Values) *http.Response {
		t.Helper()
		values.Set(auth.CSRFFormFieldName, sessionCSRFProof(sessionCookie.Value, "/admin/users/casey-admin/role"))
		return postSecuritySettings(t, stack, "/admin/users/casey-admin/role", values, sessionCookie).Result()
	}
	if response := change(url.Values{"admin_role": {"help_desk"}, "role_groups": {"g-crew"}}); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("changing the role = %d", response.StatusCode)
	}
	if role, scope, groups := administratorRole(t, db, "casey-admin"); role != "help_desk" || scope != "groups" || groups != "g-crew" {
		t.Fatalf("changed role = %s %s %s", role, scope, groups)
	}
	// The groups field sends one value per group chosen.
	if response := change(url.Values{"admin_role": {"help_desk"}, "role_groups": {"g-crew", "g-field"}}); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("choosing two groups = %d", response.StatusCode)
	}
	if role, scope, groups := administratorRole(t, db, "casey-admin"); role != "help_desk" || scope != "groups" || !slices.Equal(sortedGroups(groups), []string{"g-crew", "g-field"}) {
		t.Fatalf("two groups = %s %s %s", role, scope, groups)
	}
	// A role for everyone drops the groups the hidden field still sends.
	if response := change(url.Values{"admin_role": {"operator"}, "role_groups": {"g-crew"}}); response.StatusCode != http.StatusSeeOther {
		t.Fatalf("changing to Operator = %d", response.StatusCode)
	}
	if role, scope, groups := administratorRole(t, db, "casey-admin"); role != "operator" || scope != "everyone" || groups != "" {
		t.Fatalf("Operator = %s %s %s", role, scope, groups)
	}
	if response := change(url.Values{"admin_role": {"owner"}}); response.StatusCode != http.StatusBadRequest {
		t.Fatalf("an unknown role = %d", response.StatusCode)
	}

	invite := url.Values{"name": {"Riley Chen"}, "username": {"riley.chen"}, "role": {"administrator"},
		"admin_role": {"auditor"}, "role_groups": {"g-crew"},
		auth.CSRFFormFieldName: {sessionCSRFProof(sessionCookie.Value, "/admin/users/invitations")}}
	if invited := postAdminResult(t, stack, "/admin/users/invitations", invite, sessionCookie); invited.Code != http.StatusOK {
		t.Fatalf("inviting an auditor = %d %q", invited.Code, invited.Body.String())
	}
	var rileyID string
	if err := db.Read().QueryRow(`SELECT id FROM users WHERE username = 'riley.chen'`).Scan(&rileyID); err != nil {
		t.Fatal(err)
	}
	if role, scope, groups := administratorRole(t, db, rileyID); role != "auditor" || scope != "groups" || groups != "g-crew" {
		t.Fatalf("invited auditor = %s %s %s", role, scope, groups)
	}
}

// The Roles page lists every role with what it can do and who has it, for
// roles that may see administrators.
func TestRolesPageShowsWhatEachRoleCanDoAndWhoHasIt(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	for _, statement := range []string{
		`INSERT INTO users (id, username, username_normalized, name, status, auth_version, user_type, is_admin, created_at, updated_at)
			VALUES ('casey-admin', 'casey-admin', 'casey-admin', 'Casey', 'disabled', 1, 'management', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-crew', 'Crew', 'crew', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO admin_role_assignments (user_id, role, scope, updated_at) VALUES ('casey-admin', 'help_desk', 'groups', CURRENT_TIMESTAMP)`,
		`INSERT INTO admin_role_scope_groups (user_id, group_id) VALUES ('casey-admin', 'g-crew')`,
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	response := getSecuritySettingsPath(t, stack, views.AdminRolesPath, sessionCookie)
	body := response.Body.String()
	if response.Code != http.StatusOK {
		t.Fatalf("Roles page = %d", response.Code)
	}
	cards := strings.Split(body, `data-admin-role="`)
	if len(cards) != 7 {
		t.Fatalf("Roles page has %d role cards, want 6", len(cards)-1)
	}
	card := func(role string) string {
		for _, part := range cards[1:] {
			if strings.HasPrefix(part, role+`"`) {
				return part
			}
		}
		t.Fatalf("no card for %s", role)
		return ""
	}
	helpDesk := card("help_desk")
	if !strings.Contains(helpDesk, `data-admin-role-holder="casey-admin"`) || !strings.Contains(helpDesk, "People in Crew") ||
		!strings.Contains(helpDesk, `data-admin-role-permission="users.credentials"`) || strings.Contains(helpDesk, `data-admin-role-permission="users.delete"`) {
		t.Errorf("Help desk card doesn't show what it can do or who has it")
	}
	if super := card("super_admin"); strings.Contains(super, "casey-admin") || strings.Count(super, "data-admin-role-holder=") != 1 {
		t.Errorf("Super administrator card should list only the signed-in administrator")
	}
	if !strings.Contains(card("operator"), "Nobody has this role.") {
		t.Errorf("an empty role doesn't say so")
	}

	setAdministratorRole(t, db, "operator")
	if refused := getSecuritySettingsPath(t, stack, views.AdminRolesPath, sessionCookie); refused.Code != http.StatusForbidden {
		t.Errorf("Roles page for an Operator = %d", refused.Code)
	}
}

// Disabling the last Super administrator who could still sign in is refused
// with words that name the Super administrator role.
func TestDisablingTheLastSuperAdministratorSaysWhy(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	for _, statement := range []string{
		`INSERT INTO users (id, username, username_normalized, name, status, auth_version, user_type, is_admin, created_at, updated_at)
			VALUES ('casey-admin', 'casey-admin', 'casey-admin', 'Casey', 'active', 1, 'management', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO admin_role_assignments (user_id, role, scope, updated_at) VALUES ('casey-admin', 'super_admin', 'everyone', CURRENT_TIMESTAMP)`,
		// The signed-in administrator's authenticator app is gone, so they
		// couldn't sign in again: Casey is the last who could.
		`UPDATE totp_credentials SET enabled = 0, revoked_at = CURRENT_TIMESTAMP`,
		`INSERT INTO totp_credentials (id, user_id, encrypted_seed, key_version, algorithm, digits, period, issuer, enabled, created_at)
			VALUES ('totp-casey', 'casey-admin', x'01', 1, 'SHA1', 6, 30, 'Gofer', 1, CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	form := url.Values{"status": {"disabled"}, "list": {views.AdminAdministratorsPath},
		auth.CSRFFormFieldName: {sessionCSRFProof(sessionCookie.Value, "/admin/users/casey-admin/status")}}
	response := postSecuritySettings(t, stack, "/admin/users/casey-admin/status", form, sessionCookie)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "At least one active Super administrator has to stay") {
		t.Fatalf("disabling the last Super administrator = %d %q", response.Code, response.Body.String())
	}
}
