package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Default policy's Export and import tab allows or doesn't allow
// exporting mail, importing mail, and exporting and importing profiles.
func TestDefaultPolicyAllowsExportAndImport(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines-moreau")
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabData), sessionCookie).Body.String()
	}
	shown := page()
	for _, want := range []string{">Export and import<", "Export mail", "Import mail", "Export and import profiles"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("the tab lacks %s: %q", want, shown)
		}
	}
	for _, setting := range []*policy.Setting{policy.MailExport, policy.MailImport, policy.ProfileTransfer} {
		if got := policyRowValue(t, shown, setting.Key); got != "Allowed" {
			t.Fatalf("%s = %q", setting.Key, got)
		}
	}
	key := policy.MailExport.Key
	action := views.AdminPolicySettingPath(key)
	dialog := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	if !strings.Contains(dialog, ">Allowed<") || !strings.Contains(dialog, ">Not allowed<") || strings.Contains(dialog, "Not set") {
		t.Fatalf("the dialog = %q", dialog)
	}
	if chosen := chosenPolicyValue(t, dialog); chosen != "admin-policy-value-true" {
		t.Fatalf("the dialog has %s chosen, not Allowed", chosen)
	}
	choose := func(value string) *http.Response {
		t.Helper()
		form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
		form.Set("value", value)
		return postSecuritySettings(t, stack, action, form, sessionCookie).Result()
	}
	for _, refused := range []string{`maybe`, `"false"`, ``, `0`} {
		if answer := choose(refused); answer.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s = %d", refused, answer.StatusCode)
		}
	}
	if saved := choose(`false`); saved.StatusCode != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != `false` {
		t.Fatalf("Not allowed = %d, stored %s", saved.StatusCode, storedPolicyValue(t, db, policy.DefaultID, key))
	}
	shown = page()
	if policyRowValue(t, shown, key) != "Not allowed" || policyRowValue(t, shown, policy.MailImport.Key) != "Allowed" {
		t.Fatalf("after the change the tab = %q", shown)
	}
	person := getSecuritySettingsPath(t, stack, views.AdminUserPagePath("ines-moreau", views.AdminUserTabPolicy, ""), sessionCookie).Body.String()
	if got := policyRowValue(t, person, key); got != "Not allowed" {
		t.Fatalf("her Policy tab shows %q", got)
	}
}

// A named policy can leave exporting and importing to the policies after
// it, or allow or not allow each.
func TestNamedPolicyAllowsExportAndImport(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	key := policy.ProfileTransfer.Key
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", views.AdminPolicyTabData), sessionCookie).Body.String()
	}
	if got := policyRowValue(t, page(), key); got != "Not set" {
		t.Fatalf("the row = %q", got)
	}
	action := views.AdminNamedPolicySettingPath("p-office", key)
	for _, step := range []struct{ value, stored, shown string }{
		{"false", "false", "Not allowed"},
		{"", "", "Not set"},
		{"true", "true", "Allowed"},
	} {
		form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
		form.Set("value", step.value)
		if saved := postSecuritySettings(t, stack, action, form, sessionCookie); saved.Code != http.StatusSeeOther {
			t.Fatalf("%q = %d %q", step.value, saved.Code, saved.Body.String())
		}
		if stored := storedPolicyValue(t, db, "p-office", key); stored != step.stored {
			t.Fatalf("%q stored %s", step.value, stored)
		}
		if got := policyRowValue(t, page(), key); got != step.shown {
			t.Fatalf("%q shown as %q", step.value, got)
		}
	}
}
