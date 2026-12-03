package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Default policy's Mail tab chooses the types of account people can
// have, with a checkbox for each, and the most accounts each can have.
func TestDefaultPolicyChoosesAccountTypesAndTheMostAccounts(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines-moreau")
	types, most := policy.MailAccountTypes.Key, policy.MailMaxAccounts.Key
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabAccounts), sessionCookie).Body.String()
	}
	shown := page()
	if got := policyRowValue(t, shown, types); got != "Every type" {
		t.Fatalf("the account types row = %q", got)
	}
	if got := policyRowValue(t, shown, most); got != "No limit" {
		t.Fatalf("the most accounts row = %q", got)
	}

	action := views.AdminPolicySettingPath(types)
	dialog := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	for _, want := range []string{">IMAP and iCloud<", ">Gmail<", ">Outlook<", ">JMAP<", ">Calendars or contacts only<", `name="option"`, `value="dav"`} {
		if !strings.Contains(dialog, want) {
			t.Fatalf("the dialog lacks %s: %q", want, dialog)
		}
	}
	if strings.Count(dialog, " checked") < 5 {
		t.Fatalf("every type isn't checked: %q", dialog)
	}
	choose := func(options ...string) *http.Response {
		t.Helper()
		form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+types+`"`)
		form["option"] = options
		return postSecuritySettings(t, stack, action, form, sessionCookie).Result()
	}
	refused := choose()
	if refused.StatusCode != http.StatusBadRequest || storedPolicyValue(t, db, policy.DefaultID, types) != "" {
		t.Fatalf("no type chosen = %d", refused.StatusCode)
	}
	for _, step := range []struct {
		options       []string
		stored, shown string
	}{
		{[]string{"gmail", "imap", "nonsense"}, `["gmail","imap"]`, "IMAP and iCloud, Gmail"},
		{[]string{"dav", "gmail", "imap", "jmap", "outlook"}, `["dav","gmail","imap","jmap","outlook"]`, "Every type"},
		{[]string{"dav"}, `["dav"]`, "Calendars or contacts only"},
	} {
		if saved := choose(step.options...); saved.StatusCode != http.StatusSeeOther {
			t.Fatalf("%v = %d", step.options, saved.StatusCode)
		}
		if stored := storedPolicyValue(t, db, policy.DefaultID, types); stored != step.stored {
			t.Fatalf("%v stored %s", step.options, stored)
		}
		if got := policyRowValue(t, page(), types); got != step.shown {
			t.Fatalf("%v shown as %q", step.options, got)
		}
	}
	// A person's Policy tab says what applies to them.
	person := getSecuritySettingsPath(t, stack, views.AdminUserPagePath("ines-moreau", views.AdminUserTabPolicy, ""), sessionCookie).Body.String()
	if got := policyRowValue(t, person, types); got != "Calendars or contacts only" {
		t.Fatalf("her Policy tab shows %q", got)
	}

	action = views.AdminPolicySettingPath(most)
	dialog = getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	for _, want := range []string{">No limit<", ">1 account<", ">50 accounts<", `id="admin-policy-value-10"`} {
		if !strings.Contains(dialog, want) {
			t.Fatalf("the dialog lacks %s: %q", want, dialog)
		}
	}
	if chosen := chosenPolicyValue(t, dialog); chosen != "admin-policy-value-0" {
		t.Fatalf("the dialog has %s chosen, not no limit", chosen)
	}
	set := func(value string) *http.Response {
		t.Helper()
		form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+most+`"`)
		form.Set("value", value)
		return postSecuritySettings(t, stack, action, form, sessionCookie).Result()
	}
	for _, refused := range []string{`4`, `-1`, `1001`, `"5"`, ``} {
		if answer := set(refused); answer.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s = %d", refused, answer.StatusCode)
		}
	}
	if saved := set(`5`); saved.StatusCode != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, most) != `5` {
		t.Fatalf("5 = %d, stored %s", saved.StatusCode, storedPolicyValue(t, db, policy.DefaultID, most))
	}
	if got := policyRowValue(t, page(), most); got != "5 accounts" {
		t.Fatalf("the most accounts row = %q", got)
	}
}

// A named policy can leave the account types to the policies after it, or
// allow only the types checked, and can set the most accounts.
func TestNamedPolicyChoosesAccountTypesAndTheMostAccounts(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	types, most := policy.MailAccountTypes.Key, policy.MailMaxAccounts.Key
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", views.AdminPolicyTabAccounts), sessionCookie).Body.String()
	}
	if shown := page(); policyRowValue(t, shown, types) != "Not set" || policyRowValue(t, shown, most) != "Not set" {
		t.Fatalf("the policy's Mail tab = %q", shown)
	}
	action := views.AdminNamedPolicySettingPath("p-office", types)
	dialog := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	if !strings.Contains(dialog, "Only these types") || !strings.Contains(dialog, "People this policy applies to can add only the types checked.") ||
		!strings.Contains(dialog, "data-admin-policy-only") || !strings.Contains(dialog, `value="jmap"`) {
		t.Fatalf("the dialog = %q", dialog)
	}
	choose := func(value string, options ...string) *http.Response {
		t.Helper()
		form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+types+`"`)
		form.Set("value", value)
		form["option"] = options
		return postSecuritySettings(t, stack, action, form, sessionCookie).Result()
	}
	refused := choose("set")
	if refused.StatusCode != http.StatusBadRequest || storedPolicyValue(t, db, "p-office", types) != "" {
		t.Fatalf("no type chosen = %d", refused.StatusCode)
	}
	if body := postSecuritySettings(t, stack, action, func() map[string][]string {
		form := formFields(t, dialog, `data-admin-policy-form="`+types+`"`)
		form.Set("value", "set")
		return form
	}(), sessionCookie).Body.String(); !strings.Contains(body, "Choose at least one type of account.") {
		t.Fatalf("the refusal doesn't say why: %q", body)
	}
	for _, step := range []struct {
		value         string
		options       []string
		stored, shown string
	}{
		{"set", []string{"jmap"}, `["jmap"]`, "JMAP"},
		{"", nil, "", "Not set"},
		{"set", []string{"imap", "outlook"}, `["imap","outlook"]`, "IMAP and iCloud, Outlook"},
	} {
		if saved := choose(step.value, step.options...); saved.StatusCode != http.StatusSeeOther {
			t.Fatalf("%q %v = %d", step.value, step.options, saved.StatusCode)
		}
		if stored := storedPolicyValue(t, db, "p-office", types); stored != step.stored {
			t.Fatalf("%q %v stored %s", step.value, step.options, stored)
		}
		if got := policyRowValue(t, page(), types); got != step.shown {
			t.Fatalf("%q %v shown as %q", step.value, step.options, got)
		}
	}

	action = views.AdminNamedPolicySettingPath("p-office", most)
	form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+most+`"`)
	form.Set("value", "3")
	if saved := postSecuritySettings(t, stack, action, form, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyValue(t, db, "p-office", most) != "3" {
		t.Fatalf("3 = %d %q", saved.Code, saved.Body.String())
	}
	if got := policyRowValue(t, page(), most); got != "3 accounts" {
		t.Fatalf("the most accounts row = %q", got)
	}
}
