package mail

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func pauseTestAccount(t *testing.T, db *storage.DB, owner, accountID string, paused bool) {
	t.Helper()
	if err := db.SetAccountSyncPausedGuarded(t.Context(), owner, accountID, paused, nil); err != nil {
		t.Fatal(err)
	}
}

// pausedGmail is a Gmail API that notes which accounts it hears from, by the
// tokens accountTokens gives them.
type pausedGmail struct {
	mu    sync.Mutex
	heard map[string]bool
}

type accountTokens struct{}

func (accountTokens) GetOAuthTokenForAccount(_ context.Context, accountID string) (string, error) {
	return accountID, nil
}

func newPausedGmail(t *testing.T) *pausedGmail {
	t.Helper()
	g := &pausedGmail{heard: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.heard[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] = true
		g.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "101"})
	}))
	t.Cleanup(server.Close)
	previous := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previous })
	return g
}

// take returns the accounts heard from since it was last asked.
func (g *pausedGmail) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	heard := slices.Sorted(maps.Keys(g.heard))
	clear(g.heard)
	return heard
}

func (g *pausedGmail) wait(t *testing.T, accountID, step string) {
	t.Helper()
	heard := func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		defer delete(g.heard, accountID)
		return g.heard[accountID]
	}
	deadline := time.Now().Add(10 * time.Second)
	for !heard() {
		if time.Now().After(deadline) {
			t.Fatalf("%s wasn't asked for mail after %s", accountID, step)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// pausedGmailSync has two Gmail accounts, "paused" and "other", the first of
// them paused.
func pausedGmailSync(t *testing.T) (*SyncOrchestrator, *pausedGmail) {
	t.Helper()
	gmail := newPausedGmail(t)
	db := newLabelSyncTestDB(t)
	for _, id := range []string{"paused", "other"} {
		if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address, auth_method) VALUES (?, 'default', 'gmail', ?, 'oauth2')`, id, id+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	accounts, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	pauseTestAccount(t, db, "default", "paused", true)
	return NewSyncOrchestrator(db, accounts, nil, accountTokens{}), gmail
}

// The schedule and the start of Gofer leave a paused account alone, and its
// own sync by hand goes on.
func TestPausedAccountOnlySyncsByHand(t *testing.T) {
	o, gmail := pausedGmailSync(t)
	o.scheduledSync(t.Context())
	if got := gmail.take(); !slices.Equal(got, []string{"other"}) {
		t.Fatalf("the schedule synced %v, want only the other account", got)
	}
	// Paused while it waited its turn in the run.
	o.runScheduledSyncForUser(t.Context(), "default", []string{"paused", "other"})
	if got := gmail.take(); !slices.Equal(got, []string{"other"}) {
		t.Fatalf("the run synced %v, want only the other account", got)
	}
	started := func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		_, running := o.cancelFuncs["paused"]
		return running
	}
	o.StartAccount(t.Context(), "paused")
	if started() {
		t.Fatal("a paused account started")
	}
	if _, ok := o.SyncAccounts(t.Context(), "default", []string{"paused"}); !ok {
		t.Fatal("a sync by hand was refused")
	}
	gmail.wait(t, "paused", "syncing it by hand")

	pauseTestAccount(t, o.db, "default", "paused", false)
	o.SyncPauseChanged("paused")
	t.Cleanup(func() { o.StopAccount("paused") })
	gmail.wait(t, "paused", "resuming it")
	// Pausing it again stops what watches it.
	pauseTestAccount(t, o.db, "default", "paused", true)
	o.SyncPauseChanged("paused")
	deadline := time.Now().Add(10 * time.Second)
	for started() {
		if time.Now().After(deadline) {
			t.Fatal("a paused account went on")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPausedAccountIsNotPolledWhileGoferIsOpen(t *testing.T) {
	o, gmail := pausedGmailSync(t)
	o.pollGmailAPIForUsers(t.Context(), []string{"default"}, true)
	gmail.wait(t, "other", "the check while Gofer is open")
	time.Sleep(100 * time.Millisecond)
	if got := gmail.take(); slices.Contains(got, "paused") {
		t.Fatal("a paused account was checked")
	}
}

// Labels the person changed still reach the provider at the account's turn,
// without anything being fetched.
func TestPausedAccountStillSendsLabelChanges(t *testing.T) {
	ctx := t.Context()
	db := newLabelSyncTestDB(t)
	message := seedLabelSyncMessage(t, db, providers.ProviderGmail, "<paused-label@example.com>", "gmail-paused")
	if _, err := db.Write().Exec(`UPDATE accounts SET auth_method = 'oauth2' WHERE id = 'acc'`); err != nil {
		t.Fatal(err)
	}
	if err := db.EnqueueLabelMutation(ctx, "acc", message, "acc_inbox", storage.LabelProviderGmail, storage.LabelMutationAdd, "Projects", errors.New("temporary provider failure")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE label_mutation_queue SET next_attempt_at = datetime('now', '-1 minute')`); err != nil {
		t.Fatal(err)
	}
	accounts, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]string{{"id": "Label_Projects", "name": "Projects", "type": "user"}}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "gmail-paused"})
	}))
	defer server.Close()
	previous := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previous })

	pauseTestAccount(t, db, "default", "acc", true)
	o := NewSyncOrchestrator(db, accounts, nil, labelSyncTestTokens{})
	o.scheduledSync(ctx)
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"GET /users/me/labels", "POST /users/me/messages/gmail-paused/modify"}; !slices.Equal(requests, want) {
		t.Fatalf("requests %v, want %v", requests, want)
	}
	if left, err := db.CountLabelMutations(ctx, "acc", storage.LabelProviderGmail); err != nil || left != 0 {
		t.Fatalf("%d label changes left (%v)", left, err)
	}
}

