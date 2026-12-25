package mail

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// UserIMAP is an opt-in, bounded IMAP/Gmail/Outlook worker. Main does not start it yet.
// A session holds an account activity guard, but leases user storage only for
// snapshots and commits. Background discovery/IDLE require explicit Start.
type UserIMAP struct {
	// ContentKeeper keeps people's mail on this server.
	*ContentKeeper
	accounts          *config.UserAccountStore
	blobs             *store.BlobStore
	events            *EventBus
	ctx               context.Context
	slots             chan struct{}
	contactSlots      chan struct{}
	calendarSlots     chan struct{}
	queue             chan userIMAPJob
	queueOnline       chan userIMAPJob
	onlineUsers       map[string]int
	workerLimit       int
	workerCount       int
	maxPerServer      int
	queueLimit        int
	serverSlots       map[string]*serverSlot
	lastLateWarning   time.Time
	offlineTimers     map[string]*time.Timer
	onlineSet         sync.Map // owner -> struct{}; readable without mu
	idleByHost        map[string]int
	maxIdlePerServer  int
	mu                sync.Mutex
	gates             map[userIMAPKey]*userIMAPGate
	queued            map[string]*userIMAPQueueState
	background        bool
	backgroundOptions UserIMAPBackgroundOptions
	backgroundWake    chan struct{}
	activePollQueue   chan userActivePollJob
	activePollWake    chan struct{}
	activePollUsers   map[string]*userActivePollSession
	activePollPending map[string]*userActivePollSession
	rescan            bool
	manualRuns        map[string]*userIMAPManualRun
	mailQueue         UserMailQueue
	credentials       *mailauth.UserCredentials
	fileCleanup       map[string]time.Time
	watches           map[userIMAPWatchKey]*userIMAPWatch
	idleCount         int
	watchRuns         sync.WaitGroup
	workers           sync.WaitGroup
	operations        sync.WaitGroup
	userRuns          map[*userIMAPOperation]string
	// outlookSubs is set while GOFER_OUTLOOK_WEBHOOKS is on.
	outlookSubs *outlookSubscriptions
	closing     bool

	// outlookServiceChange refreshes the calendars and contacts Microsoft
	// announced changes for.
	outlookServiceChange OutlookServiceChange
	// jmapContactsChange refreshes the contacts a JMAP server pushed changes
	// for.
	jmapContactsChange JMAPContactsChange
	// accountSynced hears about each account sync that went well.
	accountSynced func(owner, accountID string)
}
type userIMAPJob struct{ owner, account string }
type userIMAPKey struct {
	account string
	message int64
	service AccountService
}
type userIMAPOperation struct{ cancel context.CancelFunc }
type userIMAPGate struct {
	token chan struct{}
	refs  int
	runs  map[*userIMAPOperation]struct{}
}
type userIMAPScope struct {
	accounts            *config.UserAccountStore
	owner, id, password string
	config              *models.AccountConfig
	account             *models.Account
	tokens              TokenProvider
	pollInterval        time.Duration
	retryAt             time.Time
}

func (r *userIMAPScope) call(ctx context.Context, fn func(*storage.DB) error) error {
	return r.accounts.Routing().WithAccountForUser(ctx, r.owner, r.id, func(db *storage.DB) error {
		if r.config != nil && (r.config.Provider == providers.ProviderGmail || r.config.Provider == providers.ProviderOutlook) {
			var provider, subject, method string
			if err := db.Read().QueryRowContext(ctx, `SELECT provider,provider_account_id,auth_method FROM accounts WHERE id=?`, r.id).Scan(&provider, &subject, &method); err != nil {
				return err
			}
			if provider != r.config.Provider || subject != r.config.ProviderAccountID || method != r.config.AuthMethod {
				return errors.New("mailbox identity changed during provider work")
			}
		}
		return fn(db)
	})
}

