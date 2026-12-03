package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/directory"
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

// A preference's dialog sets its value and whether it's locked; its row
// says it's locked, and changing it in the row keeps the lock.
func TestPoliciesSetAndLockPreferences(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	key := policy.GroupConversations.Key
	action := views.AdminPolicySettingPath(key)
	dialog := getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String()
	if !strings.Contains(dialog, "data-admin-policy-lock") {
		t.Fatalf("the dialog doesn't offer a lock: %q", dialog)
	}
	form := formFields(t, dialog, `data-admin-policy-form="`+key+`"`)
	form.Set("value", "false")
	form.Set("locked", "1")
	if saved := postSecuritySettings(t, stack, action, form, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "false" || !storedPolicyLocked(t, db, policy.DefaultID, key) {
		t.Fatalf("lock not grouped = %d", saved.Code)
	}
	area := getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabComposeDisplay), sessionCookie).Body.String()
	row := policyRow(t, area, key)
	if !strings.Contains(row, ">Locked<") || !strings.Contains(row, `name="locked" value="1"`) {
		t.Fatalf("the row = %q", row)
	}
	inline := formFields(t, row, `data-admin-policy-inline="`+key+`"`)
	inline.Set("value", "true")
	if saved := postSecuritySettings(t, stack, action, inline, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "true" || !storedPolicyLocked(t, db, policy.DefaultID, key) {
		t.Fatalf("change in the row = %d, locked %v", saved.Code, storedPolicyLocked(t, db, policy.DefaultID, key))
	}
	form = formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
	form.Set("value", "true")
	form.Del("locked")
	if saved := postSecuritySettings(t, stack, action, form, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyLocked(t, db, policy.DefaultID, key) {
		t.Fatalf("unlock = %d", saved.Code)
	}
	if row := policyRow(t, getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabComposeDisplay), sessionCookie).Body.String(), key); strings.Contains(row, ">Locked<") {
		t.Fatalf("unlocked, the row = %q", row)
	}
}

// Saving a locked preference is refused unless it keeps the locked value,
// and other settings saved with it still are.
func TestSavingALockedPreferenceIsRefused(t *testing.T) {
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
	save := func(updates map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(updates)
		r := httptest.NewRequest(http.MethodPost, "/api/settings/ui", strings.NewReader(string(body)))
		r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "alice"}))
		rec := httptest.NewRecorder()
		f.h.LocaleMiddleware(http.HandlerFunc(f.h.handleSaveUISettings)).ServeHTTP(rec, r)
		return rec
	}
	if refused := save(map[string]string{"group_conversations": "true"}); refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "Your administrator set this") {
		t.Fatalf("change a locked preference = %d %q", refused.Code, refused.Body.String())
	}
	if saved := save(map[string]string{"group_conversations": "false", "compose_format": "plain"}); saved.Code != http.StatusOK {
		t.Fatalf("the locked value with another setting = %d %q", saved.Code, saved.Body.String())
	}
	var settings map[string]string
	if err := f.h.withUserDB(t.Context(), "alice", func(db *storage.DB) error {
		settings = db.GetUISettings(t.Context(), "alice")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if settings["compose_format"] != "plain" || storage.PreferenceChosen(settings, "group_conversations") {
		t.Fatalf("saved = %v", settings)
	}
}
