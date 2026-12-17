package mail

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"sort"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

var errUserIMAPQueueFull = errors.New("IMAP sync queue is full")

type UserIMAPBackgroundOptions struct {
	PollInterval        time.Duration
	ScanInterval        time.Duration
	FileCleanupInterval time.Duration
	// MaxIdleWatchers bounds folders watched in real time across all users
	// (default 1024); each holds one mail server connection.
	MaxIdleWatchers int
	// MaxIdlePerServer bounds watched folders on one mail server (default
	// 256). Owners beyond either limit are polled every minute instead.
	MaxIdlePerServer int
	// IdleOfflineGrace keeps an owner's watches this long after their last
	// browser tab closes (default 2 minutes).
	IdleOfflineGrace time.Duration
	// OnlinePollInterval polls online owners whose Inbox is not watched
	// (default 1 minute).
	OnlinePollInterval time.Duration
	DisableIDLE        bool
	// MaxConcurrentSyncs bounds background account syncs running at once
	// across all users. Each mostly waits on the mail server, so this is
	// limited by mail-server courtesy and open user databases, not CPU.
	MaxConcurrentSyncs int
	// MaxPerServer bounds background syncs to one IMAP server at once, so
	// many users on the same server are not seen as an attack. Interactive
	// work, such as opening a message, does not count against it.
	MaxPerServer int
	// MaxQueuedSyncs bounds accounts waiting for a worker; discovery waits
	// when it is reached.
	MaxQueuedSyncs int
}
type userIMAPQueueState struct {
	running, dirty bool
	queuedAt       time.Time
}
type userIMAPWatchKey struct{ account, folder string }
type userIMAPWatch struct {
	owner          string
	remote         string
	role           string
	host           string
	cancel         context.CancelFunc
	watcher        idleWatcher
	dirty          bool
	suppressResync bool
	status         IDLEFolderRuntimeStatus
}

// Start enables background discovery, periodic reconciliation and bounded IDLE.
// It is explicit: constructing the service alone still starts no discovery.
func (s *UserIMAP) Start(options UserIMAPBackgroundOptions) error {
	if options.PollInterval < 0 || options.ScanInterval < 0 || options.FileCleanupInterval < 0 || options.MaxIdleWatchers < 0 || options.MaxIdleWatchers > 4096 ||
		options.MaxConcurrentSyncs < 0 || options.MaxConcurrentSyncs > maxSyncWorkers || options.MaxPerServer < 0 ||
		options.MaxQueuedSyncs < 0 || options.MaxQueuedSyncs > syncQueueSize {
		return fmt.Errorf("IMAP background limits must be nonnegative, at most 4096 watchers and at most %d concurrent syncs", maxSyncWorkers)
	}
	if options.MaxConcurrentSyncs == 0 {
		options.MaxConcurrentSyncs = defaultSyncWorkers
	}
	if options.MaxPerServer == 0 {
		options.MaxPerServer = defaultSyncsPerServer
	}
	if options.MaxQueuedSyncs == 0 {
		options.MaxQueuedSyncs = syncQueueSize
	}
	if options.PollInterval == 0 {
		options.PollInterval = 5 * time.Minute
	}
	if options.ScanInterval == 0 {
		options.ScanInterval = min(options.PollInterval, time.Minute)
	}
	if options.MaxIdleWatchers == 0 {
		options.MaxIdleWatchers = defaultIdleWatchers
	}
	if options.MaxIdlePerServer <= 0 {
		options.MaxIdlePerServer = defaultIdlePerServer
	}
	if options.IdleOfflineGrace <= 0 {
		options.IdleOfflineGrace = offlineGrace
	}
	if options.OnlinePollInterval <= 0 {
		options.OnlinePollInterval = onlinePollInterval
	}
	if options.FileCleanupInterval == 0 {
		options.FileCleanupInterval = time.Hour
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.ctx.Err() != nil {
		return errors.New("IMAP worker is shutting down")
	}
	if s.background {
		return errors.New("IMAP background service already started")
	}
	s.background = true
	s.rescan = false // Startup always refreshes all accounts, including pre-start manual receives.
	s.backgroundOptions = options
	s.maxPerServer = options.MaxPerServer
	s.maxIdlePerServer = options.MaxIdlePerServer
	s.queueLimit = options.MaxQueuedSyncs
	s.setSyncWorkersLocked(options.MaxConcurrentSyncs)
	if gmailAPIPollEnabled() {
		s.startActiveGmailPollingLocked()
	}
	s.workers.Add(1)
	go s.backgroundLoop(options)
	s.workers.Add(1)
	go s.runFileCleanup(options.FileCleanupInterval)
	return nil
}

func (s *UserIMAP) defaultPollInterval() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.backgroundOptions.PollInterval > 0 {
		return s.backgroundOptions.PollInterval
	}
	return 5 * time.Minute
}