func NewUserIMAP(ctx context.Context, accounts *config.UserAccountStore, blobs *store.BlobStore, events *EventBus) (*UserIMAP, error) {
	if ctx == nil || accounts == nil || blobs == nil || events == nil {
		return nil, errors.New("user IMAP requires lifecycle context, accounts, blobs and events")
	}
	s := &UserIMAP{accounts: accounts, blobs: blobs, events: events, ctx: ctx, slots: make(chan struct{}, interactiveSlots), contactSlots: make(chan struct{}, 2), calendarSlots: make(chan struct{}, calendarServiceSlots), queue: make(chan userIMAPJob, syncQueueSize), queueOnline: make(chan userIMAPJob, syncQueueSize), onlineUsers: make(map[string]int), offlineTimers: make(map[string]*time.Timer), idleByHost: make(map[string]int), maxIdlePerServer: defaultIdlePerServer, serverSlots: make(map[string]*serverSlot), maxPerServer: defaultSyncsPerServer, queueLimit: syncQueueSize, gates: make(map[userIMAPKey]*userIMAPGate), queued: make(map[string]*userIMAPQueueState), backgroundWake: make(chan struct{}, 1), activePollQueue: make(chan userActivePollJob, 32), activePollWake: make(chan struct{}, 1), activePollUsers: make(map[string]*userActivePollSession), activePollPending: make(map[string]*userActivePollSession), watches: make(map[userIMAPWatchKey]*userIMAPWatch)}
	s.ContentKeeper = NewContentKeeper(ctx, KeptContentSource{
		WithAccount: accounts.Routing().WithAccountForUser,
		Limits: func(ctx context.Context, owner string) (policy.KeepContentLimits, error) {
			return policy.KeepContentForUser(ctx, accounts.Routing().System(), owner)
		},
		Download: func(ctx context.Context, owner, _ string, msgID int64) error {
			_, err := s.ensureBody(ctx, owner, msgID, bodyKeep)
			return err
		},
		Events: events,
	})
	s.mu.Lock()
	s.setSyncWorkersLocked(syncWorkersBeforeStart)
	s.mu.Unlock()
	return s, nil
}
func (s *UserIMAP) Routing() *storage.AccountRouting { return s.accounts.Routing() }
func (s *UserIMAP) Blobs() *store.BlobStore          { return s.blobs }

// SupportsAccount reports providers configured for the routed receive service.
// Ownership and current authorization are checked separately for every call.
func (s *UserIMAP) SupportsAccount(cfg *models.AccountConfig) bool {
	if cfg == nil {
		return false
	}
	if cfg.Provider == providers.ProviderIMAP && cfg.AuthMethod == "plain" {
		return true
	}
	if cfg.Provider == providers.ProviderJMAP {
		return cfg.AuthMethod == "plain"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return (cfg.Provider == providers.ProviderGmail || cfg.Provider == providers.ProviderOutlook) && cfg.AuthMethod == "oauth2" && s.credentials != nil
}

// Wait joins workers and request sessions after cancelling the lifecycle context.
func (s *UserIMAP) Wait() {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	s.workers.Wait()
	s.waitKeptContent()
	s.operations.Wait()
	s.watchRuns.Wait()
}

// QueueAccount resolves a trusted globally unique account ID. Queued jobs keep
// only IDs; saturation is reported to the caller rather than spawning workers.
func (s *UserIMAP) QueueAccount(ctx context.Context, id string) error {
	var owner string
	err := s.accounts.WithAccount(ctx, id, func(_ *config.AccountStore, _ *storage.DB, user string) error { owner = user; return nil })
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return errors.New("IMAP worker is shutting down")
	}
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	return s.enqueueLocked(userIMAPJob{owner, id}, true)
}

// RestartAccount cancels sessions using the previous configuration before
// queuing a fresh snapshot. It is called with a trusted, routed account ID.
func (s *UserIMAP) RestartAccount(ctx context.Context, id string) error {
	s.mu.Lock()
	s.stopAccountLocked(id, true)
	s.mu.Unlock()
	if err := s.Routing().ResetActivePollingForAccount(ctx, id); err != nil {
		return err
	}
	s.wakeActivePoll()
	return s.QueueAccount(ctx, id)
}

// StopAccount cancels current sessions and IDLE for a trusted global account ID.
// It never deletes account data or queues a replacement. Future work snapshots
// current configuration and installation transport policy again.
func (s *UserIMAP) StopAccount(id string) {
	s.mu.Lock()
	s.stopAccountLocked(id, false)
	s.mu.Unlock()
	imap.DefaultPool.DropAccount(id)
}

func (s *UserIMAP) stopAccountLocked(id string, resync bool) {
	if !resync {
		for key, w := range s.watches {
			if key.account == id {
				w.suppressResync = true
			}
		}
	}
	s.stopWatchesLocked(id)
	for key, g := range s.gates {
		if key.account == id {
			for run := range g.runs {
				run.cancel()
			}
		}
	}
}

// StopMailSecuritySessions fails closed after a policy revocation when damaged
// storage prevents enumerating affected accounts. It only cancels sessions;
// discovery and later requests must read the now-revoked central policy.
func (s *UserIMAP) StopMailSecuritySessions() {
	imap.DefaultPool.DropAll()
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, w := range s.watches {
		w.suppressResync = true
		delete(s.watches, key)
		w.cancel()
	}
	for _, gate := range s.gates {
		for run := range gate.runs {
			run.cancel()
		}
	}
}

// OnAccountSynced sets what hears about each account sync that went well. It
// is called before the background service starts.
func (s *UserIMAP) OnAccountSynced(synced func(owner, accountID string)) {
	s.accountSynced = synced
}

