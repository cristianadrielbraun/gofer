package mail

import (
	"context"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// roleRecordingWatcher is an IDLE watch that keeps the special-use role the
// orchestrator gives it, so a test can see whether one was given at all.
type roleRecordingWatcher struct {
	*lifecycleIdleWatcher
	remote string
	mu     sync.Mutex
	role   string
}

func (w *roleRecordingWatcher) WithRole(role string) *imap.IdleWatcher {
	w.mu.Lock()
	w.role = role
	w.mu.Unlock()
	return nil
}

func (w *roleRecordingWatcher) recordedRole() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.role
}

// Gmail API names its system folders in English ("[Gmail]/Sent Mail"), while
// the IMAP server of an account whose Gmail is in Japanese lists them in
// Japanese, so SELECT fails. The watch has to be told the folder's role, so it
// can find the real mailbox through its \Sent attribute the way the Outlook
// path does (#219).
func TestGmailIDLEWatchKnowsTheFolderRole(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, display_name, auth_method)
		VALUES ('acc', 'default', 'gmail', 'user@example.com', 'User', 'oauth2')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "acc_sent", AccountID: "acc", RemoteID: "[Gmail]/Sent Mail", Name: "Sent", Role: "sent", Selectable: true},
	}); err != nil {
		t.Fatalf("upsert folders: %v", err)
	}
	accountStore, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAccountStore() error = %v", err)
	}
	orchestrator := NewSyncOrchestrator(db, accountStore, nil, gmailTokenStub{})

	var mu sync.Mutex
	byRemote := make(map[string]*roleRecordingWatcher)
	orchestrator.idleWatcherFactory = func(_ *models.AccountConfig, _ string, remote string, _ func(), _ func(imap.IdleWatcherStatus)) idleWatcher {
		watcher := &roleRecordingWatcher{lifecycleIdleWatcher: newLifecycleIdleWatcher(), remote: remote}
		mu.Lock()
		byRemote[remote] = watcher
		mu.Unlock()
		return watcher
	}
	orchestrator.syncAccountOverride = func(context.Context, string, bool) error { return nil }
	t.Cleanup(func() { orchestrator.stopIDLEWatchers("acc") })

	orchestrator.startIDLEWatchers(ctx, "acc")

	mu.Lock()
	sent := byRemote["[Gmail]/Sent Mail"]
	mu.Unlock()
	if sent == nil {
		t.Fatalf("no watch on the Sent folder; watches: %v", watchedRemotes(orchestrator, "acc"))
	}
	if got := sent.recordedRole(); got != "sent" {
		t.Fatalf("Sent watch role = %q, want %q", got, "sent")
	}
}

func watchedRemotes(o *SyncOrchestrator, accountID string) []string {
	group := o.idleWatchers[accountID]
	if group == nil {
		return nil
	}
	remotes := make([]string, 0, len(group.watchers))
	for _, watcher := range group.watchers {
		if recorded, ok := watcher.(*roleRecordingWatcher); ok {
			remotes = append(remotes, recorded.remote)
		}
	}
	return remotes
}