func TestPausedAccountHasNoOutlookSubscription(t *testing.T) {
	ctx := t.Context()
	o, graph := newOutlookSubscriptionTest(t)
	synced := make(chan string, 4)
	o.syncAccountOverride = func(_ context.Context, accountID string, _ bool) error {
		synced <- accountID
		return nil
	}
	now := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	o.sweepOutlookSubscriptions(ctx, now)
	graph.takeCalls()

	pauseTestAccount(t, o.db, "default", "out-1", true)
	if err := o.CheckOutlookPush(ctx, "out-1"); !errors.Is(err, errAccountSyncPaused) {
		t.Fatalf("testing a paused account's notifications = %v", err)
	}
	if _, err := o.CheckOutlookPushServices(ctx, "out-1"); !errors.Is(err, errAccountSyncPaused) {
		t.Fatalf("testing a paused account's calendar notifications = %v", err)
	}
	state, _ := outlookClientState(testOutlookWebhookKey, "out-1")
	o.ReceiveOutlookNotifications([]OutlookNotification{{SubscriptionID: "sub-1", ClientState: state}})
	select {
	case got := <-synced:
		t.Fatalf("a late notification synced %s", got)
	case <-time.After(100 * time.Millisecond):
	}
	o.sweepOutlookSubscriptions(ctx, now.Add(time.Minute))
	equalCalls(t, "sweep after pausing", graph.takeCalls(), "DELETE /subscriptions/sub-1")

	pauseTestAccount(t, o.db, "default", "out-1", false)
	o.sweepOutlookSubscriptions(ctx, now.Add(2*time.Minute))
	equalCalls(t, "sweep after resuming", graph.takeCalls(), "GET /subscriptions", "POST /subscriptions")
}