func (s *UserIMAP) work(index int) {
	defer s.workers.Done()
	for {
		if s.workerRetired(index) {
			return
		}
		job, ok := s.nextJob()
		if !ok {
			return
		}
		for {
			s.mu.Lock()
			s.startJobLocked(job)
			s.mu.Unlock()
			s.wakeBackground()
			err := s.sync(s.ctx, job.owner, job.account, userSyncOptions{background: true, automatic: true})
			if errors.Is(err, errAccountSyncPaused) {
				// Nothing was fetched, so there is nothing to follow up on.
			} else if err != nil {
				if s.ctx.Err() == nil {
					log.Printf("user IMAP sync %s: %v", job.account, err)
				}
			} else {
				// New mail may be mail to keep.
				s.RequestKeptContent(job.owner, job.account)
				if s.accountSynced != nil {
					s.accountSynced(job.owner, job.account)
				}
			}
			next := s.finishJob(job)
			s.wakeBackground()
			if next == nil {
				break
			}
			job = *next
		}
	}
}

// Serialize duplicate syncs and duplicate message fetches independently. Opening
// a message need not wait for a full mailbox sync. Publication rechecks the
// message/folder identity in its SQL transaction if sync resets the mailbox.
func (s *UserIMAP) operation(ctx context.Context, owner, id string, messageID int64, timeout time.Duration, fn func(context.Context) error) error {
	return s.operationWithSlots(ctx, owner, id, messageID, 0, timeout, s.slots, fn)
}

func (s *UserIMAP) operationWithSlots(ctx context.Context, owner, id string, messageID int64, service AccountService, timeout time.Duration, slots chan struct{}, fn func(context.Context) error) error {
	if err := s.Routing().ValidateUser(ctx, owner); err != nil {
		return err
	}
	state, err := s.Routing().AccountStateForUser(ctx, owner, id)
	if err != nil {
		return err
	}
	if state != storage.AccountActive {
		return storage.ErrAccountRoute
	}
	workCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stopRoot := context.AfterFunc(s.ctx, cancel)
	defer stopRoot()
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return errors.New("IMAP worker is shutting down")
	}
	s.operations.Add(1)
	defer s.operations.Done()
	key := userIMAPKey{account: id, message: messageID, service: service}
	g := s.gates[key]
	if g == nil {
		g = &userIMAPGate{token: make(chan struct{}, 1), runs: make(map[*userIMAPOperation]struct{})}
		s.gates[key] = g
	}
	g.refs++
	run := &userIMAPOperation{cancel: cancel}
	g.runs[run] = struct{}{}
	s.trackUserRunLocked(run, owner)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		g.refs--
		delete(g.runs, run)
		delete(s.userRuns, run)
		if g.refs == 0 {
			delete(s.gates, key)
		}
		s.mu.Unlock()
	}()
	select {
	case g.token <- struct{}{}:
		defer func() { <-g.token }()
	case <-workCtx.Done():
		return workCtx.Err()
	}
	if slots != nil {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-workCtx.Done():
			return workCtx.Err()
		}
	}
	return s.Routing().WithAccountActivityForUser(workCtx, owner, id, func() error {
		// Deletion commits its intent before draining. Cancel protocol waits when
		// that intent becomes visible, so cleanup does not wait for the timeout.
		stopped := make(chan struct{})
		defer func() { cancel(); <-stopped }()
		go func() {
			defer close(stopped)
			tick := time.NewTicker(100 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-workCtx.Done():
					return
				case <-tick.C:
					state, err := s.Routing().AccountStateForUser(workCtx, owner, id)
					if err != nil || state != storage.AccountActive || s.Routing().ValidateUser(workCtx, owner) != nil {
						cancel()
						return
					}
				}
			}
		}()
		return fn(workCtx)
	})
}
func (s *UserIMAP) snapshot(ctx context.Context, owner, id string) (*userIMAPScope, error) {
	return s.snapshotAccount(ctx, owner, id, false)
}

// snapshotAccount also accepts JMAP when the caller uses its native transport.
// Callers that only support IMAP or provider OAuth keep refusing JMAP.
func (s *UserIMAP) snapshotAccount(ctx context.Context, owner, id string, allowJMAP bool) (*userIMAPScope, error) {
	r := &userIMAPScope{accounts: s.accounts, owner: owner, id: id, pollInterval: s.defaultPollInterval()}
	s.mu.Lock()
	credentials := s.credentials
	s.mu.Unlock()
	err := s.accounts.WithAccountForUser(ctx, owner, id, func(local *config.AccountStore, db *storage.DB) error {
		var err error
		interval, err := db.GetSetting(ctx, owner, "sync_interval_minutes")
		if err != nil {
			return err
		}
		if n, err := strconv.ParseInt(interval, 10, 64); err == nil && n > 0 && n <= int64((1<<63-1)/time.Minute) {
			r.pollInterval = time.Duration(n) * time.Minute
		}
		// Checked no more often than the person's policies allow.
		if routing := s.accounts.Routing(); routing != nil {
			minimum, err := policy.MinSyncIntervalForUser(ctx, routing.System(), owner)
			if err != nil {
				log.Printf("user imap: %v", err)
			} else if floor := time.Duration(minimum) * time.Minute; r.pollInterval < floor {
				r.pollInterval = floor
			}
		}
		r.config, err = local.GetConfig(ctx, id)
		if err != nil {
			return err
		}
		if (r.config.Provider == providers.ProviderGmail || r.config.Provider == providers.ProviderOutlook) && r.config.AuthMethod == "oauth2" && credentials != nil {
			r.tokens = credentials.Account(owner, id)
		} else if allowJMAP && r.config.Provider == providers.ProviderJMAP && r.config.AuthMethod == "plain" {
			// Signs in with its stored password, like plain IMAP.
		} else if r.config.Provider == providers.ProviderJMAP {
			return ErrJMAPSyncUnavailable
		} else if r.config.Provider == providers.ProviderDAV {
			return config.ErrAccountHasNoMail
		} else if r.config.Provider == providers.ProviderLocal {
			return config.ErrLocalFolders
		} else if r.config.Provider != providers.ProviderIMAP || r.config.AuthMethod != "plain" {
			return errors.New("routed worker supports plain IMAP and configured Gmail/Outlook OAuth accounts only")
		}
		r.account, err = local.GetAccountByIDForUser(ctx, owner, id)
		if err != nil {
			return err
		}
		if r.tokens == nil {
			r.password, err = local.DecryptPassword(ctx, id)
		}
		return err
	})
	return r, err
}

