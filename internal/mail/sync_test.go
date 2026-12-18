package mail

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type lifecycleIdleWatcher struct {
	startedOnce sync.Once
	stoppedOnce sync.Once
	closedOnce  sync.Once
	started     chan struct{}
	stopped     chan struct{}
	closed      chan struct{}
	onStatus    func(imap.IdleWatcherStatus)
}

type folderMessageSyncerStub struct {
	result  *imap.SyncResult
	err     error
	batches [][]storage.SyncMessage
}

func (s folderMessageSyncerStub) SyncFolder(_ context.Context, _ string, _ string, options imap.FolderSyncOptions, onBatch func([]storage.SyncMessage) error) (*imap.SyncResult, error) {
	if s.result != nil && options.OnTotal != nil {
		options.OnTotal(int(s.result.NumMessages))
	}
	for _, batch := range s.batches {
		if err := onBatch(batch); err != nil {
			return s.result, fmt.Errorf("callback: %w", err)
		}
	}
	return s.result, s.err
}

func newLifecycleIdleWatcher() *lifecycleIdleWatcher {
	return &lifecycleIdleWatcher{
		started: make(chan struct{}),
		stopped: make(chan struct{}),
		closed:  make(chan struct{}),
	}
}

func (w *lifecycleIdleWatcher) Run(ctx context.Context) {
	if w.onStatus != nil {
		w.onStatus(imap.IdleWatcherStatus{Healthy: true})
	}
	w.startedOnce.Do(func() { close(w.started) })
	<-ctx.Done()
	w.stoppedOnce.Do(func() { close(w.stopped) })
}

func (w *lifecycleIdleWatcher) Close() {
	w.closedOnce.Do(func() { close(w.closed) })
}

func waitForLifecycleCondition(t *testing.T, condition func() bool, description string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", description)
}

func newFolderMessageSyncTestOrchestrator(t *testing.T) (*SyncOrchestrator, *storage.DB, chan Event) {
	t.Helper()
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', 'imap', 'user@example.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{
		ID:         "acc_inbox",
		AccountID:  "acc",
		RemoteID:   "INBOX",
		Name:       "Inbox",
		Role:       "inbox",
		Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	orchestrator := NewSyncOrchestrator(db, nil, nil, nil)
	events := orchestrator.events.Subscribe()
	t.Cleanup(func() { orchestrator.events.Unsubscribe(events) })
	return orchestrator, db, events
}

func drainSyncEvents(events <-chan Event) []Event {
	var drained []Event
	for {
		select {
		case event := <-events:
			drained = append(drained, event)
		default:
			return drained
		}
	}
}

func TestAccountSyncParallelismTreatsZeroAsUnlimited(t *testing.T) {
	if got := accountSyncParallelism(4, 0); got != 4 {
		t.Fatalf("parallelism = %d, want 4", got)
	}
}

func TestAccountSyncParallelismCapsPositiveLimit(t *testing.T) {
	if got := accountSyncParallelism(4, 3); got != 3 {
		t.Fatalf("parallelism = %d, want 3", got)
	}
}

func TestBackgroundSyncSlotsTreatsZeroAsUnlimited(t *testing.T) {
	if slots := newAccountSyncSlots(0); slots != nil {
		t.Fatalf("slots = %#v, want nil", slots)
	}

	orchestrator := &SyncOrchestrator{backgroundSyncSlots: newAccountSyncSlots(0)}
	release, ok := orchestrator.acquireBackgroundSyncSlot(context.Background())
	if !ok {
		t.Fatal("acquire returned false for unlimited slots")
	}
	release()
}

func TestFolderUIDStateNeedsReset(t *testing.T) {
	tests := []struct {
		name       string
		expected   uint32
		current    uint32
		highestUID uint32
		want       bool
	}{
		{name: "same generation", expected: 100, current: 100, highestUID: 5000},
		{name: "new generation", expected: 100, current: 200, highestUID: 5000, want: true},
		{name: "new folder without cursor", current: 200},
		{name: "cursor without known generation", current: 200, highestUID: 5000, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := folderUIDStateNeedsReset(tt.expected, tt.current, tt.highestUID); got != tt.want {
				t.Fatalf("folderUIDStateNeedsReset(%d, %d, %d) = %v, want %v", tt.expected, tt.current, tt.highestUID, got, tt.want)
			}
		})
	}
}

func TestSyncFolderMessagesReturnsFetchErrorWithoutCompleting(t *testing.T) {
	orchestrator, db, events := newFolderMessageSyncTestOrchestrator(t)
	fetchErr := errors.New("server disconnected")

	err := orchestrator.syncFolderMessages(
		context.Background(),
		folderMessageSyncerStub{err: fetchErr},
		"acc",
		"imap",
		"acc_inbox",
		"INBOX",
	)
	if !errors.Is(err, fetchErr) {
		t.Fatalf("syncFolderMessages() error = %v, want server disconnect", err)
	}

	var storedError string
	var lastFullSyncIsNull int
	if err := db.Read().QueryRow(`SELECT COALESCE(sync_error, ''), last_full_sync_at IS NULL FROM folders WHERE id = 'acc_inbox'`).Scan(&storedError, &lastFullSyncIsNull); err != nil {
		t.Fatalf("query folder sync state: %v", err)
	}
	if !strings.Contains(storedError, fetchErr.Error()) {
		t.Fatalf("sync_error = %q, want fetch error", storedError)
	}
	if lastFullSyncIsNull != 1 {
		t.Fatal("last_full_sync_at was set after a failed fetch")
	}

	var started, completed bool
	for _, event := range drainSyncEvents(events) {
		started = started || event.Type == EventSyncStarted
		completed = completed || event.Type == EventSyncComplete
	}
	if !started {
		t.Fatal("failed folder sync did not publish its start event")
	}
	if completed {
		t.Fatal("failed folder sync published a completion event")
	}
}

