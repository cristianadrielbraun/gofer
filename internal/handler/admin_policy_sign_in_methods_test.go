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

// formFields are the hidden fields of the form marked with attribute, the
// way the browser would send them.
func formFields(t *testing.T, body, attribute string) url.Values {
	t.Helper()
	form := regexp.MustCompile(`(?s)<form[^>]*` + regexp.QuoteMeta(attribute) + `[^>]*>(.*?)</form>`).FindStringSubmatch(body)
	if form == nil {
		t.Fatalf("no form marked %s in %q", attribute, body)
	}
	fields := url.Values{}
	for _, input := range regexp.MustCompile(`<input type="hidden" name="([^"]*)" value="([^"]*)"`).FindAllStringSubmatch(form[1], -1) {
		fields.Add(html.UnescapeString(input[1]), html.UnescapeString(input[2]))
	}
	return fields
}

// storedSignInMethods is what a policy stores for its ways to sign in, or
// "" when it stores nothing.
func storedSignInMethods(t *testing.T, db *storage.DB, policyID string) string {
	t.Helper()
	var stored string
	err := db.Read().QueryRowContext(t.Context(), `SELECT COALESCE((SELECT value_json FROM policy_values WHERE policy_id = ? AND setting_key = ?), '')`, policyID, policy.SignInMethods.Key).Scan(&stored)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestDefaultPolicySignInMethodsAskFirstAndShowWhoCantSignIn(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines-moreau")
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO password_credentials (user_id, password_hash, created_at, changed_at) VALUES ('ines-moreau', 'password-hash', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	key := policy.SignInMethods.Key
	action := views.AdminPolicySettingPath(key)
	if page := getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie).Body.String(); !strings.Contains(page, `data-admin-policy-setting="`+key+`"`) || !strings.Contains(page, "Every way") {
		t.Fatalf("the Sign-in tab doesn't show every way allowed: %q", page)
	}

	// The dialog offers only the ways this server does.
	dialog := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	for _, want := range []string{`value="password"`, `value="passkey"`, "Only the ways this server offers are listed."} {
		if !strings.Contains(dialog, want) {
			t.Fatalf("the dialog lacks %s: %q", want, dialog)
		}
	}
	if strings.Contains(dialog, `value="google"`) || strings.Contains(dialog, `value="microsoft"`) {
		t.Fatalf("the dialog offers a way this server doesn't: %q", dialog)
	}
	form := formFields(t, dialog, `data-admin-policy-form="`+key+`"`)

	if none := postSecuritySettings(t, stack, action, form, sessionCookie); none.Code != http.StatusBadRequest || !strings.Contains(none.Body.String(), "Choose at least one way to sign in.") {
		t.Fatalf("no way chosen = %d %q", none.Code, none.Body.String())
	}

	// Ines signs in with a password, so leaving it out asks first.
	form.Set("option", policy.SignInPasskey)
	asks := postSecuritySettings(t, stack, action, form, sessionCookie)
	body := asks.Body.String()
	if asks.Code != http.StatusOK || !strings.Contains(body, "data-admin-sign-in-methods-confirm") ||
		!strings.Contains(body, "Take a way to sign in from 1 person?") || !strings.Contains(body, "1 person will have no way left to sign in:") ||
		!strings.Contains(body, ">ines-moreau</a>") {
		t.Fatalf("leaving passwords out = %d %q", asks.Code, body)
	}
	if stored := storedSignInMethods(t, db, policy.DefaultID); stored != "" {
		t.Fatalf("the change was made before it was confirmed: %s", stored)
	}
	confirmed := postSecuritySettings(t, stack, action, formFields(t, body, "data-admin-sign-in-methods-confirm"), sessionCookie)
	if confirmed.Code != http.StatusSeeOther {
		t.Fatalf("confirmed = %d %q", confirmed.Code, confirmed.Body.String())
	}
	// Ways the server doesn't offer are left out with the ones unchecked.
	if stored := storedSignInMethods(t, db, policy.DefaultID); stored != `["passkey"]` {
		t.Fatalf("stored %s", stored)
	}

	// Everywhere the console shows people, it says she can't sign in.
	cantSignIn := views.AdminUsersQuery{Attention: "cant_sign_in"}.Path(1)
	defaultPage := getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie).Body.String()
	if !strings.Contains(defaultPage, "1 person can&#39;t sign in because of this policy") || !strings.Contains(defaultPage, `href="`+html.EscapeString(cantSignIn)+`"`) ||
		!strings.Contains(defaultPage, ">Passkey<") {
		t.Fatalf("the Default policy's row = %q", defaultPage)
	}
	if list := getSecuritySettingsPath(t, stack, views.AdminPoliciesPath, sessionCookie).Body.String(); !strings.Contains(list, "data-admin-policy-cant-sign-in") || !strings.Contains(list, "1 can&#39;t sign in") {
		t.Fatalf("the Policies list = %q", list)
	}
	users := getSecuritySettingsPath(t, stack, cantSignIn, sessionCookie).Body.String()
	if !strings.Contains(users, "ines-moreau") || !strings.Contains(users, "data-admin-user-cant-sign-in") {
		t.Fatalf("the Users page's Can't sign in = %q", users)
	}
	person := getSecuritySettingsPath(t, stack, views.AdminUserPagePath("ines-moreau", "", ""), sessionCookie).Body.String()
	if !strings.Contains(person, "data-admin-user-cant-sign-in-notice") || !strings.Contains(person, `href="`+views.AdminDefaultPolicyPath+`" class="font-medium text-primary underline-offset-4 hover:underline" data-admin-user-sign-in-policy`) {
		t.Fatalf("her page = %q", person)
	}
	if overview := getSecuritySettingsPath(t, stack, "/admin/overview", sessionCookie).Body.String(); !strings.Contains(overview, "1 person can&#39;t sign in because of their policies") {
		t.Fatalf("the overview = %q", overview)
	}
}

