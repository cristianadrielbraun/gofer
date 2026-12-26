package handler

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

func setSyncPaused(t *testing.T, db *storage.DB, owner, accountID string, paused bool) {
	t.Helper()
	if err := db.SetAccountSyncPausedGuarded(t.Context(), owner, accountID, paused, nil); err != nil {
		t.Fatal(err)
	}
}

// heardFrom notes who a fake server hears from.
type heardFrom struct {
	mu    sync.Mutex
	names map[string]int
}

func (h *heardFrom) add(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.names == nil {
		h.names = map[string]int{}
	}
	h.names[name]++
}

// take returns the names heard since it was last asked.
func (h *heardFrom) take() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	names := slices.Sorted(maps.Keys(h.names))
	clear(h.names)
	return names
}

func (h *heardFrom) wait(t *testing.T, name, step string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		h.mu.Lock()
		heard := h.names[name] > 0
		h.mu.Unlock()
		if heard {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("nothing heard from %s after %s", name, step)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type heardFromTransport struct {
	base  http.RoundTripper
	heard *heardFrom
}

func (rt heardFromTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	username, _, _ := r.BasicAuth()
	rt.heard.add(username)
	return rt.base.RoundTrip(r)
}

// pauseTestHandler is the handler of open and personal mode for alice, who
// has the mail accounts "work" and "home", and Local folders. Bob has
// "theirs".
func pauseTestHandler(t *testing.T) (*Handler, *http.ServeMux) {
	t.Helper()
	h, _ := newSharedDAVAccountHandler(t)
	if _, err := h.db.Write().Exec(`INSERT INTO users (id, username, username_normalized) VALUES ('bob', 'bob', 'bob')`); err != nil {
		t.Fatal(err)
	}
	for _, account := range [][3]string{{"work", "alice", "imap"}, {"home", "alice", "imap"}, {"local", "alice", "local"}, {"theirs", "bob", "imap"}} {
		if _, err := h.db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address, display_name) VALUES (?, ?, ?, ?, ?)`,
			account[0], account[1], account[2], account[0]+"@example.com", account[0]); err != nil {
			t.Fatal(err)
		}
	}
	h.syncer = mail.NewSyncOrchestrator(h.db, h.accountStore, nil, nil)
	t.Cleanup(func() {
		for _, id := range []string{"work", "home"} {
			h.syncer.StopAccount(id)
		}
	})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	return h, mux
}

func postAsAlice(mux *http.ServeMux, path string, form url.Values) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, davAccountRequest(path, form))
	return rec
}

// saysNothingSynced reports whether the answer to a sync button is that
// everything is paused.
func saysNothingSynced(rec *httptest.ResponseRecorder) bool {
	return rec.Header().Get("X-Gofer-Status") == "error" && rec.Header().Get("X-Gofer-Sync-Paused") == "true" && strings.Contains(rec.Body.String(), nothingSyncedPausedText)
}

// Pausing and resuming answer with the account's card and tell the user's
// open pages. Other people's accounts and Local folders can't be paused.
func TestPauseAndResumeAnAccount(t *testing.T) {
	h, mux := pauseTestHandler(t)
	// The redrawn card's menu still knows that the account has tags.
	if _, err := h.db.EnsureLabel(t.Context(), storage.LabelInput{AccountID: "work", ProviderID: "holiday", ProviderType: "imap", Name: "Holiday"}); err != nil {
		t.Fatal(err)
	}
	events := h.syncer.Events().Subscribe()
	defer h.syncer.Events().Unsubscribe(events)
	for _, step := range []struct{ paused, status, next string }{
		{"true", "paused", `{&#34;paused&#34;:&#34;false&#34;}`}, {"false", "resumed", `{&#34;paused&#34;:&#34;true&#34;}`},
	} {
		rec := postAsAlice(mux, "/api/accounts/work/sync-paused", url.Values{"paused": {step.paused}})
		body := rec.Body.String()
		if rec.Code != http.StatusOK || !strings.Contains(body, `id="account-card-work"`) || !strings.Contains(body, step.next) || !strings.Contains(body, "Folders and tags") ||
			strings.Contains(body, "Sync is paused") != (step.paused == "true") {
			t.Fatalf("%s: %d %s", step.status, rec.Code, body)
		}
		if paused, err := h.db.AccountSyncPaused(t.Context(), "work"); err != nil || paused != (step.paused == "true") {
			t.Fatalf("%s: saved %t, %v", step.status, paused, err)
		}
		deadline := time.After(10 * time.Second)
		for announced := false; !announced; {
			select {
			case event := <-events:
				if event.Type == mail.EventAccountSyncStatus && event.Payload["status"] == step.status {
					if event.UserID != "alice" || event.AccountID != "work" || event.Payload["account_id"] != "work" {
						t.Fatalf("announced to %q: %+v", event.UserID, event)
					}
					announced = true
				}
			case <-deadline:
				t.Fatalf("%s wasn't announced", step.status)
			}
		}
	}
	for _, id := range []string{"theirs", "local", "missing"} {
		if rec := postAsAlice(mux, "/api/accounts/"+id+"/sync-paused", url.Values{"paused": {"true"}}); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d, want not found", id, rec.Code)
		}
	}
	if paused, err := h.db.AccountSyncPaused(t.Context(), "theirs"); err != nil || paused {
		t.Fatalf("someone else's account: paused %t, %v", paused, err)
	}
	for _, value := range []string{"", "yes", "1"} {
		if rec := postAsAlice(mux, "/api/accounts/work/sync-paused", url.Values{"paused": {value}}); rec.Code != http.StatusBadRequest {
			t.Fatalf("paused=%q: %d", value, rec.Code)
		}
	}
}

// A sync of all accounts leaves the paused ones out, and says so when there
// is nothing else. A paused account still syncs on its own.
func TestSyncMailOfAllAccountsSkipsPausedOnes(t *testing.T) {
	h, mux := pauseTestHandler(t)
	events := h.syncer.Events().Subscribe()
	defer h.syncer.Events().Unsubscribe(events)
	finished := func(runID string) {
		t.Helper()
		deadline := time.After(20 * time.Second)
		for {
			select {
			case event := <-events:
				if event.Type == mail.EventManualSyncComplete && event.Payload["run_id"] == runID {
					return
				}
			case <-deadline:
				t.Fatal("the sync didn't finish")
			}
		}
	}
	setSyncPaused(t, h.db, "alice", "work", true)
	for _, sync := range []struct{ path, accounts string }{{"/api/mail/sync", "1"}, {"/api/mail/sync/accounts/work", "1"}} {
		rec := postAsAlice(mux, sync.path, nil)
		runID := rec.Header().Get("X-Gofer-Mail-Sync-Run-ID")
		if rec.Code != http.StatusOK || runID == "" || rec.Header().Get("X-Gofer-Mail-Sync-Accounts") != sync.accounts {
			t.Fatalf("%s: %d %v %s", sync.path, rec.Code, rec.Header(), rec.Body.String())
		}
		finished(runID)
	}
	setSyncPaused(t, h.db, "alice", "home", true)
	rec := postAsAlice(mux, "/api/mail/sync", nil)
	if !saysNothingSynced(rec) || rec.Header().Get("X-Gofer-Mail-Sync-Run-ID") != "" {
		t.Fatalf("with only paused accounts: %d %s", rec.Code, rec.Body.String())
	}
}

// pauseTestContacts are the contacts-only accounts of alice, which sign in to
// one server as "paused" and "other". The first of them is paused.
func pauseTestContacts(t *testing.T) (h *Handler, heard *heardFrom, pausedID string) {
	t.Helper()
	h, server := newSharedDAVAccountHandler(t)
	heard = &heardFrom{}
	t.Cleanup(netguard.UseTransportForTests(heardFromTransport{http.DefaultTransport, heard}))
	for _, name := range []string{"paused", "other"} {
		account, err := h.accountStore.CreateAccount(t.Context(), "alice", &models.CreateAccountRequest{Provider: "imap", EmailAddress: name + "@example.com",
			DisplayName: name, IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com", Username: name, Password: "synthetic"})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.accountStore.SaveContactSyncConfig(t.Context(), "alice", account.ID, models.ContactSyncConfig{Enabled: true, Provider: "carddav", Username: name, BaseURL: server.URL,
			AddressBooks: []models.ContactAddressBook{{ID: name + "-book", URL: server.URL + "/books/" + name + "/", Default: true}}}, "synthetic"); err != nil {
			t.Fatal(err)
		}
		if name == "paused" {
			pausedID = account.ID
			setSyncPaused(t, h.db, "alice", pausedID, true)
		}
	}
	return h, heard, pausedID
}

// The contacts of a paused account are read only when the person asks for
// that account, or resumes it.
func TestPausedAccountContactsOnlySyncByHand(t *testing.T) {
	h, heard, pausedID := pauseTestContacts(t)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	h.SyncContactsForAllAccounts(t.Context())
	if got := heard.take(); !slices.Equal(got, []string{"other"}) {
		t.Fatalf("the schedule read the contacts of %v, want only the other account's", got)
	}
	postAsAlice(mux, "/api/settings/contacts/accounts/sync", nil)
	if got := heard.take(); !slices.Equal(got, []string{"other"}) {
		t.Fatalf("a sync of all accounts read the contacts of %v, want only the other account's", got)
	}
	postAsAlice(mux, "/api/settings/contacts/accounts/sync", url.Values{"account_id": {pausedID}})
	if got := heard.take(); !slices.Equal(got, []string{"paused"}) {
		t.Fatalf("a sync of the paused account read the contacts of %v", got)
	}

	// Turning contacts off and on again waits too.
	for _, enabled := range []string{"false", "true"} {
		if rec := postAsAlice(mux, "/api/accounts/"+pausedID+"/services", url.Values{"service": {"contacts"}, "enabled": {enabled}}); rec.Code != http.StatusOK {
			t.Fatalf("contacts enabled=%s: %d %s", enabled, rec.Code, rec.Body.String())
		}
	}
	time.Sleep(200 * time.Millisecond)
	if got := heard.take(); len(got) != 0 {
		t.Fatalf("turning contacts on read the contacts of %v", got)
	}

	if _, err := h.db.Write().Exec(`UPDATE accounts SET sync_paused = 1`); err != nil {
		t.Fatal(err)
	}
	if rec := postAsAlice(mux, "/api/settings/contacts/accounts/sync", nil); !saysNothingSynced(rec) {
		t.Fatalf("with only paused accounts: %d %s", rec.Code, rec.Body.String())
	}
	if rec := postAsAlice(mux, "/api/accounts/"+pausedID+"/sync-paused", url.Values{"paused": {"false"}}); rec.Code != http.StatusOK {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body.String())
	}
	heard.wait(t, "paused", "resuming it")
}