func TestSyncFolderMessagesReturnsStateWriteErrorWithoutCompleting(t *testing.T) {
	orchestrator, db, events := newFolderMessageSyncTestOrchestrator(t)
	if _, err := db.Write().Exec(`
		CREATE TRIGGER fail_folder_sync_state
		BEFORE UPDATE OF highest_seen_uid ON folders
		WHEN NEW.id = 'acc_inbox'
		BEGIN
			SELECT RAISE(ABORT, 'forced sync state failure');
		END;
	`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}

	err := orchestrator.syncFolderMessages(
		context.Background(),
		folderMessageSyncerStub{result: &imap.SyncResult{HighestUID: 40, UIDValidity: 200, NumMessages: 40}},
		"acc",
		"imap",
		"acc_inbox",
		"INBOX",
	)
	if err == nil || !strings.Contains(err.Error(), "save sync state") || !strings.Contains(err.Error(), "forced sync state failure") {
		t.Fatalf("syncFolderMessages() error = %v, want state write failure", err)
	}

	var storedError string
	if err := db.Read().QueryRow(`SELECT COALESCE(sync_error, '') FROM folders WHERE id = 'acc_inbox'`).Scan(&storedError); err != nil {
		t.Fatalf("query folder sync_error: %v", err)
	}
	if !strings.Contains(storedError, "save sync state") {
		t.Fatalf("sync_error = %q, want state write error", storedError)
	}
	for _, event := range drainSyncEvents(events) {
		if event.Type == EventSyncComplete {
			t.Fatal("folder sync published completion after its state write failed")
		}
	}
}

func TestSyncFolderMessagesCompletesAfterStateIsSaved(t *testing.T) {
	orchestrator, db, events := newFolderMessageSyncTestOrchestrator(t)
	if _, err := db.Write().Exec(`UPDATE folders SET sync_error = 'old error' WHERE id = 'acc_inbox'`); err != nil {
		t.Fatalf("seed folder sync_error: %v", err)
	}

	err := orchestrator.syncFolderMessages(
		context.Background(),
		folderMessageSyncerStub{result: &imap.SyncResult{HighestUID: 40, UIDValidity: 200, NumMessages: 40}},
		"acc",
		"imap",
		"acc_inbox",
		"INBOX",
	)
	if err != nil {
		t.Fatalf("syncFolderMessages() error = %v", err)
	}

	var highestUID, uidValidity, totalCount int
	var lastFullSyncIsSet, syncErrorIsEmpty int
	if err := db.Read().QueryRow(`
		SELECT highest_seen_uid, uid_validity, total_count,
		       last_full_sync_at IS NOT NULL, COALESCE(sync_error, '') = ''
		FROM folders WHERE id = 'acc_inbox'`).Scan(
		&highestUID, &uidValidity, &totalCount, &lastFullSyncIsSet, &syncErrorIsEmpty,
	); err != nil {
		t.Fatalf("query folder sync state: %v", err)
	}
	if highestUID != 40 || uidValidity != 200 || totalCount != 40 || lastFullSyncIsSet != 1 || syncErrorIsEmpty != 1 {
		t.Fatalf("saved folder state = highest:%d validity:%d total:%d last full:%d error empty:%d", highestUID, uidValidity, totalCount, lastFullSyncIsSet, syncErrorIsEmpty)
	}

	var completed bool
	for _, event := range drainSyncEvents(events) {
		completed = completed || event.Type == EventSyncComplete
	}
	if !completed {
		t.Fatal("successful folder sync did not publish completion")
	}
}

func TestSyncFolderMessagesUsesDiscoveredTotalBeforeFetching(t *testing.T) {
	orchestrator, db, events := newFolderMessageSyncTestOrchestrator(t)
	if _, err := db.Write().Exec(`UPDATE folders SET total_count = 3 WHERE id = 'acc_inbox'`); err != nil {
		t.Fatalf("seed stale folder count: %v", err)
	}

	err := orchestrator.syncFolderMessages(
		context.Background(),
		folderMessageSyncerStub{result: &imap.SyncResult{NumMessages: 42, HighestUID: 42, UIDValidity: 200}},
		"acc",
		"imap",
		"acc_inbox",
		"INBOX",
	)
	if err != nil {
		t.Fatalf("syncFolderMessages() error = %v", err)
	}

	var startedTotal, firstProgressTotal int
	for _, event := range drainSyncEvents(events) {
		switch event.Type {
		case EventSyncStarted:
			if startedTotal != 0 {
				t.Fatalf("duplicate sync-started event with totals %d and %d", startedTotal, event.Total)
			}
			startedTotal = event.Total
		case EventSyncProgress:
			if firstProgressTotal == 0 {
				firstProgressTotal = event.Total
			}
		}
	}
	if startedTotal != 42 || firstProgressTotal != 42 {
		t.Fatalf("progress totals started=%d first_progress=%d, want 42/42", startedTotal, firstProgressTotal)
	}
	var storedTotal int
	if err := db.Read().QueryRow(`SELECT total_count FROM folders WHERE id = 'acc_inbox'`).Scan(&storedTotal); err != nil {
		t.Fatalf("query stored total: %v", err)
	}
	if storedTotal != 42 {
		t.Fatalf("stored total = %d, want 42", storedTotal)
	}
}

func TestSyncFolderMessagesDoesNotCompleteAfterBatchCallbackError(t *testing.T) {
	orchestrator, _, events := newFolderMessageSyncTestOrchestrator(t)
	err := orchestrator.syncFolderMessages(
		context.Background(),
		folderMessageSyncerStub{
			result:  &imap.SyncResult{NumMessages: 1, HighestUID: 1, UIDValidity: 200},
			batches: [][]storage.SyncMessage{{{AccountID: "acc", FolderID: "missing-folder", RemoteUID: 1, MessageID: "<callback@example.com>", Subject: "Callback"}}},
		},
		"acc",
		"imap",
		"acc_inbox",
		"INBOX",
	)
	if err == nil || !strings.Contains(err.Error(), "callback") {
		t.Fatalf("syncFolderMessages() error = %v, want callback failure", err)
	}
	for _, event := range drainSyncEvents(events) {
		if event.Type == EventSyncComplete {
			t.Fatal("folder sync published completion after callback failure")
		}
	}
}

