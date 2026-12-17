package mail

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providerquota"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

const (
	manualSyncMaxParallelAccounts     = 0
	backgroundSyncMaxParallelAccounts = 0
	manualSyncTimeout                 = 6 * time.Hour
	manualRepairSyncTimeout           = 6 * time.Hour
)

type manualSyncJob struct {
	index     int
	accountID string
}

type manualSyncOperation func(context.Context, string) error

type folderMessageSyncer interface {
	SyncFolder(context.Context, string, string, imap.FolderSyncOptions, func([]storage.SyncMessage) error) (*imap.SyncResult, error)
}

type manualSyncRun struct {
	runID      string
	mode       string
	accountIDs []string
	cancel     context.CancelFunc
}

type accountSyncKind string

const (
	accountSyncBackground accountSyncKind = "background"
	accountSyncManual     accountSyncKind = "manual"
)

type accountSyncProgressScope struct {
	kind          string
	mode          string
	userID        string
	runID         string
	accountIDs    []string
	accountsTotal int
	accountIndex  int
	parallelism   int
}

type accountSyncProgressScopeKey struct{}

type accountSyncRun struct {
	kind   accountSyncKind
	mode   string
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

type accountWorker struct {
	cancel context.CancelFunc
	ctx    context.Context
	done   chan struct{}
	ready  bool
}

// idleRoleWatcher is an IDLE watch that can find its folder by its special-use
// role when the name the provider gave is not the one the server lists.
type idleRoleWatcher interface {
	WithRole(role string) *imap.IdleWatcher
}

type idleWatcher interface {
	Run(context.Context)
	Close()
}

type IDLEFolderRuntimeStatus struct {
	AccountID  string
	FolderID   string
	RemoteName string
	Healthy    bool
	ReasonCode string
	Reason     string
	RetryAt    time.Time
}

type idleWatcherGroup struct {
	cancel    context.CancelFunc
	done      chan struct{}
	watchers  []idleWatcher
	folderIDs map[string]bool
}

type dirtyIMAPFolder struct {
	ctx        context.Context
	folderID   string
	remoteName string
}

// newMailSummary gathers the mail one sync found arriving in a folder, to
// tell about it once the sync and the mail rules are done.
type newMailSummary struct {
	arrivals []newMailArrival
}

type newMailArrival struct {
	msg storage.SyncMessage
	// key names the message in a MailRuleOutcome.
	key string
}

type TokenProvider interface {
	GetOAuthTokenForAccount(ctx context.Context, accountID string) (string, error)
}

type refreshingTokenProvider interface {
	RefreshOAuthTokenForAccount(ctx context.Context, accountID string) (string, error)
}

type graphMailTokenProvider interface {
	GetMicrosoftGraphMailTokenForAccount(ctx context.Context, accountID string) (string, error)
}

type SyncOrchestrator struct {
	imapScope           *userIMAPScope
	userGraphToken      string
	userGraphRetryErr   error
	outlookRetryUntil   sync.Map // shared mode: account ID -> time.Time
	db                  *storage.DB
	accountStore        *config.AccountStore
	blobStore           *store.BlobStore
	tokenProvider       TokenProvider
	events              *EventBus
	mu                  sync.Mutex
	running             map[string]*accountSyncRun
	manualRuns          map[string]map[string]*manualSyncRun
	backgroundSyncSlots chan struct{}
	idleWatchers        map[string]*idleWatcherGroup
	idleWatcherFactory  func(*models.AccountConfig, string, string, func(), func(imap.IdleWatcherStatus)) idleWatcher
	idleMu              sync.Mutex
	idleFolderStatuses  map[string]map[string]IDLEFolderRuntimeStatus
	dirtyIMAPFolders    map[string]map[string]dirtyIMAPFolder
	dirtyIMAPDraining   map[string]bool
	dirtyIMAPDrainDone  map[string]chan struct{}
	// jmapPushSyncs holds the JMAP accounts syncing after a push; true means
	// another push came in meanwhile and asks for one more sync.
	jmapPushSyncs       map[string]bool
	cancelFuncs         map[string]*accountWorker
	lifecycleCtx        context.Context
	syncAccountOverride func(context.Context, string, bool) error
	incrementalOverride func(context.Context, string, string, string)
	// outlookSubs is set while GOFER_OUTLOOK_WEBHOOKS is on.
	outlookSubs         *outlookSubscriptions
	outlookGraphRequest graphJSONRequest
	gmailPollMu         sync.Mutex
	activeUsers         map[string]int
	gmailPollRuntime    map[string]gmailPollRuntimeState
	interval            int
	intervalMu          sync.RWMutex
	intervalChanged     chan struct{}
	mutationWake        func()

	// outlookServiceChange refreshes the calendars and contacts Microsoft
	// announced changes for.
	outlookServiceChange OutlookServiceChange
	// jmapContactsChange refreshes the contacts a JMAP server pushed changes
	// for.
	jmapContactsChange JMAPContactsChange
}

func newAccountSyncSlots(limit int) chan struct{} {
	if limit <= 0 {
		return nil
	}
	return make(chan struct{}, limit)
}

func accountSyncParallelism(total, limit int) int {
	if total <= 0 {
		return 0
	}
	if limit <= 0 || limit > total {
		return total
	}
	return limit
}

func withAccountSyncProgressScope(ctx context.Context, scope accountSyncProgressScope) context.Context {
	return context.WithValue(ctx, accountSyncProgressScopeKey{}, scope)
}

func accountSyncProgressPayload(ctx context.Context, fallbackKind accountSyncKind, payload map[string]any) map[string]any {
	if payload == nil {
		payload = make(map[string]any)
	}
	if fallbackKind != "" {
		payload["kind"] = string(fallbackKind)
	}
	scope, ok := ctx.Value(accountSyncProgressScopeKey{}).(accountSyncProgressScope)
	if !ok {
		return payload
	}
	if scope.kind != "" {
		payload["kind"] = scope.kind
	}
	if scope.mode != "" {
		payload["mode"] = scope.mode
	}
	if scope.userID != "" {
		payload["user_id"] = scope.userID
	}
	if scope.runID != "" {
		payload["run_id"] = scope.runID
	}
	if len(scope.accountIDs) > 0 {
		payload["account_ids"] = append([]string(nil), scope.accountIDs...)
	}
	if scope.accountsTotal > 0 {
		payload["accounts_total"] = scope.accountsTotal
	}
	if scope.accountIndex > 0 {
		payload["account_index"] = scope.accountIndex
	}
	if scope.parallelism > 0 {
		payload["parallelism"] = scope.parallelism
	}
	return payload
}

func (o *SyncOrchestrator) accountSyncStatusPayload(ctx context.Context, accountID string, fallbackKind accountSyncKind, payload map[string]any) map[string]any {
	payload = accountSyncProgressPayload(ctx, fallbackKind, payload)
	if accountID == "" || (o.accountStore == nil && o.imapScope == nil) {
		return payload
	}
	account, err := o.imapAccount(ctx, accountID)
	if err != nil || account == nil {
		return payload
	}
	if name := strings.TrimSpace(account.Name); name != "" {
		payload["account_name"] = name
	}
	if email := strings.TrimSpace(account.Email); email != "" {
		payload["account_email"] = email
	}
	return payload
}

func (o *SyncOrchestrator) folderSyncProgressPayload(ctx context.Context, accountID, folderName, provider string, payload map[string]any) map[string]any {
	if payload == nil {
		payload = make(map[string]any)
	}
	if folderName = strings.TrimSpace(folderName); folderName != "" {
		payload["current_folder"] = folderName
		payload["folder_name"] = folderName
	}
	if provider = strings.TrimSpace(provider); provider != "" {
		payload["provider"] = provider
	}
	return o.accountSyncStatusPayload(ctx, accountID, "", payload)
}

func (o *SyncOrchestrator) refreshOAuthTokenForAccount(ctx context.Context, accountID string) (string, error) {
	if o == nil || o.tokenProvider == nil {
		return "", errProviderLabelAuth
	}
	if refresher, ok := o.tokenProvider.(refreshingTokenProvider); ok {
		return refresher.RefreshOAuthTokenForAccount(ctx, accountID)
	}
	return "", errProviderLabelAuth
}

func NewSyncOrchestrator(db *storage.DB, accountStore *config.AccountStore, blobStore *store.BlobStore, tokenProvider TokenProvider) *SyncOrchestrator {
	return &SyncOrchestrator{
		db:                  db,
		accountStore:        accountStore,
		blobStore:           blobStore,
		tokenProvider:       tokenProvider,
		events:              NewEventBus(),
		running:             make(map[string]*accountSyncRun),
		manualRuns:          make(map[string]map[string]*manualSyncRun),
		backgroundSyncSlots: newAccountSyncSlots(backgroundSyncMaxParallelAccounts),
		idleWatchers:        make(map[string]*idleWatcherGroup),
		idleFolderStatuses:  make(map[string]map[string]IDLEFolderRuntimeStatus),
		dirtyIMAPFolders:    make(map[string]map[string]dirtyIMAPFolder),
		dirtyIMAPDraining:   make(map[string]bool),
		dirtyIMAPDrainDone:  make(map[string]chan struct{}),
		idleWatcherFactory: func(cfg *models.AccountConfig, password, remoteName string, onNotify func(), onStatus func(imap.IdleWatcherStatus)) idleWatcher {
			return imap.NewIdleWatcher(cfg, password, remoteName, onNotify, onStatus)
		},
		cancelFuncs:      make(map[string]*accountWorker),
		activeUsers:      make(map[string]int),
		gmailPollRuntime: make(map[string]gmailPollRuntimeState),
		interval:         5,
		intervalChanged:  make(chan struct{}, 1),
	}
}

func (o *SyncOrchestrator) BlobStore() *store.BlobStore {
	return o.blobStore
}

func (o *SyncOrchestrator) Events() *EventBus {
	return o.events
}

func (o *SyncOrchestrator) UpdateInterval(minutes int) {
	o.intervalMu.Lock()
	o.interval = minutes
	o.intervalMu.Unlock()
	select {
	case o.intervalChanged <- struct{}{}:
	default:
	}
}

func (o *SyncOrchestrator) StopAccount(accountID string) {
	o.stopAccount(accountID)
	imap.DefaultPool.DropAccount(strings.TrimSpace(accountID))
}

func (o *SyncOrchestrator) stopAccount(accountID string) (<-chan struct{}, <-chan struct{}, <-chan struct{}) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, nil, nil
	}
	o.mu.Lock()
	worker := o.cancelFuncs[accountID]
	if worker != nil {
		delete(o.cancelFuncs, accountID)
	}
	run := o.running[accountID]
	o.mu.Unlock()

	if worker != nil {
		worker.cancel()
	}
	if run != nil {
		run.cancel()
	}
	o.stopIDLEWatchers(accountID)
	drainDone := o.clearDirtyIMAPFolders(accountID)
	o.clearIDLEFolderStatuses(accountID)
	var workerDone, runDone <-chan struct{}
	if worker != nil {
		workerDone = worker.done
	}
	if run != nil {
		runDone = run.done
	}
	return workerDone, runDone, drainDone
}

func (o *SyncOrchestrator) IsAccountSyncRunning(accountID string) bool {
	if o == nil {
		return false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.running[strings.TrimSpace(accountID)] != nil
}

func (o *SyncOrchestrator) StartAccount(ctx context.Context, accountID string) {
	ctx = o.accountLifecycleContext(ctx)
	if !o.db.IsEmailSyncEnabled(ctx, accountID) || !o.db.IsBackgroundSyncEnabled(ctx, accountID) {
		return
	}
	o.startAccount(ctx, accountID)
}

// PauseBackgroundSync stops automatic background sync, real-time watches, and
// queued background pushes for accountID without cancelling an active manual
// sync or dropping connections used by reader actions.
func (o *SyncOrchestrator) PauseBackgroundSync(accountID string) {
	if o == nil {
		return
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	o.mu.Lock()
	worker := o.cancelFuncs[accountID]
	if worker != nil {
		delete(o.cancelFuncs, accountID)
	}
	delete(o.jmapPushSyncs, accountID)
	run := o.running[accountID]
	var bgRun *accountSyncRun
	if run != nil && run.kind == accountSyncBackground {
		bgRun = run
	}
	o.mu.Unlock()

	if worker != nil {
		worker.cancel()
	}
	if bgRun != nil {
		bgRun.cancel()
	}
	o.stopIDLEWatchers(accountID)
	_ = o.clearDirtyIMAPFolders(accountID)
	o.clearIDLEFolderStatuses(accountID)
	o.resetActivePollDeadline(accountID)
	o.WakeOutlookSubscriptions()
}

// ResumeBackgroundSync re-enables automatic background checks, watches, and
// Outlook webhook subscriptions for accountID without cancelling an active
// manual sync or reader operation.
func (o *SyncOrchestrator) ResumeBackgroundSync(ctx context.Context, accountID string) {
	if o == nil {
		return
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	ctx = o.accountLifecycleContext(ctx)
	o.resetActivePollDeadline(accountID)
	o.StartAccount(ctx, accountID)
	o.WakeOutlookSubscriptions()
}

func (o *SyncOrchestrator) RestartAccount(accountID string) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	workerDone, runDone, drainDone := o.stopAccount(accountID)
	ctx := o.accountLifecycleContext(context.Background())
	go func() {
		for _, done := range []<-chan struct{}{workerDone, runDone, drainDone} {
			if done == nil {
				continue
			}
			select {
			case <-ctx.Done():
				return
			case <-done:
			}
		}
		o.StartAccount(ctx, accountID)
	}()
}

func (o *SyncOrchestrator) RestartIDLEWatchers(accountIDs []string) {
	seen := make(map[string]bool, len(accountIDs))
	for _, accountID := range accountIDs {
		accountID = strings.TrimSpace(accountID)
		if accountID == "" || seen[accountID] {
			continue
		}
		seen[accountID] = true

		o.mu.Lock()
		worker := o.cancelFuncs[accountID]
		ready := worker != nil && worker.ready
		o.mu.Unlock()
		if worker == nil {
			o.StartAccount(o.accountLifecycleContext(context.Background()), accountID)
			continue
		}
		if !ready {
			continue
		}
		o.startIDLEWatchers(worker.ctx, accountID)
	}
}

func (o *SyncOrchestrator) restartIDLEWatchersAfterFolderReconciliation(accountID string) {
	o.mu.Lock()
	worker := o.cancelFuncs[accountID]
	ready := worker != nil && worker.ready
	var ctx context.Context
	if ready {
		ctx = worker.ctx
	}
	o.mu.Unlock()
	if !ready || ctx == nil {
		return
	}
	o.startIDLEWatchers(ctx, accountID)
}

func (o *SyncOrchestrator) publishFolderReconciliationChange(accountID string, result storage.FolderDiscoveryResult) {
	if o == nil || o.events == nil || !result.Changed() {
		return
	}
	o.publishEvent(Event{Type: EventAccountSyncStatus, AccountID: accountID, Payload: map[string]any{
		"status":            "folders_changed",
		"folders_changed":   true,
		"folders_missing":   len(result.MissingIDs),
		"folders_removed":   len(result.RemovedIDs),
		"folders_recovered": len(result.RecoveredIDs),
	}})
}

func (o *SyncOrchestrator) stopIDLEWatchers(accountID string) {
	o.idleMu.Lock()
	defer o.idleMu.Unlock()
	o.stopIDLEWatchersLocked(accountID)
}

func (o *SyncOrchestrator) stopIDLEWatchersLocked(accountID string) {
	o.mu.Lock()
	group := o.idleWatchers[accountID]
	delete(o.idleWatchers, accountID)
	o.mu.Unlock()
	if group == nil {
		return
	}
	group.cancel()
	for _, watcher := range group.watchers {
		watcher.Close()
	}
	<-group.done
}

func (o *SyncOrchestrator) activeIdleFolderIDs(accountID string) map[string]bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	group := o.idleWatchers[accountID]
	if group == nil {
		return map[string]bool{}
	}
	statuses := o.idleFolderStatuses[accountID]
	result := make(map[string]bool, len(group.folderIDs))
	for folderID := range group.folderIDs {
		if statuses[folderID].Healthy {
			result[folderID] = true
		}
	}
	return result
}

func (o *SyncOrchestrator) IDLEFolderStatuses(accountID string) map[string]IDLEFolderRuntimeStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	statuses := o.idleFolderStatuses[strings.TrimSpace(accountID)]
	result := make(map[string]IDLEFolderRuntimeStatus, len(statuses))
	for folderID, status := range statuses {
		result[folderID] = status
	}
	return result
}