// The calendars of a paused account are refreshed only when the person asks
// for that account.
func TestPausedAccountCalendarsOnlySyncByHand(t *testing.T) {
	h := calendarWorkerFixture(t)
	ctx := t.Context()
	if _, err := h.db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('open-account', 'one', 'gmail', 'open@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := h.db.ReplaceCalendarSources(ctx, "one", "open-account", "gmail", []storage.CalendarSource{{ID: "open-source", RemoteID: "primary", IsSelected: true}}); err != nil {
		t.Fatal(err)
	}
	heard := &heardFrom{}
	h.calendarFetchEvents = func(_ context.Context, source storage.CalendarSource, _ calendar.EventQuery) (calendar.EventPage, error) {
		heard.add(source.ID)
		return calendar.EventPage{}, nil
	}
	setSyncPaused(t, h.db, "one", "one-account", true)
	h.runCalendarSyncTick(ctx, time.Now())
	if got := heard.take(); !slices.Equal(got, []string{"open-source", "two-source"}) {
		t.Fatalf("the schedule refreshed %v", got)
	}
	start := time.Now().AddDate(0, 6, 0)
	for _, sync := range []struct {
		account string
		want    []string
	}{{"", []string{"open-source"}}, {"one-account", []string{"one-source"}}} {
		if _, err := h.syncCalendarScopedWindow(ctx, "one", start, start.AddDate(0, 1, 0), "", sync.account); err != nil {
			t.Fatal(err)
		}
		if got := heard.take(); !slices.Equal(got, sync.want) {
			t.Fatalf("a refresh of %q refreshed %v, want %v", sync.account, got, sync.want)
		}
	}
	for account, want := range map[string]string{"": "open-account", "one-account": "one-account"} {
		sources, err := calendarListSources(ctx, h.db, "one", account)
		if err != nil || len(sources) != 1 || sources[0].AccountID != want {
			t.Fatalf("calendar lists read for %q = %+v, %v; want %s", account, sources, err, want)
		}
	}
}