// Sync runs one background sync of the account. Background syncs are bounded
// by the worker count and the per-server limit rather than the interactive
// slots, so they never hold up work people are waiting for.
func (s *UserIMAP) Sync(ctx context.Context, owner, id string) error {
	return s.sync(ctx, owner, id, userSyncOptions{background: true})
}

// userSyncOptions is how one sync of an account runs.
type userSyncOptions struct {
	// repair reads all the account's mail again.
	repair bool
	// background bounds the sync as Sync says, rather than by the
	// interactive slots.
	background bool
	// automatic is set for a sync nobody asked for. While the person has
	// the account paused, it only sends what they changed and ends with
	// errAccountSyncPaused.
	automatic bool
}

func (s *UserIMAP) sync(ctx context.Context, owner, id string, options userSyncOptions) error {
	timeout := manualSyncTimeout
	if options.repair {
		timeout = manualRepairSyncTimeout
	}
	slots := s.slots
	if options.background {
		slots = nil
	}
	return s.operationWithSlots(ctx, owner, id, 0, 0, timeout, slots, func(ctx context.Context) error {
		revision, err := s.Routing().PollRevision(ctx, owner, id)
		if err != nil {
			return err
		}
		interval := s.defaultPollInterval()
		s.mu.Lock()
		queue := s.mailQueue
		s.mu.Unlock()
		var scope *userIMAPScope
		queueFailed := false
		// noMail is an account with no mail to sync: nothing is sent or
		// fetched.
		noMail := false
		var receiveErr error
		defer func() {
			if ctx.Err() != nil {
				return
			}
			next := time.Now().Add(interval)
			if receiveErr != nil && scope != nil && scope.config.Provider == providers.ProviderOutlook {
				next = minTime(next, time.Now().Add(30*time.Second))
				queueFailed = true
			}
			if scope != nil && !noMail {
				var queued time.Time
				err := scope.call(ctx, func(db *storage.DB) error {
					var err error
					if scope.config.Provider == providers.ProviderGmail {
						queued, err = db.NextGmailQueueAttempt(ctx, id)
					} else if scope.config.Provider == providers.ProviderOutlook {
						queued, err = db.NextProviderLabelQueueAttempt(ctx, id, storage.LabelProviderOutlook)
					}
					if err != nil {
						return err
					}
					labelNext, labelErr := db.NextUserLabelMutationAttempt(ctx, id)
					if labelErr != nil {
						return labelErr
					}
					if !labelNext.IsZero() && (queued.IsZero() || labelNext.Before(queued)) {
						queued = labelNext
					}
					mutationNext, mutationErr := db.NextMessageMutationAttempt(ctx, id)
					if mutationErr != nil {
						return mutationErr
					}
					if !mutationNext.IsZero() && (queued.IsZero() || mutationNext.Before(queued)) {
						queued = mutationNext
					}
					if err == nil && queue != nil {
						mailNext, mailErr := db.NextAccountMailQueueAttempt(ctx, id)
						if mailErr != nil {
							return mailErr
						}
						if !mailNext.IsZero() && (queued.IsZero() || mailNext.Before(queued)) {
							queued = mailNext
						}
					}
					return err
				})
				if err != nil {
					// Retry a failed queue read rather than hiding durable outbound work
					// behind a potentially day-long receive interval.
					log.Printf("user IMAP mutation deadline %s: %v", id, err)
					next = minTime(next, time.Now().Add(30*time.Second))
				} else if !queued.IsZero() {
					next = minTime(next, queued)
				}
			}
			if queueFailed && next.Before(time.Now().Add(30*time.Second)) {
				// A failed claim/finalization can leave a due processing row. Avoid
				// spinning on persistent local storage failure; a new wake still
				// wins through the polling revision check below.
				next = time.Now().Add(30 * time.Second)
			}
			if scope != nil && scope.retryAt.After(next) {
				next = scope.retryAt
			}
			updated, err := s.Routing().DeferAccountPoll(ctx, owner, id, revision, next)
			if err != nil {
				log.Printf("user IMAP polling deadline %s: %v", id, err)
			}
			if err == nil && !updated {
				s.mu.Lock()
				if state := s.queued[id]; state != nil {
					state.dirty = true
				}
				s.mu.Unlock()
				s.requestDiscovery()
			}
		}()
		scope, err = s.snapshotAccount(ctx, owner, id, true)
		if errors.Is(err, config.ErrAccountHasNoMail) || errors.Is(err, config.ErrLocalFolders) {
			// Its calendars and contacts sync on their own; there is no mail.
			// Local folders have no mail server to sync with.
			scope = nil
			noMail = true
			return nil
		}
		if err != nil {
			scope = nil
			s.mu.Lock()
			s.stopWatchesLocked(id)
			s.mu.Unlock()
			if storage.IsMailAllowlistError(err) && ctx.Err() == nil {
				s.reportAllowlistRefusal(ctx, owner, id, err)
			}
			return err
		}
		interval = scope.pollInterval
		if options.background && scope.config.Provider == providers.ProviderIMAP {
			release, err := s.acquireServer(ctx, scope.config.IMAPHost)
			if err != nil {
				return err
			}
			defer release()
		}
		if scope.tokens != nil {
			scope.retryAt, err = s.Routing().ProviderRetryUntil(ctx, owner, id)
			if err != nil {
				return err
			}
			if scope.retryAt.After(time.Now()) {
				return fmt.Errorf("provider retry is deferred until %s", scope.retryAt.Format(time.RFC3339))
			}
		}
		var mutationErr error
		// JMAP accounts replay their label and message changes and send their
		// queued mail, without the IMAP and OAuth retry gates.
		jmapAccount := scope.config.Provider == providers.ProviderJMAP
		if jmapAccount {
			mutationErr = errors.Join(s.replayLabelMutations(ctx, scope), s.replayMutations(ctx, scope))
			if queue != nil {
				mutationErr = errors.Join(mutationErr, queue.Run(ctx, owner, id, nil))
			}
			queueFailed = mutationErr != nil
		} else {
			mutationErr = s.replayLabelMutations(ctx, scope)
			if mutationErr != nil && scope.retryAt.After(time.Now()) {
				queueFailed = true
				return mutationErr
			}
			mutationErr = errors.Join(mutationErr, s.replayMutations(ctx, scope))
			if queue != nil && !scope.retryAt.After(time.Now()) {
				var providerMail *UserProviderMail
				if scope.tokens != nil {
					providerMail = &UserProviderMail{scope: scope, lifetime: ctx}
				}
				mutationErr = errors.Join(mutationErr, queue.Run(ctx, owner, id, providerMail))
			}
			queueFailed = mutationErr != nil
			if mutationErr != nil && scope.retryAt.After(time.Now()) {
				return mutationErr
			}
		}
		var enabled, push, paused int
		if err := scope.call(ctx, func(db *storage.DB) error {
			return db.Read().QueryRowContext(ctx, `SELECT COALESCE(email_sync_enabled,1),provider_push_enabled,sync_paused FROM accounts WHERE id=?`, id).Scan(&enabled, &push, &paused)
		}); err != nil {
			return err
		}
		if enabled == 1 && paused == 1 && options.automatic {
			s.mu.Lock()
			s.stopWatchesLocked(id)
			s.mu.Unlock()
			s.dropOutlookSubscription(ctx, scope)
			if mutationErr != nil {
				return mutationErr
			}
			return errAccountSyncPaused
		}
		if enabled != 1 {
			s.mu.Lock()
			s.stopWatchesLocked(id)
			s.mu.Unlock()
			s.dropOutlookSubscription(ctx, scope)
			if progress, ok := ctx.Value(accountSyncProgressScopeKey{}).(accountSyncProgressScope); ok && progress.kind == string(accountSyncManual) {
				return errUserIMAPDisabled
			}
			return mutationErr
		}
		// Fresh orchestration state for one bounded session, sharing only services.
		o := NewSyncOrchestrator(nil, nil, s.blobs, scope.tokens)
		o.imapScope = scope
		o.events = s.events
		if options.repair {
			err = o.repairGmailAPIAccount(ctx, id)
		} else {
			err = o.syncAccount(ctx, id, true)
		}
		receiveErr = err
		// A paused account the person synced themselves isn't watched after.
		if err == nil && paused != 1 {
			s.keepOutlookSubscription(ctx, o, scope, push == 1)
			err = s.reconcileWatches(ctx, scope, s.outlookSubs != nil && push == 1)
		}
		if (scope.config.Provider == providers.ProviderIMAP || scope.config.Provider == providers.ProviderJMAP) && scope.config.AuthMethod == "plain" {
			interval = s.pollIntervalFor(owner, id, interval)
		}
		err = errors.Join(err, mutationErr)
		if ctx.Err() == nil {
			statusErr := scope.call(ctx, func(db *storage.DB) error {
				if err != nil {
					return db.MarkEmailSyncError(ctx, id, err.Error(), time.Now().UTC())
				}
				return db.ClearEmailSyncError(ctx, id)
			})
			err = errors.Join(err, statusErr)
			payload := map[string]any{"status": "ok"}
			if err != nil {
				payload["status"] = "error"
				payload["error"] = err.Error()
			}
			o.publishEvent(Event{Type: EventAccountSyncStatus, AccountID: id, Payload: o.accountSyncStatusPayload(ctx, id, "", payload)})
		}
		return err
	})
}

