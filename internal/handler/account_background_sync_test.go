package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestAccountBackgroundSyncRefreshKeepsOutlookMailAccessNote(t *testing.T) {
	p := newOutlookConsentFixture(t)
	rec := httptest.NewRecorder()
	p.h.auth.Middleware(http.HandlerFunc(p.h.renderSettingsAccountsSection)).ServeHTTP(rec, p.request("alice", http.MethodGet, "/settings/accounts", ""))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `data-mail-access="`+p.id+`"`) {
		t.Fatal("the accounts refresh lost the Outlook mail access button")
	}
}

func TestAccountBackgroundSyncHandlersSyncAllAndCalendarInvitations(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()

	asUser := func(userID string, r *http.Request) *http.Request {
		return r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: userID, Username: userID}))
	}

	// Create an account with BackgroundSyncDisabled=true.
	pausedAcc, err := h.accountStore.CreateAccount(ctx, "owner", &models.CreateAccountRequest{
		Provider:               "imap",
		EmailAddress:           "paused@example.test",
		DisplayName:            "Paused Mail",
		IMAPHost:               "imap.example.test",
		IMAPPort:               993,
		IMAPTLSMode:            "tls",
		SMTPHost:               "smtp.example.test",
		SMTPPort:               465,
		SMTPTLSMode:            "tls",
		Username:               "paused@example.test",
		Password:               "secret",
		AuthMethod:             "plain",
		BackgroundSyncDisabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if db.IsBackgroundSyncEnabled(ctx, pausedAcc.ID) {
		t.Fatal("account created with BackgroundSyncDisabled=true should start paused")
	}

	// Foreign user gets 404.
	foreignReq := httptest.NewRequest(http.MethodPost, "/api/accounts/victim-account/background-sync", strings.NewReader(url.Values{"enabled": {"false"}}.Encode()))
	foreignReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	foreignRec := httptest.NewRecorder()
	h.handleSaveAccountBackgroundSync(foreignRec, asUser("attacker", withPath(foreignReq, "id", "victim-account")))
	if foreignRec.Code != http.StatusNotFound {
		t.Fatalf("foreign account background-sync = %d, want 404", foreignRec.Code)
	}

	// Pause victim-account too via unchecked switch form submission.
	offReq := httptest.NewRequest(http.MethodPost, "/api/accounts/victim-account/background-sync", strings.NewReader(url.Values{
		"background_sync_present": {"1"},
	}.Encode()))
	offReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	offRec := httptest.NewRecorder()
	h.handleSaveAccountBackgroundSync(offRec, asUser("owner", withPath(offReq, "id", "victim-account")))
	if offRec.Code != http.StatusOK || !strings.Contains(offRec.Body.String(), "data-account-sync-paused") {
		t.Fatalf("account pause status = %d, want paused badge in rendered HTML", offRec.Code)
	}
	if db.IsBackgroundSyncEnabled(ctx, "victim-account") {
		t.Fatal("victim-account should be paused")
	}

	// "Sync all" skips paused accounts and renders the mail.sync.all_paused notice when every mail account is paused.
	syncAllReq := asUser("owner", httptest.NewRequest(http.MethodPost, "/api/mail/sync", nil))
	syncAllRec := httptest.NewRecorder()
	h.handleSyncMail(syncAllRec, syncAllReq)
	if syncAllRec.Code != http.StatusOK || !strings.Contains(syncAllRec.Body.String(), "Background sync is paused for all mail accounts") {
		t.Fatalf("Sync all with all accounts paused = %d %q, want 200 paused notice", syncAllRec.Code, syncAllRec.Body.String())
	}

	// Automatic calendar invitation & incoming reply queries skip paused accounts.
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO folders(id, account_id, remote_id, name, role) VALUES ('f_in', ?, 'INBOX', 'Inbox', 'inbox');
		INSERT INTO calendar_sources(id, user_id, account_id, provider, remote_id, name, is_selected) VALUES ('cs_paused', 'owner', ?, 'caldav', 'https://dav.example.test/cal/', 'Work', 1);
		INSERT INTO messages(id, account_id, from_email, subject, date_received, size_bytes) VALUES (901, ?, 'host@example.test', 'Invite', CURRENT_TIMESTAMP, 512);
		INSERT INTO message_folder_state(message_id, folder_id, is_deleted, is_draft) VALUES (901, 'f_in', 0, 0);
	`, pausedAcc.ID, pausedAcc.ID, pausedAcc.ID); err != nil {
		t.Fatal(err)
	}
	invitations, err := db.ListCalendarInvitationMessages(ctx, "", "", message.CalendarIncomingMaxSize, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(invitations) != 0 {
		t.Fatalf("ListCalendarInvitationMessages returned %d candidates for paused account, want 0", len(invitations))
	}

	// Inline toggle turns victim-account back on with 204 + HX-Trigger.
	inlineReq := httptest.NewRequest(http.MethodPost, "/api/accounts/victim-account/background-sync", strings.NewReader(url.Values{
		"background_sync_present": {"1"},
		"background_sync":         {"true"},
		"inline":                  {"1"},
	}.Encode()))
	inlineReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	inlineRec := httptest.NewRecorder()
	h.handleSaveAccountBackgroundSync(inlineRec, asUser("owner", withPath(inlineReq, "id", "victim-account")))
	if inlineRec.Code != http.StatusNoContent || !strings.Contains(inlineRec.Header().Get("HX-Trigger"), "accountBackgroundSyncSaved") {
		t.Fatalf("inline toggle = %d trigger=%q, want 204 with accountBackgroundSyncSaved", inlineRec.Code, inlineRec.Header().Get("HX-Trigger"))
	}
	if !db.IsBackgroundSyncEnabled(ctx, "victim-account") {
		t.Fatal("inline toggle should re-enable victim-account")
	}
}

func TestUserCalendarWorkersKeepLocalSubscriptionsAndParkPausedAccounts(t *testing.T) {
	var feedReads atomic.Int32
	var graphReads atomic.Int32
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/feed.ics" {
			feedReads.Add(1)
			w.Header().Set("Content-Type", "text/calendar")
			_, _ = w.Write([]byte(calendarFeedTestData))
			return
		}
		graphReads.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{}})
	})
	f := ownedCalendarWorkerFixture(t, api, "alice")
	accountID := f.accounts["alice"].ID

	// Add an independent ICS subscription (stored under Local folders).
	rec := httptest.NewRecorder()
	f.h.handleCalendarSubscriptionAdd(rec, subscriptionTestRequest(http.MethodPost, "/api/calendar/subscriptions", `{"url":"`+f.server.URL+`/feed.ics","name":"Team Feed"}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("add subscription: %d %q", rec.Code, rec.Body.String())
	}
	initialReads := feedReads.Load()

	var localAccountID, feedSourceID string
	if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
		if err := db.SetAccountBackgroundSyncEnabled(t.Context(), "alice", accountID, false); err != nil {
			return err
		}
		sources, err := db.ListSelectedCalendarSources(t.Context(), "alice")
		if err != nil {
			return err
		}
		for _, s := range sources {
			if s.Provider == storage.CalendarSourceProviderICS {
				localAccountID = s.AccountID
				feedSourceID = s.ID
			}
		}
		// Make the ICS feed immediately due for a scheduled worker refresh.
		_, err = db.Write().Exec(`UPDATE calendar_sync_state SET next_attempt_at = datetime('now', '-1 minute') WHERE source_id = ?`, feedSourceID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if localAccountID == "" {
		t.Fatal("missing Local folders account for ICS subscription")
	}
	f.h.applyAccountBackgroundSync(t.Context(), "alice", accountID, false)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := f.h.StartUserCalendarSync(ctx, UserCalendarSyncOptions{ScanInterval: 20 * time.Millisecond, RecoveryInterval: 5 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	if err := f.h.WakeUserCalendarAccount(ctx, "alice", localAccountID); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for feedReads.Load() <= initialReads {
		if time.Now().After(deadline) {
			t.Fatal("background calendar worker never refreshed the independent ICS subscription on Local folders")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := graphReads.Load(); got != 0 {
		t.Fatalf("paused Outlook account made %d background calendar requests, want 0", got)
	}

	// Verify the paused connected account is parked far beyond the 5-minute recovery interval
	// once the startup reclamation pass has run.
	deadline = time.Now().Add(5 * time.Second)
	for {
		dueSoon, err := f.h.userStorage.ListDueServiceAccounts(ctx, storage.ScheduledCalendar, "", time.Now().Add(48*time.Hour), 16, false)
		if err != nil {
			t.Fatal(err)
		}
		stillDue := false
		for _, entry := range dueSoon {
			if entry.AccountID == accountID {
				stillDue = true
				break
			}
		}
		if !stillDue {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("paused calendar account remained scheduled within 48 hours without pending follow-ups")
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Resuming background sync wakes the connected account immediately.
	if err := f.h.userAccounts.WithUser(ctx, "alice", func(_ *config.AccountStore, db *storage.DB) error {
		return db.SetAccountBackgroundSyncEnabled(ctx, "alice", accountID, true)
	}); err != nil {
		t.Fatal(err)
	}
	f.h.applyAccountBackgroundSync(ctx, "alice", accountID, true)
	deadline = time.Now().Add(10 * time.Second)
	for graphReads.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("resumed account did not refresh its calendar")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