// The state shown under the calendar leaves the calendars of paused accounts
// out, as they only grow older, until there are no others.
func TestCalendarSyncSummaryLeavesPausedAccountsOut(t *testing.T) {
	old, now := time.Now().Add(-72*time.Hour), time.Now()
	paused := storage.CalendarSource{ID: "paused", SyncPaused: true, SyncState: "ok", LastSuccessAt: &old}
	open := storage.CalendarSource{ID: "open", SyncState: "ok", LastSuccessAt: &now}
	ids := func(month views.CalendarMonthData) []string {
		var sources []struct {
			ID     string `json:"source_id"`
			Paused bool   `json:"paused"`
		}
		if err := json.Unmarshal([]byte(month.SyncSourcesJSON), &sources); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, source := range sources {
			if source.Paused != (source.ID == "paused") {
				t.Fatalf("calendar states = %s", month.SyncSourcesJSON)
			}
			ids = append(ids, source.ID)
		}
		return ids
	}
	var both, only views.CalendarMonthData
	applyCalendarSyncSummary(t.Context(), &both, []storage.CalendarSource{paused, open})
	if both.SyncPaused || !both.LastSyncedAt.Equal(now) || !slices.Equal(ids(both), []string{"open"}) {
		t.Fatalf("with another account = %+v", both)
	}
	applyCalendarSyncSummary(t.Context(), &only, []storage.CalendarSource{paused})
	if !only.SyncPaused || !only.HasSources || !slices.Equal(ids(only), []string{"paused"}) {
		t.Fatalf("with only paused accounts = %+v", only)
	}
	// What went wrong before they were paused isn't news anymore.
	failed := paused
	failed.SyncState = "failed"
	var before views.CalendarMonthData
	applyCalendarSyncSummary(t.Context(), &before, []storage.CalendarSource{failed})
	if !before.SyncPaused || before.SyncError || before.SyncMessage != "" {
		t.Fatalf("paused after a failed sync = %+v", before)
	}
	var none views.CalendarMonthData
	applyCalendarSyncSummary(t.Context(), &none, nil)
	if none.SyncPaused {
		t.Fatal("no calendars count as paused")
	}
	// Opening the calendar doesn't refresh them either.
	if stale := calendarSourceNeedsRefresh(paused, now, now.Add(time.Hour), now, time.Minute); stale {
		t.Fatal("a paused account's calendar is due for a refresh")
	}
}

