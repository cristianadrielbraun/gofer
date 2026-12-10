package mail

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type gmailTokenStub struct{}

func (gmailTokenStub) GetOAuthTokenForAccount(context.Context, string) (string, error) {
	return "access-token", nil
}

// gmailRealtimeSetup is a Gmail account with an Inbox and a Sent folder, whose
// syncs are counted instead of run, and whose IDLE watches are recorded.
type gmailRealtimeSetup struct {
	orchestrator *SyncOrchestrator
	db           *storage.DB
	mu           sync.Mutex
	watchRemotes []string
	onNotify     []func()
	syncs        chan struct{}
}

func newGmailRealtimeSetup(t *testing.T) *gmailRealtimeSetup {
	t.Helper()
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, display_name, auth_method)
		VALUES ('acc', 'default', 'gmail', 'user@example.com', 'User', 'oauth2')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "acc_sent", AccountID: "acc", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true},
	}); err != nil {
		t.Fatalf("upsert folders: %v", err)
	}
	accountStore, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAccountStore() error = %v", err)
	}
	s := &gmailRealtimeSetup{
		orchestrator: NewSyncOrchestrator(db, accountStore, nil, gmailTokenStub{}),
		db:           db,
		syncs:        make(chan struct{}, 4),
	}
	s.orchestrator.idleWatcherFactory = func(_ *models.AccountConfig, _ string, remote string, onNotify func(), onStatus func(imap.IdleWatcherStatus)) idleWatcher {
		s.mu.Lock()
		s.watchRemotes = append(s.watchRemotes, remote)
		s.onNotify = append(s.onNotify, onNotify)
		s.mu.Unlock()
		return newLifecycleIdleWatcher()
	}
	s.orchestrator.syncAccountOverride = func(context.Context, string, bool) error {
		s.syncs <- struct{}{}
		return nil
	}
	t.Cleanup(func() { s.orchestrator.stopIDLEWatchers("acc") })
	return s
}

func TestGmailWatchesOnlyTheSelectedFolders(t *testing.T) {
	s := newGmailRealtimeSetup(t)
	ctx := context.Background()

	// Nothing saved: the default selection applies, the same as IMAP accounts
	// (Inbox and Sent).
	s.orchestrator.startIDLEWatchers(ctx, "acc")
	s.mu.Lock()
	if got := s.watchRemotes; len(got) != 2 || got[0] != "INBOX" || got[1] != "Sent" {
		t.Fatalf("default watches = %v, want INBOX and Sent", got)
	}
	s.watchRemotes, s.onNotify = nil, nil
	s.mu.Unlock()
	s.orchestrator.stopIDLEWatchers("acc")

	// Only the Inbox is chosen: one watch, on the Inbox.
	if err := s.db.SetIdleFoldersAll(ctx, "default", map[string][]string{"acc": {"acc_inbox"}}); err != nil {
		t.Fatal(err)
	}
	s.orchestrator.startIDLEWatchers(ctx, "acc")
	s.mu.Lock()
	remotes, notifies := append([]string(nil), s.watchRemotes...), append([]func(){}, s.onNotify...)
	s.mu.Unlock()
	if len(remotes) != 1 || remotes[0] != "INBOX" {
		t.Fatalf("watched folders = %v, want only INBOX", remotes)
	}

	// A change the watch reports starts the account's sync, the same as a push.
	notifies[0]()
	select {
	case <-s.syncs:
	case <-time.After(time.Second):
		t.Fatal("a change on a watched folder did not start a sync")
	}
}
