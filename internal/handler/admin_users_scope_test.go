package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The Users list is the people who use Gofer for mail: administrators have
// their own page, so they're left out of the list, its counts and its
// export. The Overview still counts them, and what an administrator needs
// leads to the Administrators page, which marks it.
func TestAdminUsersListLeavesOutAdministrators(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	now := time.Now().UTC()
	addBulkPeople(t, db, "active", "scope-mail-user")
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users (id, username, username_normalized, name, status, auth_version, user_type, is_admin, password_reset_requested_at, created_at, updated_at)
			VALUES ('scope-admin', 'scope-admin', 'scope-admin', '', 'active', 1, 'management', 1, ?, ?, ?)`, []any{now, now, now}},
		{`UPDATE users SET password_reset_requested_at = ? WHERE id = 'scope-mail-user'`, []any{now}},
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	giveAdministratorsRoles(t, db.Write())
	get := func(path string) string {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.AddCookie(sessionCookie)
		response := httptest.NewRecorder()
		stack.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %q", path, response.Code, response.Body.String())
		}
		return response.Body.String()
	}

	users := get("/admin/users")
	if !strings.Contains(users, ">scope-mail-user<") || strings.Contains(users, ">scope-admin<") || !strings.Contains(users, "1 user") {
		t.Fatalf("the Users list = %s", users)
	}
	if reset := get("/admin/users?attention=reset_requested"); !strings.Contains(reset, ">scope-mail-user<") || strings.Contains(reset, ">scope-admin<") {
		t.Fatalf("the reset requests filter = %s", reset)
	}
	if export := get("/admin/users/export"); !strings.Contains(export, "scope-mail-user") || strings.Contains(export, "scope-admin") {
		t.Fatalf("the export = %s", export)
	}

	overview := get("/admin/overview")
	for _, want := range []string{
		// One mail user asked, and the line leading to the Users list
		// counts only them.
		"1 person asked for a password reset",
		`data-admin-overview-item="administrator_reset_requests"`, "1 administrator asked for a password reset", `href="/admin/administrators"`,
	} {
		if !strings.Contains(overview, want) {
			t.Fatalf("the Overview lacks %q: %s", want, overview)
		}
	}
	// That line leads to the administrator, marked on their page.
	administrators := get("/admin/administrators")
	row := administrators[strings.Index(administrators, ">scope-admin<"):]
	if row = row[:strings.Index(row, "</tr>")]; !strings.Contains(row, "data-admin-user-reset-requested") || !strings.Contains(row, "Password reset requested") {
		t.Fatalf("the Administrators page doesn't mark the reset request: %s", row)
	}

	// The Administrators card counts them: the signed-in one and
	// scope-admin.
	at := strings.Index(overview, `text-muted-foreground">Administrators</p>`)
	if at < 0 || !strings.HasPrefix(overview[strings.Index(overview[at:], "</p>")+at+4:], `<p class="mt-1 text-xl font-bold tabular-nums text-foreground">2</p>`) {
		t.Fatalf("the Administrators card isn't 2: %s", overview)
	}
}
