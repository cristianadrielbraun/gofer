package handler

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Security overview counts what it promises and leads to the lists it
// counts, for the roles that may see security settings only.
func TestSecurityOverviewPage(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	now := time.Now().UTC()
	for i, event := range []struct {
		ago    time.Duration
		reason string
	}{{time.Hour, ""}, {time.Hour, "throttled"}, {time.Hour, "throttled"}, {3 * 24 * time.Hour, "throttled"}} {
		if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO auth_events (id, occurred_at, event_type, success, reason) VALUES (?, ?, 'login_failed', 0, ?)`,
			"overview-failed-"+string(rune('a'+i)), now.Add(-event.ago), event.reason); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddPlaintextTransportException(t.Context(), "imap", "mail.example.org", 143, "admin"); err != nil {
		t.Fatal(err)
	}

	response := getSecuritySettingsPath(t, stack, views.AdminSecurityOverviewPath, sessionCookie)
	body := response.Body.String()
	if response.Code != http.StatusOK {
		t.Fatalf("Security overview = %d", response.Code)
	}
	for _, want := range []string{
		`data-admin-navigation-label="Security overview"`,
		`data-admin-security-overview-section="sign_in"`,
		`data-admin-security-overview-section="sessions"`,
		`data-admin-security-overview-line="failed_day"`,
		`href="/admin/activity?filter=failures"`,
		`data-admin-security-overview-line="unencrypted_servers"`,
		`href="` + views.AdminDefaultPolicyPath + `"`,
		`href="/admin/activity/administration?kind=security"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Security overview is missing %s", want)
		}
	}
	line := body[strings.Index(body, `data-admin-security-overview-line="failed_day"`):]
	if day := line[:strings.Index(line, "</a>")]; !strings.Contains(day, `data-admin-security-overview-count="3"`) || !strings.Contains(day, "2 refused for too many attempts") {
		t.Errorf("failed sign-ins in the last day aren't 3, 2 of them throttled")
	}
	line = body[strings.Index(body, `data-admin-security-overview-line="failed_week"`):]
	if week := line[:strings.Index(line, "</a>")]; !strings.Contains(week, `data-admin-security-overview-count="4"`) || !strings.Contains(week, "3 refused for too many attempts") {
		t.Errorf("failed sign-ins in the last week aren't 4, 3 of them throttled")
	}
	line = body[strings.Index(body, `data-admin-security-overview-line="unencrypted_servers"`):]
	if !strings.Contains(line[:strings.Index(line, "</a>")], `data-admin-security-overview-count="1"`) {
		t.Errorf("the server allowed without encryption isn't counted")
	}

	// An Auditor sees it; Help desk and Operator don't.
	setAdministratorRole(t, db, authz.RoleAuditor)
	if seen := getSecuritySettingsPath(t, stack, views.AdminSecurityOverviewPath, sessionCookie); seen.Code != http.StatusOK {
		t.Errorf("Security overview for an Auditor = %d", seen.Code)
	}
	for _, role := range []authz.Role{authz.RoleHelpDesk, authz.RoleOperator} {
		setAdministratorRole(t, db, role)
		if refused := getSecuritySettingsPath(t, stack, views.AdminSecurityOverviewPath, sessionCookie); refused.Code != http.StatusForbidden {
			t.Errorf("Security overview for %s = %d", role, refused.Code)
		}
	}
}

// Links to the old Exceptions tab lead to the Default policy, where the
// server exceptions are now; the page itself shows the proxies.
func TestOldServerExceptionsTabLeadsToTheDefaultPolicy(t *testing.T) {
	_, _, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	old := getSecuritySettingsPath(t, stack, "/admin/security?tab=exceptions", sessionCookie)
	if old.Code != http.StatusSeeOther && old.Code != http.StatusFound {
		t.Fatalf("old Exceptions tab = %d, want a redirect", old.Code)
	}
	if location := old.Header().Get("Location"); location != views.AdminDefaultPolicyPath {
		t.Fatalf("old Exceptions tab leads to %q, want %q", location, views.AdminDefaultPolicyPath)
	}
	page := getSecuritySettingsPath(t, stack, "/admin/security", sessionCookie)
	if body := page.Body.String(); page.Code != http.StatusOK || !strings.Contains(body, `action="/admin/security/proxies"`) || strings.Contains(body, `action="/admin/security/plaintext"`) {
		t.Fatalf("Mail security page = %d", page.Code)
	}
}