func (s *UserIMAP) requestDiscovery() {
	s.mu.Lock()
	s.rescan = true
	s.mu.Unlock()
	s.wakeBackground()
}

// RefreshUserSettings is called after local preferences commit, without a user
// lease. Reset deadlines durably; queue saturation is retried by discovery.
func (s *UserIMAP) RefreshUserSettings(ctx context.Context, owner string) error {
	if err := s.Routing().ResetUserPolling(ctx, owner); err != nil {
		return err
	}
	if err := s.Routing().ResetActivePolling(ctx, owner, ""); err != nil {
		return err
	}
	s.wakeActivePoll()
	s.mu.Lock()
	for key, w := range s.watches {
		if w.owner == owner {
			delete(s.watches, key)
			w.cancel()
		}
	}
	s.rescan = true
	s.mu.Unlock()
	s.wakeBackground()
	return nil
}
func (s *UserIMAP) wakeBackground() {
	select {
	case s.backgroundWake <- struct{}{}:
	default:
	}
}

// Caller holds mu. Pending jobs coalesce; a notification during a running sync
// records one follow-up so changes arriving after its snapshot are not lost.
func (s *UserIMAP) enqueueLocked(job userIMAPJob, changed bool) error {
	if s.closing || s.ctx.Err() != nil {
		return errors.New("IMAP worker is shutting down")
	}
	if state := s.queued[job.account]; state != nil {
		if changed && state.running {
			state.dirty = true
		}
		return nil
	}
	if len(s.queue)+len(s.queueOnline) >= s.queueLimit {
		s.noteQueueFullLocked()
		return errUserIMAPQueueFull
	}
	select {
	case s.queueFor(job.owner) <- job:
		s.queued[job.account] = &userIMAPQueueState{queuedAt: time.Now()}
		return nil
	default:
		s.noteQueueFullLocked()
		return errUserIMAPQueueFull
	}
}

// A full queue must not deadlock all workers trying to enqueue their follow-up.
// Swap its oldest job into this worker and append the follow-up at the tail.
func (s *UserIMAP) finishJob(job userIMAPJob) *userIMAPJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.queued[job.account]
	if state == nil {
		return nil
	}
	if !state.dirty || s.ctx.Err() != nil || s.closing {
		delete(s.queued, job.account)
		return nil
	}
	state.running = false
	state.dirty = false
	state.queuedAt = time.Now()
	queue := s.queueFor(job.owner)
	select {
	case queue <- job:
		return nil
	default:
	}
	var next *userIMAPJob
	select {
	case old := <-queue:
		next = &old
	default:
	}
	queue <- job // Only receives can occur while mu is held; a slot is now free.
	return next
}
func (s *UserIMAP) backgroundLoop(options UserIMAPBackgroundOptions) {
	defer s.workers.Done()
	poll := time.NewTicker(options.ScanInterval)
	defer poll.Stop()
	monitor := time.NewTicker(250 * time.Millisecond)
	defer monitor.Stop()
	cursor := ""
	scanning := true
	bootstrap := true
	for {
		s.mu.Lock()
		if s.rescan {
			s.rescan = false
			scanning = true
			cursor = ""
			bootstrap = false
		}
		s.mu.Unlock()
		if scanning {
			var page []storage.AccountRoute
			var err error
			if bootstrap {
				page, err = s.Routing().ListAccounts(s.ctx, "", storage.AccountActive, cursor, 64)
			} else {
				page, err = s.Routing().ListDueAccounts(s.ctx, cursor, time.Now(), 64)
			}
			if err != nil {
				if s.ctx.Err() == nil {
					log.Printf("user IMAP discovery: %v", err)
				}
				scanning = false
			} else if len(page) == 0 {
				scanning = false
				bootstrap = false
				cursor = ""
			} else {
				progressed := true
				for _, entry := range page {
					s.mu.Lock()
					err := s.enqueueLocked(userIMAPJob{entry.UserID, entry.AccountID}, false)
					s.mu.Unlock()
					if err != nil {
						progressed = false
						break
					}
					cursor = entry.AccountID
				}
				if progressed {
					s.wakeBackground()
				}
			}
		}
		select {
		case <-s.ctx.Done():
			s.stopAllWatches()
			return
		case <-poll.C:
			if !scanning {
				cursor = ""
				scanning = true
			}
		case <-s.backgroundWake:
			s.flushIdleChanges()
		case <-monitor.C:
			s.validateWatches()
			s.flushIdleChanges()
		}
	}
}
func (s *UserIMAP) flushIdleChanges() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, w := range s.watches {
		if w.dirty {
			if s.enqueueLocked(userIMAPJob{w.owner, key.account}, true) == nil {
				w.dirty = false
			}
		}
	}
}
func (s *UserIMAP) validateWatches() {
	s.mu.Lock()
	owners := make(map[string]string)
	for key, w := range s.watches {
		owners[key.account] = w.owner
	}
	s.mu.Unlock()
	if len(owners) == 0 {
		return
	}
	ids := make([]string, 0, len(owners))
	for id := range owners {
		ids = append(ids, id)
	}
	active, err := s.Routing().ActiveAccountOwners(s.ctx, ids)
	// A transient central read failure does not authorize new work. Existing
	// connections retry validation on the next tick; all writes still route.
	if err != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, owner := range owners {
		if active[id] != owner {
			s.stopWatchesLocked(id)
		}
	}
}
func (s *UserIMAP) stopWatchesLocked(id string) {
	for key, w := range s.watches {
		if key.account == id {
			delete(s.watches, key)
			w.cancel()
		}
	}
}
func (s *UserIMAP) stopAllWatches() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, w := range s.watches {
		delete(s.watches, key)
		w.cancel()
	}
}

