package handler

import (
	"net/http"
	"net/url"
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
	if invited := postSecuritySettings(t, stack, "/admin/users/invitations", invite, sessionCookie); invited.Code != http.StatusCreated {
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