func TestNamedPolicySignInMethodsChooseOnlySomeWaysOrLeaveThemToOthers(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	key := policy.SignInMethods.Key
	action := views.AdminNamedPolicySettingPath("p-office", key)
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", ""), sessionCookie).Body.String()
	}
	choose := func(value string, methods ...string) *http.Response {
		t.Helper()
		form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
		form.Set("value", value)
		form["option"] = methods
		return postSecuritySettings(t, stack, action, form, sessionCookie).Result()
	}
	if !strings.Contains(page(), `data-admin-policy-setting="`+key+`"`) {
		t.Fatal("the policy's Sign-in tab doesn't show its ways to sign in")
	}
	dialog := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	if !strings.Contains(dialog, "Only these ways") || !strings.Contains(dialog, `value="passkey"`) {
		t.Fatalf("the dialog = %q", dialog)
	}

	refused := postSecuritySettings(t, stack, action, func() url.Values {
		form := formFields(t, dialog, `data-admin-policy-form="`+key+`"`)
		form.Set("value", "set")
		return form
	}(), sessionCookie)
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "Choose at least one way to sign in.") || storedSignInMethods(t, db, "p-office") != "" {
		t.Fatalf("no way chosen = %d %q", refused.Code, refused.Body.String())
	}

	// Some ways leave out the ones this server doesn't offer yet; every way
	// includes them.
	for _, step := range []struct {
		value   string
		methods []string
		stored  string
		shown   string
	}{
		{"set", []string{"password"}, `["password"]`, ">Password<"},
		{"set", []string{"password", "passkey"}, `["passkey","password"]`, ">Password, Passkey<"},
		{"", nil, "", ">Not set<"},
		{"set", []string{"passkey", "password"}, `["google","mail","microsoft","oidc","passkey","password"]`, ">Every way<"},
	} {
		if saved := choose(step.value, step.methods...); saved.StatusCode != http.StatusSeeOther {
			t.Fatalf("%q %v = %d", step.value, step.methods, saved.StatusCode)
		}
		if stored := storedSignInMethods(t, db, "p-office"); stored != step.stored {
			t.Fatalf("%q %v stored %s, want %s", step.value, step.methods, stored, step.stored)
		}
		if shown := page(); !strings.Contains(shown, step.shown) {
			t.Fatalf("%q %v isn't shown as %s: %q", step.value, step.methods, step.shown, shown)
		}
	}
}
