package handler

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// policyRow is a setting's row on a policy page.
func policyRow(t *testing.T, body, key string) string {
	t.Helper()
	start := strings.Index(body, `data-admin-policy-setting="`+key+`"`)
	if start < 0 {
		t.Fatalf("no row for %s in %q", key, body)
	}
	end := strings.Index(body[start:], "</li>")
	return body[start : start+end]
}

// Settings that allow something or don't have a switch in their row, and
// ones with a few choices a dropdown, sent as soon as they change. Lists
// and checkbox choices keep their dialog, and the changes with
// consequences open theirs first.
func TestDefaultPolicyRowsChangeSettingsInPlace(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	exportImport := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabExportImport), sessionCookie).Body.String()
	}
	security := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie).Body.String()
	}

	key := policy.MailExport.Key
	row := policyRow(t, exportImport(), key)
	if !strings.Contains(row, `data-admin-policy-switch`) || !strings.Contains(row, `data-admin-policy-current="true"`) || strings.Contains(row, `data-admin-policy-edit`) {
		t.Fatalf("the Export mail row = %q", row)
	}
	form := formFields(t, exportImport(), `data-admin-policy-inline="`+key+`"`)
	form.Set("value", "false")
	if saved := postSecuritySettings(t, stack, views.AdminPolicySettingPath(key), form, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "false" {
		t.Fatalf("turning it off = %d, stored %s", saved.Code, storedPolicyValue(t, db, policy.DefaultID, key))
	}
	if row := policyRow(t, exportImport(), key); !strings.Contains(row, `data-admin-policy-current="false"`) {
		t.Fatalf("after turning it off the row = %q", row)
	}

	// A dropdown is sent with the policy's version as it is now, so a
	// change made since isn't lost.
	key = policy.PasswordMinimumLength.Key
	row = policyRow(t, security(), key)
	for _, want := range []string{`data-admin-policy-select`, `data-admin-policy-current="15"`, ">64 characters<", "How many characters a new password needs.", `data-admin-policy-detail`, "Gofer never takes fewer than 15."} {
		if !strings.Contains(row, want) {
			t.Fatalf("the password row lacks %s: %q", want, row)
		}
	}
	form = formFields(t, security(), `data-admin-policy-inline="`+key+`"`)
	form.Set("value", "20")
	if saved := postSecuritySettings(t, stack, views.AdminPolicySettingPath(key), form, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "20" {
		t.Fatalf("20 characters = %d, stored %s", saved.Code, storedPolicyValue(t, db, policy.DefaultID, key))
	}
	// A setting changed in its row has no dialog.
	if dialog := getSecuritySettingsPath(t, stack, views.AdminPolicySettingPath(key), sessionCookie); dialog.Code != http.StatusNotFound {
		t.Fatalf("the password dialog = %d, want none", dialog.Code)
	}

	shown := security()
	if row := policyRow(t, shown, policy.MFARequired.Key); !strings.Contains(row, `data-admin-policy-confirm="true false"`) || !strings.Contains(row, `data-admin-policy-switch`) {
		t.Fatalf("the two-factor row = %q", row)
	}
	if row := policyRow(t, shown, policy.OwnProxies.Key); !strings.Contains(row, `data-admin-policy-confirm="false"`) || !strings.Contains(row, `data-admin-policy-confirm-path="`+views.AdminPolicySettingPath(policy.OwnProxies.Key)+`"`) {
		t.Fatalf("the own proxies row = %q", row)
	}
	if row := policyRow(t, shown, policy.SignInMethods.Key); !strings.Contains(row, `data-admin-policy-edit="`+policy.SignInMethods.Key+`"`) || strings.Contains(row, `data-admin-policy-inline`) {
		t.Fatalf("the sign-in methods row = %q", row)
	}

	// The own proxies switch opens the dialog with the choice it was
	// turned to.
	for value, radio := range map[string]string{"false": "admin-policy-own-proxies-off", "true": "admin-policy-own-proxies-on"} {
		dialog := getSecuritySettingsPath(t, stack, views.AdminPolicySettingPath(policy.OwnProxies.Key)+"?value="+value, sessionCookie).Body.String()
		if !regexp.MustCompile(`id="` + radio + `" name="value" value="` + value + `" checked`).MatchString(dialog) {
			t.Fatalf("?value=%s doesn't have %s chosen: %q", value, radio, dialog)
		}
	}
}

// A named policy's dropdown has "Not set" first, to leave the setting to
// the policies after it.
func TestNamedPolicyRowsChangeSettingsInPlace(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	key := policy.ProfileTransfer.Key
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", views.AdminPolicyTabExportImport), sessionCookie).Body.String()
	}
	row := policyRow(t, page(), key)
	for _, want := range []string{`data-admin-policy-select`, `data-admin-policy-current=""`, `data-tui-selectbox-value="" data-tui-selectbox-selected="true"`, ">Allowed<", ">Not allowed<"} {
		if !strings.Contains(row, want) {
			t.Fatalf("the row lacks %s: %q", want, row)
		}
	}
	if strings.Contains(row, "The policies after this one") {
		t.Fatalf("the row explains Not set: %q", row)
	}
	action := views.AdminNamedPolicySettingPath("p-office", key)
	for _, step := range []struct{ value, stored string }{{"true", "true"}, {"", ""}} {
		form := formFields(t, page(), `data-admin-policy-inline="`+key+`"`)
		form.Set("value", step.value)
		if saved := postSecuritySettings(t, stack, action, form, sessionCookie); saved.Code != http.StatusSeeOther {
			t.Fatalf("%q = %d %q", step.value, saved.Code, saved.Body.String())
		}
		if stored := storedPolicyValue(t, db, "p-office", key); stored != step.stored {
			t.Fatalf("%q stored %s", step.value, stored)
		}
	}
	// "Not set" says all it needs to in the dropdown: the row doesn't
	// explain it again.
	form := formFields(t, page(), `data-admin-policy-inline="`+key+`"`)
	form.Set("value", "false")
	postSecuritySettings(t, stack, action, form, sessionCookie)
	if row := policyRow(t, page(), key); strings.Contains(row, "The policies after this one") || strings.Contains(row, `data-admin-policy-source`) || !strings.Contains(row, `data-admin-policy-current="false"`) {
		t.Fatalf("after Not allowed the row = %q", row)
	}
	// A setting changed in its row has no dialog.
	if dialog := getSecuritySettingsPath(t, stack, action, sessionCookie); dialog.Code != http.StatusNotFound {
		t.Fatalf("the dialog = %d, want none", dialog.Code)
	}
}