func (o *SyncOrchestrator) IDLEFolderStatusSnapshot(accountIDs []string) []Event {
	o.mu.Lock()
	var statuses []IDLEFolderRuntimeStatus
	for _, accountID := range accountIDs {
		for _, status := range o.idleFolderStatuses[strings.TrimSpace(accountID)] {
			if status.Healthy || status.Reason != "" {
				statuses = append(statuses, status)
			}
		}
	}
	o.mu.Unlock()
	sort.Slice(statuses, func(i, j int) bool {
		if statuses[i].AccountID != statuses[j].AccountID {
			return statuses[i].AccountID < statuses[j].AccountID
		}
		return statuses[i].FolderID < statuses[j].FolderID
	})
	events := make([]Event, 0, len(statuses))
	for _, status := range statuses {
		events = append(events, idleFolderStatusEvent(status))
	}
	return events
}

func (o *SyncOrchestrator) clearIDLEFolderStatuses(accountID string) {
	o.mu.Lock()
	delete(o.idleFolderStatuses, strings.TrimSpace(accountID))
	o.mu.Unlock()
}

func (o *SyncOrchestrator) setIDLEFolderStatusesPending(accountID string, folderIDs map[string]bool) {
	o.mu.Lock()
	if o.idleFolderStatuses == nil {
		o.idleFolderStatuses = make(map[string]map[string]IDLEFolderRuntimeStatus)
	}
	statuses := make(map[string]IDLEFolderRuntimeStatus, len(folderIDs))
	for folderID := range folderIDs {
		statuses[folderID] = IDLEFolderRuntimeStatus{AccountID: accountID, FolderID: folderID}
	}
	o.idleFolderStatuses[accountID] = statuses
	o.mu.Unlock()
}

func (o *SyncOrchestrator) updateIDLEFolderStatus(accountID, folderID, remoteName string, watcherStatus imap.IdleWatcherStatus) {
	status := IDLEFolderRuntimeStatus{
		AccountID:  accountID,
		FolderID:   folderID,
		RemoteName: remoteName,
		Healthy:    watcherStatus.Healthy,
		ReasonCode: watcherStatus.ReasonCode,
		Reason:     watcherStatus.Reason,
		RetryAt:    watcherStatus.RetryAt,
	}

	o.mu.Lock()
	if o.idleFolderStatuses == nil {
		o.idleFolderStatuses = make(map[string]map[string]IDLEFolderRuntimeStatus)
	}
	statuses := o.idleFolderStatuses[accountID]
	if statuses == nil {
		statuses = make(map[string]IDLEFolderRuntimeStatus)
		o.idleFolderStatuses[accountID] = statuses
	}
	previous := statuses[folderID]
	if previous.Healthy == status.Healthy && previous.ReasonCode == status.ReasonCode && previous.Reason == status.Reason && previous.RetryAt.Equal(status.RetryAt) {
		o.mu.Unlock()
		return
	}
	statuses[folderID] = status
	o.mu.Unlock()

	o.publishEvent(idleFolderStatusEvent(status))
}

func idleFolderStatusEvent(status IDLEFolderRuntimeStatus) Event {
	payload := map[string]any{
		"remote_name":    status.RemoteName,
		"healthy":        status.Healthy,
		"effective_mode": "polling",
		"reason_code":    status.ReasonCode,
		"reason":         status.Reason,
	}
	if status.Healthy {
		payload["effective_mode"] = "idle"
	}
	if !status.RetryAt.IsZero() {
		payload["retry_at"] = status.RetryAt.UTC().Format(time.RFC3339)
	}
	return Event{Type: EventIDLEFolderStatus, AccountID: status.AccountID, FolderID: status.FolderID, Payload: payload}
}

func (o *SyncOrchestrator) markIMAPFolderDirty(ctx context.Context, accountID, folderID, remoteName string) {
	accountID = strings.TrimSpace(accountID)
	folderID = strings.TrimSpace(folderID)
	remoteName = strings.TrimSpace(remoteName)
	if ctx == nil {
		ctx = context.Background()
	}
	if accountID == "" || folderID == "" || remoteName == "" || ctx.Err() != nil {
		return
	}

	o.mu.Lock()
	if o.dirtyIMAPFolders == nil {
		o.dirtyIMAPFolders = make(map[string]map[string]dirtyIMAPFolder)
	}
	if o.dirtyIMAPDraining == nil {
		o.dirtyIMAPDraining = make(map[string]bool)
	}
	if o.dirtyIMAPDrainDone == nil {
		o.dirtyIMAPDrainDone = make(map[string]chan struct{})
	}
	folders := o.dirtyIMAPFolders[accountID]
	if folders == nil {
		folders = make(map[string]dirtyIMAPFolder)
		o.dirtyIMAPFolders[accountID] = folders
	}
	folders[folderID] = dirtyIMAPFolder{
		ctx:        ctx,
		folderID:   folderID,
		remoteName: remoteName,
	}
	if o.dirtyIMAPDraining[accountID] {
		o.mu.Unlock()
		return
	}
	o.dirtyIMAPDraining[accountID] = true
	done := make(chan struct{})
	o.dirtyIMAPDrainDone[accountID] = done
	o.mu.Unlock()

	go o.drainDirtyIMAPFolders(accountID, done)
}

func (o *SyncOrchestrator) clearDirtyIMAPFolders(accountID string) <-chan struct{} {
	o.mu.Lock()
	accountID = strings.TrimSpace(accountID)
	delete(o.dirtyIMAPFolders, accountID)
	done := o.dirtyIMAPDrainDone[accountID]
	o.mu.Unlock()
	return done
}

func (o *SyncOrchestrator) drainDirtyIMAPFolders(accountID string, done chan struct{}) {
	for {
		o.mu.Lock()
		folders := o.dirtyIMAPFolders[accountID]
		folderIDs := make([]string, 0, len(folders))
		for folderID, folder := range folders {
			if folder.ctx.Err() != nil {
				delete(folders, folderID)
				continue
			}
			folderIDs = append(folderIDs, folderID)
		}
		if len(folderIDs) == 0 {
			delete(o.dirtyIMAPFolders, accountID)
			if o.dirtyIMAPDrainDone[accountID] == done {
				delete(o.dirtyIMAPDraining, accountID)
				delete(o.dirtyIMAPDrainDone, accountID)
			}
			o.mu.Unlock()
			close(done)
			return
		}
		if run := o.running[accountID]; run != nil {
			done := run.done
			o.mu.Unlock()
			<-done
			continue
		}
		sort.Strings(folderIDs)
		folder := folders[folderIDs[0]]
		delete(folders, folder.folderID)
		o.mu.Unlock()

		if folder.ctx.Err() != nil {
			continue
		}
		if o.db != nil && (!o.db.IsEmailSyncEnabled(folder.ctx, accountID) || !o.db.IsBackgroundSyncEnabled(folder.ctx, accountID)) {
			continue
		}
		if !o.trySyncIncremental(folder.ctx, accountID, folder.folderID, folder.remoteName) && folder.ctx.Err() == nil {
			o.mu.Lock()
			folders := o.dirtyIMAPFolders[accountID]
			if folders == nil {
				folders = make(map[string]dirtyIMAPFolder)
				o.dirtyIMAPFolders[accountID] = folders
			}
			if _, alreadyDirty := folders[folder.folderID]; !alreadyDirty {
				folders[folder.folderID] = folder
			}
			o.mu.Unlock()
		}
	}
}

func (o *SyncOrchestrator) startIDLEWatchers(ctx context.Context, accountID string) {
	o.idleMu.Lock()
	defer o.idleMu.Unlock()
	o.stopIDLEWatchersLocked(accountID)
	o.clearIDLEFolderStatuses(accountID)

	if !o.db.IsEmailSyncEnabled(ctx, accountID) || !o.db.IsBackgroundSyncEnabled(ctx, accountID) {
		return
	}
	cfg, err := o.accountStore.GetConfig(ctx, accountID)
	if err != nil {
		log.Printf("idle %s: config: %v", accountID, err)
		o.markAccountSyncError(ctx, accountID, err)
		return
	}
	// Gmail API and Outlook accounts watch their selected folders the same
	// way an IMAP account does. A watch only says that mail changed; the
	// provider's API sync still fetches it.
	outlook := o.shouldUseOutlookGraphMail(cfg)
	if outlook && !o.outlookUsesIDLE(ctx, accountID) {
		log.Printf("idle %s: skipping IMAP IDLE while Outlook webhooks are on", accountID)
		return
	}
	providerAPI := outlook || o.shouldUseGmailAPIMail(cfg)

	var password string
	if outlook {
		// Microsoft's IMAP server needs a token of its own, which each
		// connection asks for.
		email, err := o.db.GetAccountEmail(ctx, accountID)
		if err != nil {
			log.Printf("idle %s: address: %v", accountID, err)
			return
		}
		cfg = outlookIMAPConfig(cfg, email)
	} else {
		password, err = o.resolvePassword(ctx, cfg, accountID)
		if err != nil {
			log.Printf("idle %s: password: %v", accountID, err)
			o.markAccountSyncError(ctx, accountID, err)
			return
		}
	}

	idleFolderIDs := o.getIdleFolderIDsForAccount(ctx, accountID)
	folders, err := o.db.GetFoldersForAccount(ctx, accountID)
	if err != nil {
		log.Printf("idle %s: folders: %v", accountID, err)
		o.markAccountSyncError(ctx, accountID, err)
		return
	}
	watcherCtx, cancel := context.WithCancel(ctx)
	var watchers []idleWatcher
	folderIDs := make(map[string]bool)
	factory := o.idleWatcherFactory
	if factory == nil {
		factory = func(cfg *models.AccountConfig, password, remoteName string, onNotify func(), onStatus func(imap.IdleWatcherStatus)) idleWatcher {
			return imap.NewIdleWatcher(cfg, password, remoteName, onNotify, onStatus)
		}
	}

	var ranks map[string]int
	if cfg.Provider != providers.ProviderJMAP {
		if userID, err := o.db.GetAccountUserID(ctx, accountID); err == nil && userID != "" {
			if ranks, err = o.db.IdleFolderRanks(ctx, userID, accountID); err != nil {
				log.Printf("idle %s: folder order: %v", accountID, err)
			}
		}
	}
	limitStore := dbIdleLimitStore{db: o.db, accountID: accountID}

	for _, folder := range folders {
		if cfg.Provider == providers.ProviderJMAP {
			// One push connection covers the whole JMAP account; its status
			// shows on the Inbox, whichever folders are chosen for IDLE.
			if folder.Role != "inbox" || len(watchers) > 0 {
				continue
			}
			folderID, remoteName := folder.ID, folder.RemoteID
			watcher := NewJMAPPushWatcher(cfg, password,
				func() { o.requestPushSync(watcherCtx, accountID) },
				func(status imap.IdleWatcherStatus) { o.updateIDLEFolderStatus(accountID, folderID, remoteName, status) })
			if change := o.jmapContactsChange; change != nil {
				watcher.WithContacts(func() { change(watcherCtx, accountID) })
			}
			// A failure to read them wakes the sync, which then leaves them
			// all alone.
			watcher.WithSharedMailboxesOff(func(ctx context.Context) map[string]bool {
				off, _ := o.disabledSharedMailboxes(ctx, accountID)
				return off
			})
			watchers = append(watchers, watcher)
			folderIDs[folderID] = true
			continue
		}
		if !idleFolderIDs[folder.ID] || strings.TrimSpace(folder.RemoteID) == "" {
			continue
		}

		folderID := folder.ID
		remoteName := folder.RemoteID
		onNotify := func() { o.markIMAPFolderDirty(watcherCtx, accountID, folderID, remoteName) }
		if providerAPI {
			// API mail is synced through the account, not an IMAP folder, so a
			// change on a watched folder starts the account's sync.
			onNotify = func() { o.requestPushSync(watcherCtx, accountID) }
		}
		watcher := factory(
			cfg,
			password,
			remoteName,
			onNotify,
			func(status imap.IdleWatcherStatus) { o.updateIDLEFolderStatus(accountID, folderID, remoteName, status) },
		)
		if limited, ok := watcher.(*imap.IdleWatcher); ok {
			limited.WithMailboxLimit(idleFolderRank(ranks, folderID), limitStore)
			if outlook {
				limited.WithPasswordSource(outlookIMAPPassword(o.tokenProvider, accountID))
			} else if providerAPI {
				// The OAuth token expires; each connection asks for a fresh one.
				limited.WithPasswordSource(func(ctx context.Context) (string, error) {
					return o.resolvePassword(ctx, cfg, accountID)
				})
			}
		}
		if providerAPI && folder.Role != "" {
			// Outlook's names come from Graph and Gmail API's from its label
			// list, both in English, while the IMAP server lists the system
			// folders in the account's language. The role lets the watch find
			// the mailbox by its special-use attribute when the name is not
			// the one the server knows (#219).
			if roleAware, ok := watcher.(idleRoleWatcher); ok {
				roleAware.WithRole(folder.Role)
			}
		}
		watchers = append(watchers, watcher)
		folderIDs[folderID] = true
	}

	if len(watchers) == 0 {
		cancel()
		return
	}
	group := &idleWatcherGroup{
		cancel:    cancel,
		done:      make(chan struct{}),
		watchers:  watchers,
		folderIDs: folderIDs,
	}
	o.mu.Lock()
	o.idleWatchers[accountID] = group
	o.mu.Unlock()
	o.setIDLEFolderStatusesPending(accountID, folderIDs)

	var wg sync.WaitGroup
	wg.Add(len(watchers))
	for _, watcher := range watchers {
		go func(w idleWatcher) {
			defer wg.Done()
			w.Run(watcherCtx)
		}(watcher)
	}
	go func() {
		wg.Wait()
		close(group.done)
	}()
}