// EnsureBody fetches and persists synchronously, so errors are visible and retry
// never mistakes a partial cache for success. The account gate coalesces readers.
func (s *UserIMAP) EnsureBody(ctx context.Context, owner string, msgID int64) error {
	_, err := s.ensureBody(ctx, owner, msgID, bodyEnsure)
	return s.opened(ctx, owner, msgID, err)
}

// EnsureFullBody is EnsureBody for a message the reader asked to see although
// it is larger than Gofer downloads on its own.
func (s *UserIMAP) EnsureFullBody(ctx context.Context, owner string, msgID int64) error {
	_, err := s.ensureBody(ctx, owner, msgID, bodyEnsureFull)
	return s.opened(ctx, owner, msgID, err)
}

// RefetchBody bypasses saved MIME and replaces the cache only after a complete,
// verified fetch. Failed refreshes leave the readable body and attachments intact.
func (s *UserIMAP) RefetchBody(ctx context.Context, owner string, msgID int64) error {
	_, err := s.ensureBody(ctx, owner, msgID, bodyRefetch)
	return s.opened(ctx, owner, msgID, err)
}

// PrefetchBody downloads a message the person may open next, as EnsureBody
// does. It doesn't count as opening it.
func (s *UserIMAP) PrefetchBody(ctx context.Context, owner string, msgID int64) error {
	var accountID string
	var fetched bool
	err := s.Routing().WithUser(ctx, owner, func(db *storage.DB) error {
		info, err := db.GetMessageStorageInfoForUser(ctx, msgID, owner)
		if err != nil {
			return err
		}
		if info == nil {
			return sql.ErrNoRows
		}
		accountID, fetched = info.AccountID, db.IsBodyFetchedInternal(ctx, msgID)
		return nil
	})
	if err != nil || fetched {
		return err
	}
	if _, err := s.ensureBody(ctx, owner, msgID, bodyEnsure); err != nil {
		return err
	}
	return s.Prefetched(ctx, owner, accountID, msgID)
}

