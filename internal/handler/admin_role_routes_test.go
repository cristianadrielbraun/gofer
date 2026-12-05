package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// consoleRoute is a console route and the permission it was registered
// with.
type consoleRoute struct {
	pattern    string
	permission authz.Permission
}

func consoleRoutes(t *testing.T) []consoleRoute {
	t.Helper()
	var routes []consoleRoute
	(&Handler{}).registerConsoleRoutes(func(pattern string, permission authz.Permission, _ http.HandlerFunc) {
		routes = append(routes, consoleRoute{pattern, permission})
	})
	if len(routes) < 50 {
		t.Fatalf("only %d console routes", len(routes))
	}
	return routes
}

// setAdministratorRole gives every administrator role.
func setAdministratorRole(t *testing.T, db *storage.DB, role authz.Role) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE admin_role_assignments SET role = ?`, string(role)); err != nil {
		t.Fatal(err)
	}
}

// sessionCSRFProof is the proof a page would render for a form posting to
// path, from the session's cookie, as auth computes it.
func sessionCSRFProof(sessionToken, path string) string {
	key := hmac.New(sha256.New, []byte(sessionToken))
	key.Write([]byte("gofer-csrf-session-key-v1"))
	mac := hmac.New(sha256.New, key.Sum(nil))
	mac.Write([]byte("gofer-csrf-action-v1"))
	mac.Write([]byte{0})
	mac.Write([]byte("POST\x00" + path))
	return hex.EncodeToString(mac.Sum(nil))
}

// Every console page and action is open only to administrators whose role
// includes its permission: an administrator whose role doesn't is refused
// before anything is read or changed.
func TestEveryConsoleRouteChecksItsPermission(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	wildcard := regexp.MustCompile(`\{[^}]*\}`)
	refusals := 0
	for _, route := range consoleRoutes(t) {
		if _, known := authz.Lookup(route.permission); !known {
			t.Errorf("%s has no known permission (%q)", route.pattern, route.permission)
			continue
		}
		// A role without the permission. Every role may see the Overview
		// and the Activity, so those have no one to refuse.
		var without authz.Role
		for _, role := range authz.Roles() {
			if !authz.RoleAllows(role, route.permission) {
				without = role
				break
			}
		}
		if without == "" {
			if route.permission != authz.OverviewRead && route.permission != authz.ActivityRead {
				t.Errorf("%s: every role has %s", route.pattern, route.permission)
			}
			continue
		}
		setAdministratorRole(t, db, without)
		method, path, _ := strings.Cut(route.pattern, " ")
		path = strings.ReplaceAll(path, "{$}", "")
		path = wildcard.ReplaceAllString(path, "sample")
		var request *http.Request
		if method == http.MethodPost {
			form := url.Values{auth.CSRFFormFieldName: {sessionCSRFProof(sessionCookie.Value, path)}}
			request = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		} else {
			request = httptest.NewRequest(method, path, nil)
		}
		request.AddCookie(sessionCookie)
		response := httptest.NewRecorder()
		stack.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "Your administrator role doesn't allow this.") {
			t.Errorf("%s %s as %s = %d %q", method, path, without, response.Code, response.Body.String())
			continue
		}
		refusals++
	}
	if refusals < 50 {
		t.Fatalf("only %d routes were refused", refusals)
	}
}

// The console shows each administrator the sections and actions their
// role allows, and nothing else.
func TestConsoleOffersWhatTheRoleAllows(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "role-mail-user")
	get := func(path string) string {
		t.Helper()
		response := getSecuritySettingsPath(t, stack, path, sessionCookie)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %q", path, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	sections := func(body string) map[string]bool {
		found := map[string]bool{}
		for _, match := range regexp.MustCompile(`data-admin-navigation-label="([^"]+)"`).FindAllStringSubmatch(body, -1) {
			found[match[1]] = true
		}
		return found
	}

	setAdministratorRole(t, db, authz.RoleHelpDesk)
	overview := get("/admin/overview")
	nav := sections(overview)
	for section, want := range map[string]bool{
		"Overview": true, "Users": true, "Groups": true, "Activity": true,
		"Administrators": false, "Policies": false, "Mail security": false, "Avatars": false,
	} {
		if nav[section] != want {
			t.Errorf("help desk sees %s = %v, want %v (%v)", section, nav[section], want, nav)
		}
	}
	if !strings.Contains(overview, ">Active<") || strings.Contains(overview, `text-muted-foreground">Administrators</p>`) {
		t.Errorf("help desk's Overview cards: %s", overview)
	}
	users := get("/admin/users")
	for _, want := range []string{"/admin/users/role-mail-user/sign-out", "/admin/users/role-mail-user/credential-reset", "/admin/users/role-mail-user/status"} {
		if !strings.Contains(users, want) {
			t.Errorf("help desk isn't offered %s", want)
		}
	}
	for _, unwanted := range []string{"/admin/users/role-mail-user/mfa-policy", "/admin/users/role-mail-user/delete"} {
		if strings.Contains(users, unwanted) {
			t.Errorf("help desk is offered %s", unwanted)
		}
	}

	// An Operator sees no one, and the Overview still opens for them.
	setAdministratorRole(t, db, authz.RoleOperator)
	overview = get("/admin/overview")
	nav = sections(overview)
	if !nav["Overview"] || !nav["Avatars"] || nav["Users"] || nav["Groups"] {
		t.Errorf("operator's sections = %v", nav)
	}
	if strings.Contains(overview, ">Active<") || strings.Contains(overview, `data-admin-overview-item="reset_requests"`) {
		t.Errorf("operator's Overview counts people: %s", overview)
	}

	// A help desk can't open an administrator's page: to them it's like
	// someone who doesn't exist.
	setAdministratorRole(t, db, authz.RoleHelpDesk)
	var administratorID string
	if err := db.Read().QueryRow(`SELECT id FROM users WHERE user_type = 'management' LIMIT 1`).Scan(&administratorID); err != nil {
		t.Fatal(err)
	}
	missing := getSecuritySettingsPath(t, stack, "/admin/users/no-such-person", sessionCookie)
	response := getSecuritySettingsPath(t, stack, "/admin/users/"+administratorID, sessionCookie)
	if response.Code != missing.Code || response.Header().Get("Location") != missing.Header().Get("Location") || response.Code == http.StatusOK {
		t.Errorf("help desk opening an administrator's page = %d %q, someone missing = %d %q",
			response.Code, response.Header().Get("Location"), missing.Code, missing.Header().Get("Location"))
	}
}