// requestPushSync syncs an account after its server announced a change, by a
// JMAP push or an Outlook notification. Announcements that arrive while that
// sync runs ask for one more sync after it, however many there are.
func (o *SyncOrchestrator) requestPushSync(ctx context.Context, accountID string) {
	o.mu.Lock()
	if o.jmapPushSyncs == nil {
		o.jmapPushSyncs = make(map[string]bool)
	}
	if _, syncing := o.jmapPushSyncs[accountID]; syncing {
		o.jmapPushSyncs[accountID] = true
		o.mu.Unlock()
		return
	}
	o.jmapPushSyncs[accountID] = false
	o.mu.Unlock()
	go func() {
		for {
			o.syncAfterPush(ctx, accountID)
			o.mu.Lock()
			again := o.jmapPushSyncs[accountID] && ctx.Err() == nil
			if !again {
				delete(o.jmapPushSyncs, accountID)
				o.mu.Unlock()
				return
			}
			o.jmapPushSyncs[accountID] = false
			o.mu.Unlock()
		}
	}()
}

// syncAfterPush runs one account sync for a push. A sync already running
// may have read the server before the pushed change, so it waits for that one
// to end and then syncs anyway.
func (o *SyncOrchestrator) syncAfterPush(ctx context.Context, accountID string) {
	for ctx.Err() == nil {
		if o.db != nil && (!o.db.IsEmailSyncEnabled(ctx, accountID) || !o.db.IsBackgroundSyncEnabled(ctx, accountID)) {
			return
		}
		o.mu.Lock()
		run := o.running[accountID]
		o.mu.Unlock()
		if run != nil {
			select {
			case <-ctx.Done():
				return
			case <-run.done:
			}
			continue
		}
		if o.db != nil && (!o.db.IsEmailSyncEnabled(ctx, accountID) || !o.db.IsBackgroundSyncEnabled(ctx, accountID)) {
			return
		}
		syncCtx, finish, ok := o.beginAccountSync(ctx, accountID, accountSyncBackground)
		if !ok {
			continue
		}
		syncAccount := o.syncAccount
		if o.syncAccountOverride != nil {
			syncAccount = o.syncAccountOverride
		}
		if err := syncAccount(syncCtx, accountID, false); err != nil {
			log.Printf("sync account %s after a push: %v", accountID, err)
			o.markAccountSyncError(syncCtx, accountID, err)
		} else {
			o.clearAccountSyncError(syncCtx, accountID)
		}
		finish()
		return
	}
}

func (o *SyncOrchestrator) getInterval() int {
	o.intervalMu.RLock()
	defer o.intervalMu.RUnlock()
	return o.interval
}

func (o *SyncOrchestrator) accountLifecycleContext(fallback context.Context) context.Context {
	if fallback == nil {
		fallback = context.Background()
	}
	o.mu.Lock()
	ctx := o.lifecycleCtx
	o.mu.Unlock()
	if ctx != nil {
		return ctx
	}
	return fallback
}

func (o *SyncOrchestrator) resolvePassword(ctx context.Context, cfg *models.AccountConfig, accountID string) (string, error) {
	if o.imapScope != nil {
		return o.imapScope.password, nil
	}
	if strings.TrimSpace(cfg.Provider) == providers.ProviderOutlook {
		return "", fmt.Errorf("outlook mail uses Microsoft Graph; IMAP credential resolution is disabled")
	}
	if cfg.AuthMethod == "oauth2" && o.tokenProvider != nil {
		return o.tokenProvider.GetOAuthTokenForAccount(ctx, accountID)
	}
	return o.accountStore.DecryptPassword(ctx, accountID)
}

func (o *SyncOrchestrator) markAccountSyncError(ctx context.Context, accountID string, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	message := strings.TrimSpace(err.Error())
	if message == "" {
		return
	}
	failedAt := time.Now().UTC()
	if storeErr := o.db.MarkEmailSyncError(context.Background(), accountID, message, failedAt); storeErr != nil {
		log.Printf("sync %s: store account error: %v", accountID, storeErr)
	}
	o.publishEvent(Event{Type: EventAccountSyncStatus, AccountID: accountID, Payload: o.accountSyncStatusPayload(ctx, accountID, "", map[string]any{
		"status":    "error",
		"error":     message,
		"failed_at": failedAt.Format(time.RFC3339),
	})})
}

func (o *SyncOrchestrator) clearAccountSyncError(ctx context.Context, accountID string) {
	if ctx.Err() != nil {
		return
	}
	if err := o.db.ClearEmailSyncError(context.Background(), accountID); err != nil {
		log.Printf("sync %s: clear account error: %v", accountID, err)
	}
	o.publishEvent(Event{Type: EventAccountSyncStatus, AccountID: accountID, Payload: o.accountSyncStatusPayload(ctx, accountID, "", map[string]any{
		"status": "ok",
	})})
}

func (o *SyncOrchestrator) getIdleFolderIDsForAccount(ctx context.Context, accountID string) map[string]bool {
	userID, err := o.db.GetAccountUserID(ctx, accountID)
	if err != nil || userID == "" {
		return map[string]bool{}
	}
	return o.db.GetIdleFolderIDsForAccount(ctx, userID, accountID)
}

func pollingFoldersForPeriodicSync(folders []storage.FolderSyncInfo, idleFolderIDs map[string]bool) ([]storage.FolderSyncInfo, int) {
	if len(folders) == 0 || len(idleFolderIDs) == 0 {
		return folders, 0
	}

	polling := make([]storage.FolderSyncInfo, 0, len(folders))
	excluded := 0
	for _, folder := range folders {
		if idleFolderIDs[folder.ID] {
			excluded++
			continue
		}
		polling = append(polling, folder)
	}
	return polling, excluded
}

func pollingIMAPFoldersForAutomaticSync(folders []imap.FolderInfo, idleRemoteNames map[string]bool) ([]imap.FolderInfo, int) {
	if len(folders) == 0 || len(idleRemoteNames) == 0 {
		return folders, 0
	}

	polling := make([]imap.FolderInfo, 0, len(folders))
	excluded := 0
	for _, folder := range folders {
		if idleRemoteNames[folder.Name] {
			excluded++
			continue
		}
		polling = append(polling, folder)
	}
	return polling, excluded
}

func idleRemoteNamesFromFolders(folders []storage.FolderSyncInfo, idleFolderIDs map[string]bool) map[string]bool {
	if len(folders) == 0 || len(idleFolderIDs) == 0 {
		return map[string]bool{}
	}
	remoteNames := make(map[string]bool, len(idleFolderIDs))
	for _, folder := range folders {
		if idleFolderIDs[folder.ID] && folder.RemoteID != "" {
			remoteNames[folder.RemoteID] = true
		}
	}
	return remoteNames
}

func (o *SyncOrchestrator) publishAutomaticSyncScope(ctx context.Context, accountID string, idleFolderIDs map[string]bool) {
	allFolders, err := o.db.GetFoldersForAccount(ctx, accountID)
	if err != nil || len(allFolders) == 0 {
		return
	}
	folders, idleExcluded := pollingFoldersForPeriodicSync(allFolders, idleFolderIDs)
	payload := accountSyncProgressPayload(ctx, accountSyncBackground, map[string]any{
		"status":                "syncing",
		"account_folders_total": len(folders),
	})
	if idleExcluded > 0 {
		payload["idle_folders_excluded"] = idleExcluded
	}
	o.publishEvent(Event{Type: EventAccountSyncStatus, AccountID: accountID, Payload: payload})
}

func (o *SyncOrchestrator) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	o.mu.Lock()
	o.lifecycleCtx = ctx
	o.mu.Unlock()
	log.Printf("sync: startup scan started")
	accounts, err := o.db.GetAllBackgroundEmailSyncAccountIDs(ctx)
	if err != nil {
		log.Printf("sync start: get accounts: %v", err)
		return
	}
	log.Printf("sync: found %d account(s)", len(accounts))

	if len(accounts) > 0 {
		userID, _ := o.db.GetAccountUserID(ctx, accounts[0])
		if userID != "" {
			interval, err := policy.SyncIntervalForUser(ctx, o.db, userID, o.db.GetSyncInterval(ctx, userID))
			if err != nil {
				log.Printf("sync start: %v", err)
			}
			if interval > 0 {
				o.interval = interval
			}
		}
	}

	for _, accountID := range accounts {
		log.Printf("sync: starting account bootstrap for %s", accountID)
		o.StartAccount(ctx, accountID)
	}
	if o.tokenProvider != nil && gmailAPIPollEnabled() {
		go o.runGmailAPIPoller(ctx)
		log.Printf("sync: Gmail API active poll worker started")
	}
	if o.tokenProvider != nil && o.outlookSubs != nil {
		go o.runOutlookSubscriptions(ctx)
		log.Printf("sync: Outlook webhook subscriptions started")
	}
	go o.runScheduledSync(ctx)
	log.Printf("sync: scheduled sync worker started")
	go o.runQueuedLabelMutationReplay(ctx)
	log.Printf("sync: startup scan complete")
}

func (o *SyncOrchestrator) startAccount(ctx context.Context, accountID string) {
	if !o.db.IsEmailSyncEnabled(ctx, accountID) || !o.db.IsBackgroundSyncEnabled(ctx, accountID) {
		log.Printf("sync: account %s automatic email sync disabled", accountID)
		return
	}
	accountCtx, cancel := context.WithCancel(ctx)
	worker := &accountWorker{cancel: cancel, ctx: accountCtx, done: make(chan struct{})}
	o.mu.Lock()
	if _, running := o.cancelFuncs[accountID]; running {
		o.mu.Unlock()
		cancel()
		return
	}
	o.cancelFuncs[accountID] = worker
	o.mu.Unlock()
	go o.runAccountWorker(accountCtx, accountID, worker)
}

func (o *SyncOrchestrator) runAccountWorker(ctx context.Context, accountID string, worker *accountWorker) {
	defer close(worker.done)
	defer o.clearAccountWorker(accountID, worker)
	if ctx.Err() != nil {
		return
	}

	o.runInitialAccountSync(ctx, accountID)
	if ctx.Err() != nil {
		return
	}
	o.startIDLEWatchers(ctx, accountID)
	o.mu.Lock()
	if o.cancelFuncs[accountID] == worker {
		worker.ready = true
	}
	o.mu.Unlock()
	log.Printf("sync: account %s IDLE watchers started after baseline sync", accountID)

	<-ctx.Done()
	o.stopIDLEWatchers(accountID)
}

func (o *SyncOrchestrator) runInitialAccountSync(ctx context.Context, accountID string) {
	if !o.db.IsEmailSyncEnabled(ctx, accountID) || !o.db.IsBackgroundSyncEnabled(ctx, accountID) {
		return
	}
	log.Printf("sync: account %s initial sync started", accountID)
	syncCtx, finish, ok := o.beginAccountSync(ctx, accountID, accountSyncBackground)
	if !ok {
		log.Printf("sync: account %s initial sync skipped, account already syncing", accountID)
		return
	}
	defer finish()

	includeIDLEFolders := false
	if cfg, err := o.accountStore.GetConfig(syncCtx, accountID); err == nil {
		includeIDLEFolders = !o.shouldUseOutlookGraphMail(cfg) && !o.shouldUseGmailAPIMail(cfg)
	}
	syncAccount := o.syncAccount
	if o.syncAccountOverride != nil {
		syncAccount = o.syncAccountOverride
	}
	if err := syncAccount(syncCtx, accountID, includeIDLEFolders); err != nil {
		log.Printf("sync account %s: %v", accountID, err)
		o.markAccountSyncError(syncCtx, accountID, err)
	} else {
		o.clearAccountSyncError(syncCtx, accountID)
		log.Printf("sync: account %s initial sync finished", accountID)
	}
}

func (o *SyncOrchestrator) runScheduledSync(ctx context.Context) {
	for {
		intervalMinutes := o.getInterval()
		interval := time.Duration(intervalMinutes) * time.Minute
		if interval < time.Minute {
			interval = time.Minute
		}
		timer := time.NewTimer(interval)

		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-o.intervalChanged:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			log.Printf("scheduled sync: interval updated to %d minute(s), rescheduled", o.getInterval())
			continue
		case <-timer.C:
			o.scheduledSync(ctx)
		}
	}
}

func (o *SyncOrchestrator) scheduledSync(ctx context.Context) {
	o.ReplayAllQueuedLabelMutations(ctx)
	accountIDs, err := o.db.GetAllBackgroundEmailSyncAccountIDs(ctx)
	if err != nil {
		log.Printf("scheduled sync: get accounts: %v", err)
		return
	}
	if len(accountIDs) == 0 {
		return
	}

	accountsByUser := make(map[string][]string)
	for _, accountID := range accountIDs {
		userID, err := o.db.GetAccountUserID(ctx, accountID)
		if err != nil || userID == "" {
			log.Printf("scheduled sync %s: get user: %v", accountID, err)
			continue
		}
		accountsByUser[userID] = append(accountsByUser[userID], accountID)
	}

	for userID, ids := range accountsByUser {
		o.runScheduledSyncForUser(ctx, userID, ids)
	}
}