// opened finishes a body the person asked for: once it is on disk, it is
// theirs, even if Gofer downloaded it on its own before.
func (s *UserIMAP) opened(ctx context.Context, owner string, msgID int64, err error) error {
	if err != nil {
		return err
	}
	return s.Routing().WithUser(ctx, owner, func(db *storage.DB) error {
		return db.MarkOpened(ctx, msgID, time.Now())
	})
}

// RepairCalendarBody re-parses the saved MIME of a message the old parser
// cached as calendar text, with no HTML body or attachments. It never contacts
// the provider and replaces the cache only when the saved message really has a
// calendar part. It reports whether the cache was replaced.
func (s *UserIMAP) RepairCalendarBody(ctx context.Context, owner string, msgID int64) (bool, error) {
	return s.ensureBody(ctx, owner, msgID, bodyRepairCalendar)
}

type bodyMode int

const (
	bodyEnsure bodyMode = iota
	bodyEnsureFull
	bodyRefetch
	bodyRepairCalendar
	// bodyKeep downloads a message to keep it on disk: it counts as stored
	// only once its original is, since bodies cached without it can't
	// give the attachments again. The caller sets the size limit.
	bodyKeep
)

func (s *UserIMAP) ensureBody(ctx context.Context, owner string, msgID int64, mode bodyMode) (repaired bool, err error) {
	force := mode == bodyRefetch
	if mode == bodyEnsure {
		ctx = message.WithDownloadLimit(ctx, message.AutoDownloadMaxBytes)
	}
	release, err := s.blobs.PinUserFiles(ctx, owner)
	if err != nil {
		return false, err
	}
	defer release()
	var id string
	err = s.Routing().WithUser(ctx, owner, func(db *storage.DB) error {
		info, err := db.GetMessageStorageInfoForUser(ctx, msgID, owner)
		if err != nil {
			return err
		}
		if info == nil {
			return sql.ErrNoRows
		}
		id = info.AccountID
		return nil
	})
	if err != nil {
		return false, err
	}
	err = s.operation(ctx, owner, id, msgID, 2*time.Minute, func(ctx context.Context) error {
		var fetched bool
		var info *storage.MessageFetchInfo
		var rawPath string
		var validity uint32
		var providerID string
		err := s.Routing().WithAccountForUser(ctx, owner, id, func(db *storage.DB) error {
			stored, err := db.GetMessageStorageInfoForUser(ctx, msgID, owner)
			if err != nil {
				return err
			}
			if stored == nil || stored.AccountID != id {
				return sql.ErrNoRows
			}
			rawPath = stored.RawPath
			if mode == bodyRepairCalendar {
				// Only the old parser's result qualifies; anything else is current.
				var legacy bool
				if err := db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages m WHERE m.id=? AND COALESCE(m.body_html_path,'')=''
 AND COALESCE(m.body_text_path,'')<>'' AND COALESCE(m.raw_path,'')<>'' AND NOT EXISTS(SELECT 1 FROM attachments a WHERE a.message_id=m.id))`, msgID).Scan(&legacy); err != nil {
					return err
				}
				fetched = !legacy
			} else if mode == bodyKeep {
				fetched = rawPath != ""
			} else {
				fetched = !force && db.IsBodyFetchedInternal(ctx, msgID)
			}
			if fetched {
				return nil
			}
			provider, err := db.GetMessageMutationInfoForUser(ctx, msgID, owner)
			if err != nil {
				return err
			}
			if provider == nil || provider.AccountID != id {
				return sql.ErrNoRows
			}
			if provider.AccountProvider == providers.ProviderGmail || provider.AccountProvider == providers.ProviderOutlook || provider.AccountProvider == providers.ProviderJMAP {
				providerID = provider.RemoteMessageID
				if providerID == "" {
					return errors.New("provider message identity is unavailable")
				}
				return nil
			}
			info, err = db.GetMessageFetchInfoForUser(ctx, msgID, owner)
			if err != nil {
				return err
			}
			if info == nil || info.AccountID != id {
				return sql.ErrNoRows
			}
			return db.Read().QueryRowContext(ctx, `SELECT COALESCE(uid_validity,0) FROM folders WHERE account_id=? AND remote_id=?`, id, info.FolderRemoteID).Scan(&validity)
		})
		if err != nil || fetched {
			return err
		}
		scope, err := s.snapshotAccount(ctx, owner, id, true)
		if err != nil {
			return err
		}
		var raw []byte
		if rawPath != "" && !force {
			raw, err = message.ReadSavedMessage(ctx, rawPath)
			if err != nil {
				return err
			}
		}
		if len(raw) == 0 && mode == bodyRepairCalendar {
			return nil // Repair only uses the saved original.
		}
		if len(raw) == 0 {
			raw, err = fetchOriginal(ctx, scope, providerID, info, validity)
			if err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		candidate, err := s.blobs.NewMessageVersion()
		if err != nil {
			return err
		}
		published := false
		defer func() {
			if !published {
				if err := candidate.DeleteMessage(id, msgID); err != nil {
					log.Printf("discard IMAP body candidate: %v", err)
				}
			}
		}()
		parsed, err := message.ParseMessage(ctx, bytes.NewReader(raw), candidate, id, msgID)
		if err != nil {
			return err
		}
		if mode == bodyRepairCalendar && !hasCalendarPart(parsed) {
			return nil
		}
		cache, err := prepareUserIMAPBody(ctx, candidate, id, msgID, parsed)
		cache.FetchInfo, cache.UIDValidity = info, validity
		if userIMAPProviderBody(scope.config.Provider) {
			cache.ProviderMessageID, cache.ProviderAccountID, cache.ProviderType = providerID, scope.config.ProviderAccountID, scope.config.Provider
		}
		if err != nil {
			return err
		}
		err = scope.call(ctx, func(db *storage.DB) error {
			if userIMAPProviderBody(scope.config.Provider) {
				return db.SaveMessageBodyCache(ctx, msgID, id, cache)
			}
			current, err := db.GetMessageFetchInfoForUser(ctx, msgID, owner)
			if err != nil {
				return err
			}
			if current == nil || *current != *info {
				return errors.New("message identity changed during body fetch")
			}
			var currentValidity uint32
			if err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(uid_validity,0) FROM folders WHERE account_id=? AND remote_id=?`, id, info.FolderRemoteID).Scan(&currentValidity); err != nil {
				return err
			}
			if currentValidity != validity {
				return errors.New("folder identity changed during body fetch")
			}
			return db.SaveMessageBodyCache(ctx, msgID, id, cache)
		})
		published = err == nil
		repaired = published && mode == bodyRepairCalendar
		return err
	})
	return repaired, err
}