// A setting that's set has a button to take it back: on the Default policy
// to the built-in default, and on a named one to "Not set". Dialogs open
// from a pencil, each with a tooltip saying what it does.
func TestPolicyRowsTakeSettingsBack(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	security := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie).Body.String()
	}
	reset := func(page, key, action string) *http.Response {
		t.Helper()
		form := formFields(t, page, `data-admin-policy-reset-form="`+key+`"`)
		return postSecuritySettings(t, stack, action, form, sessionCookie).Result()
	}

	key := policy.PasswordMinimumLength.Key
	if row := policyRow(t, security(), key); strings.Contains(row, `data-admin-policy-reset`) {
		t.Fatalf("the built-in length has a reset: %q", row)
	}
	form := formFields(t, security(), `data-admin-policy-inline="`+key+`"`)
	form.Set("value", "20")
	postSecuritySettings(t, stack, views.AdminPolicySettingPath(key), form, sessionCookie)
	row := policyRow(t, security(), key)
	if !strings.Contains(row, `data-admin-policy-reset-form="`+key+`"`) || !strings.Contains(row, ">Back to the built-in default<") {
		t.Fatalf("a set length has no reset: %q", row)
	}
	if answer := reset(security(), key, views.AdminPolicySettingPath(key)); answer.StatusCode != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "" {
		t.Fatalf("reset = %d, stored %s", answer.StatusCode, storedPolicyValue(t, db, policy.DefaultID, key))
	}
	if row := policyRow(t, security(), key); policyRowValue(t, row, key) != "15 characters" || strings.Contains(row, `data-admin-policy-reset`) {
		t.Fatalf("after the reset the row = %q", row)
	}

	// Sign-in methods change in their dialog, opened from a pencil.
	if row := policyRow(t, security(), policy.SignInMethods.Key); !strings.Contains(row, `data-admin-policy-edit="`+policy.SignInMethods.Key+`"`) || !strings.Contains(row, ">Change<") || !strings.Contains(row, `aria-label="Change Sign-in methods"`) {
		t.Fatalf("the sign-in methods row = %q", row)
	}

	// A list is emptied.
	key = policy.MailAllowedDomains.Key
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, '["example.com"]', CURRENT_TIMESTAMP)`, policy.DefaultID, key); err != nil {
		t.Fatal(err)
	}
	accounts := getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabAccounts), sessionCookie).Body.String()
	if answer := reset(accounts, key, views.AdminPolicySettingPath(key)); answer.StatusCode != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "" {
		t.Fatalf("emptying the list = %d, stored %s", answer.StatusCode, storedPolicyValue(t, db, policy.DefaultID, key))
	}

	// A setting kept where it lives goes back through its dialog.
	sent := formFields(t, security(), `data-admin-policy-inline="`+policy.OwnProxies.Key+`"`)
	sent.Set("reset", "1")
	if answer := postSecuritySettings(t, stack, views.AdminPolicySettingPath(policy.OwnProxies.Key), sent, sessionCookie); answer.Code != http.StatusBadRequest {
		t.Fatalf("resetting own proxies in place = %d", answer.Code)
	}

	// A named policy's setting goes back to Not set.
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	key = policy.ProfileTransfer.Key
	named := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", views.AdminPolicyTabExportImport), sessionCookie).Body.String()
	}
	if row := policyRow(t, named(), key); strings.Contains(row, `data-admin-policy-reset`) {
		t.Fatalf("a setting that isn't set has a reset: %q", row)
	}
	form = formFields(t, named(), `data-admin-policy-inline="`+key+`"`)
	form.Set("value", "false")
	postSecuritySettings(t, stack, views.AdminNamedPolicySettingPath("p-office", key), form, sessionCookie)
	if row := policyRow(t, named(), key); !strings.Contains(row, ">Back to Not set<") {
		t.Fatalf("a set setting has no reset: %q", row)
	}
	if answer := reset(named(), key, views.AdminNamedPolicySettingPath("p-office", key)); answer.StatusCode != http.StatusSeeOther || storedPolicyValue(t, db, "p-office", key) != "" {
		t.Fatalf("Back to Not set = %d, stored %s", answer.StatusCode, storedPolicyValue(t, db, "p-office", key))
	}
}