func (o *SyncOrchestrator) runScheduledSyncForUser(ctx context.Context, userID string, accountIDs []string) {
	if len(accountIDs) == 0 {
		return
	}
	runID := userID + "-scheduled-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	runAccountIDs := append([]string(nil), accountIDs...)
	total := len(accountIDs)
	parallelism := accountSyncParallelism(total, backgroundSyncMaxParallelAccounts)
	log.Printf("scheduled sync: run %s started with %d account(s)", runID, total)

	var progressMu sync.Mutex
	completed := 0
	skipped := 0
	failures := 0
	cancelled := 0

	o.publishEvent(Event{Type: EventScheduledSyncStarted, UserID: userID, Payload: map[string]any{
		"user_id":        userID,
		"run_id":         runID,
		"accounts_total": total,
		"accounts_done":  0,
		"account_ids":    append([]string(nil), runAccountIDs...),
		"parallelism":    parallelism,
		"kind":           "scheduled",
	}})

	jobs := make(chan manualSyncJob)
	var wg sync.WaitGroup
	for worker := 0; worker < parallelism; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}

				progressMu.Lock()
				done := completed
				currentFailures := failures
				currentSkipped := skipped
				currentCancelled := cancelled
				progressMu.Unlock()

				o.publishEvent(Event{Type: EventScheduledSyncProgress, AccountID: job.accountID, Payload: map[string]any{
					"user_id":        userID,
					"run_id":         runID,
					"account_ids":    append([]string(nil), runAccountIDs...),
					"accounts_total": total,
					"accounts_done":  done,
					"account_index":  job.index + 1,
					"parallelism":    parallelism,
					"status":         "syncing",
					"failures":       currentFailures,
					"skipped":        currentSkipped,
					"cancelled":      currentCancelled,
					"kind":           "scheduled",
				}})

				accountCtx := withAccountSyncProgressScope(ctx, accountSyncProgressScope{
					kind:          "scheduled",
					userID:        userID,
					runID:         runID,
					accountIDs:    runAccountIDs,
					accountsTotal: total,
					accountIndex:  job.index + 1,
					parallelism:   parallelism,
				})

				status := "synced"
				errorText := ""
				if enabled, checkErr := o.db.BackgroundSyncEnabled(ctx, job.accountID); checkErr != nil {
					status = "error"
					errorText = checkErr.Error()
					log.Printf("scheduled sync account %s: %v", job.accountID, checkErr)
				} else if !enabled || !o.db.IsEmailSyncEnabled(ctx, job.accountID) {
					status = "skipped"
					errorText = "automatic background sync is paused"
				} else {
					accountCtx, finish, ok := o.beginAccountSync(accountCtx, job.accountID, accountSyncBackground)
					if !ok {
						status = "skipped"
						errorText = "account is already syncing"
						log.Printf("scheduled sync: account %s skipped, account already syncing", job.accountID)
					} else {
						if enabled, checkErr := o.db.BackgroundSyncEnabled(accountCtx, job.accountID); checkErr != nil {
							status = "error"
							errorText = checkErr.Error()
						} else if !enabled || !o.db.IsEmailSyncEnabled(accountCtx, job.accountID) {
							status = "skipped"
							errorText = "automatic background sync is paused"
						} else {
							syncAccount := o.syncAccount
							if o.syncAccountOverride != nil {
								syncAccount = o.syncAccountOverride
							}
							err := syncAccount(accountCtx, job.accountID, false)
							if err != nil {
								if ctx.Err() != nil {
									status = "cancelled"
								} else {
									status = "error"
								}
								errorText = err.Error()
								log.Printf("scheduled sync account %s: %v", job.accountID, err)
								o.markAccountSyncError(accountCtx, job.accountID, err)
							} else {
								o.clearAccountSyncError(accountCtx, job.accountID)
							}
						}
						finish()
					}
				}

				progressMu.Lock()
				completed++
				if status == "skipped" {
					skipped++
				} else if status == "cancelled" {
					cancelled++
				} else if status == "error" {
					failures++
				}
				done = completed
				currentFailures = failures
				currentSkipped = skipped
				currentCancelled = cancelled
				progressMu.Unlock()

				payload := map[string]any{
					"user_id":        userID,
					"run_id":         runID,
					"account_ids":    append([]string(nil), runAccountIDs...),
					"accounts_total": total,
					"accounts_done":  done,
					"account_index":  job.index + 1,
					"parallelism":    parallelism,
					"status":         status,
					"failures":       currentFailures,
					"skipped":        currentSkipped,
					"cancelled":      currentCancelled,
					"kind":           "scheduled",
				}
				if errorText != "" {
					payload["error"] = errorText
				}
				o.publishEvent(Event{Type: EventScheduledSyncProgress, AccountID: job.accountID, Payload: payload})
			}
		}()
	}

queueLoop:
	for i, accountID := range accountIDs {
		select {
		case <-ctx.Done():
			break queueLoop
		case jobs <- manualSyncJob{index: i, accountID: accountID}:
		}
	}
	close(jobs)
	wg.Wait()

	progressMu.Lock()
	notDone := total - completed
	finalFailures := failures
	finalCancelled := cancelled
	status := "ok"
	successful := completed - skipped - failures - cancelled
	if successful < 0 {
		successful = 0
	}
	if ctx.Err() != nil {
		status = "cancelled"
	} else if (finalFailures > 0 || notDone > 0) && successful == 0 && skipped == 0 {
		status = "error"
	} else if finalFailures > 0 || skipped > 0 || notDone > 0 || finalCancelled > 0 {
		status = "partial"
	}
	finalCompleted := completed
	finalSkipped := skipped
	progressMu.Unlock()

	o.publishEvent(Event{Type: EventScheduledSyncComplete, UserID: userID, Payload: map[string]any{
		"user_id":        userID,
		"run_id":         runID,
		"account_ids":    append([]string(nil), runAccountIDs...),
		"accounts_total": total,
		"accounts_done":  finalCompleted,
		"failures":       finalFailures,
		"skipped":        finalSkipped,
		"cancelled":      finalCancelled,
		"not_done":       notDone,
		"parallelism":    parallelism,
		"status":         status,
		"kind":           "scheduled",
	}})
	log.Printf("scheduled sync: run %s finished with status %s", runID, status)
}

// arrivedMessages marks as arrived the msgs the folder doesn't already show,
// and returns them: they are new mail, to tell about and to run mail rules
// on. The ones it shows were moved there from Gofer, and the server reports
// them under new UIDs. If the folder can't be read, all of them arrived.
func arrivedMessages(ctx context.Context, repo interface {
	MessagesShownInFolder(context.Context, string, string, []string) (map[string]bool, error)
}, accountID, folderID string, msgs []storage.SyncMessage) []storage.SyncMessage {
	ids := make([]string, 0, len(msgs))
	for _, msg := range msgs {
		if msg.MessageID != "" {
			ids = append(ids, msg.MessageID)
		}
	}
	var shown map[string]bool
	if len(ids) > 0 {
		var err error
		if shown, err = repo.MessagesShownInFolder(ctx, accountID, folderID, ids); err != nil {
			shown = nil
		}
	}
	arrived := make([]storage.SyncMessage, 0, len(msgs))
	for i := range msgs {
		if msgs[i].MessageID == "" || !shown[msgs[i].MessageID] {
			msgs[i].Arrived = true
			arrived = append(arrived, msgs[i])
		}
	}
	return arrived
}

func (s *newMailSummary) Add(msgs []storage.SyncMessage) {
	for _, msg := range msgs {
		s.arrivals = append(s.arrivals, newMailArrival{msg: msg, key: msg.MailRuleKey()})
	}
}

// AddProvider adds a message synced from a provider API, shown as msg.
func (s *newMailSummary) AddProvider(row storage.ProviderSyncMessage, msg storage.SyncMessage) {
	s.arrivals = append(s.arrivals, newMailArrival{msg: msg, key: row.MailRuleKey()})
}

// ApplyRules leaves out the mail rules moved away and counts the mail they
// marked read as read.
func (s *newMailSummary) ApplyRules(outcome storage.MailRuleOutcome) {
	if !outcome.Changed() {
		return
	}
	kept := s.arrivals[:0]
	for _, arrival := range s.arrivals {
		if outcome.Moved[arrival.key] {
			continue
		}
		if outcome.Read[arrival.key] {
			arrival.msg.IsRead = true
		}
		kept = append(kept, arrival)
	}
	s.arrivals = kept
}

func (o *SyncOrchestrator) publishNewMail(ctx context.Context, accountID, folderID, remoteName string, summary newMailSummary) {
	if len(summary.arrivals) == 0 {
		return
	}
	unread := 0
	latest := summary.arrivals[0].msg
	for _, arrival := range summary.arrivals {
		if !arrival.msg.IsRead {
			unread++
		}
		if arrival.msg.DateSent.After(latest.DateSent) {
			latest = arrival.msg
		}
	}

	folderRole, _ := o.imapRepository().GetFolderRole(ctx, folderID)
	payload := map[string]any{
		"count":        len(summary.arrivals),
		"unread_count": unread,
		"folder_name":  displayName(remoteName, folderRole),
		"subject":      latest.Subject,
		"preview":      latest.Snippet,
		"from_name":    latest.FromName,
		"from_email":   latest.FromEmail,
	}
	if avatarURL := o.imapSenderAvatarURL(ctx, latest.FromEmail); avatarURL != "" {
		payload["avatar_url"] = avatarURL
	}
	if latest.RemoteUID > 0 {
		payload["remote_uid"] = latest.RemoteUID
	}

	o.publishEvent(Event{
		Type:       EventNewMail,
		AccountID:  accountID,
		FolderID:   folderID,
		FolderRole: folderRole,
		Payload:    payload,
	})
}