// In managed mode the contacts worker sends what the person changed in a
// paused account's contacts, and reads nothing from its provider until they
// ask.
func TestUserPausedAccountContactsOnlySyncByHand(t *testing.T) {
	heard := &heardFrom{}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "-")[0]
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method != http.MethodGet:
			heard.add(owner + " write")
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "created-" + owner, "changeKey": "v1"})
			return
		case r.URL.Query().Get("$filter") == "":
			heard.add(owner + " pull")
		}
		_, _ = w.Write([]byte(`{"value":[]}`))
	})
	f := newUserContactPushFixture(t, "outlook", api)
	for _, owner := range []string{"alice", "bob"} {
		seedUserContactPush(t, f, owner, "outlook")
	}
	id := f.accounts["alice"].ID
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		return db.SetAccountSyncPausedGuarded(t.Context(), "alice", id, true, nil)
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := f.h.StartUserContactSync(ctx, UserContactSyncOptions{ScanInterval: 20 * time.Millisecond, RecoveryInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	waitUserContactWorkers(t, func() bool {
		var scheduled int
		if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM gofer_account_service_schedule WHERE service='contacts' AND next_due_ms>?`, time.Now().Add(4*time.Minute).UnixMilli()).Scan(&scheduled); err != nil {
			t.Fatal(err)
		}
		heard.mu.Lock()
		defer heard.mu.Unlock()
		return scheduled == 2 && heard.names["alice write"] == 1 && heard.names["bob write"] == 1
	})
	if got := heard.take(); !slices.Equal(got, []string{"alice write", "bob pull", "bob write"}) {
		t.Fatalf("the workers did %v; want nothing read for alice", got)
	}
	cancel()

	sync := func(form url.Values) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		f.h.handleUserSyncAccountContacts(rec, davAccountRequest("/api/settings/contacts/accounts/sync", form))
		return rec
	}
	if rec := sync(nil); !saysNothingSynced(rec) {
		t.Fatalf("a sync of all accounts: %d %s", rec.Code, rec.Body.String())
	}
	if got := heard.take(); len(got) != 0 {
		t.Fatalf("a sync of all accounts did %v", got)
	}
	if rec := sync(url.Values{"account_id": {id}}); rec.Code != http.StatusOK {
		t.Fatalf("a sync of the paused account: %d %s", rec.Code, rec.Body.String())
	}
	if got := heard.take(); !slices.Equal(got, []string{"alice pull"}) {
		t.Fatalf("a sync of the paused account did %v", got)
	}
}

// In managed mode the calendar worker leaves a paused account's calendars
// alone, and a refresh of that account reads them.
func TestUserPausedAccountCalendarsOnlySyncByHand(t *testing.T) {
	heard := &heardFrom{}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		heard.add(strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "-")[0])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"value":[]}`))
	})
	f := ownedCalendarWorkerFixture(t, api, "alice", "bob")
	id := f.accounts["alice"].ID
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		return db.SetAccountSyncPausedGuarded(t.Context(), "alice", id, true, nil)
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := f.h.StartUserCalendarSync(ctx, UserCalendarSyncOptions{ScanInterval: 20 * time.Millisecond, RecoveryInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	waitUserContactWorkers(t, func() bool {
		var scheduled int
		if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM gofer_account_service_schedule WHERE service='calendar' AND next_due_ms>?`, time.Now().Add(time.Minute).UnixMilli()).Scan(&scheduled); err != nil {
			t.Fatal(err)
		}
		f.h.userCalendarWorkers.mu.Lock()
		idle := len(f.h.userCalendarWorkers.pending) == 0
		f.h.userCalendarWorkers.mu.Unlock()
		heard.mu.Lock()
		defer heard.mu.Unlock()
		return scheduled == 2 && idle && heard.names["bob"] > 0
	})
	if got := heard.take(); !slices.Equal(got, []string{"bob"}) {
		t.Fatalf("the worker refreshed the calendars of %v, want only bob's", got)
	}
	cancel()

	start := time.Now().AddDate(0, 6, 0)
	for _, sync := range []struct {
		account   string
		scheduled bool
		want      []string
	}{{"", false, nil}, {id, true, nil}, {id, false, []string{"alice"}}} {
		if _, err := f.h.syncUserCalendarWindow(t.Context(), "alice", start, start.AddDate(0, 1, 0), sync.account, sync.scheduled, true); err != nil {
			t.Fatal(err)
		}
		if got := heard.take(); !slices.Equal(got, sync.want) {
			t.Fatalf("refresh of %q (scheduled %t) read the calendars of %v, want %v", sync.account, sync.scheduled, got, sync.want)
		}
	}
	// With Gofer open, calendars are asked every minute whether they changed,
	// and the account's list is read again; neither while it is paused.
	for _, paused := range []bool{true, false} {
		if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
			return db.SetAccountSyncPausedGuarded(t.Context(), "alice", id, paused, nil)
		}); err != nil {
			t.Fatal(err)
		}
		f.h.calendarChanges.mu.Lock()
		for key, mark := range f.h.calendarChanges.marks {
			mark.checked = time.Now().Add(-2 * time.Minute)
			f.h.calendarChanges.marks[key] = mark
		}
		f.h.calendarChanges.mu.Unlock()
		if err := f.h.checkUserCalendarChanges(t.Context(), "alice", id, start, start.AddDate(0, 1, 0)); err != nil {
			t.Fatal(err)
		}
		if got := heard.take(); (len(got) == 0) != paused {
			t.Fatalf("paused %t: the check for changes asked about the calendars of %v", paused, got)
		}
		if reads := f.h.userAccountHasProviderCalendar(t.Context(), "alice", id); reads == paused {
			t.Fatalf("paused %t: the calendar list is read again %t", paused, reads)
		}
	}
}

// Finding or choosing an account's shared mailboxes syncs it even while it is
// paused, as the person just asked for it.
func TestUserPausedAccountStillFindsSharedMailboxes(t *testing.T) {
	f := newUserContactPushFixture(t, "outlook", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"value":[]}`))
	}))
	if err := f.h.userIMAP.SetCredentials(f.h.userCredentials); err != nil {
		t.Fatal(err)
	}
	id := f.accounts["alice"].ID
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		if _, err := db.Write().Exec(`UPDATE accounts SET email_sync_enabled = 1 WHERE id = ?`, id); err != nil {
			return err
		}
		return db.SetAccountSyncPausedGuarded(t.Context(), "alice", id, true, nil)
	}); err != nil {
		t.Fatal(err)
	}
	events := f.h.mailRuleRunEvents().Subscribe()
	defer f.h.mailRuleRunEvents().Unsubscribe(events)
	f.h.startSharedMailboxSync(davAccountRequest("/", nil).Context(), id)
	deadline := time.After(10 * time.Second)
	for {
		select {
		case event := <-events:
			if event.Type == mail.EventManualSyncStarted && event.UserID == "alice" {
				return
			}
		case <-deadline:
			t.Fatal("the paused account wasn't synced")
		}
	}
}