// fetchOriginal downloads a message from its account's server as it was
// received: by providerID from Gmail, Outlook and JMAP, and by its folder and
// UID in info from IMAP, where validity tells a folder that was rebuilt.
func fetchOriginal(ctx context.Context, scope *userIMAPScope, providerID string, info *storage.MessageFetchInfo, validity uint32) ([]byte, error) {
	switch scope.config.Provider {
	case providers.ProviderOutlook:
		return fetchOutlookRaw(ctx, scope, providerID)
	case providers.ProviderGmail:
		return fetchGmailRaw(ctx, scope, providerID)
	case providers.ProviderJMAP:
		return FetchJMAPRawMessage(ctx, scope.config, scope.password, providerID)
	}
	if info == nil || validity == 0 || info.RemoteUID == 0 {
		return nil, errors.New("message has no verified IMAP body identity")
	}
	client, err := imap.DefaultPool.Get(ctx, scope.config, scope.password)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	return client.FetchBodyWithValidity(ctx, info.FolderRemoteID, info.RemoteUID, validity)
}

func hasCalendarPart(parsed *message.ParsedMessage) bool {
	if parsed == nil || parsed.ParseError != nil {
		return false
	}
	for _, attachment := range parsed.Attachments {
		if attachment.ContentType == "text/calendar" {
			return true
		}
	}
	return false
}
func prepareUserIMAPBody(ctx context.Context, blobs *store.BlobStore, id string, msgID int64, p *message.ParsedMessage) (storage.MessageBodyCache, error) {
	c := storage.MessageBodyCache{Parsed: p}
	var err error
	if p.TextBody != "" || len(p.HTMLBody) == 0 {
		c.TextPath, err = blobs.StoreBodyText(ctx, id, msgID, []byte(p.TextBody))
		if err != nil {
			return c, err
		}
	}
	cid := map[string]string{}
	for _, a := range p.Attachments {
		if a.Inline && a.ContentID != "" {
			cid[a.ContentID] = fmt.Sprintf("/api/inline-content/%d/%s", msgID, url.PathEscape(a.ContentID))
		}
	}
	if len(p.HTMLBody) > 0 {
		c.OriginalHTMLPath, err = blobs.StoreBodyOriginalHTML(ctx, id, msgID, p.HTMLBody)
		if err != nil {
			return c, err
		}
		c.HTMLPath, err = blobs.StoreBodyHTML(ctx, id, msgID, message.RewriteCIDReferences(message.SanitizeHTML(p.HTMLBody), cid))
		if err != nil {
			return c, err
		}
	}
	return c, nil
}