func (o *SyncOrchestrator) recordFolderSyncError(ctx context.Context, folderID string, syncErr error) {
	if o.imapScope != nil {
		if syncErr != nil && ctx.Err() == nil {
			_ = o.imapScope.call(ctx, func(db *storage.DB) error {
				_, err := db.Write().ExecContext(ctx, `UPDATE folders SET sync_error = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, syncErr.Error(), folderID)
				return err
			})
		}
		return
	}
	if syncErr == nil || ctx.Err() != nil {
		return
	}
	if _, err := o.db.Write().ExecContext(ctx,
		`UPDATE folders SET sync_error = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, syncErr.Error(), folderID); err != nil {
		log.Printf("sync folder %s: store error: %v", folderID, err)
	}
}

func (o *SyncOrchestrator) resetFolderUIDStateAndSync(ctx context.Context, client folderMessageSyncer, accountID, accountProvider string, folder storage.FolderSyncInfo, oldUIDValidity, newUIDValidity uint32) (syncErr error) {
	defer func() {
		if syncErr != nil {
			o.recordFolderSyncError(ctx, folder.ID, syncErr)
		}
	}()

	log.Printf("UIDVALIDITY changed for %s/%s: %d -> %d, rebuilding local folder state", accountID, folder.RemoteID, oldUIDValidity, newUIDValidity)
	if err := o.imapRepository().ResetFolderUIDState(ctx, folder.ID, newUIDValidity); err != nil {
		return err
	}
	return o.syncFolderMessages(ctx, client, accountID, accountProvider, folder.ID, folder.RemoteID)
}

func folderUIDStateNeedsReset(expectedUIDValidity, currentUIDValidity, highestUID uint32) bool {
	if currentUIDValidity == 0 {
		return false
	}
	if expectedUIDValidity > 0 {
		return expectedUIDValidity != currentUIDValidity
	}
	return highestUID > 0
}

func (o *SyncOrchestrator) senderAvatarURL(ctx context.Context, email string) string {
	if o == nil || o.db == nil {
		return ""
	}
	return senderAvatarURLFrom(ctx, o.db, email, "")
}

// senderAvatarURLFrom returns the cached avatar address for email, checked
// against userID's mail when one is given.
func senderAvatarURLFrom(ctx context.Context, db *storage.DB, email, userID string) string {
	hash := avatarresolver.GravatarHash(email)
	if hash == "" {
		return ""
	}
	var rec *storage.SenderAvatarRecord
	var err error
	if userID != "" {
		rec, err = db.GetSenderAvatarByHashForUser(ctx, hash, userID)
	} else {
		rec, err = db.GetSenderAvatarByHash(ctx, hash)
	}
	if err != nil || rec == nil || rec.Status != "found" {
		return ""
	}
	if rec.ExpiresAtValid && time.Now().After(rec.ExpiresAt) {
		return ""
	}
	if rec.StoragePath == "" && len(rec.ImageData) == 0 {
		return ""
	}
	return storage.SenderAvatarURL(rec.EmailHash, rec.ExpiresAt)
}

func (o *SyncOrchestrator) fullFolderSync(ctx context.Context, client *imap.Client, accountID, accountProvider string, folder storage.FolderSyncInfo, listed *imap.FolderStatus, folderIndex, folderTotal, idleExcluded int) (syncErr error) {
	folderName := displayName(folder.RemoteID, folder.Role)
	status, statusKnown := o.imapFolderStatus(ctx, client, folder, listed)
	if statusKnown && o.imapFolderUnchanged(ctx, folder, status) {
		if o.staleUIDNext(ctx, accountID) {
			if err := o.checkForMailPastStatus(ctx, client, accountID, accountProvider, folder); err != nil {
				o.recordFolderSyncError(ctx, folder.ID, err)
				return err
			}
		}
		payload := map[string]any{
			"account_folders_total": folderTotal,
			"account_folders_done":  folderIndex,
			"status":                "complete",
			"unchanged":             true,
		}
		if idleExcluded > 0 {
			payload["idle_folders_excluded"] = idleExcluded
		}
		o.publishEvent(Event{
			Type:       EventSyncComplete,
			AccountID:  accountID,
			FolderID:   folder.ID,
			FolderRole: folder.Role,
			Payload:    o.folderSyncProgressPayload(ctx, accountID, folderName, accountProvider, payload),
		})
		return nil
	}
	if statusKnown {
		// Remember the UIDNEXT seen before this sync once it succeeds. Mail
		// arriving during the sync has a higher UID, so the next poll still
		// notices it.
		defer func() {
			if syncErr == nil && ctx.Err() == nil {
				if err := o.imapRepository().SetFolderUIDNext(context.WithoutCancel(ctx), folder.ID, status.UIDValidity, status.UIDNext); err != nil {
					log.Printf("sync folder %s/%s: save UIDNEXT: %v", accountID, folder.RemoteID, err)
				}
			}
		}()
	}
	totalHint, _ := o.imapRepository().GetFolderEmailCount(ctx, folder.ID)
	startPayload := map[string]any{
		"account_folders_total": folderTotal,
		"account_folders_done":  folderIndex - 1,
	}
	if idleExcluded > 0 {
		startPayload["idle_folders_excluded"] = idleExcluded
	}
	startPayload = o.folderSyncProgressPayload(ctx, accountID, folderName, accountProvider, startPayload)
	o.publishEvent(Event{
		Type:       EventSyncStarted,
		AccountID:  accountID,
		FolderID:   folder.ID,
		FolderRole: folder.Role,
		Total:      totalHint,
		Payload:    startPayload,
	})
	defer func() {
		completePayload := map[string]any{
			"account_folders_total": folderTotal,
			"account_folders_done":  folderIndex,
			"status":                "complete",
		}
		if syncErr != nil {
			o.recordFolderSyncError(ctx, folder.ID, syncErr)
			completePayload["status"] = "error"
			completePayload["error"] = syncErr.Error()
		}
		if ctx.Err() != nil {
			completePayload["status"] = "cancelled"
		}
		if idleExcluded > 0 {
			completePayload["idle_folders_excluded"] = idleExcluded
		}
		// Failed and cancelled folders still complete so open lists stop showing them as syncing.
		completePayload = o.folderSyncProgressPayload(context.WithoutCancel(ctx), accountID, folderName, accountProvider, completePayload)
		o.publishEvent(Event{
			Type:       EventSyncComplete,
			AccountID:  accountID,
			FolderID:   folder.ID,
			FolderRole: folder.Role,
			Payload:    completePayload,
		})
	}()
	storedValidity, err := o.imapRepository().GetStoredUIDValidity(ctx, folder.ID)
	if err != nil {
		return err
	}
	highestUID, err := o.imapRepository().GetHighestSeenUID(ctx, folder.ID)
	if err != nil {
		return err
	}
	expectedUIDValidity := storedValidity

	if folder.LastFullSyncAt.Valid {
		currentValidity, changed, err := o.reconcileFolder(ctx, client, accountID, folder, expectedUIDValidity, highestUID)
		if err != nil {
			return err
		}
		if changed {
			return o.resetFolderUIDStateAndSync(ctx, client, accountID, accountProvider, folder, storedValidity, currentValidity)
		}
		if currentValidity > 0 {
			expectedUIDValidity = currentValidity
		}
	}

	if highestUID > 0 {
		result, err := o.fetchNewIMAPMail(ctx, client, accountID, accountProvider, folder, highestUID, expectedUIDValidity)
		if err != nil {
			return err
		}
		if result.UIDValidityChanged {
			return o.resetFolderUIDStateAndSync(ctx, client, accountID, accountProvider, folder, expectedUIDValidity, result.UIDValidity)
		}
		expectedUIDValidity = result.UIDValidity
	} else {
		return o.syncFolderMessages(ctx, client, accountID, accountProvider, folder.ID, folder.RemoteID)
	}

	currentValidity, changed, err := o.refreshFlags(ctx, client, accountID, folder, expectedUIDValidity)
	if err != nil {
		return err
	}
	if changed {
		return o.resetFolderUIDStateAndSync(ctx, client, accountID, accountProvider, folder, expectedUIDValidity, currentValidity)
	}
	if currentValidity > 0 {
		expectedUIDValidity = currentValidity
	}
	o.backfillIMAPFolderSizes(ctx, client, folder, expectedUIDValidity)

	if _, err := o.imapRepository().RefreshFolderUnreadCount(ctx, folder.ID); err != nil {
		return fmt.Errorf("refresh unread count %s/%s: %w", accountID, folder.RemoteID, err)
	}

	return nil
}

// fetchNewIMAPMail downloads the folder's mail above highestUID, saves the
// folder's new sync state and announces what arrived. When the folder's
// UIDVALIDITY changed, nothing is saved and the result says so.
func (o *SyncOrchestrator) fetchNewIMAPMail(ctx context.Context, client *imap.Client, accountID, accountProvider string, folder storage.FolderSyncInfo, highestUID, expectedUIDValidity uint32) (*imap.SyncResult, error) {
	var summary newMailSummary
	result, err := client.SyncFolderIncremental(ctx, folder.ID, folder.RemoteID, highestUID, expectedUIDValidity, func(msgs []storage.SyncMessage) error {
		summary.Add(arrivedMessages(ctx, o.imapRepository(), accountID, folder.ID, msgs))
		return o.imapRepository().UpsertSyncMessages(ctx, withFolderLabels(msgs, accountProvider, folder.RemoteID, folder.Role))
	})
	if err != nil {
		return nil, fmt.Errorf("incremental %s/%s: %w", accountID, folder.RemoteID, err)
	}
	if result == nil {
		return nil, fmt.Errorf("incremental %s/%s returned no result", accountID, folder.RemoteID)
	}
	if result.UIDValidityChanged {
		return result, nil
	}
	o.noteStaleUIDNext(ctx, o.imapRepository(), accountID, result)
	if err := o.imapRepository().UpdateFolderIncrementalSync(ctx, folder.ID, result.HighestUID, result.UIDValidity, int(result.NumMessages)); err != nil {
		return nil, fmt.Errorf("save incremental state %s/%s: %w", accountID, folder.RemoteID, err)
	}
	if result.TotalFetched > 0 {
		log.Printf("periodic incremental %s/%s: %d new", accountID, folder.RemoteID, result.TotalFetched)
		summary.ApplyRules(o.runMailRules(ctx, accountID))
		o.publishNewMail(ctx, accountID, folder.ID, folder.RemoteID, summary)
	}
	return result, nil
}

// checkForMailPastStatus downloads new mail that the server's STATUS hides,
// for a folder whose STATUS looks unchanged on an account whose server was
// caught reporting a stale UIDNEXT. A folder never synced is left to the
// full sync.
func (o *SyncOrchestrator) checkForMailPastStatus(ctx context.Context, client *imap.Client, accountID, accountProvider string, folder storage.FolderSyncInfo) error {
	if client == nil {
		return nil
	}
	storedValidity, err := o.imapRepository().GetStoredUIDValidity(ctx, folder.ID)
	if err != nil {
		return err
	}
	highestUID, err := o.imapRepository().GetHighestSeenUID(ctx, folder.ID)
	if err != nil || highestUID == 0 {
		return err
	}
	result, err := o.fetchNewIMAPMail(ctx, client, accountID, accountProvider, folder, highestUID, storedValidity)
	if err != nil {
		return err
	}
	if result.UIDValidityChanged {
		return o.resetFolderUIDStateAndSync(ctx, client, accountID, accountProvider, folder, storedValidity, result.UIDValidity)
	}
	if result.TotalFetched > 0 {
		if _, err := o.imapRepository().RefreshFolderUnreadCount(ctx, folder.ID); err != nil {
			return fmt.Errorf("refresh unread count %s/%s: %w", accountID, folder.RemoteID, err)
		}
	}
	return nil
}

// imapStaleUIDNext caches, per account ID, whether the account's server was
// caught reporting a stale UIDNEXT, so polls don't ask the database for
// every folder.
var imapStaleUIDNext sync.Map

// staleUIDNext reports whether the account's server was caught reporting a
// stale UIDNEXT. When that can't be read, STATUS is trusted as before.
func (o *SyncOrchestrator) staleUIDNext(ctx context.Context, accountID string) bool {
	if caught, ok := imapStaleUIDNext.Load(accountID); ok {
		return caught.(bool)
	}
	caught, err := o.imapRepository().HasStaleUIDNext(ctx, accountID)
	if err != nil {
		log.Printf("sync %s: read stale UIDNEXT: %v", accountID, err)
		return false
	}
	imapStaleUIDNext.Store(accountID, caught)
	return caught
}

// noteStaleUIDNext remembers the account once a sync caught its server
// reporting a stale UIDNEXT. From then on its folders are checked for new
// mail on every poll, even when STATUS shows no change.
func (o *SyncOrchestrator) noteStaleUIDNext(ctx context.Context, repo interface {
	MarkStaleUIDNext(context.Context, string) error
}, accountID string, result *imap.SyncResult) {
	if result == nil || !result.StaleUIDNext {
		return
	}
	if caught, ok := imapStaleUIDNext.Load(accountID); ok && caught.(bool) {
		return
	}
	if err := repo.MarkStaleUIDNext(context.WithoutCancel(ctx), accountID); err != nil {
		log.Printf("sync %s: remember stale UIDNEXT: %v", accountID, err)
		return
	}
	imapStaleUIDNext.Store(accountID, true)
	log.Printf("sync %s: the server reported a UIDNEXT that was already in use; its folders are now checked for new mail on every poll", accountID)
}

// imapFlagSweepInterval bounds how long a flag change can go unnoticed on a
// server without CONDSTORE, where STATUS reveals only the unread count.
const imapFlagSweepInterval = 15 * time.Minute

// imapFlagSweeps records, per folder ID, when every flag was last read from a
// server without CONDSTORE. After a restart each folder is swept once.
var imapFlagSweeps sync.Map

// imapFolderStatus returns the folder's STATUS, from the folder list when the
// server sent it there, otherwise with one STATUS command.
func (o *SyncOrchestrator) imapFolderStatus(ctx context.Context, client *imap.Client, folder storage.FolderSyncInfo, listed *imap.FolderStatus) (imap.FolderStatus, bool) {
	if listed != nil {
		return *listed, true
	}
	if client == nil {
		return imap.FolderStatus{}, false
	}
	status, ok, err := client.FolderStatus(ctx, folder.RemoteID)
	if err != nil {
		log.Printf("sync folder %s/%s: status: %v", folder.AccountID, folder.RemoteID, err)
		return imap.FolderStatus{}, false
	}
	return status, ok
}

// imapFolderUnchanged reports whether the server's STATUS shows nothing a
// full folder sync would pick up: no new or removed messages and, with
// CONDSTORE, no flag changes. Without CONDSTORE only the unread count can be
// compared, so every flag is still read at least every imapFlagSweepInterval.
func (o *SyncOrchestrator) imapFolderUnchanged(ctx context.Context, folder storage.FolderSyncInfo, status imap.FolderStatus) bool {
	if folder.UIDNext == 0 || status.UIDValidity != folder.UIDValidity || status.UIDNext != folder.UIDNext {
		return false
	}
	messages, unseen, err := o.imapRepository().IMAPFolderLocalCounts(ctx, folder.ID)
	if err != nil || messages < 0 || uint32(messages) != status.Messages {
		return false
	}
	if status.HighestModSeq > 0 {
		return folder.HighestModSeq == status.HighestModSeq
	}
	if unseen < 0 || uint32(unseen) != status.Unseen {
		return false
	}
	swept, ok := imapFlagSweeps.Load(folder.ID)
	return ok && time.Since(swept.(time.Time)) < imapFlagSweepInterval
}

func (o *SyncOrchestrator) reconcileFolder(ctx context.Context, client *imap.Client, accountID string, folder storage.FolderSyncInfo, expectedUIDValidity, highestUID uint32) (uint32, bool, error) {
	snapshot, err := client.FetchUIDSnapshot(ctx, folder.RemoteID, expectedUIDValidity)
	currentUIDValidity := snapshot.UIDValidity
	if err != nil {
		return currentUIDValidity, false, fmt.Errorf("reconcile %s/%s: fetch uids: %w", accountID, folder.RemoteID, err)
	}
	if snapshot.UIDValidityChanged || folderUIDStateNeedsReset(expectedUIDValidity, currentUIDValidity, highestUID) {
		return currentUIDValidity, true, nil
	}

	// Read after the snapshot: a message Gofer stores in the folder meanwhile,
	// such as a new draft revision, has a UID the snapshot cannot list.
	localUIDs, err := o.imapRepository().GetLocalUIDs(ctx, folder.ID)
	if err != nil {
		return currentUIDValidity, false, fmt.Errorf("reconcile %s/%s: local uids: %w", accountID, folder.RemoteID, err)
	}

	expunged := snapshot.ExpungedUIDs(localUIDs, highestUID)

	if len(expunged) > 0 {
		removed, err := o.imapRepository().RemoveExpungedUIDs(ctx, folder.ID, expunged)
		if err != nil {
			return currentUIDValidity, false, fmt.Errorf("reconcile %s/%s: remove: %w", accountID, folder.RemoteID, err)
		} else {
			log.Printf("reconcile %s/%s: removed %d expunged messages", accountID, folder.RemoteID, removed)
		}
	}
	return currentUIDValidity, false, nil
}

func (o *SyncOrchestrator) refreshFlags(ctx context.Context, client *imap.Client, accountID string, folder storage.FolderSyncInfo, expectedUIDValidity uint32) (uint32, bool, error) {
	localUIDs, err := o.imapRepository().GetLocalUIDs(ctx, folder.ID)
	if err != nil {
		return expectedUIDValidity, false, fmt.Errorf("flags %s/%s: local uids: %w", accountID, folder.RemoteID, err)
	}

	if len(localUIDs) == 0 {
		return expectedUIDValidity, false, nil
	}

	uids := make([]uint32, 0, len(localUIDs))
	for uid := range localUIDs {
		uids = append(uids, uid)
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })

	result, err := client.FetchFlagChanges(ctx, folder.RemoteID, uids, expectedUIDValidity, folder.HighestModSeq)
	if err != nil {
		return result.UIDValidity, false, fmt.Errorf("flags %s/%s: fetch: %w", accountID, folder.RemoteID, err)
	}
	if result.UIDValidityChanged {
		return result.UIDValidity, true, nil
	}

	converted := convertFlagUpdates(result.Updates)
	var changedCount int
	if result.CheckpointValid {
		changedCount, err = o.imapRepository().ApplyIMAPFlagChanges(ctx, folder.ID, result.UIDValidity, converted, result.HighestModSeq)
	} else {
		changedCount, err = o.imapRepository().BatchUpdateFlags(ctx, folder.ID, converted)
	}
	if err != nil {
		return result.UIDValidity, false, fmt.Errorf("flags %s/%s: update: %w", accountID, folder.RemoteID, err)
	} else if changedCount > 0 {
		log.Printf("flags %s/%s: %d changed", accountID, folder.RemoteID, changedCount)
		if _, err := o.imapRepository().RefreshFolderUnreadCount(ctx, folder.ID); err != nil {
			return result.UIDValidity, false, fmt.Errorf("flags %s/%s: refresh unread count: %w", accountID, folder.RemoteID, err)
		}
	}
	if result.UsedCondStore {
		log.Printf("flags %s/%s: CONDSTORE advanced to %d", accountID, folder.RemoteID, result.HighestModSeq)
	}
	if !result.CheckpointValid {
		imapFlagSweeps.Store(folder.ID, time.Now())
	}
	return result.UIDValidity, false, nil
}

func (o *SyncOrchestrator) acquireBackgroundSyncSlot(ctx context.Context) (func(), bool) {
	if o.backgroundSyncSlots == nil {
		return func() {}, true
	}
	select {
	case o.backgroundSyncSlots <- struct{}{}:
		return func() { <-o.backgroundSyncSlots }, true
	case <-ctx.Done():
		return nil, false
	}
}

func (o *SyncOrchestrator) beginAccountSync(ctx context.Context, accountID string, kind accountSyncKind) (context.Context, func(), bool) {
	return o.beginAccountSyncWithMode(ctx, accountID, kind, "")
}

func (o *SyncOrchestrator) beginAccountSyncWithMode(ctx context.Context, accountID string, kind accountSyncKind, mode string) (context.Context, func(), bool) {
	releaseSlot := func() {}
	if kind == accountSyncBackground {
		var ok bool
		releaseSlot, ok = o.acquireBackgroundSyncSlot(ctx)
		if !ok {
			return nil, nil, false
		}
	}

	syncCtx, cancel := context.WithCancel(ctx)
	run := &accountSyncRun{
		kind:   kind,
		mode:   strings.TrimSpace(mode),
		cancel: cancel,
		done:   make(chan struct{}),
	}

	o.mu.Lock()
	if o.running[accountID] != nil {
		o.mu.Unlock()
		cancel()
		releaseSlot()
		return nil, nil, false
	}
	o.running[accountID] = run
	o.mu.Unlock()

	o.publishEvent(Event{Type: EventAccountSyncStatus, AccountID: accountID, Payload: accountSyncProgressPayload(ctx, kind, map[string]any{
		"status": "syncing",
	})})

	finish := func() {
		run.once.Do(func() {
			o.mu.Lock()
			if o.running[accountID] == run {
				delete(o.running, accountID)
			}
			o.mu.Unlock()
			cancel()
			releaseSlot()
			close(run.done)
		})
	}
	return syncCtx, finish, true
}

func (o *SyncOrchestrator) accountManualMode(accountID string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	run := o.running[accountID]
	if run == nil || run.kind != accountSyncManual {
		return ""
	}
	return strings.TrimSpace(run.mode)
}

func (o *SyncOrchestrator) beginManualAccountSync(ctx context.Context, accountID, mode string) (context.Context, func(), bool) {
	for {
		syncCtx, finish, ok := o.beginAccountSyncWithMode(ctx, accountID, accountSyncManual, mode)
		if ok {
			return syncCtx, finish, true
		}

		done := o.cancelAccountSync(accountID, accountSyncBackground)
		if done == nil {
			select {
			case <-ctx.Done():
				return nil, nil, false
			default:
				continue
			}
		}

		select {
		case <-ctx.Done():
			return nil, nil, false
		case <-done:
		}
	}
}

func (o *SyncOrchestrator) cancelAccountSync(accountID string, cancelKind accountSyncKind) <-chan struct{} {
	o.mu.Lock()
	defer o.mu.Unlock()
	run := o.running[accountID]
	if run == nil {
		return nil
	}
	if run.kind == cancelKind {
		run.cancel()
	}
	return run.done
}

func (o *SyncOrchestrator) clearAccountWorker(accountID string, worker *accountWorker) {
	o.mu.Lock()
	if o.cancelFuncs[accountID] == worker {
		delete(o.cancelFuncs, accountID)
	}
	o.mu.Unlock()
}

func (o *SyncOrchestrator) markManualRunning(userID, mode string, run *manualSyncRun) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = "sync"
	}
	if o.manualRuns[userID] == nil {
		o.manualRuns[userID] = make(map[string]*manualSyncRun)
	}
	if o.manualRuns[userID][mode] != nil {
		return false
	}
	run.mode = mode
	o.manualRuns[userID][mode] = run
	return true
}

func (o *SyncOrchestrator) clearManualRunning(userID string, run *manualSyncRun) {
	o.mu.Lock()
	mode := strings.TrimSpace(run.mode)
	if mode == "" {
		mode = "sync"
	}
	if runs := o.manualRuns[userID]; runs != nil && runs[mode] == run {
		delete(runs, mode)
		if len(runs) == 0 {
			delete(o.manualRuns, userID)
		}
	}
	o.mu.Unlock()
}

func (o *SyncOrchestrator) CancelManualSync(userID string) bool {
	o.mu.Lock()
	runs := o.manualRuns[userID]
	toCancel := make([]*manualSyncRun, 0, len(runs))
	for _, run := range runs {
		if run != nil {
			toCancel = append(toCancel, run)
		}
	}
	o.mu.Unlock()
	if len(toCancel) == 0 {
		return false
	}
	for _, run := range toCancel {
		run.cancel()
	}
	return true
}

func (o *SyncOrchestrator) ActiveManualSyncSnapshot(ctx context.Context, userID string) []Event {
	if o == nil {
		return nil
	}
	type runSnapshot struct {
		runID      string
		mode       string
		accountIDs []string
		active     map[string]bool
	}

	o.mu.Lock()
	runs := o.manualRuns[userID]
	snapshots := make([]runSnapshot, 0, len(runs))
	for mode, run := range runs {
		if run == nil {
			continue
		}
		snap := runSnapshot{
			runID:      run.runID,
			mode:       strings.TrimSpace(mode),
			accountIDs: append([]string(nil), run.accountIDs...),
			active:     make(map[string]bool),
		}
		if snap.mode == "" {
			snap.mode = strings.TrimSpace(run.mode)
		}
		if snap.mode == "" {
			snap.mode = "sync"
		}
		for _, accountID := range snap.accountIDs {
			accountRun := o.running[accountID]
			if accountRun != nil && accountRun.kind == accountSyncManual && strings.TrimSpace(accountRun.mode) == snap.mode {
				snap.active[accountID] = true
			}
		}
		snapshots = append(snapshots, snap)
	}
	o.mu.Unlock()

	var events []Event
	for _, snap := range snapshots {
		total := len(snap.accountIDs)
		parallelism := accountSyncParallelism(total, manualSyncMaxParallelAccounts)
		events = append(events, Event{Type: EventManualSyncStarted, UserID: userID, Payload: map[string]any{
			"user_id":        userID,
			"run_id":         snap.runID,
			"mode":           snap.mode,
			"accounts_total": total,
			"accounts_done":  0,
			"account_ids":    append([]string(nil), snap.accountIDs...),
			"parallelism":    parallelism,
		}})
		for index, accountID := range snap.accountIDs {
			if !snap.active[accountID] {
				continue
			}
			scope := accountSyncProgressScope{
				kind:          string(accountSyncManual),
				mode:          snap.mode,
				userID:        userID,
				runID:         snap.runID,
				accountIDs:    snap.accountIDs,
				accountsTotal: total,
				accountIndex:  index + 1,
				parallelism:   parallelism,
			}
			accountCtx := withAccountSyncProgressScope(ctx, scope)
			events = append(events, Event{Type: EventManualSyncProgress, AccountID: accountID, Payload: o.accountSyncStatusPayload(accountCtx, accountID, accountSyncManual, map[string]any{
				"status": "syncing",
			})})
			events = append(events, Event{Type: EventAccountSyncStatus, AccountID: accountID, Payload: o.accountSyncStatusPayload(accountCtx, accountID, accountSyncManual, map[string]any{
				"status": "syncing",
			})})
			if snap.mode == "repair" && o.db != nil {
				folders, err := o.db.GetFoldersForAccount(ctx, accountID)
				if err != nil {
					log.Printf("manual repair snapshot account=%s: folders: %v", accountID, err)
					continue
				}
				for _, folder := range folders {
					providerID := strings.TrimSpace(folder.ProviderRemoteID)
					if providerID == "" {
						continue
					}
					events = append(events, Event{
						Type:       EventSyncStarted,
						AccountID:  accountID,
						FolderID:   folder.ID,
						FolderRole: folder.Role,
						Payload:    o.gmailAPIFolderRefreshPayload(accountCtx, accountID, displayName(folder.RemoteID, folder.Role), true),
					})
				}
			}
		}
	}
	return events
}

func (o *SyncOrchestrator) SyncAccounts(ctx context.Context, userID string, accountIDs []string) (string, bool) {
	return o.syncAccountsWithOperation(ctx, userID, accountIDs, manualSyncTimeout, "sync", func(accountCtx context.Context, accountID string) error {
		return o.syncAccount(accountCtx, accountID, true)
	})
}

func (o *SyncOrchestrator) RepairGmailAPIAccount(ctx context.Context, userID, accountID string) (string, bool) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return "", false
	}
	return o.syncAccountsWithOperation(ctx, userID, []string{accountID}, manualRepairSyncTimeout, "repair", func(accountCtx context.Context, accountID string) error {
		return o.repairGmailAPIAccount(accountCtx, accountID)
	})
}

