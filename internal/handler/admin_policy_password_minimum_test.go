package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// givePasswordMinimum makes a policy of its own ask userID for passwords of
// at least minimum characters.
func givePasswordMinimum(t *testing.T, db *storage.DB, userID, minimum string) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-long', 'Long passwords', 'long passwords', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-long', 'user', '` + userID + `', CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-long', '` + policy.PasswordMinimumLength.Key + `', '` + minimum + `', CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

// requireMinimumShown checks that a password form asks for minimum
// characters in every field that has a minimum, and says so.
func requireMinimumShown(t *testing.T, page, minimum, help string) {
	t.Helper()
	lengths := regexp.MustCompile(`minlength="(\d+)"`).FindAllStringSubmatch(page, -1)
	for _, length := range lengths {
		if length[1] != minimum {
			lengths = nil
			break
		}
	}
	if len(lengths) == 0 || !strings.Contains(page, help) {
		t.Fatalf("the form doesn't ask for %s characters: %q", minimum, page)
	}
}

func TestChangingYourPasswordAsksForThePolicysMinimum(t *testing.T) {
	handler, manager, mux, current, _ := passwordSecurityStack(t)
	givePasswordMinimum(t, handler.db, "person", "32")
	page := getPasswordSecurityPage(t, manager, mux, current.Token).Body.String()
	requireMinimumShown(t, page, "32", "Use at least 32 characters.")

	// 30 characters is enough for Gofer, not for this policy.
	form := url.Values{
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page, passwordChangePath)},
		"current_password":     {localLoginPassword},
		"new_password":         {"lanterns over the quiet harbor"},
		"confirm_password":     {"lanterns over the quiet harbor"},
	}
	request := httptest.NewRequest(http.MethodPost, passwordChangePath, strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(&http.Cookie{Name: "gofer_session", Value: current.Token})
	refused := httptest.NewRecorder()
	manager.Middleware(mux).ServeHTTP(refused, request)
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "password must contain at least 32 characters") {
		t.Fatalf("a 30-character password = %d %q", refused.Code, refused.Body.String())
	}
	// The form it comes back with still asks for the policy's minimum.
	requireMinimumShown(t, refused.Body.String(), "32", "Use at least 32 characters.")
}

func TestARequiredPasswordChangeAsksForThePolicysMinimum(t *testing.T) {
	handler, manager, mux, _, _ := passwordSecurityStack(t)
	givePasswordMinimum(t, handler.db, "person", "24")
	if _, err := handler.db.Write().ExecContext(t.Context(), `UPDATE password_credentials SET must_change = 1 WHERE user_id = 'person'`); err != nil {
		t.Fatal(err)
	}
	session, err := manager.CreateAuthenticatedSession(t.Context(), "person", "browser", auth.AuthenticationMethodPassword, auth.AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	stack := manager.Middleware(mux)
	cookie := &http.Cookie{Name: "gofer_session", Value: session.Token}
	page := getSecuritySettingsPath(t, stack, auth.RequiredPasswordChangePath, cookie).Body.String()
	requireMinimumShown(t, page, "24", "Use at least 24 characters and choose a password different from your current one.")

	submit := func(password string) *httptest.ResponseRecorder {
		return postSecuritySettings(t, stack, auth.RequiredPasswordChangePath, url.Values{
			"current_password": {localLoginPassword}, "new_password": {password}, "confirm_password": {password},
			auth.CSRFFormFieldName: {csrfProofFromForm(t, page, auth.RequiredPasswordChangePath)},
		}, cookie)
	}
	refused := submit("violet pebbles drifting")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "password must contain at least 24 characters") {
		t.Fatalf("a 23-character password = %d %q", refused.Code, refused.Body.String())
	}
	requireMinimumShown(t, refused.Body.String(), "24", "Use at least 24 characters")
	if changed := submit("violet pebbles drifting slowly by"); changed.Code != http.StatusSeeOther {
		t.Fatalf("a 33-character password = %d %q", changed.Code, changed.Body.String())
	}
}

func TestTheDefaultPolicySetsTheAdministratorsPasswordMinimum(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	key := policy.PasswordMinimumLength.Key
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie).Body.String()
	}
	// Until it's changed, passwords need 15 characters, as they always did.
	if shown := page(); policyRowValue(t, shown, key) != "15 characters" || !strings.Contains(shown, "Minimum password length") {
		t.Fatalf("the Sign-in tab's row = %q", shown)
	}
	requireMinimumShown(t, getSecuritySettings(t, stack, sessionCookie).Body.String(), "15", "Use at least 15 characters.")

	action := views.AdminPolicySettingPath(key)
	dialog := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	for _, want := range []string{
		`data-admin-policy-choices`, `id="admin-policy-value-16"`, `value="24"`, ">64 characters<",
		"Administrators follow the Default policy&#39;s minimum.",
	} {
		if !strings.Contains(dialog, want) {
			t.Fatalf("the dialog lacks %s: %q", want, dialog)
		}
	}
	if chosen := chosenPolicyValue(t, dialog); chosen != "admin-policy-value-15" {
		t.Fatalf("the dialog has %s chosen, not today's 15", chosen)
	}
	if strings.Contains(dialog, "Not set") {
		t.Fatalf("the Default policy's dialog offers to leave it unset: %q", dialog)
	}
	choose := func(value string) *http.Response {
		t.Helper()
		form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
		form.Set("value", value)
		return postSecuritySettings(t, stack, action, form, sessionCookie).Result()
	}
	for _, refused := range []string{`14`, `17`, `65`, `"24"`, ``} {
		if answer := choose(refused); answer.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s = %d", refused, answer.StatusCode)
		}
	}
	if stored := storedPolicyValue(t, db, policy.DefaultID, key); stored != "" {
		t.Fatalf("a refused minimum was stored: %s", stored)
	}
	if saved := choose(`24`); saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("24 = %d", saved.StatusCode)
	}
	if stored := storedPolicyValue(t, db, policy.DefaultID, key); stored != `24` {
		t.Fatalf("stored %s", stored)
	}
	if shown := policyRowValue(t, page(), key); shown != "24 characters" {
		t.Fatalf("the row shows %q", shown)
	}
	if chosen := chosenPolicyValue(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()); chosen != "admin-policy-value-24" {
		t.Fatalf("the dialog has %s chosen, not 24", chosen)
	}
	// The administrator's own password now needs 24 characters.
	requireMinimumShown(t, getSecuritySettings(t, stack, sessionCookie).Body.String(), "24", "Use at least 24 characters.")
}