// Microsoft's notice about a change is dropped for an account paused just
// now, before its subscription ended.
func TestPausedOutlookAccountIgnoresNotices(t *testing.T) {
	h := calendarWorkerFixture(t)
	h.calendarFetchEvents = func(context.Context, storage.CalendarSource, calendar.EventQuery) (calendar.EventPage, error) {
		return calendar.EventPage{}, nil
	}
	h.runCalendarSyncTick(t.Context(), time.Now())
	for _, paused := range []bool{true, false} {
		setSyncPaused(t, h.db, "two", "two-account", paused)
		h.OutlookServiceChanged(t.Context(), mail.OutlookPushCalendar, []string{"two-account"})
		sources, err := h.db.ListSelectedCalendarSources(t.Context(), "two")
		if err != nil || len(sources) != 1 || sources[0].NextAttemptAt == nil {
			t.Fatalf("calendars = %+v, %v", sources, err)
		}
		if waits := sources[0].NextAttemptAt.After(time.Now()); waits != paused {
			t.Fatalf("paused %t: the calendar waits for its next turn %t", paused, waits)
		}
	}
}

// A paused account is still paused after its profile is exported and
// imported, or replaces the one there.
func TestProfileKeepsPausedAccounts(t *testing.T) {
	ctx := t.Context()
	source := newProfileTestHandler(t)
	imapID, _ := seedProfileSource(t, source)
	setSyncPaused(t, source.db, "default", imapID, true)
	data := exportProfileForTest(t, source, false)
	if strings.Count(string(data), `"sync_paused":true`) != 1 {
		t.Fatalf("exported profile = %s", data)
	}
	file, err := parseProfile(data)
	if err != nil {
		t.Fatal(err)
	}
	chosen := map[string]bool{}
	for _, account := range file.Accounts {
		chosen[account.Ref] = true
	}
	target := newProfileTestHandler(t)
	if _, err := target.importProfile(ctx, "default", file, profileImportOptions{Accounts: chosen}); err != nil {
		t.Fatal(err)
	}
	accounts, err := target.db.GetAccounts(ctx, "default")
	if err != nil || len(accounts) != 1 || accounts[0].Email != "robin@mail.example.test" || !accounts[0].SyncPaused {
		t.Fatalf("imported accounts = %+v, %v", accounts, err)
	}
	for _, account := range file.Accounts {
		if !account.SyncPaused {
			continue
		}
		for _, paused := range []bool{false, true} {
			account.SyncPaused = paused
			if err := source.replaceProfileAccount(ctx, "default", imapID, account, nil); err != nil {
				t.Fatal(err)
			}
			if got, err := source.db.AccountSyncPaused(ctx, imapID); err != nil || got != paused {
				t.Fatalf("replaced with paused %t: %t, %v", paused, got, err)
			}
		}
	}
}