// Each page shows its changes only to roles that may make them: a role that
// may only look sees what's there without the buttons that would be
// refused, and a Super administrator still sees them all.
func TestConsolePagesHideChangesTheRoleCantMake(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "role-mail-user")
	for _, statement := range []string{
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-crew', 'Crew', 'crew', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-crew', 'role-mail-user', CURRENT_TIMESTAMP)`,
		`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-office', 'group', 'g-crew', CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	pages := []struct {
		path     string
		role     authz.Role
		controls []string
	}{
		{"/admin/users", authz.RoleHelpDesk, []string{`data-tui-dialog-target="admin-user-invitation-dialog"`, `data-admin-users-export`, `data-admin-users-bulk-action="require-mfa"`, `data-admin-users-bulk-action="add-to-group"`}},
		{views.AdminAdministratorsPath, authz.RoleSecurityAdmin, []string{`data-tui-dialog-target="admin-user-invitation-dialog"`}},
		{views.AdminGroupsPath, authz.RoleHelpDesk, []string{`data-admin-group-create`}},
		{views.AdminGroupPath("g-crew", views.AdminGroupTabMembers), authz.RoleHelpDesk, []string{`data-admin-group-add`, `data-admin-group-remove`, `admin-group-member-role-mail-user`}},
		{views.AdminGroupPath("g-crew", views.AdminGroupTabSettings), authz.RoleHelpDesk, []string{`data-admin-group-settings`, `data-admin-group-delete`}},
		{views.AdminGroupPath("g-crew", views.AdminGroupTabPolicies), authz.RoleAuditor, []string{`data-admin-target-policy-assign`, `data-admin-target-policy-remove`}},
		{views.AdminPoliciesPath, authz.RoleAuditor, []string{`data-admin-policy-create`, `data-admin-policy-move`}},
		{views.AdminDefaultPolicyPath, authz.RoleAuditor, []string{`data-admin-policy-inline`, `data-admin-policy-edit`}},
		{views.AdminPolicyPath("p-office", views.AdminNamedPolicyTabAssigned), authz.RoleAuditor, []string{`data-admin-policy-assign`, `data-admin-policy-unassign`, `admin-policy-target-`}},
		{views.AdminPolicyPath("p-office", views.AdminNamedPolicyTabDetails), authz.RoleAuditor, []string{`data-admin-policy-details`, `data-admin-policy-delete`}},
		{"/admin/security", authz.RoleAuditor, []string{`action="/admin/security/http-discovery"`, `action="/admin/security/proxies"`}},
		{views.AdminAuditActivityPath, authz.RoleHelpDesk, []string{`/export?`, `data-admin-audit-retention`}},
		{views.AdminAuditActivityPath, authz.RoleAuditor, []string{`data-admin-audit-retention`}},
		{"/admin/activity", authz.RoleAuditor, []string{`data-admin-security-retention`}},
		{views.AdminAvatarsPath, authz.RoleAuditor, []string{`data-avatar-recheck-form`, `data-avatar-cancel-form`}},
		{views.AdminContactsPath, authz.RoleAuditor, []string{`data-contact-backfill-form`}},
	}
	for _, page := range pages {
		for _, role := range []authz.Role{authz.RoleSuperAdmin, page.role} {
			setAdministratorRole(t, db, role)
			response := getSecuritySettingsPath(t, stack, page.path, sessionCookie)
			if response.Code != http.StatusOK {
				t.Errorf("GET %s as %s = %d", page.path, role, response.Code)
				continue
			}
			body := response.Body.String()
			for _, control := range page.controls {
				if offered := strings.Contains(body, control); offered != (role == authz.RoleSuperAdmin) {
					t.Errorf("%s as %s offers %s = %v", page.path, role, control, offered)
				}
			}
		}
	}
}

