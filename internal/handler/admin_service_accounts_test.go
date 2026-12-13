package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func TestServiceAccountPagesManageAnAccountAndItsTokens(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)

	list := getSecuritySettingsPath(t, stack, views.AdminServiceAccountsPath, sessionCookie)
	body := list.Body.String()
	if list.Code != http.StatusOK || !strings.Contains(body, "No service accounts yet.") || !strings.Contains(body, "data-admin-service-account-create") {
		t.Fatalf("empty Service accounts page = %d %q", list.Code, body)
	}
	// The New service account dialog offers every role but Super admin.
	if strings.Contains(body, `value="super_admin"`) || !strings.Contains(body, `value="auditor"`) {
		t.Fatalf("roles offered = %q", body)
	}
	csrf := csrfProofFromForm(t, body, views.AdminServiceAccountsPath)
	create := func(name string, role authz.Role) *httptest.ResponseRecorder {
		return postSecuritySettings(t, stack, views.AdminServiceAccountsPath, url.Values{
			"name": {name}, "description": {"Nightly sync from the HR system"}, "admin_role": {string(role)}, auth.CSRFFormFieldName: {csrf},
		}, sessionCookie)
	}
	if refused := postSecuritySettings(t, stack, views.AdminServiceAccountsPath, url.Values{"name": {"hr-sync"}}, sessionCookie); refused.Code != http.StatusForbidden {
		t.Fatalf("create without CSRF = %d", refused.Code)
	}
	created := create("hr-sync", authz.RoleHelpDesk)
	location := created.Header().Get("Location")
	if created.Code != http.StatusSeeOther || !strings.HasPrefix(location, views.AdminServiceAccountsPath+"/") {
		t.Fatalf("create = %d %q %q", created.Code, location, created.Body.String())
	}
	accountID := strings.TrimPrefix(location, views.AdminServiceAccountsPath+"/")

	taken := create("HR-sync", authz.RoleHelpDesk)
	if body := taken.Body.String(); taken.Code != http.StatusBadRequest || !strings.Contains(body, "Someone or something already uses this name.") ||
		!strings.Contains(body, `value="HR-sync"`) || !strings.Contains(body, `data-tui-dialog-open="true"`) {
		t.Fatalf("name taken = %d %q", taken.Code, body)
	}
	if invalid := create("no spaces", authz.RoleHelpDesk); invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), "Use 3–32 letters") {
		t.Fatalf("invalid name = %d %q", invalid.Code, invalid.Body.String())
	}
	if superAdmin := create("backup-job", authz.RoleSuperAdmin); superAdmin.Code != http.StatusBadRequest || !strings.Contains(superAdmin.Body.String(), "That choice isn&#39;t available.") {
		t.Fatalf("Super admin service account = %d %q", superAdmin.Code, superAdmin.Body.String())
	}

	page := getSecuritySettingsPath(t, stack, views.AdminServiceAccountPath(accountID), sessionCookie)
	body = page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "hr-sync") || !strings.Contains(body, "No tokens yet.") || strings.Contains(body, `data-tui-dialog-open="true"`) ||
		strings.Contains(body, "data-admin-dialog-return") {
		t.Fatalf("account page = %d %q", page.Code, body)
	}

	// A new token is shown once, on the answer that made it.
	tokenAction := views.AdminServiceAccountPath(accountID, views.AdminServiceAccountDialogToken)
	dialog := getSecuritySettingsPath(t, stack, tokenAction, sessionCookie)
	body = dialog.Body.String()
	if dialog.Code != http.StatusOK || !strings.Contains(body, "New token for hr-sync") || !regexp.MustCompile(`<input[^>]* checked [^>]*name="lifetime" value="90"`).MatchString(body) ||
		!strings.Contains(body, `data-admin-dialog-return="`+views.AdminServiceAccountPath(accountID)+`"`) {
		t.Fatalf("New token dialog = %d %q", dialog.Code, body)
	}
	tokenCSRF := csrfProofFromForm(t, body, tokenAction)
	if odd := postSecuritySettings(t, stack, tokenAction, url.Values{"name": {"Nightly"}, "lifetime": {"7"}, auth.CSRFFormFieldName: {tokenCSRF}}, sessionCookie); odd.Code != http.StatusBadRequest {
		t.Fatalf("token with an unknown lifetime = %d", odd.Code)
	}
	if unnamed := postSecuritySettings(t, stack, tokenAction, url.Values{"name": {" "}, "lifetime": {"30"}, auth.CSRFFormFieldName: {tokenCSRF}}, sessionCookie); unnamed.Code != http.StatusBadRequest ||
		!strings.Contains(unnamed.Body.String(), "Give the token a name.") || !regexp.MustCompile(`<input[^>]* checked [^>]*name="lifetime" value="30"`).MatchString(unnamed.Body.String()) {
		t.Fatalf("token without a name = %d %q", unnamed.Code, unnamed.Body.String())
	}
	// Making a token redirects, so a reload of what follows can't make
	// another; the token is shown once on the account's page.
	made := postSecuritySettings(t, stack, tokenAction, url.Values{"name": {"Nightly HR sync"}, "lifetime": {"never"}, auth.CSRFFormFieldName: {tokenCSRF}}, sessionCookie)
	var reveal *http.Cookie
	for _, cookie := range made.Result().Cookies() {
		if cookie.Name == adminRevealCookie {
			reveal = cookie
		}
	}
	if made.Code != http.StatusSeeOther || made.Header().Get("Location") != views.AdminServiceAccountPath(accountID) || reveal == nil ||
		strings.Contains(reveal.Value, "gofer_at_") {
		t.Fatalf("made token = %d %q %+v", made.Code, made.Header().Get("Location"), reveal)
	}
	// Another account's page doesn't show it, and uses it up.
	other := create("payroll-export", authz.RoleAuditor)
	otherPage := getSecuritySettingsPath(t, stack, other.Header().Get("Location"), sessionCookie, reveal)
	if strings.Contains(otherPage.Body.String(), "gofer_at_") {
		t.Fatalf("another account's page shows the token: %q", otherPage.Body.String())
	}
	made = postSecuritySettings(t, stack, tokenAction, url.Values{"name": {"Nightly HR sync"}, "lifetime": {"never"}, auth.CSRFFormFieldName: {tokenCSRF}}, sessionCookie)
	for _, cookie := range made.Result().Cookies() {
		if cookie.Name == adminRevealCookie {
			reveal = cookie
		}
	}
	shown := getSecuritySettingsPath(t, stack, views.AdminServiceAccountPath(accountID), sessionCookie, reveal)
	body = shown.Body.String()
	raw := regexp.MustCompile(`gofer_at_[0-9a-f]{64}`).FindString(body)
	if shown.Code != http.StatusOK || raw == "" || !strings.Contains(body, "data-admin-service-account-created-token") || !strings.Contains(body, "data-admin-service-account-never-expires") {
		t.Fatalf("page showing the made token = %d %q", shown.Code, body)
	}
	if actor, err := manager.AuthenticateAPIToken(t.Context(), raw, "test-client"); err != nil || actor.ServiceAccountID != accountID {
		t.Fatalf("authenticate the shown token = %+v, %v", actor, err)
	}
	// A reload, even with the cookie still sent, shows it no more.
	if again := getSecuritySettingsPath(t, stack, views.AdminServiceAccountPath(accountID), sessionCookie, reveal); strings.Contains(again.Body.String(), "gofer_at_") {
		t.Fatalf("reload shows the token again: %q", again.Body.String())
	}
	// The first token, never shown, goes, so one is left.
	var unshown string
	if err := db.Read().QueryRow(`SELECT id FROM api_tokens WHERE service_account_id = ? ORDER BY created_at, rowid LIMIT 1`, accountID).Scan(&unshown); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`DELETE FROM api_tokens WHERE id = ?`, unshown); err != nil {
		t.Fatal(err)
	}
	page = getSecuritySettingsPath(t, stack, views.AdminServiceAccountPath(accountID), sessionCookie)
	body = page.Body.String()
	if strings.Contains(body, raw) || !strings.Contains(body, "data-admin-service-account-token-hint>…"+raw[len(raw)-4:]+"<") {
		t.Fatalf("page after the token was made = %q", body)
	}
	tokenID := regexp.MustCompile(`data-admin-service-account-token="([^"]+)"`).FindStringSubmatch(body)
	if tokenID == nil {
		t.Fatalf("no token row in %q", body)
	}

	// A role that may only look sees the accounts without the changes.
	setAdministratorRole(t, db, authz.RoleAuditor)
	for path, controls := range map[string][]string{
		views.AdminServiceAccountsPath:           {"data-admin-service-account-create"},
		views.AdminServiceAccountPath(accountID): {"data-admin-service-account-new-token", "data-admin-service-account-revoke", "data-admin-service-account-role", "data-admin-service-account-disable", "data-admin-service-account-delete"},
	} {
		response := getSecuritySettingsPath(t, stack, path, sessionCookie)
		for _, control := range controls {
			if response.Code != http.StatusOK || strings.Contains(response.Body.String(), control) {
				t.Errorf("%s as an auditor = %d, offers %s", path, response.Code, control)
			}
		}
	}
	if refused := getSecuritySettingsPath(t, stack, tokenAction, sessionCookie); refused.Code != http.StatusForbidden {
		t.Errorf("New token dialog as an auditor = %d", refused.Code)
	}
	setAdministratorRole(t, db, authz.RoleSuperAdmin)
	// That gave the service account Super admin too; put it back.
	if _, err := db.Write().Exec(`UPDATE admin_role_assignments SET role = 'help_desk' WHERE user_id = ?`, accountID); err != nil {
		t.Fatal(err)
	}

	revokeAction := views.AdminServiceAccountPath(accountID, views.AdminServiceAccountDialogRevoke, tokenID[1])
	confirm := getSecuritySettingsPath(t, stack, revokeAction, sessionCookie)
	body = confirm.Body.String()
	if confirm.Code != http.StatusOK || !strings.Contains(body, "Revoke Nightly HR sync?") || !strings.Contains(body, `data-tui-dialog-open="true"`) {
		t.Fatalf("revoke confirmation = %d %q", confirm.Code, body)
	}
	revoked := postSecuritySettings(t, stack, revokeAction, url.Values{auth.CSRFFormFieldName: {csrfProofFromForm(t, body, revokeAction)}}, sessionCookie)
	if revoked.Code != http.StatusSeeOther || revoked.Header().Get("Location") != views.AdminServiceAccountPath(accountID) {
		t.Fatalf("revoke = %d %q", revoked.Code, revoked.Body.String())
	}
	if _, err := manager.AuthenticateAPIToken(t.Context(), raw, "test-client"); !errors.Is(err, auth.ErrAPITokenInvalid) {
		t.Fatalf("revoked token = %v", err)
	}
	// A revoked token has no Revoke dialog: its address shows the page.
	if again := getSecuritySettingsPath(t, stack, revokeAction, sessionCookie); again.Code != http.StatusOK || strings.Contains(again.Body.String(), `data-tui-dialog-open="true"`) ||
		!strings.Contains(again.Body.String(), "Revoked") {
		t.Fatalf("revoke dialog of a revoked token = %d %q", again.Code, again.Body.String())
	}

	roleAction := views.AdminServiceAccountPath(accountID, views.AdminServiceAccountDialogRole)
	body = getSecuritySettingsPath(t, stack, roleAction, sessionCookie).Body.String()
	if strings.Contains(body, `value="super_admin"`) || !regexp.MustCompile(`<input[^>]* checked [^>]*name="admin_role" value="help_desk"`).MatchString(body) {
		t.Fatalf("Change role dialog = %q", body)
	}
	roleCSRF := csrfProofFromForm(t, body, roleAction)
	if refused := postSecuritySettings(t, stack, roleAction, url.Values{"admin_role": {"super_admin"}, auth.CSRFFormFieldName: {roleCSRF}}, sessionCookie); refused.Code != http.StatusBadRequest ||
		!strings.Contains(refused.Body.String(), `data-tui-dialog-open="true"`) {
		t.Fatalf("make it Super admin = %d %q", refused.Code, refused.Body.String())
	}
	if changed := postSecuritySettings(t, stack, roleAction, url.Values{"admin_role": {"auditor"}, auth.CSRFFormFieldName: {roleCSRF}}, sessionCookie); changed.Code != http.StatusSeeOther {
		t.Fatalf("change role = %d %q", changed.Code, changed.Body.String())
	}
	var role string
	if err := db.Read().QueryRow(`SELECT role FROM admin_role_assignments WHERE user_id = ?`, accountID).Scan(&role); err != nil || role != "auditor" {
		t.Fatalf("role = %q, %v", role, err)
	}

	disableAction := views.AdminServiceAccountPath(accountID, views.AdminServiceAccountDialogDisable)
	body = getSecuritySettingsPath(t, stack, disableAction, sessionCookie).Body.String()
	if !strings.Contains(body, "Disable hr-sync?") {
		t.Fatalf("disable confirmation = %q", body)
	}
	if disabled := postSecuritySettings(t, stack, disableAction, url.Values{auth.CSRFFormFieldName: {csrfProofFromForm(t, body, disableAction)}}, sessionCookie); disabled.Code != http.StatusSeeOther {
		t.Fatalf("disable = %d %q", disabled.Code, disabled.Body.String())
	}
	body = getSecuritySettingsPath(t, stack, views.AdminServiceAccountPath(accountID), sessionCookie).Body.String()
	enableAction := views.AdminServiceAccountPath(accountID, views.AdminServiceAccountDialogEnable)
	if !strings.Contains(body, `data-admin-service-account-status="disabled"`) || !strings.Contains(body, "data-admin-service-account-enable") {
		t.Fatalf("disabled account page = %q", body)
	}
	if enabled := postSecuritySettings(t, stack, enableAction, url.Values{auth.CSRFFormFieldName: {csrfProofFromForm(t, body, enableAction)}}, sessionCookie); enabled.Code != http.StatusSeeOther {
		t.Fatalf("enable = %d %q", enabled.Code, enabled.Body.String())
	}

	deleteAction := views.AdminServiceAccountPath(accountID, views.AdminServiceAccountDialogDelete)
	body = getSecuritySettingsPath(t, stack, deleteAction, sessionCookie).Body.String()
	if !strings.Contains(body, "Delete hr-sync?") || !strings.Contains(body, "It has no working tokens.") {
		t.Fatalf("delete confirmation = %q", body)
	}
	deleted := postSecuritySettings(t, stack, deleteAction, url.Values{auth.CSRFFormFieldName: {csrfProofFromForm(t, body, deleteAction)}}, sessionCookie)
	if deleted.Code != http.StatusSeeOther || deleted.Header().Get("Location") != views.AdminServiceAccountsPath {
		t.Fatalf("delete = %d %q", deleted.Code, deleted.Body.String())
	}
	if gone := getSecuritySettingsPath(t, stack, views.AdminServiceAccountPath(accountID), sessionCookie); gone.Code != http.StatusNotFound {
		t.Fatalf("deleted account's page = %d", gone.Code)
	}

	// Two accounts made, two tokens made, one revoked, disabled, enabled,
	// deleted.
	var recorded int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action LIKE 'service_account.%'`).Scan(&recorded); err != nil || recorded != 8 {
		t.Fatalf("service account records = %d, %v", recorded, err)
	}
	activity := getSecuritySettingsPath(t, stack, views.AdminAuditActivityPath+"?kind=service_account", sessionCookie)
	body = activity.Body.String()
	// The role change is a change to an administrator, filed under People.
	if strings.Contains(body, "Changed hr-sync") {
		t.Errorf("Service accounts filter shows the role change: %q", body)
	}
	for _, sentence := range []string{
		"Created the service account hr-sync", "Made the token Nightly HR sync for hr-sync", "Revoked the token Nightly HR sync of hr-sync",
		"Disabled the service account hr-sync", "Enabled the service account hr-sync", "Deleted the service account hr-sync<",
	} {
		if activity.Code != http.StatusOK || !strings.Contains(body, sentence) {
			t.Errorf("Activity for service accounts = %d, without %q", activity.Code, sentence)
		}
	}
}

func TestVerificationLeadsBackToServiceAccountPages(t *testing.T) {
	for value, want := range map[string]string{
		"/admin/service-accounts":                        "/admin/service-accounts",
		"/admin/service-accounts/new":                    "/admin/service-accounts/new",
		"/admin/service-accounts/sa-1":                   "/admin/service-accounts/sa-1",
		"/admin/service-accounts/sa-1/tokens/new":        "/admin/service-accounts/sa-1/tokens/new",
		"/admin/service-accounts/sa-1/role":              "/admin/service-accounts/sa-1/role",
		"/admin/service-accounts/sa-1/disable":           "/admin/service-accounts/sa-1/disable",
		"/admin/service-accounts/sa-1/delete":            "/admin/service-accounts/sa-1/delete",
		"/admin/service-accounts/sa-1/tokens/revoke/t":   "/admin/service-accounts/sa-1/tokens/revoke/t",
		"/admin/service-accounts/sa-1/enable":            "",
		"/admin/service-accounts/sa-1/tokens/revoke/":    "",
		"/admin/service-accounts/sa-1/tokens/revoke/t/x": "",
		"/admin/service-accounts/sa-1/role?x=1":          "",
		"/admin/service-accounts//role":                  "",
	} {
		if got := adminSecurityVerificationReturnTo(value); got != want {
			t.Errorf("return to %q = %q, want %q", value, got, want)
		}
	}
}