func TestFullFolderSyncCompletesWithErrorStatusAfterFailure(t *testing.T) {
	orchestrator, _, events := newFolderMessageSyncTestOrchestrator(t)
	// A folder missing from the database fails before the IMAP client is used.
	folder := storage.FolderSyncInfo{ID: "acc_missing", AccountID: "acc", RemoteID: "Missing", Role: ""}
	if err := orchestrator.fullFolderSync(context.Background(), nil, "acc", "imap", folder, nil, 1, 1, 0); err == nil {
		t.Fatal("fullFolderSync() error = nil, want missing folder failure")
	}

	var completion *Event
	for _, event := range drainSyncEvents(events) {
		if event.Type == EventSyncComplete {
			completion = &event
		}
	}
	if completion == nil {
		t.Fatal("failed folder sync did not publish completion, so open lists keep showing it as syncing")
	}
	if status, _ := completion.Payload["status"].(string); status != "error" {
		t.Fatalf("completion status = %q, want error", status)
	}
}

func TestAccountLifecycleBaselinesBeforeIDLEAndRestartsWatchers(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, display_name)
		VALUES ('acc', 'default', 'imap', 'user@example.com', 'User')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	accountStore, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAccountStore() error = %v", err)
	}
	orchestrator := NewSyncOrchestrator(db, accountStore, nil, nil)
	appCtx, cancelApp := context.WithCancel(context.Background())
	defer cancelApp()
	orchestrator.lifecycleCtx = appCtx

	includeIDLE := make(chan bool, 1)
	orchestrator.syncAccountOverride = func(syncCtx context.Context, accountID string, includeIDLEFolders bool) error {
		if err := db.UpsertFolders(syncCtx, []storage.UpsertFolderInput{{
			ID:         "acc_inbox",
			AccountID:  accountID,
			RemoteID:   "INBOX",
			Name:       "Inbox",
			Role:       "inbox",
			Selectable: true,
		}}); err != nil {
			return err
		}
		includeIDLE <- includeIDLEFolders
		return nil
	}

	var watcherMu sync.Mutex
	var watchers []*lifecycleIdleWatcher
	orchestrator.idleWatcherFactory = func(_ *models.AccountConfig, _ string, _ string, _ func(), onStatus func(imap.IdleWatcherStatus)) idleWatcher {
		watcher := newLifecycleIdleWatcher()
		watcher.onStatus = onStatus
		watcherMu.Lock()
		watchers = append(watchers, watcher)
		watcherMu.Unlock()
		return watcher
	}

	requestCtx, cancelRequest := context.WithCancel(context.Background())
	orchestrator.StartAccount(requestCtx, "acc")
	cancelRequest()

	select {
	case include := <-includeIDLE:
		if !include {
			t.Fatal("initial generic IMAP sync excluded IDLE folders")
		}
	case <-time.After(time.Second):
		t.Fatal("initial account sync did not start")
	}
	waitForLifecycleCondition(t, func() bool {
		watcherMu.Lock()
		defer watcherMu.Unlock()
		return len(watchers) == 1
	}, "first IDLE watcher")
	watcherMu.Lock()
	first := watchers[0]
	watcherMu.Unlock()
	select {
	case <-first.started:
	case <-time.After(time.Second):
		t.Fatal("first IDLE watcher did not start")
	}
	if active := orchestrator.activeIdleFolderIDs("acc"); !active["acc_inbox"] || len(active) != 1 {
		t.Fatalf("active IDLE folders = %#v, want acc_inbox", active)
	}
	select {
	case <-first.stopped:
		t.Fatal("request cancellation stopped the account-owned IDLE watcher")
	case <-time.After(50 * time.Millisecond):
	}
	waitForLifecycleCondition(t, func() bool {
		orchestrator.mu.Lock()
		defer orchestrator.mu.Unlock()
		worker := orchestrator.cancelFuncs["acc"]
		return worker != nil && worker.ready
	}, "account worker readiness")

	orchestrator.RestartIDLEWatchers([]string{"acc"})
	select {
	case <-first.closed:
	case <-time.After(time.Second):
		t.Fatal("old IDLE watcher connection was not closed")
	}
	select {
	case <-first.stopped:
	case <-time.After(time.Second):
		t.Fatal("old IDLE watcher generation did not stop")
	}
	waitForLifecycleCondition(t, func() bool {
		watcherMu.Lock()
		defer watcherMu.Unlock()
		return len(watchers) == 2
	}, "replacement IDLE watcher")
	watcherMu.Lock()
	second := watchers[1]
	watcherMu.Unlock()
	select {
	case <-second.started:
	case <-time.After(time.Second):
		t.Fatal("replacement IDLE watcher did not start")
	}

	orchestrator.RestartAccount("acc")
	select {
	case include := <-includeIDLE:
		if !include {
			t.Fatal("restarted generic IMAP account excluded IDLE folders from its baseline")
		}
	case <-time.After(time.Second):
		t.Fatal("restarted account did not run a baseline sync")
	}
	select {
	case <-second.closed:
	case <-time.After(time.Second):
		t.Fatal("account restart did not close the previous watcher")
	}
	select {
	case <-second.stopped:
	case <-time.After(time.Second):
		t.Fatal("account restart did not stop the previous watcher generation")
	}
	waitForLifecycleCondition(t, func() bool {
		watcherMu.Lock()
		defer watcherMu.Unlock()
		return len(watchers) == 3
	}, "account restart IDLE watcher")
	watcherMu.Lock()
	third := watchers[2]
	watcherMu.Unlock()
	select {
	case <-third.started:
	case <-time.After(time.Second):
		t.Fatal("account restart IDLE watcher did not start")
	}

	cancelApp()
	select {
	case <-third.stopped:
	case <-time.After(time.Second):
		t.Fatal("application cancellation did not stop the restarted watcher")
	}
	waitForLifecycleCondition(t, func() bool {
		orchestrator.mu.Lock()
		defer orchestrator.mu.Unlock()
		return orchestrator.cancelFuncs["acc"] == nil && orchestrator.idleWatchers["acc"] == nil
	}, "account lifecycle cleanup")
	if active := orchestrator.activeIdleFolderIDs("acc"); len(active) != 0 {
		t.Fatalf("active IDLE folders after shutdown = %#v, want none", active)
	}
}