// The Sync tab says which accounts are paused, and doesn't call their folders
// broken for not being watched.
func TestSyncSettingsSayWhichAccountsArePaused(t *testing.T) {
	h, _, ctx := newOutlookPushHandler(t)
	setSyncPaused(t, h.db, "default", "out", true)
	// Managed mode without a watch for either account's Inbox.
	h.userIdleStatuses = map[string]map[string]mail.IDLEFolderRuntimeStatus{}
	for _, id := range []string{"out", "imap"} {
		if _, err := h.db.Write().Exec(`INSERT INTO folders (id, account_id, remote_id, name, role) VALUES (?, ?, 'INBOX', 'Inbox', 'inbox')`, id+"-inbox", id); err != nil {
			t.Fatal(err)
		}
	}
	accounts, err := h.db.GetAccounts(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	settings := h.buildSyncSettings(ctx, accounts)
	if len(settings.Accounts) != 2 {
		t.Fatalf("accounts = %+v", settings.Accounts)
	}
	for _, account := range settings.Accounts {
		paused := account.AccountID == "out"
		if account.Paused != paused || (account.OutlookPush != nil && !account.OutlookPush.Paused) {
			t.Fatalf("%s: paused %t, Outlook notifications %+v", account.AccountID, account.Paused, account.OutlookPush)
		}
		if len(account.Folders) != 1 || !account.Folders[0].IsIDLE || (account.Folders[0].IDLEFallbackReason == "") != paused {
			t.Fatalf("%s: folders %+v", account.AccountID, account.Folders)
		}
	}
}

// An assistant sees which accounts are paused, so it can tell why their mail
// is old.
func TestManagedMCPListsPausedAccounts(t *testing.T) {
	f := newManagedMCPFixture(t)
	account, err := f.accounts.CreateAccount(t.Context(), managedMCPAlex, &models.CreateAccountRequest{Provider: "imap", EmailAddress: "alex@example.com", DisplayName: "Work",
		IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com", Username: "alex", Password: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	session := f.session(t, managedMCPAlex)
	for _, paused := range []bool{true, false} {
		f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
			return db.SetAccountSyncPausedGuarded(t.Context(), managedMCPAlex, account.ID, paused, nil)
		})
		listed, _ := mcpCall[mcpListAccountsOut](t, session, "list_accounts", nil)
		if len(listed.Accounts) != 1 || listed.Accounts[0].SyncPaused != paused {
			t.Fatalf("list_accounts = %+v, want paused %t", listed.Accounts, paused)
		}
	}
}

// The administrator sees that someone paused an account, which is no failure.
func TestAdminUserMailboxesShowPausedAccounts(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	id := f.accounts["alice"].ID
	if err := f.h.withUserDB(t.Context(), "alice", func(db *storage.DB) error {
		if _, err := db.Write().Exec(`UPDATE accounts SET email_sync_enabled = 1 WHERE id = ?`, id); err != nil {
			return err
		}
		if err := db.MarkEmailSyncError(t.Context(), id, "the invented server didn't answer", time.Now()); err != nil {
			return err
		}
		return db.SetAccountSyncPausedGuarded(t.Context(), "alice", id, true, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if body := f.request("/admin/users/alice/mailboxes").Body.String(); !strings.Contains(body, "Sync is paused") {
		t.Fatalf("alice's mailboxes = %s", body)
	}
	if body := f.request("/admin/users/bob/mailboxes").Body.String(); strings.Contains(body, "Sync is paused") {
		t.Fatalf("bob's mailboxes = %s", body)
	}
}