// Cleanup is invoked only after routing has drained active sessions. Queued jobs
// subsequently fail directory validation and cannot recreate account blobs.
func (s *UserIMAP) Cleanup(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	credentials := s.credentials
	s.mu.Unlock()
	if credentials != nil {
		if err := credentials.CleanupAccount(ctx, id); err != nil {
			return err
		}
	}
	// The sign-in is gone; Graph ends the subscription on its own.
	s.outlookSubs.dropAccount(id)
	return s.blobs.DeleteAccount(id)
}

// SetCredentials installs account-bound provider tokens and central credential
// cleanup before work starts.
func (s *UserIMAP) SetCredentials(credentials *mailauth.UserCredentials) error {
	if credentials == nil || credentials.Routing() != s.Routing() {
		return errors.New("mailbox credentials must use the same account router")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.credentials != nil || s.background || len(s.gates) != 0 || len(s.queued) != 0 || s.closing || s.ctx.Err() != nil {
		return errors.New("mailbox credentials must be configured once before IMAP work starts")
	}
	s.credentials = credentials
	return nil
}

func (s *UserIMAP) Accounts() *config.UserAccountStore { return s.accounts }
func (s *UserIMAP) Events() *EventBus                  { return s.events }

// userIMAPProviderBody reports whether an account's bodies come from its
// provider's API by message id rather than from an IMAP folder and UID.
func userIMAPProviderBody(provider string) bool {
	return provider == providers.ProviderGmail || provider == providers.ProviderOutlook || provider == providers.ProviderJMAP
}

// reportAllowlistRefusal shows the owner why an account the allowed mail
// lists no longer let in stopped syncing.
func (s *UserIMAP) reportAllowlistRefusal(ctx context.Context, owner, id string, refusal error) {
	err := s.accounts.WithAccountForUser(ctx, owner, id, func(_ *config.AccountStore, db *storage.DB) error {
		return db.MarkEmailSyncError(ctx, id, refusal.Error(), time.Now().UTC())
	})
	if err != nil {
		log.Printf("user IMAP allowed mail lists %s: %v", id, err)
		return
	}
	s.events.Publish(Event{Type: EventAccountSyncStatus, AccountID: id, UserID: owner,
		Payload: map[string]any{"status": "error", "error": refusal.Error()}})
}

// PrepareMessageBody saves a parsed message's text and HTML bodies in blobs,
// the way sync saves a fetched body, for SaveMessageBodyCache to publish.
func PrepareMessageBody(ctx context.Context, blobs *store.BlobStore, accountID string, msgID int64, p *message.ParsedMessage) (storage.MessageBodyCache, error) {
	return prepareUserIMAPBody(ctx, blobs, accountID, msgID, p)
}
