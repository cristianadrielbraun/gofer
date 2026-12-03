package handler

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// policyRowValue is the value a policy page's row for key shows.
func policyRowValue(t *testing.T, body, key string) string {
	t.Helper()
	found := regexp.MustCompile(`(?s)data-admin-policy-setting="` + regexp.QuoteMeta(key) + `".*?data-admin-policy-value[^>]*>\s*([^<]*?)\s*<`).FindStringSubmatch(body)
	if found == nil {
		t.Fatalf("no row for %s in %q", key, body)
	}
	return html.UnescapeString(found[1])
}

// chosenPolicyValue is the choice a policy dialog has chosen, by its
// radio's id.
func chosenPolicyValue(t *testing.T, dialog string) string {
	t.Helper()
	var chosen []string
	for _, input := range regexp.MustCompile(`<input[^>]*>`).FindAllString(dialog, -1) {
		if regexp.MustCompile(`\schecked(\s|>|/)`).MatchString(input) {
			if id := regexp.MustCompile(`id="(admin-policy-value-[^"]*)"`).FindStringSubmatch(input); id != nil {
				chosen = append(chosen, id[1])
			}
		}
	}
	if len(chosen) != 1 {
		t.Fatalf("the dialog has %v chosen: %q", chosen, dialog)
	}
	return chosen[0]
}

// storedPolicyValue is what a policy stores for key, or "" when it stores
// nothing.
func storedPolicyValue(t *testing.T, db *storage.DB, policyID, key string) string {
	t.Helper()
	var stored string
	err := db.Read().QueryRowContext(t.Context(), `SELECT COALESCE((SELECT value_json FROM policy_values WHERE policy_id = ? AND setting_key = ?), '')`, policyID, key).Scan(&stored)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestDefaultPolicySessionLengthsOfferTheirChoices(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie).Body.String()
	}
	// Until they're changed, sessions last as long as they always did.
	for key, label := range map[string]string{policy.SessionIdleTimeout.Key: "Sign out after inactivity", policy.SessionLifetime.Key: "Maximum session length"} {
		if shown := page(); policyRowValue(t, shown, key) != "30 days" || !strings.Contains(shown, label) {
			t.Fatalf("the Sign-in tab's %s row = %q", key, shown)
		}
	}

	key := policy.SessionIdleTimeout.Key
	action := views.AdminPolicySettingPath(key)
	dialog := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	for _, want := range []string{
		`data-admin-policy-choices`, `id="admin-policy-value-15m"`, `value="&#34;15m&#34;"`, ">15 minutes<", ">90 days<",
		"Administrators follow the Default policy&#39;s time.",
	} {
		if !strings.Contains(dialog, want) {
			t.Fatalf("the dialog lacks %s: %q", want, dialog)
		}
	}
	if chosen := chosenPolicyValue(t, dialog); chosen != "admin-policy-value-30d" {
		t.Fatalf("the dialog has %s chosen, not today's 30 days", chosen)
	}
	// The Default policy always sets a length. The page around the dialog
	// has the other length's dropdown, with its own choices.
	choices := dialog[strings.Index(dialog, `data-admin-policy-form="`+key+`"`):]
	if strings.Contains(choices, "Not set") || strings.Contains(choices, `value="&#34;12h&#34;"`) {
		t.Fatalf("the dialog offers a choice it doesn't have: %q", dialog)
	}
	form := formFields(t, dialog, `data-admin-policy-form="`+key+`"`)
	choose := func(form url.Values, value string) *http.Response {
		t.Helper()
		sent := url.Values{}
		for name, values := range form {
			sent[name] = values
		}
		sent.Set("value", value)
		return postSecuritySettings(t, stack, action, sent, sessionCookie).Result()
	}

	for _, refused := range []string{`"2w"`, `"12h"`, `15m`, ``} {
		if answer := choose(form, refused); answer.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s = %d", refused, answer.StatusCode)
		}
	}
	if stored := storedPolicyValue(t, db, policy.DefaultID, key); stored != "" {
		t.Fatalf("a refused length was stored: %s", stored)
	}
	if saved := choose(form, `"15m"`); saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("15 minutes = %d", saved.StatusCode)
	}
	if stored := storedPolicyValue(t, db, policy.DefaultID, key); stored != `"15m"` {
		t.Fatalf("stored %s", stored)
	}
	if shown := policyRowValue(t, page(), key); shown != "15 minutes" {
		t.Fatalf("the row shows %q", shown)
	}
	again := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	if chosen := chosenPolicyValue(t, again); chosen != "admin-policy-value-15m" {
		t.Fatalf("the dialog has %s chosen, not 15 minutes", chosen)
	}
	// A form from before that change is out of date; one from after it
	// isn't.
	if stale := choose(form, `"1h"`); stale.StatusCode != http.StatusConflict {
		t.Fatalf("a stale form = %d", stale.StatusCode)
	}
	if stored := storedPolicyValue(t, db, policy.DefaultID, key); stored != `"15m"` {
		t.Fatalf("a stale form stored %s", stored)
	}
	if saved := choose(formFields(t, again, `data-admin-policy-form="`+key+`"`), `"1h"`); saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("1 hour from a fresh form = %d", saved.StatusCode)
	}
	if stored := storedPolicyValue(t, db, policy.DefaultID, key); stored != `"1h"` {
		t.Fatalf("stored %s", stored)
	}
}