func (o *SyncOrchestrator) syncAccountsWithOperation(ctx context.Context, userID string, accountIDs []string, timeout time.Duration, mode string, operation manualSyncOperation) (string, bool) {
	if len(accountIDs) == 0 {
		return "", false
	}
	if timeout <= 0 {
		timeout = manualSyncTimeout
	}
	mode = strings.TrimSpace(mode)
	if mode == "" {
		mode = "sync"
	}

	accountIDs = append([]string(nil), accountIDs...)
	runAccountIDs := append([]string(nil), accountIDs...)
	runID := userID + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	syncCtx, cancel := context.WithTimeout(ctx, timeout)
	run := &manualSyncRun{runID: runID, mode: mode, accountIDs: append([]string(nil), runAccountIDs...), cancel: cancel}
	if !o.markManualRunning(userID, mode, run) {
		cancel()
		return "", false
	}

	go func() {
		defer cancel()
		defer o.clearManualRunning(userID, run)

		total := len(accountIDs)
		parallelism := accountSyncParallelism(total, manualSyncMaxParallelAccounts)

		var progressMu sync.Mutex
		completed := 0
		skipped := 0
		failures := 0
		cancelled := 0

		o.publishEvent(Event{Type: EventManualSyncStarted, UserID: userID, Payload: map[string]any{
			"user_id":        userID,
			"run_id":         runID,
			"mode":           mode,
			"accounts_total": total,
			"accounts_done":  0,
			"account_ids":    append([]string(nil), runAccountIDs...),
			"parallelism":    parallelism,
		}})

		jobs := make(chan manualSyncJob)
		var wg sync.WaitGroup
		for worker := 0; worker < parallelism; worker++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for job := range jobs {
					if syncCtx.Err() != nil {
						return
					}

					progressMu.Lock()
					done := completed
					currentFailures := failures
					currentSkipped := skipped
					currentCancelled := cancelled
					progressMu.Unlock()

					o.publishEvent(Event{Type: EventManualSyncProgress, AccountID: job.accountID, Payload: map[string]any{
						"user_id":        userID,
						"run_id":         runID,
						"mode":           mode,
						"account_ids":    append([]string(nil), runAccountIDs...),
						"accounts_total": total,
						"accounts_done":  done,
						"account_index":  job.index + 1,
						"parallelism":    parallelism,
						"status":         "syncing",
						"failures":       currentFailures,
						"skipped":        currentSkipped,
						"cancelled":      currentCancelled,
					}})

					status := "synced"
					errorText := ""
					accountRunCtx := withAccountSyncProgressScope(syncCtx, accountSyncProgressScope{
						kind:          string(accountSyncManual),
						mode:          mode,
						userID:        userID,
						runID:         runID,
						accountIDs:    runAccountIDs,
						accountsTotal: total,
						accountIndex:  job.index + 1,
						parallelism:   parallelism,
					})
					var accountCtx context.Context
					var finish func()
					var ok bool
					if mode == "sync" && o.accountManualMode(job.accountID) == "repair" {
						status = "skipped"
						errorText = "account is being repaired"
					} else {
						accountCtx, finish, ok = o.beginManualAccountSync(accountRunCtx, job.accountID, mode)
					}
					if status == "skipped" {
						// Account is intentionally omitted from this regular sync because a repair run owns it.
					} else if !ok {
						status = "cancelled"
						errorText = "manual sync could not start"
						if err := syncCtx.Err(); err != nil {
							errorText = err.Error()
						}
					} else {
						err := operation(accountCtx, job.accountID)
						if err != nil {
							if syncCtx.Err() != nil {
								status = "cancelled"
							} else {
								status = "error"
							}
							errorText = err.Error()
							log.Printf("manual %s account %s: %v", mode, job.accountID, err)
							o.markAccountSyncError(accountCtx, job.accountID, err)
						} else {
							o.clearAccountSyncError(accountCtx, job.accountID)
						}
						finish()
					}

					progressMu.Lock()
					completed++
					if status == "skipped" {
						skipped++
					} else if status == "cancelled" {
						cancelled++
					} else if status == "error" {
						failures++
					}
					done = completed
					currentFailures = failures
					currentSkipped = skipped
					currentCancelled = cancelled
					progressMu.Unlock()

					payload := map[string]any{
						"user_id":        userID,
						"run_id":         runID,
						"mode":           mode,
						"account_ids":    append([]string(nil), runAccountIDs...),
						"accounts_total": total,
						"accounts_done":  done,
						"account_index":  job.index + 1,
						"parallelism":    parallelism,
						"status":         status,
						"failures":       currentFailures,
						"skipped":        currentSkipped,
						"cancelled":      currentCancelled,
					}
					if errorText != "" {
						payload["error"] = errorText
					}
					o.publishEvent(Event{Type: EventManualSyncProgress, AccountID: job.accountID, Payload: payload})
				}
			}()
		}

	queueLoop:
		for i, accountID := range accountIDs {
			select {
			case <-syncCtx.Done():
				break queueLoop
			case jobs <- manualSyncJob{index: i, accountID: accountID}:
			}
		}
		close(jobs)
		wg.Wait()

		progressMu.Lock()
		notDone := total - completed
		finalFailures := failures
		finalCancelled := cancelled
		status := "ok"
		successful := completed - skipped - failures - cancelled
		if successful < 0 {
			successful = 0
		}
		if syncCtx.Err() != nil {
			status = "cancelled"
		} else if (finalFailures > 0 || notDone > 0) && successful == 0 && skipped == 0 {
			status = "error"
		} else if finalFailures > 0 || skipped > 0 || notDone > 0 || finalCancelled > 0 {
			status = "partial"
		}
		finalCompleted := completed
		finalSkipped := skipped
		progressMu.Unlock()

		o.publishEvent(Event{Type: EventManualSyncComplete, UserID: userID, Payload: map[string]any{
			"user_id":        userID,
			"run_id":         runID,
			"mode":           mode,
			"account_ids":    append([]string(nil), runAccountIDs...),
			"accounts_total": total,
			"accounts_done":  finalCompleted,
			"failures":       finalFailures,
			"skipped":        finalSkipped,
			"cancelled":      finalCancelled,
			"not_done":       notDone,
			"parallelism":    parallelism,
			"status":         status,
		}})
	}()

	return runID, true
}

func convertFlagUpdates(imapUpdates []imap.FlagUpdate) []storage.FlagUpdate {
	updates := make([]storage.FlagUpdate, len(imapUpdates))
	for i, u := range imapUpdates {
		updates[i] = storage.FlagUpdate{
			UID:             u.UID,
			IsRead:          u.IsRead,
			IsStarred:       u.IsStarred,
			Labels:          u.Labels,
			LabelsKnown:     true,
			LabelProvider:   storage.LabelProviderKeyword,
			KeywordSnapshot: u.KeywordSnapshot,
		}
	}
	return updates
}

