package imap

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

const (
	idleRefreshInterval         = 25 * time.Minute
	idleUnsupportedRetry        = 30 * time.Minute
	idleInitialReconnectBackoff = time.Second
	idleMaxReconnectBackoff     = 5 * time.Minute
)

// ErrSignInRequired, wrapped by a password source's error, says the account
// has to sign in again before it can be watched. The watch stops retrying
// soon, since only the person can fix it.
var ErrSignInRequired = errors.New("the account has to sign in again")

// IdleSignInRequiredReason explains a folder whose account has to sign in
// again before it can be watched.
const IdleSignInRequiredReason = "the account has to sign in again before this folder can be watched"

type IdleWatcherStatus struct {
	Healthy    bool
	ReasonCode string
	Reason     string
	RetryAt    time.Time
}

type idleRunError struct {
	code      string
	reason    string
	permanent bool
	err       error
}

func (e *idleRunError) Error() string {
	if e.err == nil {
		return e.reason
	}
	return e.err.Error()
}

func (e *idleRunError) Unwrap() error { return e.err }

type IdleWatcher struct {
	config     *models.AccountConfig
	password   string
	remoteName string
	onNotify   func()
	onStatus   func(IdleWatcherStatus)
	refreshIn  time.Duration
	connect    func(*models.AccountConfig, string, *imapclient.Options) (*imapclient.Client, error)
	// passwordFor, when set, supplies the credential for each connection, so
	// an OAuth access token that has expired is replaced before the next
	// attempt instead of failing every reconnect.
	passwordFor func(context.Context) (string, error)
	// role, when set, finds the folder by its special-use attribute when the
	// server doesn't know remoteName.
	role string

	// A watch with a mailbox limit shares the folders its mailbox may watch
	// with the other watches of that mailbox, by rank.
	limited    bool
	limitRank  int
	limitStore IdleLimitStore
	limits     *idleLimits

	mu     sync.Mutex
	client *imapclient.Client
	closed bool
}

func NewIdleWatcher(cfg *models.AccountConfig, password, remoteName string, onNotify func(), onStatus func(IdleWatcherStatus)) *IdleWatcher {
	if onNotify == nil {
		onNotify = func() {}
	}
	if onStatus == nil {
		onStatus = func(IdleWatcherStatus) {}
	}
	return &IdleWatcher{
		config:     cfg,
		password:   password,
		remoteName: remoteName,
		onNotify:   onNotify,
		onStatus:   onStatus,
		refreshIn:  idleRefreshInterval,
	}
}

// WithPasswordSource makes each connection ask for its credential instead of
// using the one the watch was made with. A failed lookup is a connection error,
// so the watch retries with backoff like any other.
func (w *IdleWatcher) WithPasswordSource(passwordFor func(context.Context) (string, error)) *IdleWatcher {
	w.passwordFor = passwordFor
	return w
}

// WithRole finds the folder by its role's special-use attribute when the
// server has no folder named as the watch says. A server may name a special
// folder differently from the provider's own API, such as "Sent" over IMAP
// for Outlook's "Sent Items". The Inbox and ordinary folders have no such
// attribute, so their role changes nothing.
func (w *IdleWatcher) WithRole(role string) *IdleWatcher {
	w.role = role
	return w
}

// WithMailboxLimit makes the watch one of its mailbox's, which may watch only
// as many folders as Gofer learned its server allows. A lower rank is watched
// first; the store keeps what was learned.
func (w *IdleWatcher) WithMailboxLimit(rank int, store IdleLimitStore) *IdleWatcher {
	w.limited = true
	w.limitRank = rank
	w.limitStore = store
	return w
}

func (w *IdleWatcher) Run(ctx context.Context) {
	backoff := idleInitialReconnectBackoff

	limits, member := w.joinMailbox(ctx)
	if member != nil {
		defer limits.leave(member)
	}

	for {
		if w.isClosed() {
			return
		}
		select {
		case <-ctx.Done():
			return
		default:
		}
		if member != nil && !w.waitForRoom(ctx, limits, member) {
			return
		}

		becameHealthy := false
		err := w.run(ctx, limits, member, func() {
			becameHealthy = true
			w.onStatus(IdleWatcherStatus{Healthy: true})
		})
		if ctx.Err() != nil || w.isClosed() {
			return
		}
		if errors.Is(err, errIdleSlotLost) {
			log.Printf("idle %s: %v", w.remoteName, err)
			w.closeConnection()
			continue
		}
		if member != nil && isConnectionRefusal(err) {
			limits.refused(member)
		}
		if becameHealthy {
			backoff = idleInitialReconnectBackoff
		}
		retryIn := backoff
		status := idleStatusForError(err)
		var cooldown *LoginCooldownError
		if runErr, ok := err.(*idleRunError); ok && runErr.permanent {
			retryIn = idleUnsupportedRetry
		} else if errors.As(err, &cooldown) {
			// Logins to this mailbox are on hold: retrying sooner would only
			// be refused here, so wake when the hold ends.
			retryIn = max(time.Until(cooldown.Until), idleInitialReconnectBackoff)
			status.RetryAt = time.Now().Add(retryIn)
		} else {
			status.RetryAt = time.Now().Add(retryIn)
		}
		w.onStatus(status)
		log.Printf("idle %s: %v (reconnecting in %v)", w.remoteName, err, retryIn)

		w.closeConnection()

		timer := time.NewTimer(retryIn)
		select {
		case <-ctx.Done():
			stopIdleTimer(timer)
			return
		case <-timer.C:
		}

		if retryIn != idleUnsupportedRetry && backoff < idleMaxReconnectBackoff {
			backoff *= 2
			if backoff > idleMaxReconnectBackoff {
				backoff = idleMaxReconnectBackoff
			}
		}
	}
}

