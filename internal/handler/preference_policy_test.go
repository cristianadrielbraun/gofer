package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func storedPolicyLocked(t *testing.T, db *storage.DB, policyID, key string) bool {
	t.Helper()
	var locked bool
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COALESCE((SELECT locked FROM policy_values WHERE policy_id = ? AND setting_key = ?), 0)`, policyID, key).Scan(&locked); err != nil {
		t.Fatal(err)
	}
	return locked
}

// A preference's row has a padlock that locks it at the value it has, or
// unlocks it, at once; a locked row says so, and changing it in the row
// keeps the lock. A named policy offers the padlock once it sets a value.
func TestPoliciesSetAndLockPreferences(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	key := policy.GroupConversations.Key
	action := views.AdminPolicySettingPath(key)
	composeDisplay := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabComposeDisplay), sessionCookie).Body.String()
	}
	press := func(page, path string) {
		t.Helper()
		if pressed := postSecuritySettings(t, stack, path, formFields(t, page, `data-admin-policy-lock-form="`+key+`"`), sessionCookie); pressed.Code != http.StatusSeeOther {
			t.Fatalf("the padlock = %d %q", pressed.Code, pressed.Body.String())
		}
	}
	row := policyRow(t, composeDisplay(), key)
	if !strings.Contains(row, `data-admin-policy-lock="unlocked"`) || !strings.Contains(row, `aria-label="Lock Group by conversation"`) || strings.Contains(row, ">Locked<") {
		t.Fatalf("the unlocked row = %q", row)
	}
	form := formFields(t, composeDisplay(), `data-admin-policy-inline="`+key+`"`)
	form.Set("value", "false")
	if saved := postSecuritySettings(t, stack, action, form, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyLocked(t, db, policy.DefaultID, key) {
		t.Fatalf("not grouped = %d, locked %v", saved.Code, storedPolicyLocked(t, db, policy.DefaultID, key))
	}
	press(composeDisplay(), action)
	if storedPolicyValue(t, db, policy.DefaultID, key) != "false" || !storedPolicyLocked(t, db, policy.DefaultID, key) {
		t.Fatalf("locked, stored %s locked %v", storedPolicyValue(t, db, policy.DefaultID, key), storedPolicyLocked(t, db, policy.DefaultID, key))
	}
	row = policyRow(t, composeDisplay(), key)
	if !strings.Contains(row, ">Locked<") || !strings.Contains(row, `data-admin-policy-lock="locked"`) || !strings.Contains(row, `name="locked" value="1"`) {
		t.Fatalf("the locked row = %q", row)
	}
	inline := formFields(t, row, `data-admin-policy-inline="`+key+`"`)
	inline.Set("value", "true")
	if saved := postSecuritySettings(t, stack, action, inline, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "true" || !storedPolicyLocked(t, db, policy.DefaultID, key) {
		t.Fatalf("change in the row = %d, locked %v", saved.Code, storedPolicyLocked(t, db, policy.DefaultID, key))
	}
	press(composeDisplay(), action)
	if storedPolicyValue(t, db, policy.DefaultID, key) != "true" || storedPolicyLocked(t, db, policy.DefaultID, key) {
		t.Fatalf("unlocked, stored %s locked %v", storedPolicyValue(t, db, policy.DefaultID, key), storedPolicyLocked(t, db, policy.DefaultID, key))
	}
	if row := policyRow(t, composeDisplay(), key); strings.Contains(row, ">Locked<") || !strings.Contains(row, `data-admin-policy-lock="unlocked"`) {
		t.Fatalf("unlocked, the row = %q", row)
	}
	// Settings that aren't people's preferences have no padlock.
	if row := policyRow(t, getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie).Body.String(), policy.PasswordMinimumLength.Key); strings.Contains(row, "data-admin-policy-lock") {
		t.Fatalf("the password row has a padlock: %q", row)
	}

	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	named := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", views.AdminPolicyTabComposeDisplay), sessionCookie).Body.String()
	}
	namedAction := views.AdminNamedPolicySettingPath("p-office", key)
	if row := policyRow(t, named(), key); strings.Contains(row, "data-admin-policy-lock") {
		t.Fatalf("Not set has a padlock: %q", row)
	}
	form = formFields(t, named(), `data-admin-policy-inline="`+key+`"`)
	form.Set("value", "false")
	postSecuritySettings(t, stack, namedAction, form, sessionCookie)
	press(named(), namedAction)
	if storedPolicyValue(t, db, "p-office", key) != "false" || !storedPolicyLocked(t, db, "p-office", key) {
		t.Fatalf("Office locked, stored %s locked %v", storedPolicyValue(t, db, "p-office", key), storedPolicyLocked(t, db, "p-office", key))
	}
}

// Saving a locked preference keeps its locked value, and the other
// settings saved with it are saved.
func TestSavingALockedPreferenceKeepsItLocked(t *testing.T) {
	f := newOwnedMessageContentFixture(t)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, locked, updated_at) VALUES (?, ?, 'false', 1, CURRENT_TIMESTAMP)`, []any{policy.DefaultID, policy.GroupConversations.Key}},
		{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}},
	} {
		if _, err := f.system.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	body, _ := json.Marshal(map[string]string{"group_conversations": "true", "compose_format": "plain"})
	r := httptest.NewRequest(http.MethodPost, "/api/settings/ui", strings.NewReader(string(body)))
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "alice"}))
	rec := httptest.NewRecorder()
	f.h.LocaleMiddleware(http.HandlerFunc(f.h.handleSaveUISettings)).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("save = %d %q", rec.Code, rec.Body.String())
	}
	var settings map[string]string
	if err := f.h.withUserDB(t.Context(), "alice", func(db *storage.DB) error {
		settings = db.GetUISettings(t.Context(), "alice")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if settings["compose_format"] != "plain" || settings["group_conversations"] != "true" || storage.PreferenceChosen(settings, "group_conversations") {
		t.Fatalf("saved = %v", settings)
	}
}

// setDefaultPreference sets one of the Default policy's preferences in db,
// the central database, locked or not.
func setDefaultPreference(t *testing.T, db *storage.DB, key, value string, locked bool) {
	t.Helper()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, locked, updated_at) VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP) ON CONFLICT DO UPDATE SET value_json = excluded.value_json, locked = excluded.locked`, []any{policy.DefaultID, key, value, locked}},
		{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}},
	} {
		if _, err := db.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// Pages are in the policies' language until people choose their own, and
// in a locked one whatever they chose; a language picked before signing in
// isn't saved over a lock.
func TestPagesFollowThePoliciesLanguage(t *testing.T) {
	h := localeTestHandler(t)
	setDefaultPreference(t, h.db, policy.Language.Key, `"es"`, false)
	if got := requestLocale(h, true, "en-US", ""); got != "es" {
		t.Fatalf("with a Spanish default = %q", got)
	}
	if err := h.db.MergeUISettings(t.Context(), "locale-user", map[string]string{i18n.SettingKey: "en"}); err != nil {
		t.Fatal(err)
	}
	forgetSavedRegional("locale-user")
	if got := requestLocale(h, true, "es-AR", ""); got != i18n.English {
		t.Fatalf("having chosen English = %q", got)
	}
	setDefaultPreference(t, h.db, policy.Language.Key, `"de"`, true)
	if got := requestLocale(h, true, "en-US", ""); got != "de" {
		t.Fatalf("with German locked = %q", got)
	}
	picked := httptest.NewRequest(http.MethodGet, "/", nil)
	picked.AddCookie(&http.Cookie{Name: i18n.PickCookieName, Value: "1"})
	picked.AddCookie(&http.Cookie{Name: i18n.CookieName, Value: "es"})
	picked = picked.WithContext(auth.ContextWithUser(picked.Context(), &auth.User{ID: "locale-user"}))
	h.LocaleMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), picked)
	if saved := h.db.GetUISettings(t.Context(), "locale-user")[i18n.SettingKey]; saved != "en" {
		t.Fatalf("picking Spanish over a lock saved %q", saved)
	}
	setDefaultPreference(t, h.db, policy.Language.Key, `"de"`, false)
	if got := requestLocale(h, true, "en-US", ""); got != i18n.English {
		t.Fatalf("unlocked, having chosen English = %q", got)
	}
}

// The console names a regional preference's choices as Settings does.
func TestRegionalChoicesAreNamedAsInSettings(t *testing.T) {
	_, _, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	area := getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabRegional), sessionCookie).Body.String()
	language := policyRow(t, area, policy.Language.Key)
	for _, want := range []string{"Español", "Deutsch", `value="&#34;auto&#34;"`} {
		if !strings.Contains(language, want) {
			t.Fatalf("the language row lacks %s: %q", want, language)
		}
	}
	for _, key := range []string{policy.Language.Key, policy.DateFormat.Key, policy.TimeFormat.Key, policy.WeekStart.Key} {
		policyRow(t, area, key)
	}
	if !strings.Contains(policyRow(t, area, policy.WeekStart.Key), "Monday") {
		t.Fatalf("the week start row = %q", policyRow(t, area, policy.WeekStart.Key))
	}
}