func (o *SyncOrchestrator) SyncAccount(ctx context.Context, accountID string) bool {
	return o.syncSingleAccount(ctx, accountID, false)
}

func (o *SyncOrchestrator) syncBackgroundAccount(ctx context.Context, accountID string) bool {
	return o.syncSingleAccount(ctx, accountID, true)
}

func (o *SyncOrchestrator) syncSingleAccount(ctx context.Context, accountID string, requireBackground bool) bool {
	if o.db != nil && !o.db.IsEmailSyncEnabled(ctx, accountID) {
		return false
	}
	if requireBackground && o.db != nil && !o.db.IsBackgroundSyncEnabled(ctx, accountID) {
		return false
	}
	syncCtx, finish, ok := o.beginAccountSync(ctx, accountID, accountSyncBackground)
	if !ok {
		return false
	}

	go func() {
		defer finish()
		if requireBackground && o.db != nil && !o.db.IsBackgroundSyncEnabled(syncCtx, accountID) {
			return
		}
		syncAccount := o.syncAccount
		if o.syncAccountOverride != nil {
			syncAccount = o.syncAccountOverride
		}
		if err := syncAccount(syncCtx, accountID, false); err != nil {
			log.Printf("sync account %s: %v", accountID, err)
			o.markAccountSyncError(syncCtx, accountID, err)
		} else {
			o.clearAccountSyncError(syncCtx, accountID)
		}
	}()
	return true
}

// ReplayQueuedLabelMutations sends due outbound label changes for accountID
// without running a full mailbox receive, so user label edits and retries
// finish even when automatic background sync is paused.
func (o *SyncOrchestrator) ReplayQueuedLabelMutations(ctx context.Context, accountID string) {
	if o == nil || o.db == nil || o.accountStore == nil {
		return
	}
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return
	}
	cfg, err := o.accountStore.GetConfig(ctx, accountID)
	if err != nil {
		return
	}
	switch strings.TrimSpace(cfg.Provider) {
	case providers.ProviderJMAP:
		password, err := o.resolvePassword(ctx, cfg, accountID)
		if err != nil {
			return
		}
		o.replayJMAPLabelMutationQueue(ctx, accountID, cfg, password)
	case providers.ProviderGmail:
		if o.tokenProvider == nil {
			return
		}
		token, err := o.tokenProvider.GetOAuthTokenForAccount(ctx, accountID)
		if err != nil {
			return
		}
		o.replayGmailLabelMutationQueue(ctx, accountID, token)
	case providers.ProviderOutlook:
		graphTokens, ok := o.tokenProvider.(graphMailTokenProvider)
		if !ok {
			return
		}
		token, err := graphTokens.GetMicrosoftGraphMailTokenForAccount(ctx, accountID)
		if err != nil {
			return
		}
		o.replayOutlookLabelMutationQueue(ctx, accountID, token)
	default:
		o.replayIMAPLabelMutationQueue(ctx, accountID)
	}
}

// ReplayAllQueuedLabelMutations drains due outbound label changes across all
// active accounts, including accounts with automatic background receive paused.
func (o *SyncOrchestrator) ReplayAllQueuedLabelMutations(ctx context.Context) {
	if o == nil || o.db == nil {
		return
	}
	ids, err := o.db.ListDueLabelMutationAccountIDs(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("label mutation replay: list accounts: %v", err)
		}
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		o.ReplayQueuedLabelMutations(runCtx, id)
		cancel()
	}
}

func (o *SyncOrchestrator) runQueuedLabelMutationReplay(ctx context.Context) {
	o.ReplayAllQueuedLabelMutations(ctx)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			o.ReplayAllQueuedLabelMutations(ctx)
		}
	}
}

func (o *SyncOrchestrator) syncAccount(ctx context.Context, accountID string, includeIDLEFolders bool) (err error) {
	// Syncing yields to what the reader is doing on the same mailbox.
	ctx = providerquota.Background(ctx)
	if o.imapScope == nil && !o.db.IsEmailSyncEnabled(ctx, accountID) {
		return nil
	}
	cfg, err := o.imapAccountConfig(ctx, accountID)
	if err != nil {
		return err
	}
	// Mail an earlier sync set aside for the rules and didn't get to them.
	o.runMailRules(ctx, accountID)
	// The addresses the account may send from follow a sync that worked.
	defer func() {
		if err == nil {
			o.syncProviderIdentities(ctx, accountID, cfg)
			o.correctAttachmentFlags(ctx, accountID, o.shouldUseGmailAPIMail(cfg))
		}
	}()
	if cfg.Provider == providers.ProviderJMAP {
		return o.syncJMAPAccount(ctx, accountID, cfg)
	}

	if o.shouldUseOutlookGraphMail(cfg) {
		if err := o.sharedOutlookRetryDeferred(accountID); err != nil {
			return err
		}
		if err := o.syncOutlookGraphAccount(ctx, accountID, includeIDLEFolders); err != nil {
			o.deferSharedOutlookRetry(accountID, err)
			return err
		}
		o.backfillOutlookMessageSizes(ctx, accountID)
		return nil
	}
	if o.shouldUseGmailAPIMail(cfg) {
		if err := o.syncGmailAPIAccount(ctx, accountID, includeIDLEFolders); err != nil {
			return err
		}
		o.backfillGmailMessageSizes(ctx, accountID)
		return nil
	}

	var idleFolderIDs map[string]bool
	if !includeIDLEFolders {
		idleFolderIDs = o.activeIdleFolderIDs(accountID)
		o.publishAutomaticSyncScope(ctx, accountID, idleFolderIDs)
	}

	password, err := o.resolvePassword(ctx, cfg, accountID)
	if err != nil {
		return err
	}

	client, err := o.newIMAPSyncClient(ctx, cfg, password)
	if err != nil {
		return err
	}
	defer func() { client.Close() }()

	folders, err := client.ListFolders(ctx)
	if err != nil {
		return err
	}
	folders = imapFoldersWithParents(folders)

	choices, err := o.imapRepository().FolderRoleChoices(ctx, accountID)
	if err != nil {
		return fmt.Errorf("read folder roles chosen for %s: %w", accountID, err)
	}
	existingIDs, err := o.imapRepository().IMAPFolderIDs(ctx, accountID)
	if err != nil {
		return fmt.Errorf("read folder IDs for %s: %w", accountID, err)
	}
	folderInputs, err := imapFolderInputs(accountID, folders, choices, existingIDs)
	if err != nil {
		return err
	}
	folderIDByRemote := make(map[string]string, len(folderInputs))
	for _, input := range folderInputs {
		folderIDByRemote[input.RemoteID] = input.ID
	}
	if len(folderInputs) > 0 {
		if err := o.imapRepository().UpsertFolders(ctx, folderInputs); err != nil {
			return fmt.Errorf("save IMAP folders for %s: %w", accountID, err)
		}
	}
	seenRemoteNames := make([]string, 0, len(folders))
	for _, f := range folders {
		if f.Name != "" {
			seenRemoteNames = append(seenRemoteNames, f.Name)
		}
	}
	reconcileResult, err := o.imapRepository().ReconcileDiscoveredFolders(ctx, accountID, storage.FolderDiscoveryIMAP, seenRemoteNames, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("reconcile IMAP folders for %s: %w", accountID, err)
	}
	if reconcileResult.Changed() {
		log.Printf("reconciled IMAP folders %s: missing=%d removed=%d recovered=%d", accountID, len(reconcileResult.MissingIDs), len(reconcileResult.RemovedIDs), len(reconcileResult.RecoveredIDs))
		o.publishFolderReconciliationChange(accountID, reconcileResult)
		if o.imapScope == nil {
			o.restartIDLEWatchersAfterFolderReconciliation(accountID)
		}
	}

	o.applySharedMailboxDiscovery(ctx, accountID, folders, client.SharedMailboxesComplete())
	// Once the folders are synced, whatever the outcome, the server is asked
	// about shared mailbox addresses it wasn't asked about yet.
	defer o.checkPendingSharedSenders(ctx, accountID, cfg, password)

	folderInfos, err := o.imapRepository().GetFoldersForAccount(ctx, accountID)
	if err != nil {
		return err
	}
	folderInfoByRemote := make(map[string]storage.FolderSyncInfo, len(folderInfos))
	for _, folder := range folderInfos {
		folderInfoByRemote[folder.RemoteID] = folder
	}
	if !includeIDLEFolders {
		idleFolderIDs = o.activeIdleFolderIDs(accountID)
	}
	idleRemoteNames := idleRemoteNamesFromFolders(folderInfos, idleFolderIDs)

	// Shared mailboxes the user turned off are not synced.
	sharedOff, sharedKnown := o.disabledSharedMailboxes(ctx, accountID)
	var syncFolders []imap.FolderInfo
	for _, f := range folders {
		if f.Selectable && sharedMailboxSynced(sharedOff, sharedKnown, f.SharedMailbox) {
			syncFolders = append(syncFolders, f)
		}
	}
	idleExcluded := 0
	if !includeIDLEFolders {
		syncFolders, idleExcluded = pollingIMAPFoldersForAutomaticSync(syncFolders, idleRemoteNames)
	}
	if len(syncFolders) == 0 {
		if o.imapScope != nil {
			return nil
		}
		if err := o.syncProviderLabelChanges(ctx, accountID, cfg.Provider); err != nil {
			return err
		}
		payload := accountSyncProgressPayload(ctx, accountSyncBackground, map[string]any{
			"status":                "ok",
			"account_folders_total": 0,
		})
		if idleExcluded > 0 {
			payload["idle_folders_excluded"] = idleExcluded
		}
		o.publishEvent(Event{Type: EventAccountSyncStatus, AccountID: accountID, Payload: payload})
		return nil
	}

	var firstFolderErr error
	failedFolders := 0
	for i, f := range syncFolders {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		folderInfo, ok := folderInfoByRemote[f.Name]
		if !ok {
			folderInfo = storage.FolderSyncInfo{ID: folderIDByRemote[f.Name], AccountID: accountID, RemoteID: f.Name, Role: f.Role}
		}
		err := o.fullFolderSync(ctx, client, accountID, cfg.Provider, folderInfo, f.Status, i+1, len(syncFolders), idleExcluded)
		if err != nil && client.ConnectionLost() && ctx.Err() == nil {
			// Without a new session every remaining folder would fail on the
			// dead one, so reconnect and give this folder one more attempt.
			log.Printf("sync folder %s/%s: connection lost, reconnecting: %v", accountID, f.Name, err)
			reconnected, reconnectErr := o.newIMAPSyncClient(ctx, cfg, password)
			if reconnectErr != nil {
				return fmt.Errorf("reconnect IMAP for %s after %w: %w", accountID, err, reconnectErr)
			}
			client.Close()
			client = reconnected
			err = o.fullFolderSync(ctx, client, accountID, cfg.Provider, folderInfo, nil, i+1, len(syncFolders), idleExcluded)
		}
		if err != nil {
			log.Printf("sync folder %s/%s: %v", accountID, f.Name, err)
			failedFolders++
			if firstFolderErr == nil {
				firstFolderErr = err
			}
		}
	}

	if o.imapScope != nil {
		if failedFolders > 0 {
			return fmt.Errorf("%d IMAP folder sync(s) failed: %w", failedFolders, firstFolderErr)
		}
		return nil
	}
	var labelSyncErr error
	if includeIDLEFolders {
		labelSyncErr = o.syncProviderLabels(ctx, accountID, cfg.Provider)
	} else {
		labelSyncErr = o.syncProviderLabelChanges(ctx, accountID, cfg.Provider)
	}
	if failedFolders > 0 {
		folderSyncErr := fmt.Errorf("%d IMAP folder sync(s) failed: %w", failedFolders, firstFolderErr)
		return errors.Join(folderSyncErr, labelSyncErr)
	}
	return labelSyncErr
}

func (o *SyncOrchestrator) syncFolderMessages(ctx context.Context, client folderMessageSyncer, accountID, accountProvider, folderID, remoteName string) (syncErr error) {
	defer func() {
		if syncErr != nil {
			o.recordFolderSyncError(ctx, folderID, syncErr)
		}
	}()

	folderRole, err := o.imapRepository().GetFolderRole(ctx, folderID)
	if err != nil {
		return fmt.Errorf("load folder role %s/%s: %w", accountID, remoteName, err)
	}
	totalHint, _ := o.imapRepository().GetFolderEmailCount(ctx, folderID)
	folderName := displayName(remoteName, folderRole)
	fetched := 0
	total := totalHint
	started := false
	publishStarted := func() {
		o.publishEvent(Event{Type: EventSyncStarted, AccountID: accountID, FolderID: folderID, FolderRole: folderRole, Total: total, Payload: o.folderSyncProgressPayload(ctx, accountID, folderName, accountProvider, nil)})
		started = true
	}
	result, err := client.SyncFolder(ctx, folderID, remoteName, imap.FolderSyncOptions{
		ChunkSize: 500,
		OnTotal: func(remoteTotal int) {
			total = max(0, remoteTotal)
			publishStarted()
		},
	}, func(msgs []storage.SyncMessage) error {
		fetched += len(msgs)
		o.publishEvent(Event{Type: EventSyncProgress, AccountID: accountID, FolderID: folderID, FolderRole: folderRole, Current: fetched, Total: total, Payload: o.folderSyncProgressPayload(ctx, accountID, folderName, accountProvider, nil)})
		return o.imapRepository().UpsertSyncMessages(ctx, withFolderLabels(msgs, accountProvider, remoteName, folderRole))
	})
	if err != nil {
		if !started {
			publishStarted()
		}
		return fmt.Errorf("sync messages %s/%s: %w", accountID, remoteName, err)
	}
	if result == nil {
		if !started {
			publishStarted()
		}
		return fmt.Errorf("sync messages %s/%s returned no result", accountID, remoteName)
	}
	if !started {
		total = int(result.NumMessages)
		publishStarted()
	}
	if err := o.imapRepository().UpdateFolderSyncState(ctx, folderID, result.HighestUID, result.UIDValidity, int(result.NumMessages)); err != nil {
		return fmt.Errorf("save sync state %s/%s: %w", accountID, remoteName, err)
	}
	total = int(result.NumMessages)
	o.publishEvent(Event{Type: EventSyncProgress, AccountID: accountID, FolderID: folderID, FolderRole: folderRole, Current: int(result.TotalFetched), Total: total, Payload: o.folderSyncProgressPayload(ctx, accountID, folderName, accountProvider, nil)})
	if _, err := o.imapRepository().RefreshFolderUnreadCount(ctx, folderID); err != nil {
		return fmt.Errorf("refresh unread count %s/%s: %w", accountID, remoteName, err)
	}
	log.Printf("synced %s/%s: %d messages", accountID, remoteName, result.TotalFetched)
	o.publishEvent(Event{Type: EventSyncComplete, AccountID: accountID, FolderID: folderID, FolderRole: folderRole, Payload: o.folderSyncProgressPayload(ctx, accountID, folderName, accountProvider, nil)})
	return nil
}