// With separate storage per user, a paused account keeps its turn but only
// sends what its owner changed; syncing it by hand fetches its mail.
func TestUserPausedAccountOnlySyncsByHand(t *testing.T) {
	f := newUserGmailFixture(t)
	alice := f.ids["alice"]
	if err := f.worker.Sync(t.Context(), "alice", alice); err != nil {
		t.Fatal(err)
	}
	message := f.messageID(t, "alice", "m1")
	f.local(t, "alice", func(db *storage.DB) error {
		if _, err := db.Write().Exec(`INSERT INTO label_mutation_queue(account_id,message_id,provider_type,operation,label_name) VALUES(?,?,'gmail','add','Work')`, alice, message); err != nil {
			return err
		}
		return db.SetAccountSyncPausedGuarded(t.Context(), "alice", alice, true, nil)
	})
	f.api.change("alice", func(state *routedGmailState) { state.phase = 1 })
	automatic := userSyncOptions{background: true, automatic: true}
	if err := f.worker.sync(t.Context(), "alice", alice, automatic); !errors.Is(err, errAccountSyncPaused) {
		t.Fatalf("the paused account's turn = %v", err)
	}
	if got := f.api.count("alice", "/users/me/messages/m1/modify", ""); got != 1 {
		t.Fatalf("the label change was sent %d times", got)
	}
	if got := f.api.count("alice", "/users/me/messages/m2", "full"); got != 0 {
		t.Fatal("a paused account fetched new mail")
	}
	job, release := activeGmailJob(t, f, "alice")
	defer release()
	profile := f.api.count("alice", "/users/me/profile", "")
	if err := f.worker.pollActiveGmailAccount(job); err != nil {
		t.Fatal(err)
	}
	if got := f.api.count("alice", "/users/me/profile", ""); got != profile {
		t.Fatal("a paused account was checked while Gofer was open")
	}

	if _, _, err := f.worker.StartManualSync(t.Context(), "alice", []string{alice}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for f.api.count("alice", "/users/me/messages/m2", "full") == 0 {
		if time.Now().After(deadline) {
			t.Fatal("a sync by hand didn't fetch new mail")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestUserPausedAccountHasNoOutlookSubscription(t *testing.T) {
	f := newUserOutlookFixture(t)
	f.worker.EnableOutlookWebhooks("https://mail.example.com/webhooks/outlook", []byte("fedcba9876543210fedcba9876543210"))
	alice := f.ids["alice"]
	if err := f.worker.Sync(t.Context(), "alice", alice); err != nil {
		t.Fatal(err)
	}
	pause := func(paused bool) {
		t.Helper()
		f.local(t, "alice", func(db *storage.DB) error {
			return db.SetAccountSyncPausedGuarded(t.Context(), "alice", alice, paused, nil)
		})
	}
	subscribed := func() bool { return f.worker.OutlookPushStatus(alice).Subscribed }
	if !subscribed() {
		t.Fatal("not subscribed after the first sync")
	}
	pause(true)
	if err := f.worker.CheckOutlookPush(t.Context(), "alice", alice); !errors.Is(err, errAccountSyncPaused) {
		t.Fatalf("testing a paused account's notifications = %v", err)
	}
	if _, err := f.worker.CheckOutlookPushServices(t.Context(), "alice", alice); !errors.Is(err, errAccountSyncPaused) {
		t.Fatalf("testing a paused account's calendar notifications = %v", err)
	}
	automatic := userSyncOptions{background: true, automatic: true}
	if err := f.worker.sync(t.Context(), "alice", alice, automatic); !errors.Is(err, errAccountSyncPaused) {
		t.Fatalf("the paused account's turn = %v", err)
	}
	if subscribed() {
		t.Fatal("a paused account is still subscribed")
	}
	// Syncing it by hand doesn't start its notifications again.
	if err := f.worker.Sync(t.Context(), "alice", alice); err != nil {
		t.Fatal(err)
	}
	if subscribed() {
		t.Fatal("a sync by hand subscribed the paused account")
	}
	pause(false)
	if err := f.worker.sync(t.Context(), "alice", alice, automatic); err != nil {
		t.Fatal(err)
	}
	if !subscribed() {
		t.Fatal("a resumed account isn't subscribed")
	}
}

func TestPausedAccountDownloadsNothingAhead(t *testing.T) {
	f := newUserGmailFixture(t)
	ids := keptContentMail(t, f, map[string]time.Duration{"k-new": 24 * time.Hour})
	alice := f.ids["alice"]
	f.setKeepContent(t, models.KeepContentAll)
	for _, paused := range []bool{true, false} {
		f.local(t, "alice", func(db *storage.DB) error {
			return db.SetAccountSyncPausedGuarded(t.Context(), "alice", alice, paused, nil)
		})
		status, err := f.worker.KeptContentStatus(t.Context(), "alice", alice)
		if err != nil || status.Paused != paused {
			t.Fatalf("status %+v (%v), want paused %t", status, err, paused)
		}
		result, err := f.worker.KeepContent(t.Context(), "alice", alice)
		if err != nil || f.kept(t, ids["k-new"]) == paused || (result.Downloaded == 0) != paused {
			t.Fatalf("paused %t: %+v (%v)", paused, result, err)
		}
	}
}
