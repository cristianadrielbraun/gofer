package mail

import (
	"context"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestPauseBackgroundSyncSkipsQueuedScheduledReceiveAndPreservesManualSync(t *testing.T) {
	ctx := t.Context()
	server := newFakeJMAPServer(t)
	server.emailState = "c0"
	server.setMailboxes(jmap.Mailbox{ID: "mb-in", Name: "Inbox", Role: "inbox", MyRights: readable()})
	server.emails = []jmap.Email{testJMAPEmail("e1", "Initial mail", 1, "mb-in")}

	db := newLabelSyncTestDB(t)
	endpoint, err := jmap.ParseEndpoint(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddPlaintextTransportException(ctx, "http", endpoint.Host, endpoint.Port, "default"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPrivateTargetException(ctx, "http", endpoint.Host, endpoint.Port, "default"); err != nil {
		t.Fatal(err)
	}
	accounts, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	account, err := accounts.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		Provider:       "jmap",
		EmailAddress:   "robin@example.test",
		JMAPSessionURL: server.URL + "/.well-known/jmap",
		Username:       "robin@example.test",
		Password:       "secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	orchestrator := NewSyncOrchestrator(db, accounts, nil, nil)
	stored := func(emailID string) bool {
		var n int
		_ = db.Read().QueryRow(`SELECT COUNT(DISTINCT s.message_id) FROM message_folder_state s JOIN folders f ON f.id=s.folder_id WHERE f.account_id=? AND s.remote_message_id=?`, account.ID, emailID).Scan(&n)
		return n > 0
	}

	// First manual sync populates e1.
	if err := orchestrator.syncAccount(ctx, account.ID, true); err != nil {
		t.Fatal(err)
	}
	if !stored("e1") {
		t.Fatal("initial message was not stored")
	}

	// Simulate a scheduled sync batch that listed account.ID before the user
	// paused background sync, and simultaneously hold an active manual sync run
	// to verify PauseBackgroundSync never cancels manual work.
	manualCtx, finishManual, ok := orchestrator.beginAccountSync(ctx, account.ID, accountSyncManual)
	if !ok {
		t.Fatal("could not start manual sync")
	}
	if err := db.SetAccountBackgroundSyncEnabled(ctx, "default", account.ID, false); err != nil {
		t.Fatal(err)
	}
	orchestrator.PauseBackgroundSync(account.ID)
	if manualCtx.Err() != nil {
		finishManual()
		t.Fatalf("PauseBackgroundSync cancelled an in-flight manual sync: %v", manualCtx.Err())
	}
	finishManual()

	server.addEmail(testJMAPEmail("e2", "Arrived while paused", 0, "mb-in"))
	orchestrator.runScheduledSyncForUser(ctx, "default", []string{account.ID})
	if stored("e2") {
		t.Fatal("queued scheduled sync fetched remote mail after background sync was paused")
	}

	// User-initiated single-account manual sync still succeeds while paused and
	// does not start a real-time JMAP push watcher afterwards.
	if _, started := orchestrator.SyncAccounts(ctx, "default", []string{account.ID}); !started {
		t.Fatal("single-account manual sync did not start while background sync was paused")
	}
	waitJMAP(t, "manual sync of paused account", func() bool { return stored("e2") })
	server.mu.Lock()
	openStreams := server.streams
	server.mu.Unlock()
	if openStreams != 0 {
		t.Fatalf("paused account opened %d push stream(s)", openStreams)
	}

	// Outbound label mutation replay continues working while background receive is paused.
	var msgID int64
	var folderID string
	if err := db.Read().QueryRow(`SELECT s.message_id, s.folder_id FROM message_folder_state s JOIN folders f ON f.id=s.folder_id WHERE f.account_id=? AND s.remote_message_id='e1'`, account.ID).Scan(&msgID, &folderID); err != nil {
		t.Fatal(err)
	}
	if err := db.EnqueueLabelMutation(ctx, account.ID, msgID, folderID, storage.LabelProviderKeyword, storage.LabelMutationAdd, "$Junk", context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE label_mutation_queue SET next_attempt_at = datetime('now', '-1 minute') WHERE account_id = ?`, account.ID); err != nil {
		t.Fatal(err)
	}
	server.addEmail(testJMAPEmail("e3", "Must stay unfetched during label replay", 0, "mb-in"))
	orchestrator.ReplayAllQueuedLabelMutations(ctx)
	if email, ok := server.email("e1"); !ok || !email.Keywords["$junk"] {
		t.Fatalf("queued label mutation was not replayed while paused: %+v", email.Keywords)
	}
	if stored("e3") {
		t.Fatal("outbound label replay fetched new mail while background sync was paused")
	}
}

func TestUserIMAPPauseBackgroundSyncKeepsUserOperationsAndReplaysMutations(t *testing.T) {
	f := newUserGmailFixture(t)
	server := newFakeJMAPServer(t)
	server.emailState = "c0"
	server.setMailboxes(jmap.Mailbox{ID: "mb-in", Name: "Inbox", Role: "inbox", MyRights: readable()})
	email := testJMAPEmail("e1", "Project notes", 1, "mb-in")
	email.Size = int64(len(testJMAPRawMIME))
	server.emails = []jmap.Email{email}
	server.blobs["blob-e1"] = testJMAPRawMIME
	useFakeJMAPAccount(t, f, server)

	accountID := f.ids["alice"]
	if err := f.worker.Sync(t.Context(), "alice", accountID); err != nil {
		t.Fatal(err)
	}
	msgID := f.messageID(t, "alice", "e1")

	// Hold an interactive contact service operation while pausing background sync;
	// PauseBackgroundSync must not cancel it.
	serviceStarted := make(chan struct{})
	releaseService := make(chan struct{})
	serviceDone := make(chan error, 1)
	go func() {
		serviceDone <- f.worker.RunAccountService(t.Context(), "alice", accountID, AccountServiceContacts, 5*time.Second, func(opCtx context.Context) error {
			close(serviceStarted)
			<-releaseService
			return opCtx.Err()
		})
	}()
	<-serviceStarted

	f.local(t, "alice", func(db *storage.DB) error {
		return db.SetAccountBackgroundSyncEnabled(t.Context(), "alice", accountID, false)
	})
	if err := f.worker.PauseBackgroundSync(t.Context(), "alice", accountID); err != nil {
		close(releaseService)
		t.Fatal(err)
	}
	close(releaseService)
	if err := <-serviceDone; err != nil {
		t.Fatalf("PauseBackgroundSync cancelled an active user contact operation: %v", err)
	}

	// User-initiated raw message / attachment body download continues working while paused.
	if raw, err := f.worker.ReadRawMessage(t.Context(), "alice", msgID); err != nil || string(raw.Bytes()) != testJMAPRawMIME {
		t.Fatalf("ReadRawMessage while paused = %v", err)
	}

	// Outbound read-state mutation replays during background worker pass without fetching new mail.
	server.addEmail(testJMAPEmail("e2", "Unread while paused", 0, "mb-in"))
	f.local(t, "alice", func(db *storage.DB) error {
		return db.SetMessageReadAndQueue(t.Context(), msgID, true)
	})
	if err := f.worker.sync(t.Context(), "alice", accountID, false, true); err != nil {
		t.Fatalf("background pass for outbound mutation = %v", err)
	}
	if got, ok := server.email("e1"); !ok || !got.Keywords["$seen"] {
		t.Fatalf("outbound read mutation did not replay while paused: %+v", got.Keywords)
	}
	var e2Count int
	f.local(t, "alice", func(db *storage.DB) error {
		return db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE remote_message_id='e2'`).Scan(&e2Count)
	})
	if e2Count != 0 {
		t.Fatal("background worker pass fetched new mail while account background sync was paused")
	}

	// Without pending outbound work, the account's background poll is parked far in the future.
	due, err := f.routing.ListDueAccounts(t.Context(), "", time.Now().Add(48*time.Hour), 16)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range due {
		if entry.AccountID == accountID {
			t.Fatal("paused account without outbound queue remained due within 48 hours")
		}
	}

	// Single-account manual sync still fetches e2 when explicitly requested by the user.
	if err := f.worker.Sync(t.Context(), "alice", accountID); err != nil {
		t.Fatalf("explicit manual Sync while paused = %v", err)
	}
	f.local(t, "alice", func(db *storage.DB) error {
		return db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE remote_message_id='e2'`).Scan(&e2Count)
	})
	if e2Count != 1 {
		t.Fatalf("manual sync while paused stored %d copies of e2, want 1", e2Count)
	}
}
