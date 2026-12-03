package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// When the policies stop allowing calendar subscriptions, a new one is
// refused, the ones people have stop being read and keep their events,
// and they can still be renamed and removed, but not pointed elsewhere.
// Nothing contacts a feed's server.
func TestCalendarSubscriptionsFollowThePolicies(t *testing.T) {
	var reads atomic.Int32
	feed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/feed.ics" && r.URL.Path != "/other.ics" {
			http.NotFound(w, r)
			return
		}
		reads.Add(1)
		w.Header().Set("Content-Type", "text/calendar")
		_, _ = w.Write([]byte(calendarFeedTestData))
	})
	f := newUserContactPushFixture(t, "carddav", feed)
	rec := httptest.NewRecorder()
	f.h.handleCalendarSubscriptionAdd(rec, subscriptionTestRequest(http.MethodPost, "/api/calendar/subscriptions", `{"url":"`+f.server.URL+`/feed.ics","name":"Club"}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("add while allowed: %d %q", rec.Code, rec.Body.String())
	}
	var source storage.CalendarSource
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		sources, err := db.ListSelectedCalendarSources(t.Context(), "alice")
		if err == nil && len(sources) == 1 {
			source = sources[0]
		}
		return err
	}); err != nil || source.ID == "" {
		t.Fatalf("subscription = %+v, %v", source, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if count, err := f.h.syncUserCalendarWindow(ctx, "alice", start, start.AddDate(0, 3, 0), source.AccountID, false, true); err != nil || count != 5 {
		t.Fatalf("sync while allowed = %d, %v", count, err)
	}

	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, 'false', CURRENT_TIMESTAMP)`, []any{policy.DefaultID, policy.CalendarSubscriptions.Key}},
		{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}},
	} {
		if _, err := f.system.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	before := reads.Load()

	rec = httptest.NewRecorder()
	f.h.handleCalendarSubscriptionAdd(rec, subscriptionTestRequest(http.MethodPost, "/api/calendar/subscriptions", `{"url":"`+f.server.URL+`/other.ics"}`))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Your administrator doesn't allow calendar subscriptions.") {
		t.Fatalf("add while not allowed: %d %q", rec.Code, rec.Body.String())
	}
	change := func(method, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := subscriptionTestRequest(method, "/api/calendar/subscriptions/"+source.ID, body)
		r.SetPathValue("id", source.ID)
		rec := httptest.NewRecorder()
		f.h.handleCalendarSubscriptionChange(rec, r)
		return rec
	}
	if moved := change(http.MethodPatch, `{"url":"`+f.server.URL+`/other.ics","name":"Club"}`); moved.Code != http.StatusForbidden {
		t.Fatalf("a new address while not allowed: %d %q", moved.Code, moved.Body.String())
	}
	if renamed := change(http.MethodPatch, `{"url":"`+f.server.URL+`/feed.ics","name":"Garden"}`); renamed.Code != http.StatusNoContent {
		t.Fatalf("rename while not allowed: %d %q", renamed.Code, renamed.Body.String())
	}
	if count, err := f.h.syncUserCalendarWindow(ctx, "alice", start, start.AddDate(0, 3, 0), source.AccountID, false, true); err != nil || count != 0 {
		t.Fatalf("sync while not allowed = %d, %v", count, err)
	}
	if got := reads.Load(); got != before {
		t.Fatalf("the feed was read %d more times while not allowed", got-before)
	}
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		var name string
		var events int
		if err := db.Read().QueryRow(`SELECT name FROM calendar_sources WHERE id = ?`, source.ID).Scan(&name); err != nil {
			return err
		}
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM calendar_events WHERE source_id = ? AND is_deleted = 0`, source.ID).Scan(&events); err != nil {
			return err
		}
		if name != "Garden" || events == 0 {
			t.Errorf("while not allowed the subscription is %q with %d events", name, events)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if removed := change(http.MethodDelete, ""); removed.Code != http.StatusNoContent {
		t.Fatalf("remove while not allowed: %d %q", removed.Code, removed.Body.String())
	}
}

// Pages learn from the request whether the signed-in person may subscribe
// to calendars.
func TestLocaleMiddlewareSaysWhetherPeopleMaySubscribeToCalendars(t *testing.T) {
	f := newOwnedMessageContentFixture(t)
	allowed := func() bool {
		t.Helper()
		var got bool
		f.h.LocaleMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = views.CalendarSubscriptionsAllowed(r.Context())
		})).ServeHTTP(httptest.NewRecorder(), ownedContentRequest("alice", "/", ""))
		return got
	}
	if !allowed() {
		t.Fatal("by default, subscribing isn't allowed")
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, 'false', CURRENT_TIMESTAMP)`, []any{policy.DefaultID, policy.CalendarSubscriptions.Key}},
		{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}},
	} {
		if _, err := f.system.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if allowed() {
		t.Fatal("turned off, subscribing is still allowed")
	}
}

// The Default policy's Accounts area turns calendar subscriptions off and
// on in its row.
func TestDefaultPolicyTurnsCalendarSubscriptionsOff(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	key := policy.CalendarSubscriptions.Key
	area := getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabAccounts), sessionCookie).Body.String()
	if !strings.Contains(area, "Calendar subscriptions") || policyRowValue(t, area, key) != "Allowed" {
		t.Fatalf("the Accounts area = %q", area)
	}
	action := views.AdminPolicySettingPath(key)
	form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
	form.Set("value", "false")
	if saved := postSecuritySettings(t, stack, action, form, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "false" {
		t.Fatalf("turn off = %d, stored %s", saved.Code, storedPolicyValue(t, db, policy.DefaultID, key))
	}
}
