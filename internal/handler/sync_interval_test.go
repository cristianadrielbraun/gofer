package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// setDefaultMinSyncInterval sets the Default policy's shortest sync
// interval in db, the central database.
func setDefaultMinSyncInterval(t *testing.T, db *storage.DB, minutes string) {
	t.Helper()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP) ON CONFLICT DO UPDATE SET value_json = excluded.value_json`, []any{policy.DefaultID, policy.MinSyncInterval.Key, minutes}},
		{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}},
	} {
		if _, err := db.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// Calendars and contacts are checked no more often than the policies'
// minimum, whatever shorter interval people chose.
func TestSyncIntervalsFollowTheMinimum(t *testing.T) {
	h := calendarWorkerFixture(t)
	ctx := t.Context()
	if err := h.db.SetSetting(ctx, "one", "sync_interval_minutes", "2"); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetSetting(ctx, "two", "sync_interval_minutes", "30"); err != nil {
		t.Fatal(err)
	}
	if got := h.calendarSyncInterval(ctx, "one"); got != 2*time.Minute {
		t.Fatalf("with no minimum = %v", got)
	}
	setDefaultMinSyncInterval(t, h.db, "15")
	if got := h.calendarSyncInterval(ctx, "one"); got != 15*time.Minute {
		t.Fatalf("2 minutes with a 15-minute minimum = %v", got)
	}
	if got := h.calendarSyncInterval(ctx, "two"); got != 30*time.Minute {
		t.Fatalf("30 minutes with a 15-minute minimum = %v", got)
	}
	if got := h.syncMinutes(ctx, "one", 5); got != 15 {
		t.Fatalf("contacts at 5 minutes with a 15-minute minimum = %d", got)
	}
}

// The Default policy's Sync area sets the shortest interval.
func TestSyncSettingsFollowTheMinimum(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	key := policy.MinSyncInterval.Key
	area := getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabSync), sessionCookie).Body.String()
	if !strings.Contains(area, "Shortest sync interval") || policyRowValue(t, area, key) != "No minimum" {
		t.Fatalf("the Sync area = %q", area)
	}
	action := views.AdminPolicySettingPath(key)
	form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
	form.Set("value", "15")
	if saved := postSecuritySettings(t, stack, action, form, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "15" {
		t.Fatalf("set 15 minutes = %d, stored %s", saved.Code, storedPolicyValue(t, db, policy.DefaultID, key))
	}
}

// Saving an interval shorter than the minimum is refused; the minimum or
// longer is saved.
func TestSavingASyncIntervalFollowsTheMinimum(t *testing.T) {
	f := newOwnedMessageContentFixture(t)
	setDefaultMinSyncInterval(t, f.system, "15")
	save := func(minutes string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/settings/sync", strings.NewReader(url.Values{"sync_interval_minutes": {minutes}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "alice"}))
		rec := httptest.NewRecorder()
		f.h.handleUserSaveSyncSettings(rec, r)
		return rec
	}
	if refused := save("5"); refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "every 15 minutes") {
		t.Fatalf("5 minutes = %d %q", refused.Code, refused.Body.String())
	}
	if saved := save("30"); saved.Code >= 300 {
		t.Fatalf("30 minutes = %d %q", saved.Code, saved.Body.String())
	}
}