func TestDirtyIMAPFolderWaitsForActiveSyncAndCoalescesNotifications(t *testing.T) {
	orchestrator := NewSyncOrchestrator(nil, nil, nil, nil)
	calls := make(chan string, 3)
	orchestrator.incrementalOverride = func(_ context.Context, _ string, folderID, remoteName string) {
		calls <- folderID + ":" + remoteName
	}

	_, finishBusySync, ok := orchestrator.beginAccountSync(context.Background(), "acc", accountSyncBackground)
	if !ok {
		t.Fatal("failed to start the busy account sync")
	}
	orchestrator.markIMAPFolderDirty(context.Background(), "acc", "acc_inbox", "INBOX")
	orchestrator.markIMAPFolderDirty(context.Background(), "acc", "acc_inbox", "INBOX")
	orchestrator.markIMAPFolderDirty(context.Background(), "acc", "acc_sent", "Sent")

	select {
	case call := <-calls:
		t.Fatalf("incremental sync started while account was busy: %q", call)
	case <-time.After(50 * time.Millisecond):
	}

	finishBusySync()
	wantCalls := []string{"acc_inbox:INBOX", "acc_sent:Sent"}
	for _, want := range wantCalls {
		select {
		case call := <-calls:
			if call != want {
				t.Fatalf("incremental sync call = %q, want %q", call, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("dirty IMAP folder %q was not synced after the busy sync finished", want)
		}
	}

	waitForLifecycleCondition(t, func() bool {
		orchestrator.mu.Lock()
		defer orchestrator.mu.Unlock()
		return len(orchestrator.dirtyIMAPFolders["acc"]) == 0 && !orchestrator.dirtyIMAPDraining["acc"] && orchestrator.running["acc"] == nil
	}, "dirty IMAP queue to drain")
	select {
	case call := <-calls:
		t.Fatalf("duplicate notification started another sync: %q", call)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestDirtyIMAPFolderRunsAgainWhenNotifiedDuringIncrementalSync(t *testing.T) {
	orchestrator := NewSyncOrchestrator(nil, nil, nil, nil)
	calls := make(chan string, 2)
	releaseFirst := make(chan struct{})
	var callMu sync.Mutex
	callCount := 0
	orchestrator.incrementalOverride = func(ctx context.Context, _ string, folderID, _ string) {
		callMu.Lock()
		callCount++
		currentCall := callCount
		callMu.Unlock()
		calls <- folderID
		if currentCall == 1 {
			select {
			case <-ctx.Done():
			case <-releaseFirst:
			}
		}
	}

	orchestrator.markIMAPFolderDirty(context.Background(), "acc", "acc_inbox", "INBOX")
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("first incremental sync did not start")
	}
	orchestrator.markIMAPFolderDirty(context.Background(), "acc", "acc_inbox", "INBOX")

	select {
	case <-calls:
		t.Fatal("second incremental sync started before the first finished")
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseFirst)
	select {
	case folderID := <-calls:
		if folderID != "acc_inbox" {
			t.Fatalf("second incremental folder = %q", folderID)
		}
	case <-time.After(time.Second):
		t.Fatal("notification received during incremental sync was lost")
	}
	waitForLifecycleCondition(t, func() bool {
		orchestrator.mu.Lock()
		defer orchestrator.mu.Unlock()
		return len(orchestrator.dirtyIMAPFolders["acc"]) == 0 && !orchestrator.dirtyIMAPDraining["acc"] && orchestrator.running["acc"] == nil
	}, "requeued dirty IMAP folder to drain")
}

func TestDirtyIMAPFolderDropsCancelledWatcherGeneration(t *testing.T) {
	orchestrator := NewSyncOrchestrator(nil, nil, nil, nil)
	calls := make(chan struct{}, 1)
	orchestrator.incrementalOverride = func(context.Context, string, string, string) {
		calls <- struct{}{}
	}

	_, finishBusySync, ok := orchestrator.beginAccountSync(context.Background(), "acc", accountSyncBackground)
	if !ok {
		t.Fatal("failed to start the busy account sync")
	}
	watcherCtx, cancelWatcher := context.WithCancel(context.Background())
	orchestrator.markIMAPFolderDirty(watcherCtx, "acc", "acc_inbox", "INBOX")
	cancelWatcher()
	finishBusySync()

	waitForLifecycleCondition(t, func() bool {
		orchestrator.mu.Lock()
		defer orchestrator.mu.Unlock()
		return len(orchestrator.dirtyIMAPFolders["acc"]) == 0 && !orchestrator.dirtyIMAPDraining["acc"]
	}, "cancelled watcher notification cleanup")
	select {
	case <-calls:
		t.Fatal("cancelled watcher generation started an incremental sync")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestStopAccountTracksDirtyIMAPDrainCompletion(t *testing.T) {
	orchestrator := NewSyncOrchestrator(nil, nil, nil, nil)
	calls := make(chan struct{}, 1)
	orchestrator.incrementalOverride = func(context.Context, string, string, string) {
		calls <- struct{}{}
	}

	_, finishBusySync, ok := orchestrator.beginAccountSync(context.Background(), "acc", accountSyncBackground)
	if !ok {
		t.Fatal("failed to start the busy account sync")
	}
	orchestrator.markIMAPFolderDirty(context.Background(), "acc", "acc_inbox", "INBOX")
	_, _, drainDone := orchestrator.stopAccount("acc")
	finishBusySync()
	if drainDone == nil {
		t.Fatal("stopAccount() did not return the active dirty-queue completion")
	}
	select {
	case <-drainDone:
	case <-time.After(time.Second):
		t.Fatal("dirty IMAP queue did not stop with the account")
	}
	select {
	case <-calls:
		t.Fatal("stopped account ran a queued incremental sync")
	default:
	}
}

func TestAccountSyncProgressPayloadCarriesRunAccountIDs(t *testing.T) {
	accountIDs := []string{"acc-a", "acc-b"}
	ctx := withAccountSyncProgressScope(context.Background(), accountSyncProgressScope{
		kind:          "scheduled",
		userID:        "user-1",
		runID:         "run-1",
		accountIDs:    accountIDs,
		accountsTotal: len(accountIDs),
		accountIndex:  1,
		parallelism:   2,
	})

	payload := accountSyncProgressPayload(ctx, "", map[string]any{"status": "syncing"})
	got, ok := payload["account_ids"].([]string)
	if !ok {
		t.Fatalf("account_ids = %#v, want []string", payload["account_ids"])
	}
	if len(got) != 2 || got[0] != "acc-a" || got[1] != "acc-b" {
		t.Fatalf("account_ids = %#v, want full run roster", got)
	}

	accountIDs[0] = "mutated"
	if got[0] != "acc-a" {
		t.Fatalf("account_ids shares backing storage with scope input: %#v", got)
	}
}

func TestRegularManualSyncSkipsAccountCurrentlyRepairing(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('repairing', 'default', 'gmail', 'repairing@example.com'), ('other', 'default', 'gmail', 'other@example.com')`); err != nil {
		t.Fatalf("insert accounts: %v", err)
	}

	orchestrator := &SyncOrchestrator{
		db:         db,
		events:     NewEventBus(),
		running:    make(map[string]*accountSyncRun),
		manualRuns: make(map[string]map[string]*manualSyncRun),
	}
	events := orchestrator.events.Subscribe()
	defer orchestrator.events.Unsubscribe(events)

	repairStarted := make(chan struct{})
	releaseRepair := make(chan struct{})
	var repairOnce sync.Once
	repairRunID, repairStartedOK := orchestrator.syncAccountsWithOperation(ctx, "default", []string{"repairing"}, time.Minute, "repair", func(accountCtx context.Context, accountID string) error {
		repairOnce.Do(func() { close(repairStarted) })
		select {
		case <-accountCtx.Done():
			return accountCtx.Err()
		case <-releaseRepair:
			return nil
		}
	})
	if !repairStartedOK || repairRunID == "" {
		t.Fatalf("repair run started=%v runID=%q, want started", repairStartedOK, repairRunID)
	}

	select {
	case <-repairStarted:
	case <-time.After(time.Second):
		t.Fatal("repair operation did not start")
	}

	var syncedMu sync.Mutex
	var syncedAccounts []string
	syncRunID, syncStartedOK := orchestrator.syncAccountsWithOperation(ctx, "default", []string{"repairing", "other"}, time.Minute, "sync", func(accountCtx context.Context, accountID string) error {
		syncedMu.Lock()
		syncedAccounts = append(syncedAccounts, accountID)
		syncedMu.Unlock()
		return nil
	})
	if !syncStartedOK || syncRunID == "" {
		t.Fatalf("sync run started=%v runID=%q, want started while repair is active", syncStartedOK, syncRunID)
	}

	complete := waitForManualSyncComplete(t, events, syncRunID)
	if got := complete.Payload["skipped"]; got != 1 {
		t.Fatalf("sync skipped = %#v, want 1 repaired account skipped", got)
	}
	if got := complete.Payload["accounts_done"]; got != 2 {
		t.Fatalf("sync accounts_done = %#v, want both accounted for", got)
	}
	syncedMu.Lock()
	gotSynced := append([]string(nil), syncedAccounts...)
	syncedMu.Unlock()
	if len(gotSynced) != 1 || gotSynced[0] != "other" {
		t.Fatalf("synced accounts = %#v, want only other account", gotSynced)
	}

	close(releaseRepair)
	_ = waitForManualSyncComplete(t, events, repairRunID)
}

func TestActiveManualSyncSnapshotReplaysRepairFolderState(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('repairing', 'default', 'gmail', 'repairing@example.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "repairing_inbox", AccountID: "repairing", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}

	orchestrator := &SyncOrchestrator{
		db:         db,
		events:     NewEventBus(),
		running:    make(map[string]*accountSyncRun),
		manualRuns: make(map[string]map[string]*manualSyncRun),
	}
	eventCh := orchestrator.events.Subscribe()
	defer orchestrator.events.Unsubscribe(eventCh)

	repairCtx, cancelRepair := context.WithCancel(ctx)
	defer cancelRepair()
	repairStarted := make(chan struct{})
	releaseRepair := make(chan struct{})
	var repairOnce sync.Once
	repairRunID, repairStartedOK := orchestrator.syncAccountsWithOperation(repairCtx, "default", []string{"repairing"}, time.Minute, "repair", func(accountCtx context.Context, accountID string) error {
		repairOnce.Do(func() { close(repairStarted) })
		select {
		case <-accountCtx.Done():
			return accountCtx.Err()
		case <-releaseRepair:
			return nil
		}
	})
	if !repairStartedOK || repairRunID == "" {
		t.Fatalf("repair run started=%v runID=%q, want started", repairStartedOK, repairRunID)
	}

	select {
	case <-repairStarted:
	case <-time.After(time.Second):
		t.Fatal("repair operation did not start")
	}

	events := orchestrator.ActiveManualSyncSnapshot(ctx, "default")
	var sawRun bool
	var sawAccount bool
	var sawFolder bool
	for _, event := range events {
		switch event.Type {
		case EventManualSyncStarted:
			sawRun = event.Payload["run_id"] == repairRunID && event.Payload["mode"] == "repair"
		case EventManualSyncProgress:
			if event.AccountID == "repairing" && event.Payload["run_id"] == repairRunID && event.Payload["mode"] == "repair" && event.Payload["status"] == "syncing" {
				sawAccount = true
			}
		case EventSyncStarted:
			if event.AccountID == "repairing" && event.FolderID == "repairing_inbox" && event.Payload["mode"] == "repair" && event.Payload["provider"] == "gmail_api" && event.Payload["refresh_only"] == true {
				sawFolder = true
			}
		}
	}
	if !sawRun {
		t.Fatalf("snapshot events did not include active repair run: %#v", events)
	}
	if !sawAccount {
		t.Fatalf("snapshot events did not include active repair account progress: %#v", events)
	}
	if !sawFolder {
		t.Fatalf("snapshot events did not include active repair folder state: %#v", events)
	}

	close(releaseRepair)
	_ = waitForManualSyncComplete(t, eventCh, repairRunID)
}

func waitForManualSyncComplete(t *testing.T, events <-chan Event, runID string) Event {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case event := <-events:
			if event.Type != EventManualSyncComplete {
				continue
			}
			if event.Payload["run_id"] == runID {
				return event
			}
		case <-timeout:
			t.Fatalf("timed out waiting for manual sync complete run %q", runID)
		}
	}
}

func TestFolderSyncProgressPayloadCarriesFolderMetadata(t *testing.T) {
	orchestrator := &SyncOrchestrator{}

	payload := orchestrator.folderSyncProgressPayload(context.Background(), "acc", "Inbox", "gmail_api", map[string]any{
		"refresh_only":    true,
		"total_estimated": true,
	})

	if payload["current_folder"] != "Inbox" || payload["folder_name"] != "Inbox" {
		t.Fatalf("folder metadata = %#v, want Inbox labels", payload)
	}
	if payload["provider"] != "gmail_api" {
		t.Fatalf("provider = %#v, want gmail_api", payload["provider"])
	}
	if payload["refresh_only"] != true || payload["total_estimated"] != true {
		t.Fatalf("refresh metadata = %#v, want true flags", payload)
	}
}

func TestPollingFoldersForPeriodicSyncExcludesIdleFolderIDs(t *testing.T) {
	folders := []storage.FolderSyncInfo{
		{ID: "inbox", Role: "inbox"},
		{ID: "sent", Role: "sent"},
		{ID: "gmail_sent", Role: "sent"},
		{ID: "archive", Role: "archive"},
		{ID: "custom", Role: "custom"},
	}

	got, excluded := pollingFoldersForPeriodicSync(folders, map[string]bool{
		"inbox": true,
		"sent":  true,
	})

	if excluded != 2 {
		t.Fatalf("excluded = %d, want 2", excluded)
	}
	if len(got) != 3 || got[0].ID != "gmail_sent" || got[1].ID != "archive" || got[2].ID != "custom" {
		t.Fatalf("polling folders = %#v, want gmail_sent, archive, and custom", got)
	}
}

func TestPollingFoldersForPeriodicSyncKeepsAllWithoutIdleFolderIDs(t *testing.T) {
	folders := []storage.FolderSyncInfo{
		{ID: "inbox", Role: "inbox"},
		{ID: "archive", Role: "archive"},
	}

	got, excluded := pollingFoldersForPeriodicSync(folders, map[string]bool{})

	if excluded != 0 {
		t.Fatalf("excluded = %d, want 0", excluded)
	}
	if len(got) != len(folders) {
		t.Fatalf("polling folders len = %d, want %d", len(got), len(folders))
	}
}

func TestIDLEFolderHealthControlsPollingFallbackAndRecovery(t *testing.T) {
	orchestrator := NewSyncOrchestrator(nil, nil, nil, nil)
	orchestrator.mu.Lock()
	orchestrator.idleWatchers["acc"] = &idleWatcherGroup{folderIDs: map[string]bool{"acc_inbox": true}}
	orchestrator.mu.Unlock()
	orchestrator.setIDLEFolderStatusesPending("acc", map[string]bool{"acc_inbox": true})
	events := orchestrator.events.Subscribe()
	defer orchestrator.events.Unsubscribe(events)

	if active := orchestrator.activeIdleFolderIDs("acc"); len(active) != 0 {
		t.Fatalf("pending IDLE folder counted as active: %#v", active)
	}
	if snapshot := orchestrator.IDLEFolderStatusSnapshot([]string{"acc"}); len(snapshot) != 0 {
		t.Fatalf("pending IDLE status leaked into SSE snapshot: %#v", snapshot)
	}
	retryAt := time.Now().Add(2 * time.Minute).UTC().Truncate(time.Second)
	orchestrator.updateIDLEFolderStatus("acc", "acc_inbox", "INBOX", imap.IdleWatcherStatus{
		ReasonCode: "connection_lost",
		Reason:     "the IDLE connection was closed",
		RetryAt:    retryAt,
	})
	if active := orchestrator.activeIdleFolderIDs("acc"); len(active) != 0 {
		t.Fatalf("unhealthy IDLE folder excluded from polling: %#v", active)
	}
	var fallback Event
	select {
	case fallback = <-events:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for IDLE polling fallback event")
	}
	if fallback.Type != EventIDLEFolderStatus || fallback.Payload["effective_mode"] != "polling" || fallback.Payload["reason_code"] != "connection_lost" || fallback.Payload["retry_at"] != retryAt.Format(time.RFC3339) {
		t.Fatalf("fallback event = %#v", fallback)
	}
	snapshot := orchestrator.IDLEFolderStatusSnapshot([]string{"acc"})
	if len(snapshot) != 1 || snapshot[0].Payload["effective_mode"] != "polling" {
		t.Fatalf("IDLE status snapshot = %#v", snapshot)
	}

	orchestrator.updateIDLEFolderStatus("acc", "acc_inbox", "INBOX", imap.IdleWatcherStatus{Healthy: true})
	if active := orchestrator.activeIdleFolderIDs("acc"); len(active) != 1 || !active["acc_inbox"] {
		t.Fatalf("recovered IDLE folder not active: %#v", active)
	}
	var recovered Event
	select {
	case recovered = <-events:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for IDLE recovery event")
	}
	if recovered.Payload["effective_mode"] != "idle" || recovered.Payload["reason"] != "" {
		t.Fatalf("recovery event = %#v", recovered)
	}
}

func TestPollingIMAPFoldersForAutomaticSyncExcludesIdleRemoteNames(t *testing.T) {
	folders := []imap.FolderInfo{
		{Name: "INBOX", Role: "inbox", Selectable: true},
		{Name: "Sent", Role: "sent", Selectable: true},
		{Name: "[Gmail]/Sent Mail", Role: "sent", Selectable: true},
		{Name: "Archive", Role: "archive", Selectable: true},
		{Name: "Projects", Role: "custom", Selectable: true},
	}

	got, excluded := pollingIMAPFoldersForAutomaticSync(folders, map[string]bool{
		"INBOX": true,
		"Sent":  true,
	})

	if excluded != 2 {
		t.Fatalf("excluded = %d, want 2", excluded)
	}
	if len(got) != 3 || got[0].Name != "[Gmail]/Sent Mail" || got[1].Name != "Archive" || got[2].Name != "Projects" {
		t.Fatalf("polling folders = %#v, want [Gmail]/Sent Mail, Archive, and Projects", got)
	}
}

func TestIMAPFolderInputsNestFoldersByName(t *testing.T) {
	folders := []imap.FolderInfo{
		{Name: "INBOX", Delimiter: '.', Role: "inbox", Selectable: true},
		{Name: "INBOX.Trash", Delimiter: '.', Role: "trash", Selectable: true},
		{Name: "INBOX.Receipts", Delimiter: '.', Role: "custom", Selectable: true},
		{Name: "Work.2024", Delimiter: '.', Role: "custom", Selectable: true},
	}

	inputs, err := imapFolderInputs("acc", folders, nil, nil)
	if err != nil {
		t.Fatalf("imapFolderInputs() error = %v", err)
	}

	byRemote := make(map[string]storage.UpsertFolderInput, len(inputs))
	for _, input := range inputs {
		byRemote[input.RemoteID] = input
	}
	if trash := byRemote["INBOX.Trash"]; trash.ParentID != "" || trash.Name != "Trash" {
		t.Fatalf("INBOX.Trash = %#v, want top-level Trash", trash)
	}
	if receipts := byRemote["INBOX.Receipts"]; receipts.ParentID != byRemote["INBOX"].ID || receipts.Name != "Receipts" {
		t.Fatalf("INBOX.Receipts = %#v, want Receipts under inbox %q", receipts, byRemote["INBOX"].ID)
	}
	if orphan := byRemote["Work.2024"]; orphan.ParentID != "" || orphan.Name != "Work.2024" {
		t.Fatalf("Work.2024 = %#v, want its full name at the top, as Work is not listed", orphan)
	}
}

// A server may list "INBOX.Projects.Clients" without "INBOX.Projects". The
// missing parents are added as folders that hold no mail, so the children
// nest under them as the names say.
func TestIMAPFoldersWithParentsFillsUnlistedParents(t *testing.T) {
	folders := imapFoldersWithParents([]imap.FolderInfo{
		{Name: "INBOX", Delimiter: '.', Role: "inbox", Selectable: true},
		{Name: "INBOX.Projects.Clients", Delimiter: '.', Role: "custom", Selectable: true},
		{Name: "INBOX.Projects.Clients.Acme", Delimiter: '.', Role: "custom", Selectable: true},
		{Name: "INBOX.Projects.Internal", Delimiter: '.', Role: "custom", Selectable: true},
		{Name: "Work.2024", Delimiter: '.', Role: "custom", Selectable: true},
	})
	var names []string
	for _, f := range folders {
		names = append(names, f.Name)
	}
	want := []string{"INBOX", "INBOX.Projects", "INBOX.Projects.Clients", "INBOX.Projects.Clients.Acme", "INBOX.Projects.Internal", "Work", "Work.2024"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("folders = %v, want %v", names, want)
	}
	for _, f := range folders {
		if (f.Name == "INBOX.Projects" || f.Name == "Work") && (f.Selectable || f.Role != "custom") {
			t.Fatalf("added parent %q = %#v, want a custom folder that holds no mail", f.Name, f)
		}
	}

	inputs, err := imapFolderInputs("acc", folders, nil, nil)
	if err != nil {
		t.Fatalf("imapFolderInputs() error = %v", err)
	}
	byRemote := make(map[string]storage.UpsertFolderInput, len(inputs))
	for _, input := range inputs {
		byRemote[input.RemoteID] = input
	}
	projects := byRemote["INBOX.Projects"]
	if projects.ParentID != byRemote["INBOX"].ID || projects.Name != "Projects" || projects.Selectable {
		t.Fatalf("INBOX.Projects = %#v, want Projects under the inbox", projects)
	}
	if clients := byRemote["INBOX.Projects.Clients"]; clients.ParentID != projects.ID || clients.Name != "Clients" {
		t.Fatalf("INBOX.Projects.Clients = %#v, want Clients under Projects", clients)
	}
	if acme := byRemote["INBOX.Projects.Clients.Acme"]; acme.ParentID != byRemote["INBOX.Projects.Clients"].ID || acme.Name != "Acme" {
		t.Fatalf("INBOX.Projects.Clients.Acme = %#v, want Acme under Clients", acme)
	}
	if work := byRemote["Work.2024"]; work.ParentID != byRemote["Work"].ID || work.Name != "2024" {
		t.Fatalf("Work.2024 = %#v, want 2024 under Work", work)
	}
}

// A folder renamed in Gofer keeps the ID it had, and its children stay
// under it. A new folder with the old name gets an ID of its own.
func TestIMAPFolderInputsKeepIDsOfRenamedFolders(t *testing.T) {
	oldID := storage.FolderIDForIdentity("acc", "imap", "Trips")
	childID := storage.FolderIDForIdentity("acc", "imap", "Trips/Coast")
	existing := map[string]string{"Journeys": oldID, "Journeys/Coast": childID}
	folders := []imap.FolderInfo{
		{Name: "Journeys", Delimiter: '/', Role: "custom", Selectable: true},
		{Name: "Journeys/Coast", Delimiter: '/', Role: "custom", Selectable: true},
		{Name: "Trips", Delimiter: '/', Role: "custom", Selectable: true},
	}
	inputs, err := imapFolderInputs("acc", folders, nil, existing)
	if err != nil {
		t.Fatalf("imapFolderInputs() error = %v", err)
	}
	byRemote := make(map[string]storage.UpsertFolderInput, len(inputs))
	for _, input := range inputs {
		byRemote[input.RemoteID] = input
	}
	if got := byRemote["Journeys"].ID; got != oldID {
		t.Fatalf("Journeys ID = %q, want %q", got, oldID)
	}
	if coast := byRemote["Journeys/Coast"]; coast.ID != childID || coast.ParentID != oldID {
		t.Fatalf("Journeys/Coast = %#v, want ID %q under %q", coast, childID, oldID)
	}
	if got := byRemote["Trips"].ID; got == "" || got == oldID || got == childID {
		t.Fatalf("new Trips ID = %q, want one of its own", got)
	}
}

// A role chosen by hand goes to the chosen folder, and the folder the server
// gave it becomes an ordinary one. A choice for a folder no longer listed
// takes nothing away.
func TestIMAPFolderInputsApplyChosenRoles(t *testing.T) {
	folders := []imap.FolderInfo{
		{Name: "INBOX", Delimiter: '/', Role: "inbox", Selectable: true},
		{Name: "Trash", Delimiter: '/', Role: "trash", Selectable: true},
		{Name: "Sent", Delimiter: '/', Role: "sent", Selectable: true},
		{Name: "INBOX/Old deleted", Delimiter: '/', Role: "custom", Selectable: true},
	}
	inputs, err := imapFolderInputs("acc", folders, map[string]string{"INBOX/Old deleted": "trash", "Gone": "sent"}, nil)
	if err != nil {
		t.Fatalf("imapFolderInputs() error = %v", err)
	}
	byRemote := make(map[string]storage.UpsertFolderInput, len(inputs))
	for _, input := range inputs {
		byRemote[input.RemoteID] = input
	}
	if chosen := byRemote["INBOX/Old deleted"]; chosen.Role != "trash" || chosen.Name != "Trash" || chosen.ParentID != "" || chosen.Icon != "trash" {
		t.Fatalf("chosen folder = %#v, want the top-level Trash", chosen)
	}
	if detected := byRemote["Trash"]; detected.Role != "custom" || detected.Name != "Trash" || detected.Icon != "folder" {
		t.Fatalf("detected folder = %#v, want an ordinary folder", detected)
	}
	if sent := byRemote["Sent"]; sent.Role != "sent" {
		t.Fatalf("Sent = %#v, want it kept as the Sent folder", sent)
	}
}

type shownInFolder map[string]bool

func (s shownInFolder) MessagesShownInFolder(context.Context, string, string, []string) (map[string]bool, error) {
	return s, nil
}

// A message Gofer moved into a folder is reported by the server under a new
// UID, but it's not new mail; one without a Message-ID can't be told apart.
func TestArrivedMessagesLeavesOutMovedMail(t *testing.T) {
	msgs := []storage.SyncMessage{{MessageID: "<moved@example.com>"}, {MessageID: "<new@example.com>"}, {}}
	got := arrivedMessages(context.Background(), shownInFolder{"<moved@example.com>": true}, "acc", "inbox", msgs)
	if len(got) != 2 || got[0].MessageID != "<new@example.com>" || got[1].MessageID != "" {
		t.Fatalf("arrivedMessages = %+v", got)
	}
	if msgs[0].Arrived || !msgs[1].Arrived || !msgs[2].Arrived {
		t.Fatalf("arrived marks = %v %v %v, want only the moved message unmarked", msgs[0].Arrived, msgs[1].Arrived, msgs[2].Arrived)
	}
}

func TestNewMailInSharedUnifiedInbox(t *testing.T) {
	ctx := t.Context()
	o, db, events := newFolderMessageSyncTestOrchestrator(t)
	const mailbox = "team@example.com"
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "shared-id", AccountID: "acc", RemoteID: "Team/Inbox", Role: "custom", SharedMailbox: mailbox, SharedRole: "inbox", Selectable: true},
		{ID: "other", AccountID: "acc", RemoteID: "Team/Projects", Role: "custom", SharedMailbox: mailbox, SharedRole: "custom", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SyncSharedMailboxes(ctx, "acc", []string{mailbox}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	var summary newMailSummary
	summary.Add([]storage.SyncMessage{{Subject: "Team lunch"}})
	check := func(name, folder, role string, want bool) {
		t.Helper()
		o.publishNewMail(ctx, "acc", folder, "Inbox", summary)
		got := drainSyncEvents(events)
		if len(got) != 1 || got[0].Type != EventNewMail || got[0].FolderID != folder || got[0].FolderRole != role {
			t.Fatalf("%s: unexpected events %+v", name, got)
		}
		if included := got[0].Payload["shared_in_unified_inbox"] == true; included != want {
			t.Errorf("%s: shared_in_unified_inbox = %v, want %v", name, included, want)
		}
	}
	settings := func(value string) {
		t.Helper()
		if err := db.SetSetting(ctx, "default", "ui_settings", value); err != nil {
			t.Fatal(err)
		}
	}

	check("default", "shared-id", "custom", false)
	settings(`{"shared_mailboxes_in_unified":"false"}`)
	check("opted out", "shared-id", "custom", false)
	settings(`{"shared_mailboxes_in_unified":"true","unified_folder_inbox_account_acc_enabled":"false"}`)
	check("account excluded", "shared-id", "custom", false)
	settings(`{"shared_mailboxes_in_unified":"true"}`)
	check("included", "shared-id", "custom", true)
	check("other folder", "other", "custom", false)
	check("personal inbox", "acc_inbox", "inbox", false)
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET hidden = 1 WHERE id = 'acc'`); err != nil {
		t.Fatal(err)
	}
	check("hidden", "shared-id", "custom", false)
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET hidden = 0 WHERE id = 'acc'`); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSharedMailboxEnabled(ctx, "acc", mailbox, false); err != nil {
		t.Fatal(err)
	}
	check("disabled", "shared-id", "custom", false)
	if err := db.SetSharedMailboxEnabled(ctx, "acc", mailbox, true); err != nil {
		t.Fatal(err)
	}
	check("enabled again", "shared-id", "custom", true)
	if _, err := db.SyncSharedMailboxes(ctx, "acc", nil, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	check("access removed", "shared-id", "custom", false)
}