// An administrator limited to some groups sees the people and groups in
// them only, none of the whole-instance pages, and invites people into
// one of their groups.
func TestConsoleForAnAdministratorLimitedToSomeGroups(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "field-person", "office-person")
	for _, statement := range []string{
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-field', 'Field team', 'field team', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-office', 'Office', 'office', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'field-person', CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-office', 'office-person', CURRENT_TIMESTAMP)`,
		`UPDATE admin_role_assignments SET role = 'user_admin', scope = 'groups'`,
		`INSERT INTO admin_role_scope_groups (user_id, group_id) SELECT user_id, 'g-field' FROM admin_role_assignments`,
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string) string {
		t.Helper()
		response := getSecuritySettingsPath(t, stack, path, sessionCookie)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %q", path, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	users := get("/admin/users")
	if !strings.Contains(users, "/admin/users/field-person") || strings.Contains(users, "office-person") {
		t.Errorf("the Users list shows people outside the scope, or misses theirs: %s", users)
	}
	if strings.Contains(users, `data-admin-navigation-label="Mail security"`) || !strings.Contains(users, `data-admin-navigation-label="Groups"`) {
		t.Errorf("navigation for a scoped user administrator: %s", users)
	}
	if !strings.Contains(users, `data-admin-invitation-group`) || !strings.Contains(users, `value="g-field"`) || strings.Contains(users, `value="g-office"`) {
		t.Errorf("the invite dialog doesn't offer just their group: %s", users)
	}
	if groups := get(views.AdminGroupsPath); !strings.Contains(groups, "Field team") || strings.Contains(groups, "Office") {
		t.Errorf("the Groups list shows groups outside the scope: %s", groups)
	}
	if response := getSecuritySettingsPath(t, stack, "/admin/security", sessionCookie); response.Code != http.StatusForbidden {
		t.Errorf("a scoped administrator opening Mail security = %d", response.Code)
	}
	missing := getSecuritySettingsPath(t, stack, "/admin/users/no-such-person", sessionCookie)
	outside := getSecuritySettingsPath(t, stack, "/admin/users/office-person", sessionCookie)
	if outside.Code != missing.Code || outside.Header().Get("Location") != missing.Header().Get("Location") {
		t.Errorf("someone outside the scope = %d %q, someone missing = %d %q",
			outside.Code, outside.Header().Get("Location"), missing.Code, missing.Header().Get("Location"))
	}

	// Inviting without a group says to choose one.
	form := url.Values{"name": {"Sam Lee"}, "username": {"sam.lee"}, "role": {"user"},
		auth.CSRFFormFieldName: {sessionCSRFProof(sessionCookie.Value, "/admin/users/invitations")}}
	refused := postSecuritySettings(t, stack, "/admin/users/invitations", form, sessionCookie)
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "Choose one of the groups you manage.") {
		t.Fatalf("inviting without a group = %d %q", refused.Code, refused.Body.String())
	}
	form.Set("group", "g-field")
	if invited := postSecuritySettings(t, stack, "/admin/users/invitations", form, sessionCookie); invited.Code != http.StatusCreated {
		t.Fatalf("inviting into their group = %d %q", invited.Code, invited.Body.String())
	}
	var group string
	if err := db.Read().QueryRow(`SELECT m.group_id FROM directory_group_members m JOIN users u ON u.id = m.user_id WHERE u.username = 'sam.lee'`).Scan(&group); err != nil || group != "g-field" {
		t.Fatalf("the invited person's group = %q, %v", group, err)
	}
}