// Called inside the account sync activity/gate, after successful reconciliation.
// Copy folder/configuration data, then start watchers with no retained DB lease.
// outlookWebhooks is set when Microsoft's webhooks tell Gofer about the
// account's new mail, so an Outlook account needs no watches.
func (s *UserIMAP) reconcileWatches(ctx context.Context, scope *userIMAPScope, outlookWebhooks bool) error {
	s.mu.Lock()
	jmapAccount := scope.config.Provider == providers.ProviderJMAP
	// Gmail and Outlook accounts signed in with OAuth watch their selected
	// folders as IMAP accounts do; their API sync fetches what changed.
	oauthAPI := scope.config.AuthMethod == "oauth2" && scope.tokens != nil
	gmailAPI := scope.config.Provider == providers.ProviderGmail && oauthAPI
	outlook := scope.config.Provider == providers.ProviderOutlook && oauthAPI && !outlookWebhooks && scope.account != nil
	providerAPI := gmailAPI || outlook
	if (scope.config.Provider != "imap" && !jmapAccount && !providerAPI) || (!providerAPI && scope.config.AuthMethod != "plain") {
		s.stopWatchesLocked(scope.id)
		s.mu.Unlock()
		return nil
	}
	watchConfig := scope.config
	if outlook {
		watchConfig = outlookIMAPConfig(scope.config, scope.account.Email)
	}
	enabled := s.background && !s.backgroundOptions.DisableIDLE
	if enabled && !s.ownerOnlineLocked(scope.owner) {
		// Only owners with Gofer open are watched; others are polled.
		for key, w := range s.watches {
			if key.account == scope.id {
				w.suppressResync = true
				delete(s.watches, key)
				w.cancel()
			}
		}
		enabled = false
	}
	s.mu.Unlock()
	if !enabled {
		return nil
	}
	var folders []storage.FolderSyncInfo
	var selected map[string]bool
	var ranks map[string]int
	if err := scope.call(ctx, func(db *storage.DB) error {
		var err error
		folders, err = db.GetFoldersForAccount(ctx, scope.id)
		if err != nil {
			return err
		}
		selected = db.GetIdleFolderIDsForAccount(ctx, scope.owner, scope.id)
		if !jmapAccount {
			ranks, err = db.IdleFolderRanks(ctx, scope.owner, scope.id)
		}
		return err
	}); err != nil {
		return err
	}
	var shared map[string]outlookSharedAccount
	var delegated *SyncOrchestrator
	if outlook {
		delegated = &SyncOrchestrator{imapScope: scope, tokenProvider: scope.tokens}
		shared = delegated.outlookSharedWatchTargets(ctx, scope.id, folders, selected, ranks)
	}
	wanted := map[string]storage.FolderSyncInfo{}
	for _, f := range folders {
		if outlook && f.GraphMailbox != "" {
			if _, ok := shared[f.ID]; ok {
				wanted[f.ID] = f
			}
			continue
		}
		// One JMAP push connection covers the whole account; it is kept as
		// the Inbox's watch, whichever folders are chosen for IDLE.
		if jmapAccount && f.Role == "inbox" || !jmapAccount && selected[f.ID] && f.RemoteID != "" {
			wanted[f.ID] = f
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || ctx.Err() != nil || s.ctx.Err() != nil {
		return ctx.Err()
	}
	for key, w := range s.watches {
		if key.account == scope.id {
			f, ok := wanted[key.folder]
			if !ok || f.RemoteID != w.remote {
				delete(s.watches, key)
				w.cancel()
			}
		}
	}
	// Inboxes first, so a limit costs people Sent or other folders before
	// new mail. Repository order breaks ties.
	host := watchHost(watchConfig.IMAPHost)
	if jmapAccount {
		if session, err := url.Parse(scope.config.JMAPSessionURL); err == nil {
			host = watchHost(session.Hostname())
		}
	}
	ordered := make([]storage.FolderSyncInfo, 0, len(wanted))
	for _, folder := range folders {
		if _, ok := wanted[folder.ID]; ok && folder.Role == "inbox" {
			ordered = append(ordered, folder)
		}
	}
	for _, folder := range folders {
		if _, ok := wanted[folder.ID]; ok && folder.Role != "inbox" {
			ordered = append(ordered, folder)
		}
	}
	for _, folder := range ordered {
		key := userIMAPWatchKey{scope.id, folder.ID}
		if s.watches[key] != nil {
			continue
		}
		if room, freeing := s.idleRoomLocked(host, folder.Role); !room {
			if freeing {
				_ = s.enqueueLocked(userIMAPJob{scope.owner, scope.id}, true)
			}
			continue
		}
		watchCtx, cancel := context.WithCancel(s.ctx)
		w := &userIMAPWatch{owner: scope.owner, remote: folder.RemoteID, role: folder.Role, host: host, cancel: cancel, status: IDLEFolderRuntimeStatus{AccountID: scope.id, FolderID: folder.ID, RemoteName: folder.RemoteID, ReasonCode: "connecting", Reason: "Connecting to real-time notifications; periodic polling is active."}}
		onNotify := func() {
			s.mu.Lock()
			if s.watches[key] == w && watchCtx.Err() == nil {
				w.dirty = true
				if providerAPI {
					// API mail is synced through the account, not an IMAP folder, so
					// a change queues the account's sync.
					if err := s.enqueueLocked(userIMAPJob{scope.owner, scope.id}, true); err != nil {
						log.Printf("%s watch account=%s: queue sync: %v", scope.config.Provider, scope.id, err)
					}
				}
			}
			s.mu.Unlock()
			s.wakeBackground()
		}
		onStatus := func(status imap.IdleWatcherStatus) {
			s.mu.Lock()
			current := s.watches[key] == w && watchCtx.Err() == nil
			if current {
				wasHealthy := w.status.Healthy
				w.status.Healthy = status.Healthy
				w.status.ReasonCode = status.ReasonCode
				w.status.Reason = status.Reason
				w.status.RetryAt = status.RetryAt
				if status.Healthy && !wasHealthy && folder.GraphMailbox == "" {
					w.dirty = true
				}
			}
			snapshot := w.status
			s.mu.Unlock()
			if current {
				event := idleFolderStatusEvent(snapshot)
				event.UserID = scope.owner
				s.events.Publish(event)
				s.wakeBackground()
			}
		}
		if account, ok := shared[folder.ID]; ok {
			w.watcher = delegated.newOutlookSharedWatch(watchConfig, account, folder.GraphMailbox, func(ctx context.Context) error {
				return s.operation(ctx, scope.owner, scope.id, 0, gmailAPIPollRequestTimeout, func(ctx context.Context) error {
					current, err := s.snapshotAccount(ctx, scope.owner, scope.id, true)
					if err != nil {
						return err
					}
					if current.config.Provider != providers.ProviderOutlook || current.config.ProviderAccountID != account.subject || !current.account.EmailSyncEnabled {
						return errSharedGraphAccess
					}
					_, err = s.checkUserOutlookInboxes(ctx, current, false, folder.ID)
					return err
				})
			}, onStatus)
		} else if jmapAccount {
			watcher := NewJMAPPushWatcher(scope.config, scope.password, onNotify, onStatus)
			if change := s.jmapContactsChange; change != nil {
				account := scope.id
				watcher.WithContacts(func() {
					if watchCtx.Err() == nil {
						change(watchCtx, account)
					}
				})
			}
			watcher.WithSharedMailboxesOff(func(ctx context.Context) map[string]bool {
				var off map[string]bool
				err := scope.accounts.WithAccountForUser(ctx, scope.owner, scope.id, func(_ *config.AccountStore, db *storage.DB) error {
					var err error
					off, err = db.DisabledSharedMailboxes(ctx, scope.id)
					return err
				})
				if err != nil {
					log.Printf("shared mailboxes %s: read which are turned off: %v", scope.id, err)
				}
				return off
			})
			w.watcher = watcher
		} else {
			password := scope.password
			idle := imap.NewIdleWatcher(watchConfig, password, folder.RemoteID, onNotify, onStatus).
				WithMailboxLimit(idleFolderRank(ranks, folder.ID), userIdleLimitStore{accounts: scope.accounts, owner: scope.owner, accountID: scope.id})
			if outlook {
				// Outlook's folder names come from Graph, which names some
				// special folders differently than IMAP does on Outlook.com.
				idle.WithRole(folder.Role).WithPasswordSource(outlookIMAPPassword(scope.tokens, scope.id))
			} else if gmailAPI {
				// Gmail signs in with an OAuth token that expires, so each connection
				// asks for a fresh one.
				tokens, account := scope.tokens, scope.id
				idle.WithPasswordSource(func(ctx context.Context) (string, error) {
					return tokens.GetOAuthTokenForAccount(ctx, account)
				})
			}
			w.watcher = idle
		}
		s.watches[key] = w
		s.idleCount++
		s.idleByHost[host]++
		s.watchRuns.Add(1)
		go s.runWatch(watchCtx, key, w)
	}
	return nil
}
func (s *UserIMAP) runWatch(ctx context.Context, key userIMAPWatchKey, w *userIMAPWatch) {
	defer s.watchRuns.Done()
	defer func() {
		w.cancel()
		w.watcher.Close()
		s.mu.Lock()
		if s.watches[key] == w {
			delete(s.watches, key)
		}
		s.idleCount--
		if s.idleByHost[w.host]--; s.idleByHost[w.host] <= 0 {
			delete(s.idleByHost, w.host)
		}
		// A fresh sync may finish before a cancelled watcher releases the last
		// available slot. Revisit its account after joining the old connection.
		// Saturation is covered by the next discovery pass; never block a watcher.
		if s.ctx.Err() == nil && !s.closing && !w.suppressResync {
			_ = s.enqueueLocked(userIMAPJob{w.owner, key.account}, true)
		}
		s.mu.Unlock()
		s.wakeBackground()
	}()
	_ = s.Routing().WithAccountActivityForUser(ctx, w.owner, key.account, func() error { w.watcher.Run(ctx); return ctx.Err() })
}

func (s *UserIMAP) IdleStatusesForUser(ctx context.Context, owner string) ([]IDLEFolderRuntimeStatus, error) {
	if err := s.Routing().ValidateUser(ctx, owner); err != nil {
		return nil, err
	}
	return s.idleStatuses(owner), nil
}

// IdleStatusesForDiagnostics includes disabled owners for centrally authorized
// administrators, without retaining a local database lease.
func (s *UserIMAP) IdleStatusesForDiagnostics(ctx context.Context, actor storage.DiagnosticsActor, owner string) ([]IDLEFolderRuntimeStatus, error) {
	if err := s.Routing().ValidateDiagnosticsAccess(ctx, actor, owner); err != nil {
		return nil, err
	}
	states := s.idleStatuses(owner)
	if err := s.Routing().ValidateDiagnosticsAccess(ctx, actor, owner); err != nil {
		return nil, err
	}
	return states, nil
}

func (s *UserIMAP) idleStatuses(owner string) []IDLEFolderRuntimeStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	var states []IDLEFolderRuntimeStatus
	for _, w := range s.watches {
		if w.owner == owner {
			states = append(states, w.status)
		}
	}
	sort.Slice(states, func(i, j int) bool {
		if states[i].AccountID != states[j].AccountID {
			return states[i].AccountID < states[j].AccountID
		}
		return states[i].FolderID < states[j].FolderID
	})
	return states
}

func (s *UserIMAP) IdleEventsForUser(ctx context.Context, owner string) ([]Event, error) {
	states, err := s.IdleStatusesForUser(ctx, owner)
	if err != nil {
		return nil, err
	}
	events := make([]Event, 0, len(states))
	for _, state := range states {
		event := idleFolderStatusEvent(state)
		event.UserID = owner
		events = append(events, event)
	}
	return events, nil
}