// joinMailbox adds a limited watch to its mailbox, with what the store
// learned before.
func (w *IdleWatcher) joinMailbox(ctx context.Context) (*idleLimits, *idleMember) {
	if !w.limited || w.config == nil {
		return nil, nil
	}
	limits := w.limits
	if limits == nil {
		limits = defaultIdleLimits
	}
	var learned models.IdleConnectionLimit
	var found bool
	if w.limitStore != nil {
		loadCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		var err error
		learned, found, err = w.limitStore.LoadIdleLimit(loadCtx)
		cancel()
		if err != nil {
			log.Printf("idle %s: load learned real-time limit: %v", w.remoteName, err)
		}
	}
	return limits, limits.join(loginCooldownKey(w.config), w.limitRank, w.limitStore, learned, found)
}

// IdleMailboxLimitReason explains a folder waiting for its mailbox's
// real-time limit; %d is the limit.
const IdleMailboxLimitReason = "this account already has as many folders under IMAP IDLE as its mail server has allowed (%d)"

// waitForRoom waits until the watch may hold a connection. It reports false
// when the watch ended meanwhile.
func (w *IdleWatcher) waitForRoom(ctx context.Context, limits *idleLimits, member *idleMember) bool {
	reported := 0
	for {
		admitted, limit, changed := limits.admit(member)
		if admitted {
			return true
		}
		if limit != reported {
			reported = limit
			w.onStatus(IdleWatcherStatus{ReasonCode: "mailbox_limit", Reason: fmt.Sprintf(IdleMailboxLimitReason, limit)})
		}
		timer := time.NewTimer(idleWaitRecheck)
		select {
		case <-ctx.Done():
			stopIdleTimer(timer)
			return false
		case <-changed:
		case <-timer.C:
		}
		stopIdleTimer(timer)
		if w.isClosed() {
			return false
		}
	}
}

func idleStatusForError(err error) IdleWatcherStatus {
	status := IdleWatcherStatus{
		ReasonCode: "connection_error",
		Reason:     "the IDLE connection failed",
	}
	if runErr, ok := err.(*idleRunError); ok {
		status.ReasonCode = runErr.code
		status.Reason = runErr.reason
	}
	if errors.Is(err, ErrLoginRateLimited) {
		status.ReasonCode = "login_limited"
		status.Reason = LoginCooldownMessage
	}
	return status
}