func (o *SyncOrchestrator) trySyncIncremental(ctx context.Context, accountID, folderID, remoteName string) bool {
	if o.db != nil && (!o.db.IsEmailSyncEnabled(ctx, accountID) || !o.db.IsBackgroundSyncEnabled(ctx, accountID)) {
		return true
	}
	syncCtx, finish, ok := o.beginAccountSync(ctx, accountID, accountSyncBackground)
	if !ok {
		return false
	}
	defer finish()
	if o.db != nil && (!o.db.IsEmailSyncEnabled(syncCtx, accountID) || !o.db.IsBackgroundSyncEnabled(syncCtx, accountID)) {
		return true
	}
	if o.incrementalOverride != nil {
		o.incrementalOverride(syncCtx, accountID, folderID, remoteName)
		return true
	}
	o.syncIncremental(syncCtx, accountID, folderID, remoteName)
	return true
}

func (o *SyncOrchestrator) syncIncremental(syncCtx context.Context, accountID, folderID, remoteName string) {
	storedUIDValidity, err := o.db.GetStoredUIDValidity(syncCtx, folderID)
	if err != nil {
		log.Printf("incremental %s/%s: get UIDVALIDITY: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}

	highestUID, err := o.db.GetHighestSeenUID(syncCtx, folderID)
	if err != nil {
		log.Printf("incremental %s/%s: get uid: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}
	highestModSeq, err := o.db.GetHighestModSeq(syncCtx, folderID)
	if err != nil {
		log.Printf("incremental %s/%s: get modseq: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}

	cfg, err := o.accountStore.GetConfig(syncCtx, accountID)
	if err != nil {
		log.Printf("incremental %s/%s: config: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}

	password, err := o.resolvePassword(syncCtx, cfg, accountID)
	if err != nil {
		log.Printf("incremental %s/%s: password: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}

	client, err := imap.DefaultPool.Get(syncCtx, cfg, password)
	if err != nil {
		log.Printf("incremental %s/%s: connect: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}
	defer client.Close()

	folderRole, _ := o.db.GetFolderRole(syncCtx, folderID)
	folder := storage.FolderSyncInfo{
		ID:            folderID,
		AccountID:     accountID,
		RemoteID:      remoteName,
		Role:          folderRole,
		HighestModSeq: highestModSeq,
	}

	currentUIDValidity, changed, err := o.reconcileAndRefresh(syncCtx, client, accountID, folder, storedUIDValidity, highestUID)
	if err != nil {
		log.Printf("incremental %s/%s: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}
	if changed {
		if err := o.resetFolderUIDStateAndSync(syncCtx, client, accountID, cfg.Provider, folder, storedUIDValidity, currentUIDValidity); err != nil {
			log.Printf("incremental %s/%s: reset UID state: %v", accountID, remoteName, err)
			o.markAccountSyncError(syncCtx, accountID, err)
		}
		return
	}
	if currentUIDValidity > 0 {
		storedUIDValidity = currentUIDValidity
	}

	var summary newMailSummary
	result, err := client.SyncFolderIncremental(syncCtx, folderID, remoteName, highestUID, storedUIDValidity, func(msgs []storage.SyncMessage) error {
		summary.Add(arrivedMessages(syncCtx, o.db, accountID, folderID, msgs))
		return o.db.UpsertSyncMessages(syncCtx, withFolderLabels(msgs, cfg.Provider, remoteName, folderRole))
	})
	if err != nil {
		log.Printf("incremental %s/%s: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}
	if result == nil {
		return
	}
	if result.UIDValidityChanged {
		if err := o.resetFolderUIDStateAndSync(syncCtx, client, accountID, cfg.Provider, folder, storedUIDValidity, result.UIDValidity); err != nil {
			log.Printf("incremental %s/%s: reset UID state: %v", accountID, remoteName, err)
			o.markAccountSyncError(syncCtx, accountID, err)
		}
		return
	}
	o.clearAccountSyncError(syncCtx, accountID)
	o.noteStaleUIDNext(syncCtx, o.db, accountID, result)

	if result.TotalFetched > 0 {
		log.Printf("incremental %s/%s: %d new messages", accountID, remoteName, result.TotalFetched)
	}

	if err := o.db.UpdateFolderIncrementalSync(syncCtx, folderID, result.HighestUID, result.UIDValidity, int(result.NumMessages)); err != nil {
		log.Printf("incremental %s/%s: update sync state: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}

	if err := o.syncProviderLabelChanges(syncCtx, accountID, cfg.Provider); err != nil {
		log.Printf("incremental %s/%s labels: %v", accountID, remoteName, err)
		o.markAccountSyncError(syncCtx, accountID, err)
		return
	}

	summary.ApplyRules(o.runMailRules(syncCtx, accountID))
	unread, _ := o.db.RefreshFolderUnreadCount(syncCtx, folderID)

	o.publishNewMail(syncCtx, accountID, folderID, remoteName, summary)
	_ = unread
}

func (o *SyncOrchestrator) reconcileAndRefresh(ctx context.Context, client *imap.Client, accountID string, folder storage.FolderSyncInfo, expectedUIDValidity, highestUID uint32) (uint32, bool, error) {
	currentUIDValidity, changed, err := o.reconcileFolder(ctx, client, accountID, folder, expectedUIDValidity, highestUID)
	if err != nil || changed {
		return currentUIDValidity, changed, err
	}
	if currentUIDValidity > 0 {
		expectedUIDValidity = currentUIDValidity
	}
	return o.refreshFlags(ctx, client, accountID, folder, expectedUIDValidity)
}

// imapFoldersWithParents adds the parents a server leaves out of its
// listing: some list "INBOX.Projects.Clients" but not "INBOX.Projects",
// which was never created as a folder of its own. Without it the child has
// nowhere to go and shows at the top under its full name. Each missing
// parent comes just before its first child, as a folder that holds no mail.
// synthesizedIMAPParent is the folder a listing left out above child. Above a
// folder in a shared mailbox it is that mailbox's own folder, the folder that
// holds the shared mailboxes, or a folder inside the mailbox.
func synthesizedIMAPParent(child imap.FolderInfo, parent string) imap.FolderInfo {
	folder := imap.FolderInfo{Name: parent, Delimiter: child.Delimiter, Role: "custom"}
	if child.SharedMailbox == "" {
		if child.SharedRole == imap.SharedRoleNamespace {
			folder.SharedRole = imap.SharedRoleNamespace
		}
		return folder
	}
	lower := strings.ToLower(parent)
	sep := string(child.Delimiter)
	switch {
	case strings.HasSuffix(lower, sep+child.SharedMailbox):
		folder.SharedMailbox, folder.SharedRole = child.SharedMailbox, imap.SharedRoleRoot
	case strings.Contains(lower, sep+child.SharedMailbox+sep):
		folder.SharedMailbox, folder.SharedRole = child.SharedMailbox, "custom"
	default:
		folder.SharedRole = imap.SharedRoleNamespace
	}
	return folder
}

func imapFoldersWithParents(folders []imap.FolderInfo) []imap.FolderInfo {
	known := make(map[string]bool, len(folders))
	for _, f := range folders {
		known[f.Name] = true
	}
	out := make([]imap.FolderInfo, 0, len(folders))
	for _, f := range folders {
		if f.Delimiter != 0 {
			delimiter := string(f.Delimiter)
			var missing []imap.FolderInfo
			for parent := f.Name; ; {
				i := strings.LastIndex(parent, delimiter)
				if i <= 0 {
					break
				}
				parent = parent[:i]
				if known[parent] {
					break
				}
				known[parent] = true
				missing = append(missing, synthesizedIMAPParent(f, parent))
			}
			for i := len(missing) - 1; i >= 0; i-- {
				out = append(out, missing[i])
			}
		}
		out = append(out, f)
	}
	return out
}

// imapFolderInputs turns an IMAP folder listing into the folder rows to save.
// choices are the roles chosen by hand, by folder name; a chosen role is
// taken from the folder the server gave it. existingIDs are the IDs folders
// already have, by name: a folder renamed in Gofer keeps the one it had.
func imapFolderInputs(accountID string, folders []imap.FolderInfo, choices, existingIDs map[string]string) ([]storage.UpsertFolderInput, error) {
	folderInputs := make([]storage.UpsertFolderInput, 0, len(folders))
	sortOrder := map[string]int{"inbox": 0, "starred": 1, "sent": 2, "drafts": 3, "archive": 4, "junk": 5, "trash": 6}
	knownFolders := make(map[string]bool, len(folders))
	// Roles are chosen per set of folders: the account's own, and each
	// shared mailbox's, keyed by the mailbox and the role.
	chosenRoles := map[[2]string]bool{}
	for _, f := range folders {
		knownFolders[f.Name] = true
		if role, ok := choices[f.Name]; ok && imapRoleChoosable(f) {
			chosenRoles[[2]string{f.SharedMailbox, role}] = true
		}
	}
	takenIDs := make(map[string]bool, len(existingIDs))
	for _, id := range existingIDs {
		takenIDs[id] = true
	}
	folderIDs := make(map[string]string, len(folders))
	for _, f := range folders {
		id, ok := existingIDs[f.Name]
		if !ok {
			id = storage.NewIMAPFolderID(accountID, f.Name, takenIDs)
			takenIDs[id] = true
		}
		folderIDs[f.Name] = id
	}

	for i, f := range folders {
		folderID := folderIDs[f.Name]
		if folderID == "" {
			return nil, fmt.Errorf("IMAP folder has no stable remote identity (name=%q)", f.Name)
		}
		role := f.Role
		if f.SharedRole != "" {
			// A shared mailbox's folders never stand for the account's own
			// Inbox, Sent or Trash (imap/shared.go). A role chosen for one is
			// its role inside its mailbox, in place of the one found there.
			role = "custom"
			if choice, ok := choices[f.Name]; ok && imapRoleChoosable(f) {
				f.SharedRole = choice
			} else if imapRoleChoosable(f) && chosenRoles[[2]string{f.SharedMailbox, f.SharedRole}] {
				f.SharedRole = "custom"
			}
		} else if choice, ok := choices[f.Name]; ok {
			role = choice
		} else if chosenRoles[[2]string{"", role}] {
			role = "custom"
		}
		order, ok := sortOrder[role]
		if !ok {
			order = 100 + i
		}
		if f.SharedRole != "" {
			// After the account's own folders, each shared mailbox's special
			// folders first.
			if roleOrder, special := sortOrder[f.SharedRole]; special {
				order = 10000 + roleOrder
			} else {
				order = 10100 + i
			}
		}

		iconRole := role
		if f.SharedRole != "" {
			iconRole = f.SharedRole
		}
		parentID := ""
		name := displayName(f.Name, role)
		// Special folders stay at the top even when the server keeps them
		// under INBOX, as "INBOX.Trash".
		if role == "custom" && f.Delimiter != 0 && containsDelimiter(f.Name, f.Delimiter) {
			if delimiterIndex := strings.LastIndex(f.Name, string(f.Delimiter)); delimiterIndex > 0 {
				parentName := f.Name[:delimiterIndex]
				if knownFolders[parentName] {
					parentID = folderIDs[parentName]
					// Shown under its parent, the folder needs only its own name.
					name = f.Name[delimiterIndex+len(string(f.Delimiter)):]
				}
			}
		}

		attributes := make([]keywords.MailboxAttribute, 0, len(f.Attributes))
		for _, value := range f.Attributes {
			if attr := keywords.RFC9979MailboxAttribute(string(value)); attr != "" {
				attributes = append(attributes, attr)
			}
		}
		folderInputs = append(folderInputs, storage.UpsertFolderInput{
			ID:                folderID,
			AccountID:         accountID,
			ParentID:          parentID,
			RemoteID:          f.Name,
			Name:              name,
			Icon:              imap.RoleIcon(iconRole),
			Role:              role,
			Selectable:        f.Selectable,
			SortOrder:         order,
			MailboxAttributes: attributes,
			SharedMailbox:     f.SharedMailbox,
			SharedRole:        f.SharedRole,
		})
	}
	return folderInputs, nil
}

// imapRoleChoosable reports whether a role chosen by hand applies to f: any
// of the account's own folders, and a shared mailbox's folders other than its
// inbox and the folders that only hold others, as the folder roles dialog
// offers them.
func imapRoleChoosable(f imap.FolderInfo) bool {
	switch f.SharedRole {
	case "inbox", imap.SharedRoleRoot, imap.SharedRoleNamespace:
		return false
	}
	return true
}

func containsDelimiter(name string, delim rune) bool {
	for _, r := range name {
		if r == delim {
			return true
		}
	}
	return false
}

func displayName(remoteName, role string) string {
	if role != "custom" {
		switch role {
		case "inbox":
			return "Inbox"
		case "sent":
			return "Sent"
		case "drafts":
			return "Drafts"
		case "trash":
			return "Trash"
		case "junk":
			return "Spam"
		case "archive":
			return "Archive"
		case "starred":
			return "Starred"
		}
	}
	return remoteName
}

func withFolderLabels(msgs []storage.SyncMessage, accountProvider, remoteName, role string) []storage.SyncMessage {
	label, ok := syncedFolderLabel(accountProvider, remoteName, role)
	for i := range msgs {
		if role == "drafts" {
			msgs[i].IsDraft = true
		}
		if ok && !messageHasLabel(msgs[i].Labels, label) {
			msgs[i].Labels = append(msgs[i].Labels, label)
		}
	}
	return msgs
}

func syncedFolderLabel(accountProvider, remoteName, role string) (storage.LabelInput, bool) {
	if strings.TrimSpace(accountProvider) != providers.ProviderGmail || role != "custom" {
		return storage.LabelInput{}, false
	}
	name := strings.TrimSpace(remoteName)
	if name == "" || strings.HasPrefix(strings.ToUpper(name), "[GMAIL]") {
		return storage.LabelInput{}, false
	}
	return storage.LabelInput{
		Name:         name,
		ProviderID:   name,
		ProviderType: storage.LabelProviderGmail,
	}, true
}

func messageHasLabel(labels []storage.LabelInput, label storage.LabelInput) bool {
	name := strings.ToLower(strings.TrimSpace(label.Name))
	providerType := strings.TrimSpace(label.ProviderType)
	for _, existing := range labels {
		if strings.EqualFold(strings.TrimSpace(existing.Name), name) && strings.TrimSpace(existing.ProviderType) == providerType {
			return true
		}
	}
	return false
}
