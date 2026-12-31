package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

const (
	twoFactorSettingPath  = "/admin/policies/default/settings/auth.mfa_required"
	ownProxiesSettingPath = "/admin/policies/default/settings/mail.own_proxies"
)

func TestPoliciesPageRequiresTwoFactorOfEveryoneAfterAPreview(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines.moreau", "pavel.arden")
	addBulkPeople(t, db, "disabled", "left.already")
	if _, err := manager.CreateAuthenticatedSession(t.Context(), "ines.moreau", "Ines's laptop", auth.AuthenticationMethodPassword, auth.AssuranceLevelSingleFactor); err != nil {
		t.Fatal(err)
	}

	if list := getSecuritySettingsPath(t, stack, views.AdminPoliciesPath, sessionCookie); list.Code != http.StatusOK ||
		!strings.Contains(list.Body.String(), `data-admin-policy-row="default"`) || !strings.Contains(list.Body.String(), "No policies yet") {
		t.Fatalf("Policies = %d %q", list.Code, list.Body.String())
	}
	// The Sign-in page's control moved here.
	for old, now := range map[string]string{"/admin/security/sign-in": views.AdminDefaultPolicyPath, "/admin/security/sign-in/two-factor": twoFactorSettingPath} {
		if moved := getSecuritySettingsPath(t, stack, old, sessionCookie); moved.Code != http.StatusFound || moved.Header().Get("Location") != now {
			t.Fatalf("%s = %d %q", old, moved.Code, moved.Header().Get("Location"))
		}
	}

	page := getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie)
	body := page.Body.String()
	for _, want := range []string{
		`data-admin-policy-setting="auth.mfa_required"`, "Two-factor sign-in", ">Administrators<",
		`data-admin-policy-confirm="true false" data-admin-policy-confirm-path="` + twoFactorSettingPath + `"`,
		`href="/admin/policies/default"`, ">Security<", `href="/admin/policies/default/accounts"`, ">Accounts<",
		`href="/admin/policies" data-admin-navigation-link`, `data-admin-policy-back`,
	} {
		if page.Code != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("Default policy = %d, missing %q: %q", page.Code, want, body)
		}
	}
	if strings.Contains(body, `href="/admin/users?attention=mfa_setup"`) || strings.Contains(body, "2 people") {
		t.Fatalf("the two-factor row counts people without an authenticator app: %q", body)
	}
	if strings.Contains(body, "data-admin-policy-source") || strings.Contains(body, "Set on the Default policy") || strings.Contains(body, "Built-in default") {
		t.Fatalf("Default policy rows say where values come from: %q", body)
	}
	if strings.Contains(body, `href="/admin/security/sign-in"`) || strings.Contains(body, "data-admin-two-factor-preview") {
		t.Fatalf("Default policy still links the Sign-in page, or opened a dialog: %q", body)
	}

	dialog := getSecuritySettingsPath(t, stack, twoFactorSettingPath, sessionCookie).Body.String()
	for _, want := range []string{
		`data-templ-default-open`, "data-admin-two-factor-preview", "2 people have no authenticator app yet",
		`href="/admin/users/ines.moreau/sign-in"`, "1 session that didn&#39;t use the authenticator app will end now.",
		`name="value" value="true"`,
	} {
		if !strings.Contains(dialog, want) {
			t.Fatalf("two-factor dialog missing %q: %q", want, dialog)
		}
	}
	if strings.Contains(dialog, "left.already") {
		t.Fatal("the preview named someone disabled")
	}

	if refused := postSecuritySettings(t, stack, twoFactorSettingPath, url.Values{"value": {"true"}}, sessionCookie); refused.Code != http.StatusForbidden {
		t.Fatalf("change without CSRF = %d", refused.Code)
	}
	csrf := csrfProofFromForm(t, dialog, twoFactorSettingPath)
	if invalid := postSecuritySettings(t, stack, twoFactorSettingPath, url.Values{"value": {"some_people"}, auth.CSRFFormFieldName: {csrf}}, sessionCookie); invalid.Code != http.StatusBadRequest {
		t.Fatalf("unknown value = %d", invalid.Code)
	}
	changed := postSecuritySettings(t, stack, twoFactorSettingPath, url.Values{"value": {"true"}, auth.CSRFFormFieldName: {csrf}}, sessionCookie)
	if changed.Code != http.StatusSeeOther || changed.Header().Get("Location") != views.AdminDefaultPolicyPath {
		t.Fatalf("require of everyone = %d %q %q", changed.Code, changed.Header().Get("Location"), changed.Body.String())
	}
	if flash, ok := adminFlashOf(t, changed); !ok || !strings.Contains(flash.Message, "1 session") {
		t.Fatalf("result = %+v %v", flash, ok)
	}
	var stored string
	var recorded int
	if err := db.Read().QueryRow(`SELECT mfa_policy FROM auth_system_state WHERE id = 1`).Scan(&stored); err != nil || stored != "all_users" {
		t.Fatalf("stored policy = %q, %v", stored, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'instance.mfa_policy_changed'`).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("audit records = %d, %v", recorded, err)
	}
	body = getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie).Body.String()
	if !strings.Contains(body, ">Everyone<") || !strings.Contains(body, "Enforced") {
		t.Fatalf("Default policy after the change = %q", body)
	}
	if dialog := getSecuritySettingsPath(t, stack, twoFactorSettingPath, sessionCookie).Body.String(); !strings.Contains(dialog, `name="value" value="false"`) ||
		strings.Contains(dialog, "data-admin-two-factor-sessions") {
		t.Fatalf("two-factor dialog once required of everyone = %q", dialog)
	}

	// A session that must verify again is asked to, and led back here.
	session, err := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	if err != nil || session == nil {
		t.Fatalf("session = %#v, %v", session, err)
	}
	if _, err := db.Write().Exec(`UPDATE sessions SET step_up_at = ? WHERE id = ?`, time.Now().UTC().Add(-time.Hour), session.ID); err != nil {
		t.Fatal(err)
	}
	stale := postSecuritySettings(t, stack, twoFactorSettingPath, url.Values{"value": {"false"}, auth.CSRFFormFieldName: {csrf}}, sessionCookie)
	if body := stale.Body.String(); stale.Code != http.StatusForbidden || !strings.Contains(body, `admin-security-verification-dialog`) ||
		!strings.Contains(body, `name="return_to" value="`+twoFactorSettingPath+`"`) {
		t.Fatalf("change from a stale session = %d %q", stale.Code, body)
	}
}

func TestPoliciesPageAllowsPeoplesOwnProxies(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	// People find their own proxies on Settings' Security page, so the
	// setting is on the Security tab, not Accounts.
	if page := getSecuritySettingsPath(t, stack, "/admin/policies/default/accounts", sessionCookie).Body.String(); strings.Contains(page, `data-admin-policy-setting="mail.own_proxies"`) {
		t.Fatalf("Accounts tab has own proxies = %q", page)
	}
	page := getSecuritySettingsPath(t, stack, "/admin/policies/default", sessionCookie).Body.String()
	if !strings.Contains(page, `data-admin-policy-setting="mail.own_proxies"`) || !strings.Contains(page, "Not allowed") {
		t.Fatalf("Security tab = %q", page)
	}
	dialog := getSecuritySettingsPath(t, stack, ownProxiesSettingPath, sessionCookie).Body.String()
	if !strings.Contains(dialog, "Nobody has saved a proxy of their own.") || !strings.Contains(dialog, `checked id="admin-policy-own-proxies-off" name="value" value="false"`) {
		t.Fatalf("own proxies dialog = %q", dialog)
	}
	csrf := csrfProofFromForm(t, dialog, ownProxiesSettingPath)
	allowed := postSecuritySettings(t, stack, ownProxiesSettingPath, url.Values{"value": {"true"}, auth.CSRFFormFieldName: {csrf}}, sessionCookie)
	if allowed.Code != http.StatusSeeOther || allowed.Header().Get("Location") != "/admin/policies/default" {
		t.Fatalf("allow = %d %q %q", allowed.Code, allowed.Header().Get("Location"), allowed.Body.String())
	}
	var stored, recorded int
	if err := db.Read().QueryRow(`SELECT people_add FROM outbound_proxy_policy WHERE singleton = 1`).Scan(&stored); err != nil || stored != 1 {
		t.Fatalf("stored = %d, %v", stored, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'security.proxy_policy_changed'`).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("audit records = %d, %v", recorded, err)
	}
	if page := getSecuritySettingsPath(t, stack, "/admin/policies/default", sessionCookie).Body.String(); !strings.Contains(page, ">Allowed<") {
		t.Fatalf("Security tab after allowing = %q", page)
	}
	// The same value again changes nothing and records nothing.
	postSecuritySettings(t, stack, ownProxiesSettingPath, url.Values{"value": {"true"}, auth.CSRFFormFieldName: {csrf}}, sessionCookie)
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'security.proxy_policy_changed'`).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("audit records after the same value = %d, %v", recorded, err)
	}
	if missing := getSecuritySettingsPath(t, stack, "/admin/policies/default/settings/auth.unknown", sessionCookie); missing.Code != http.StatusNotFound {
		t.Fatalf("unknown setting = %d", missing.Code)
	}
}

func TestVerificationLeadsBackToPolicyPages(t *testing.T) {
	for value, want := range map[string]string{
		"/admin/policies/default":                               "/admin/policies/default",
		"/admin/policies/default/accounts":                      "/admin/policies/default/accounts",
		"/admin/policies/default/settings/auth.mfa_required":    "/admin/policies/default/settings/auth.mfa_required",
		"/admin/policies/default/settings/auth.nope":            "",
		"/admin/policies/default/elsewhere":                     "",
		"/admin/policies/default/settings/mail.own_proxies?x=1": "",
	} {
		if got := adminSecurityVerificationReturnTo(value); got != want {
			t.Errorf("return to %q = %q, want %q", value, got, want)
		}
	}
}

func TestPoliciesAreCreatedOrderedAssignedAndDeleted(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines.moreau", "pavel.arden")
	if _, err := db.Write().Exec(`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-field', 'Field team', 'field team', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}

	list := getSecuritySettingsPath(t, stack, views.AdminPoliciesPath, sessionCookie).Body.String()
	csrf := csrfProofFromForm(t, list, views.AdminPoliciesPath)
	create := func(name string) string {
		t.Helper()
		response := postSecuritySettings(t, stack, views.AdminPoliciesPath, url.Values{"name": {name}, auth.CSRFFormFieldName: {csrf}}, sessionCookie)
		location := response.Header().Get("Location")
		if response.Code != http.StatusSeeOther || !strings.HasPrefix(location, views.AdminPoliciesPath+"/") {
			t.Fatalf("create %s = %d %q %q", name, response.Code, location, response.Body.String())
		}
		return strings.TrimPrefix(location, views.AdminPoliciesPath+"/")
	}
	contractors := create("Contractors")
	finance := create("Finance")
	if taken := postSecuritySettings(t, stack, views.AdminPoliciesPath, url.Values{"name": {"default POLICY"}, auth.CSRFFormFieldName: {csrf}}, sessionCookie); taken.Code != http.StatusBadRequest ||
		!strings.Contains(taken.Body.String(), "Another policy already has this name.") {
		t.Fatalf("the Default policy's name = %d %q", taken.Code, taken.Body.String())
	}

	// Finance moves above Contractors.
	list = getSecuritySettingsPath(t, stack, views.AdminPoliciesPath, sessionCookie).Body.String()
	if strings.Index(list, `data-admin-policy-row="`+contractors+`"`) > strings.Index(list, `data-admin-policy-row="`+finance+`"`) ||
		strings.Index(list, `data-admin-policy-row="`+finance+`"`) > strings.Index(list, `data-admin-policy-row="default"`) {
		t.Fatalf("order before moving = %q", list)
	}
	move := views.AdminPolicyPath(finance, "move")
	if moved := postSecuritySettings(t, stack, move, url.Values{"move": {"up"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, list, move)}}, sessionCookie); moved.Code != http.StatusSeeOther {
		t.Fatalf("move up = %d %q", moved.Code, moved.Body.String())
	}
	list = getSecuritySettingsPath(t, stack, views.AdminPoliciesPath, sessionCookie).Body.String()
	if strings.Index(list, `data-admin-policy-row="`+finance+`"`) > strings.Index(list, `data-admin-policy-row="`+contractors+`"`) {
		t.Fatalf("order after moving = %q", list)
	}

	// A setting on a named policy: every one applies, none is flagged as
	// not applied yet.
	page := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(finance, ""), sessionCookie).Body.String()
	if !strings.Contains(page, `data-admin-policy-setting="auth.mfa_required"`) || !strings.Contains(page, "Not set") ||
		strings.Contains(page, "not applied yet") || strings.Contains(page, "audit.security_retention_days") {
		t.Fatalf("Finance's Security tab = %q", page)
	}
	if !strings.Contains(page, `data-admin-policy-setting="mail.own_proxies"`) {
		t.Fatalf("Finance's Security tab lacks own proxies = %q", page)
	}
	if accounts := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(finance, views.AdminPolicyTabAccounts), sessionCookie).Body.String(); !strings.Contains(accounts, `data-admin-policy-setting="mail.account_types"`) || strings.Contains(accounts, "mail.own_proxies") || strings.Contains(accounts, "not applied yet") {
		t.Fatalf("Finance's Accounts tab = %q", accounts)
	}
	settingPath := views.AdminNamedPolicySettingPath(finance, "auth.mfa_required")
	security := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(finance, ""), sessionCookie).Body.String()
	if row := policyRow(t, security, "auth.mfa_required"); !strings.Contains(row, `name="version" value="1"`) {
		t.Fatalf("the two-factor row = %q", row)
	}
	settingCSRF := csrfProofFromForm(t, security, settingPath)
	if saved := postSecuritySettings(t, stack, settingPath, url.Values{"value": {"true"}, "version": {"1"}, auth.CSRFFormFieldName: {settingCSRF}}, sessionCookie); saved.Code != http.StatusSeeOther {
		t.Fatalf("set = %d %q", saved.Code, saved.Body.String())
	}
	if stale := postSecuritySettings(t, stack, settingPath, url.Values{"value": {"false"}, "version": {"1"}, auth.CSRFFormFieldName: {settingCSRF}}, sessionCookie); stale.Code != http.StatusConflict ||
		!strings.Contains(stale.Body.String(), "This policy changed while you had it open") {
		t.Fatalf("set from an old page = %d %q", stale.Code, stale.Body.String())
	}
	if page := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(finance, ""), sessionCookie).Body.String(); !strings.Contains(page, ">Required, always ask for the app code<") {
		t.Fatalf("Finance after setting it = %q", page)
	}
	if missing := getSecuritySettingsPath(t, stack, views.AdminNamedPolicySettingPath(finance, "audit.security_retention_days"), sessionCookie); missing.Code != http.StatusNotFound {
		t.Fatalf("a whole-server setting on a named policy = %d", missing.Code)
	}

	// Assigned to a group and a person, then one taken away.
	assign := getSecuritySettingsPath(t, stack, views.AdminPolicyAssignPath(finance, ""), sessionCookie).Body.String()
	for _, want := range []string{`data-admin-policy-candidate="group:g-field"`, `data-admin-policy-candidate="user:ines.moreau"`, `data-templ-default-open`} {
		if !strings.Contains(assign, want) {
			t.Fatalf("Assign dialog missing %q: %q", want, assign)
		}
	}
	assignAction := views.AdminPolicyPath(finance, "assign")
	// Finance requires two-factor sign-in, so assigning it asks first.
	asks := postSecuritySettings(t, stack, assignAction, url.Values{"target": {"group:g-field", "user:ines.moreau"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, assign, assignAction)}}, sessionCookie)
	if body := asks.Body.String(); asks.Code != http.StatusOK || !strings.Contains(body, "data-admin-two-factor-confirm") ||
		!strings.Contains(body, `name="target" value="user:ines.moreau"`) || !strings.Contains(body, "Require two-factor sign-in of 1 more person?") {
		t.Fatalf("assign asks = %d %q", asks.Code, body)
	}
	if assigned := postSecuritySettings(t, stack, assignAction, url.Values{"target": {"group:g-field", "user:ines.moreau"}, "confirm_two_factor": {"1"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, asks.Body.String(), assignAction)}}, sessionCookie); assigned.Code != http.StatusSeeOther {
		t.Fatalf("assign = %d %q", assigned.Code, assigned.Body.String())
	}
	if search := getSecuritySettingsPath(t, stack, views.AdminPolicyAssignPath(finance, "ines"), sessionCookie).Body.String(); strings.Contains(search, `data-admin-policy-candidate="user:ines.moreau"`) ||
		!strings.Contains(search, "Nothing else matches the search.") {
		t.Fatalf("searching for someone assigned = %q", search)
	}
	assigned := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(finance, "assigned"), sessionCookie).Body.String()
	if !strings.Contains(assigned, `data-admin-policy-target="group:g-field"`) || !strings.Contains(assigned, `data-admin-policy-target="user:ines.moreau"`) {
		t.Fatalf("Assigned to = %q", assigned)
	}
	unassign := views.AdminPolicyPath(finance, "unassign")
	if removed := postSecuritySettings(t, stack, unassign, url.Values{"target": {"user:ines.moreau"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, assigned, unassign)}}, sessionCookie); removed.Code != http.StatusSeeOther {
		t.Fatalf("unassign = %d %q", removed.Code, removed.Body.String())
	}
	list = getSecuritySettingsPath(t, stack, views.AdminPoliciesPath, sessionCookie).Body.String()
	if !strings.Contains(list, "Sets 1 setting") || !strings.Contains(list, "Assigned to 1 group") {
		t.Fatalf("list after the changes = %q", list)
	}

	// Renamed, then deleted.
	details := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(finance, "details"), sessionCookie).Body.String()
	detailsAction := views.AdminPolicyPath(finance, "details")
	if renamed := postSecuritySettings(t, stack, detailsAction, url.Values{"name": {"Finance team"}, "version": {"2"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, details, detailsAction)}}, sessionCookie); renamed.Code != http.StatusSeeOther {
		t.Fatalf("rename = %d %q", renamed.Code, renamed.Body.String())
	}
	confirm := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(finance, "delete"), sessionCookie).Body.String()
	if !strings.Contains(confirm, "It&#39;s assigned to 1 group;") || !strings.Contains(confirm, `name="version" value="3"`) {
		t.Fatalf("delete confirmation = %q", confirm)
	}
	deleteAction := views.AdminPolicyPath(finance, "delete")
	if deleted := postSecuritySettings(t, stack, deleteAction, url.Values{"version": {"3"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, confirm, deleteAction)}}, sessionCookie); deleted.Code != http.StatusSeeOther ||
		deleted.Header().Get("Location") != views.AdminPoliciesPath {
		t.Fatalf("delete = %d %q %q", deleted.Code, deleted.Header().Get("Location"), deleted.Body.String())
	}
	if gone := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(finance, ""), sessionCookie); gone.Code != http.StatusNotFound {
		t.Fatalf("deleted policy's page = %d", gone.Code)
	}
	if moved := getSecuritySettingsPath(t, stack, views.AdminPoliciesPath+"/default/details", sessionCookie); moved.Code == http.StatusOK {
		t.Fatalf("the Default policy has a details tab: %d", moved.Code)
	}

	var recorded int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action LIKE 'policy.%'`).Scan(&recorded); err != nil || recorded != 8 {
		t.Fatalf("policy records = %d, %v", recorded, err)
	}
	if got := adminSecurityVerificationReturnTo(views.AdminPolicyAssignPath(contractors, "")); got != views.AdminPolicyAssignPath(contractors, "") {
		t.Fatalf("verification back to the Assign dialog = %q", got)
	}
}

func TestPoliciesEditTheAllowedMailListsOneEntryAtATime(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines-moreau")
	servers := views.AdminPolicySettingPath("mail.allowed_servers")
	providers := views.AdminPolicySettingPath("mail.allowed_providers")
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		dialog := getSecuritySettingsPath(t, stack, path, sessionCookie).Body.String()
		form.Set(auth.CSRFFormFieldName, csrfProofFromForm(t, dialog, path))
		return postSecuritySettings(t, stack, path, form, sessionCookie)
	}
	saved := func(path string, form url.Values) {
		t.Helper()
		if response := post(path, form); response.Code != http.StatusSeeOther || response.Header().Get("Location") != path {
			t.Fatalf("%s %v = %d %q %q", path, form, response.Code, response.Header().Get("Location"), response.Body.String())
		}
	}

	mail := getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabAccounts), sessionCookie).Body.String()
	for _, want := range []string{`data-admin-policy-setting="mail.allowed_servers"`, `data-admin-policy-setting="mail.allowed_address_domains"`, `data-admin-policy-setting="mail.allowed_providers"`, ">No limit<", ">Neither<"} {
		if !strings.Contains(mail, want) {
			t.Fatalf("the Default policy's Mail tab missing %q: %q", want, mail)
		}
	}
	saved(servers, url.Values{"op": {"add"}, "value": {"IMAP.Example.test"}})
	saved(servers, url.Values{"op": {"add"}, "value": {"*.corp.test"}})
	dialog := getSecuritySettingsPath(t, stack, servers, sessionCookie).Body.String()
	if !strings.Contains(dialog, `data-admin-list-entry="imap.example.test"`) || !strings.Contains(dialog, `data-admin-list-entry="*.corp.test"`) ||
		strings.Contains(dialog, "data-admin-policy-list-set") || !strings.Contains(dialog, `data-templ-default-open`) {
		t.Fatalf("servers dialog = %q", dialog)
	}
	if refused := post(servers, url.Values{"op": {"add"}, "value": {"not a host"}}); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "data-admin-list-error") {
		t.Fatalf("a server that isn't one = %d %q", refused.Code, refused.Body.String())
	}
	saved(providers, url.Values{"op": {"add"}, "value": {"outlook"}})
	mail = getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabAccounts), sessionCookie).Body.String()
	if !strings.Contains(mail, "*.corp.test, imap.example.test") || !strings.Contains(mail, ">Outlook<") {
		t.Fatalf("the Default policy's Mail tab after the changes = %q", mail)
	}

	// A named policy leaves the list to the others until it's set.
	list := getSecuritySettingsPath(t, stack, views.AdminPoliciesPath, sessionCookie).Body.String()
	created := postSecuritySettings(t, stack, views.AdminPoliciesPath, url.Values{"name": {"Field"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, list, views.AdminPoliciesPath)}}, sessionCookie)
	field := strings.TrimPrefix(created.Header().Get("Location"), views.AdminPoliciesPath+"/")
	domains := views.AdminNamedPolicySettingPath(field, "mail.allowed_address_domains")
	if dialog := getSecuritySettingsPath(t, stack, domains, sessionCookie).Body.String(); !strings.Contains(dialog, "data-admin-policy-list-unset") || strings.Contains(dialog, "data-admin-list-add") {
		t.Fatalf("an unset list's dialog = %q", dialog)
	}
	saved(domains, url.Values{"op": {"set"}})
	if tab := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(field, views.AdminPolicyTabAccounts), sessionCookie).Body.String(); !strings.Contains(tab, ">No limit<") {
		t.Fatalf("a set, empty list on Field = %q", tab)
	}
	saved(domains, url.Values{"op": {"add"}, "value": {"field.test"}})
	if dialog := getSecuritySettingsPath(t, stack, domains, sessionCookie).Body.String(); !strings.Contains(dialog, `data-admin-list-entry="field.test"`) || !strings.Contains(dialog, "data-admin-policy-list-clear") {
		t.Fatalf("Field's domains dialog = %q", dialog)
	}

	// Ines gets Field's domains, and the Default policy's servers.
	list = getSecuritySettingsPath(t, stack, views.AdminPolicyAssignPath(field, ""), sessionCookie).Body.String()
	assign := views.AdminPolicyPath(field, "assign")
	if assigned := postSecuritySettings(t, stack, assign, url.Values{"target": {"user:ines-moreau"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, list, assign)}}, sessionCookie); assigned.Code != http.StatusSeeOther {
		t.Fatalf("assign Field = %d %q", assigned.Code, assigned.Body.String())
	}
	person := getSecuritySettingsPath(t, stack, views.AdminUserPagePath("ines-moreau", views.AdminUserTabPolicy, ""), sessionCookie).Body.String()
	for _, want := range []string{">field.test<", "From Field, assigned to them", "*.corp.test, imap.example.test", `data-admin-policy-setting="mail.allowed_servers"`} {
		if !strings.Contains(person, want) {
			t.Fatalf("Ines's Policy tab missing %q: %q", want, person)
		}
	}

	saved(domains, url.Values{"op": {"clear"}})
	if tab := getSecuritySettingsPath(t, stack, views.AdminPolicyPath(field, views.AdminPolicyTabAccounts), sessionCookie).Body.String(); strings.Contains(tab, "field.test") {
		t.Fatalf("a cleared list stays on Field = %q", tab)
	}
	for value, want := range map[string]string{
		servers: servers,
		domains: domains,
		views.AdminNamedPolicySettingPath(field, "mail.nope"): "",
	} {
		if got := adminSecurityVerificationReturnTo(value); got != want {
			t.Errorf("return to %q = %q, want %q", value, got, want)
		}
	}
}

// A dialog opened at its address shows even when the session must verify
// again: sending the change asks for verification first.
func TestPolicyAndGroupDialogsOpenWhenTheSessionMustVerify(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	list := getSecuritySettingsPath(t, stack, views.AdminPoliciesPath, sessionCookie).Body.String()
	created := postSecuritySettings(t, stack, views.AdminPoliciesPath, url.Values{"name": {"Test"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, list, views.AdminPoliciesPath)}}, sessionCookie)
	id := strings.TrimPrefix(created.Header().Get("Location"), views.AdminPoliciesPath+"/")
	if _, err := db.Write().Exec(`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-field', 'Field team', 'field team', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE sessions SET step_up_at = NULL, step_up_method = ''`); err != nil {
		t.Fatal(err)
	}
	for path, dialog := range map[string]string{
		views.AdminNamedPolicySettingPath(id, "auth.sign_in_methods"): "admin-policy-setting",
		views.AdminNamedPolicySettingPath(id, "mail.allowed_servers"): "admin-policy-setting",
		views.AdminPolicySettingPath("auth.mfa_required"):             "admin-policy-setting",
		views.AdminPolicySettingPath("mail.allowed_servers"):          "admin-policy-setting",
		views.AdminPolicyAssignPath(id, ""):                           "admin-policy-assign",
		views.AdminPolicyPath(id, "delete"):                           "admin-policy-delete",
		views.AdminGroupAddPath("g-field", ""):                        "admin-group-add",
		views.AdminGroupPath("g-field", views.AdminGroupPolicyAssign): "admin-target-policy-assign",
	} {
		body := getSecuritySettingsPath(t, stack, path, sessionCookie).Body.String()
		if !strings.Contains(body, `id="`+dialog+`" role="dialog" tabindex="-1" data-base-ui-focusable data-slot="dialog-content" data-templ-default-open`) ||
			!strings.Contains(body, `id="admin-security-verification-dialog"`) || strings.Contains(body, `id="admin-security-verification-dialog" role="dialog" tabindex="-1" data-base-ui-focusable data-slot="dialog-content" data-templ-default-open`) {
			t.Errorf("%s with a session to verify: the dialog isn't open, or verification is: %q", path, body)
		}
	}
}

// Chinese and Japanese put no space after a full stop. A description that
// ends without one still needs the space, or it runs into the detail.
func TestAdminPolicyHelpInFullSpacesSentencesByHowTheyEnd(t *testing.T) {
	for _, test := range []struct {
		locale  i18n.Locale
		setting *policy.Setting
		space   string
	}{
		{"en", policy.MailAllowedServers, " "},
		{"zh-cn", policy.MailAllowedServers, ""},
		{"ja", policy.MailAllowedServers, " "},
		{"ja", policy.MFARequired, ""},
	} {
		ctx := i18n.WithLocale(t.Context(), test.locale)
		detail := adminPolicyDetail(ctx, test.setting)
		if detail == "" {
			t.Fatalf("%s has no detail to join", test.setting.Key)
		}
		if got, want := adminPolicyHelpInFull(ctx, test.setting), i18n.T(ctx, test.setting.Help)+test.space+detail; got != want {
			t.Errorf("%s %s: %q, want %q", test.locale, test.setting.Key, got, want)
		}
	}
}