func (w *IdleWatcher) run(ctx context.Context, limits *idleLimits, member *idleMember, onHealthy func()) error {
	// lost is closed when another folder of the mailbox takes this watch's
	// place; it never is for a watch without a mailbox limit.
	var lost <-chan struct{}
	if member != nil {
		admitted, _, changed := limits.admit(member)
		if !admitted {
			return errIdleSlotLost
		}
		lost = changed
		limits.activate(member, true)
		defer limits.activate(member, false)
		defer limits.connected(member, false)
		healthy := onHealthy
		onHealthy = func() {
			limits.connected(member, true)
			healthy()
		}
	}
	notifyCh := make(chan struct{}, 1)
	notify := func() {
		select {
		case notifyCh <- struct{}{}:
		default:
		}
	}

	options := &imapclient.Options{
		UnilateralDataHandler: newIdleUnilateralDataHandler(notify),
	}

	connect := w.connect
	if connect == nil {
		connect = func(cfg *models.AccountConfig, password string, options *imapclient.Options) (*imapclient.Client, error) {
			return connectWithContext(ctx, cfg, password, options)
		}
	}
	password := w.password
	if w.passwordFor != nil {
		fresh, err := w.passwordFor(ctx)
		if errors.Is(err, ErrSignInRequired) {
			return &idleRunError{code: "sign_in_required", reason: IdleSignInRequiredReason, permanent: true, err: fmt.Errorf("sign-in: %w", err)}
		}
		if err != nil {
			return &idleRunError{code: "connection_error", reason: "the IDLE connection could not be established", err: fmt.Errorf("sign-in: %w", err)}
		}
		password = fresh
	}
	c, err := connect(w.config, password, options)
	if err != nil {
		return &idleRunError{code: "connection_error", reason: "the IDLE connection could not be established", err: fmt.Errorf("connect: %w", err)}
	}

	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer stop()
	defer c.Close()
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		c.Close()
		return context.Canceled
	}
	w.client = c
	w.mu.Unlock()
	if !c.Caps().Has(imap.CapIdle) {
		return &idleRunError{code: "idle_unsupported", reason: "the server does not advertise IMAP IDLE", permanent: true}
	}

	mailbox := w.remoteName
	_, err = c.Select(mailbox, nil).Wait()
	if err != nil && w.role != "" {
		if found := specialUseMailbox(c, w.role); found != "" && found != mailbox {
			mailbox = found
			_, err = c.Select(mailbox, nil).Wait()
		}
	}
	if err != nil {
		return &idleRunError{code: "select_error", reason: "the folder could not be selected for IDLE", err: fmt.Errorf("select %s: %w", mailbox, err)}
	}

	log.Printf("idle: watching %s", mailbox)

	for {
		idleCmd, err := c.Idle()
		if err != nil {
			return &idleRunError{code: "idle_error", reason: "the server rejected the IDLE command", err: fmt.Errorf("idle start: %w", err)}
		}
		onHealthy()
		refreshIn := w.refreshIn
		if refreshIn <= 0 {
			refreshIn = idleRefreshInterval
		}
		refresh := time.NewTimer(refreshIn)

		select {
		case <-ctx.Done():
			stopIdleTimer(refresh)
			idleCmd.Close()
			return ctx.Err()
		case <-notifyCh:
			stopIdleTimer(refresh)
			idleCmd.Close()
			log.Printf("idle: notification received for %s", w.remoteName)
			w.onNotify()
			select {
			case <-notifyCh:
			default:
			}
		case <-refresh.C:
			idleCmd.Close()
			log.Printf("idle: refreshed %s after %v", w.remoteName, refreshIn)
		case <-c.Closed():
			stopIdleTimer(refresh)
			idleCmd.Close()
			return &idleRunError{code: "connection_lost", reason: "the IDLE connection was closed", err: fmt.Errorf("connection closed")}
		case <-lost:
			stopIdleTimer(refresh)
			idleCmd.Close()
			return errIdleSlotLost
		}
	}
}

// specialUseMailbox is the name of the folder whose special-use attribute
// gives it role, or "" when the server lists none. For the archive role, a
// folder marked \All stands in when none is marked \Archive: Gmail marks its
// All Mail that way, and Gofer gives All Mail the archive role.
func specialUseMailbox(c *imapclient.Client, role string) string {
	var options *imap.ListOptions
	if caps := c.Caps(); caps != nil && caps.Has(imap.CapSpecialUse) {
		// A server may leave the attributes out unless they are asked for.
		options = &imap.ListOptions{ReturnSpecialUse: true}
	}
	mailboxes, err := c.List("", "*", options).Collect()
	if err != nil {
		return ""
	}
	allMail := ""
	for _, mailbox := range mailboxes {
		if specialUseRole(mailbox.Attrs) == role {
			return mailbox.Mailbox
		}
		if role == "archive" && allMail == "" && slices.Contains(mailbox.Attrs, imap.MailboxAttrAll) {
			allMail = mailbox.Mailbox
		}
	}
	return allMail
}

func stopIdleTimer(timer *time.Timer) {
	if timer == nil || timer.Stop() {
		return
	}
	select {
	case <-timer.C:
	default:
	}
}

func newIdleUnilateralDataHandler(notify func()) *imapclient.UnilateralDataHandler {
	if notify == nil {
		notify = func() {}
	}
	return &imapclient.UnilateralDataHandler{
		Expunge: func(seqNum uint32) {
			notify()
		},
		Mailbox: func(data *imapclient.UnilateralDataMailbox) {
			if data != nil && data.NumMessages != nil {
				notify()
			}
		},
		Fetch: func(msg *imapclient.FetchMessageData) {
			if idleFetchHasFlagUpdate(msg) {
				notify()
			}
		},
	}
}

type idleFetchItemReader interface {
	Next() imapclient.FetchItemData
}

func idleFetchHasFlagUpdate(msg idleFetchItemReader) bool {
	if msg == nil {
		return false
	}
	hasFlags := false
	for {
		item := msg.Next()
		if item == nil {
			return hasFlags
		}
		if _, ok := item.(imapclient.FetchItemDataFlags); ok {
			hasFlags = true
		}
	}
}

func (w *IdleWatcher) closeConnection() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.client != nil {
		w.client.Close()
		w.client = nil
	}
}

func (w *IdleWatcher) isClosed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.closed
}

func (w *IdleWatcher) Close() {
	w.mu.Lock()
	w.closed = true
	client := w.client
	w.client = nil
	w.mu.Unlock()
	if client != nil {
		client.Close()
	}
}