func TestNamedPolicySessionLengthsCanBeLeftToOthers(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines-moreau")
	for _, statement := range []string{
		`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-office', 'user', 'ines-moreau', CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	key := policy.SessionLifetime.Key
	action := views.AdminNamedPolicySettingPath("p-office", key)
	choose := func(value string) *http.Response {
		t.Helper()
		form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
		form.Set("value", value)
		return postSecuritySettings(t, stack, action, form, sessionCookie).Result()
	}
	dialog := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	for _, want := range []string{"Not set", `data-admin-policy-choices`, `value="&#34;12h&#34;"`, ">12 hours<"} {
		if !strings.Contains(dialog, want) {
			t.Fatalf("the dialog lacks %s: %q", want, dialog)
		}
	}
	if chosen := chosenPolicyValue(t, dialog); chosen != "admin-policy-value-unset" {
		t.Fatalf("a policy that doesn't set it has %s chosen", chosen)
	}

	if saved := choose(`"12h"`); saved.StatusCode != http.StatusSeeOther {
		t.Fatalf("12 hours = %d", saved.StatusCode)
	}
	if stored := storedPolicyValue(t, db, "p-office", key); stored != `"12h"` {
		t.Fatalf("stored %s", stored)
	}
	if chosen := chosenPolicyValue(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()); chosen != "admin-policy-value-12h" {
		t.Fatalf("the dialog has %s chosen, not 12 hours", chosen)
	}
	policyPage := getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", ""), sessionCookie).Body.String()
	if shown := policyRowValue(t, policyPage, key); shown != "12 hours" {
		t.Fatalf("the policy's row shows %q", shown)
	}
	// Her Policy tab says how long her sessions last, and which policy says.
	person := getSecuritySettingsPath(t, stack, views.AdminUserPagePath("ines-moreau", views.AdminUserTabPolicy, ""), sessionCookie).Body.String()
	if policyRowValue(t, person, key) != "12 hours" || policyRowValue(t, person, policy.SessionIdleTimeout.Key) != "30 days" {
		t.Fatalf("her Policy tab = %q", person)
	}

	if refused := choose(`"2w"`); refused.StatusCode < 400 {
		t.Fatalf("a length it doesn't offer = %d", refused.StatusCode)
	}
	if stored := storedPolicyValue(t, db, "p-office", key); stored != `"12h"` {
		t.Fatalf("a refused length stored %s", stored)
	}
	if unset := choose(""); unset.StatusCode != http.StatusSeeOther {
		t.Fatalf("not set = %d", unset.StatusCode)
	}
	if stored := storedPolicyValue(t, db, "p-office", key); stored != "" {
		t.Fatalf("left to others, it stored %s", stored)
	}
	if shown := policyRowValue(t, getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", ""), sessionCookie).Body.String(), key); shown != "Not set" {
		t.Fatalf("the policy's row shows %q", shown)
	}
}
