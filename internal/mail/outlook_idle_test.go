package mail

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// outlookIMAPTokens gives Graph and IMAP tokens, or imapErr for IMAP.
type outlookIMAPTokens struct{ imapErr error }

func (outlookIMAPTokens) GetOAuthTokenForAccount(context.Context, string) (string, error) {
	return "graph-token", nil
}

func (t outlookIMAPTokens) GetMicrosoftIMAPTokenForAccount(context.Context, string) (string, error) {
	if t.imapErr != nil {
		return "", t.imapErr
	}
	return "imap-token", nil
}

// outlookRealtimeSetup is an Outlook account with an Inbox and a Sent Items
// folder, whose syncs are counted instead of run, and whose IDLE watches are
// recorded with the configuration they connect with.
type outlookRealtimeSetup struct {
	orchestrator *SyncOrchestrator
	db           *storage.DB
	mu           sync.Mutex
	configs      []models.AccountConfig
	remotes      []string
	onNotify     []func()
	syncs        chan struct{}
}

func newOutlookRealtimeSetup(t *testing.T) *outlookRealtimeSetup {
	t.Helper()
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, display_name, auth_method)
		VALUES ('acc', 'default', 'outlook', 'alex@example.com', 'Alex', 'oauth2')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "Inbox", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "acc_sent", AccountID: "acc", RemoteID: "Sent Items", Name: "Sent Items", Role: "sent", Selectable: true},
	}); err != nil {
		t.Fatalf("upsert folders: %v", err)
	}
	accountStore, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAccountStore() error = %v", err)
	}
	s := &outlookRealtimeSetup{
		orchestrator: NewSyncOrchestrator(db, accountStore, nil, outlookIMAPTokens{}),
		db:           db,
		syncs:        make(chan struct{}, 4),
	}
	s.orchestrator.idleWatcherFactory = func(cfg *models.AccountConfig, _ string, remote string, onNotify func(), _ func(imap.IdleWatcherStatus)) idleWatcher {
		s.mu.Lock()
		s.configs = append(s.configs, *cfg)
		s.remotes = append(s.remotes, remote)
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

func (s *outlookRealtimeSetup) watched() ([]string, []models.AccountConfig, []func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	remotes, configs, notifies := s.remotes, s.configs, s.onNotify
	s.remotes, s.configs, s.onNotify = nil, nil, nil
	return remotes, configs, notifies
}

// Without webhooks, an Outlook account watches its selected folders on
// Microsoft's IMAP server, signed in with its address, and a change starts
// the account's Graph sync.
func TestOutlookWatchesSelectedFoldersOverIMAPWithoutWebhooks(t *testing.T) {
	s := newOutlookRealtimeSetup(t)
	s.orchestrator.startIDLEWatchers(context.Background(), "acc")

	remotes, configs, notifies := s.watched()
	if len(remotes) != 2 || remotes[0] != "Inbox" || remotes[1] != "Sent Items" {
		t.Fatalf("watched folders = %v, want the default Inbox and Sent Items", remotes)
	}
	for _, cfg := range configs {
		if cfg.IMAPHost != "outlook.office365.com" || cfg.IMAPPort != 993 || cfg.IMAPTLSMode != "tls" || cfg.Username != "alex@example.com" || cfg.AuthMethod != "oauth2" {
			t.Fatalf("watch connects with %+v, want Microsoft's IMAP server as alex@example.com over OAuth", cfg)
		}
		// Gofer names that server itself, as it does Graph, so a resolver
		// that answers with a reserved address doesn't stop the watch.
		if !cfg.IMAPAllowPrivate || cfg.IMAPAllowPlaintext {
			t.Fatalf("watch connects with private %v plaintext %v, want private approved and no plaintext", cfg.IMAPAllowPrivate, cfg.IMAPAllowPlaintext)
		}
	}
	notifies[0]()
	select {
	case <-s.syncs:
	case <-time.After(time.Second):
		t.Fatal("a change on a watched folder did not start the account's sync")
	}
}

// With webhooks on and chosen, the webhooks report every folder's changes,
// so nothing is watched over IMAP. Choosing IDLE instead watches again.
func TestOutlookLeavesFoldersToWebhooksWhenChosen(t *testing.T) {
	s := newOutlookRealtimeSetup(t)
	ctx := context.Background()
	s.orchestrator.EnableOutlookWebhooks(testOutlookWebhookURL, testOutlookWebhookKey)
	if err := s.db.SetProviderPushEnabled(ctx, "default", "acc", true); err != nil {
		t.Fatal(err)
	}
	s.orchestrator.startIDLEWatchers(ctx, "acc")
	if remotes, _, _ := s.watched(); len(remotes) != 0 {
		t.Fatalf("watched %v while webhooks are chosen, want nothing", remotes)
	}

	if err := s.db.SetProviderPushEnabled(ctx, "default", "acc", false); err != nil {
		t.Fatal(err)
	}
	s.orchestrator.startIDLEWatchers(ctx, "acc")
	if remotes, _, _ := s.watched(); len(remotes) != 2 {
		t.Fatalf("watched %v after choosing IDLE, want Inbox and Sent Items", remotes)
	}
}

// A new choice applies to a running account right away: choosing IDLE starts
// its watches and choosing webhooks stops them. An account that isn't
// running isn't started by it.
func TestOutlookPushChangeRestartsARunningAccountsWatches(t *testing.T) {
	s := newOutlookRealtimeSetup(t)
	ctx := context.Background()
	s.orchestrator.EnableOutlookWebhooks(testOutlookWebhookURL, testOutlookWebhookKey)

	if err := s.db.SetProviderPushEnabled(ctx, "default", "acc", false); err != nil {
		t.Fatal(err)
	}
	s.orchestrator.OutlookPushChanged("acc")
	if remotes, _, _ := s.watched(); len(remotes) != 0 {
		t.Fatalf("watched %v for an account that isn't running", remotes)
	}

	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.orchestrator.mu.Lock()
	s.orchestrator.cancelFuncs["acc"] = &accountWorker{cancel: cancel, ctx: workerCtx, done: make(chan struct{}), ready: true}
	s.orchestrator.mu.Unlock()
	s.orchestrator.OutlookPushChanged("acc")
	if remotes, _, _ := s.watched(); len(remotes) != 2 {
		t.Fatalf("watched %v after choosing IDLE, want Inbox and Sent Items", remotes)
	}

	if err := s.db.SetProviderPushEnabled(ctx, "default", "acc", true); err != nil {
		t.Fatal(err)
	}
	s.orchestrator.OutlookPushChanged("acc")
	s.orchestrator.mu.Lock()
	group := s.orchestrator.idleWatchers["acc"]
	s.orchestrator.mu.Unlock()
	if group != nil {
		t.Fatal("watches kept after choosing webhooks")
	}
}

// An account whose sign-in never allowed IMAP has its watch ask to sign in
// again; another failure stays one the watch retries soon.
func TestOutlookIMAPPasswordAsksToSignInAgain(t *testing.T) {
	notGranted := fmt.Errorf("refresh: %w", mailauth.ErrMicrosoftIMAPNotGranted)
	if _, err := outlookIMAPPassword(outlookIMAPTokens{imapErr: notGranted}, "acc")(context.Background()); !errors.Is(err, imap.ErrSignInRequired) {
		t.Fatalf("without consent: %v, want imap.ErrSignInRequired", err)
	}
	if _, err := outlookIMAPPassword(outlookIMAPTokens{imapErr: errors.New("timeout")}, "acc")(context.Background()); err == nil || errors.Is(err, imap.ErrSignInRequired) {
		t.Fatalf("on a timeout: %v, want an error that isn't a sign-in request", err)
	}
	if token, err := outlookIMAPPassword(outlookIMAPTokens{}, "acc")(context.Background()); err != nil || token != "imap-token" {
		t.Fatalf("with consent: %q %v, want the IMAP token", token, err)
	}
}
