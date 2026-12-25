package mail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providerquota"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// An account whose level keeps mail ahead of time (models.KeepContent) has its
// mail downloaded in the background, newest first, and saved as opening a
// message saves it. A run goes until everything the level keeps is on disk,
// or the server keeps failing; it starts after each sync of the account and
// when its level changes, and picks up from what is still missing.
//
// What a run downloads is listed as downloaded ahead until the person opens
// it. Before downloading, a run removes the listed content the level no
// longer keeps: older than its window, in a folder that doesn't keep mail,
// or all of it once the level is back to "when opened". What people open
// themselves stays for as long as they chose (models.KeepOpened), and a run
// removes what they haven't opened for longer than that.

const (
	// keptContentWorkers bounds the accounts downloading at once across all
	// users. Each downloads one message at a time, so the reader always has
	// most of the interactive slots.
	keptContentWorkers = 2
	// keptContentQueueSize bounds the accounts waiting for a worker; an
	// account left out is asked for again after its next sync.
	keptContentQueueSize = 1024
	// keptContentBatch is how many messages a run asks for at a time.
	keptContentBatch = 50
	// keptContentFailuresInARow ends a run after this many temporary
	// failures in a row: the server is likely down, and the next sync starts
	// a new run.
	keptContentFailuresInARow = 5
	// removeOpenedEvery is how often the runs that follow syncs look for
	// mail that wasn't opened for a while.
	removeOpenedEvery = time.Hour
	// keptContentRetryLater is when a message that can't be downloaded as it
	// is, being too big or gone from the server, is tried again.
	keptContentRetryLater = 7 * 24 * time.Hour
	// keptContentFirstRetry is the wait after a first temporary failure; it
	// doubles with each failure, up to keptContentLastRetry.
	keptContentFirstRetry = 15 * time.Minute
	keptContentLastRetry  = 24 * time.Hour
)

// EventKeptContent tells how downloading an account's mail to keep it is
// going. Current and Total are the messages kept and wanted; the payload has
// the bytes, the messages too big and failed, whether the run is still going,
// and whether it stopped early after failures in a row.
const EventKeptContent EventType = "kept-content"

// EventKeptContentDone tells the owner's pages, once, that the runs they
// asked for, from the Keep mail dialog or a folder's switch, have ended. The
// payload names the account and says how it went: kept and wanted messages
// when the level keeps mail ahead, and whether the run stopped after
// failures in a row or failed.
const EventKeptContentDone EventType = "kept-content-done"

// KeptContentSource is what keeping mail needs from the rest of Gofer, which
// differs between one shared database and a database for each person.
type KeptContentSource struct {
	// WithAccount runs work with the database that holds one of owner's
	// accounts. An account that isn't theirs, or is being deleted, is an
	// error.
	WithAccount func(ctx context.Context, owner, accountID string, work func(*storage.DB) error) error
	// Limits are how much of their mail owner may keep, from their policies.
	Limits func(ctx context.Context, owner string) (policy.KeepContentLimits, error)
	// Download saves a message of one of owner's accounts with its original,
	// downloading it unless its original is saved already. ctx sets the size
	// limit (message.WithDownloadLimit).
	Download func(ctx context.Context, owner, accountID string, msgID int64) error
	Events   *EventBus
}

// ContentKeeper keeps accounts' mail on this server as their levels say. It
// answers what is kept and changes the levels at any time; it downloads in
// the background only once StartKeptContent is called.
type ContentKeeper struct {
	ctx    context.Context
	source KeptContentSource
	// runs hears about runs that download mail.
	runs    atomic.Pointer[KeptContentRunReporter]
	workers sync.WaitGroup
	mu      sync.Mutex
	kept    *keptContentState
}

// NewContentKeeper returns a keeper whose work ends with ctx.
func NewContentKeeper(ctx context.Context, source KeptContentSource) *ContentKeeper {
	return &ContentKeeper{ctx: ctx, source: source}
}

type keptContentKey struct{ owner, account string }

type keptContentState struct {
	queued  map[keptContentKey]bool
	running map[keptContentKey]bool
	again   map[keptContentKey]bool
	// asked marks accounts whose runs the person asked for; the last of
	// them publishes EventKeptContentDone.
	asked map[keptContentKey]bool
	// overLimit marks accounts whose next run also downloads the mail over
	// the size limit, once.
	overLimit map[keptContentKey]bool
	// removeOpened marks accounts whose next run also removes the mail not
	// opened for a while, and openedRemovedAt is when a run last did.
	removeOpened    map[keptContentKey]bool
	openedRemovedAt map[keptContentKey]time.Time
	queue           chan keptContentKey
}

// KeptContentResult is what one run downloaded and removed.
type KeptContentResult struct {
	// Level is the account's level when the run started.
	Level                       models.KeepContent
	Downloaded, Failed, Removed int
	// Stopped is set when the run ended early after failures in a row.
	Stopped  bool
	Progress storage.KeptContentProgress
}

// StartKeptContent starts the background downloads, once: later calls do
// nothing.
func (k *ContentKeeper) StartKeptContent() {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.kept != nil {
		return
	}
	k.kept = &keptContentState{
		queued:    make(map[keptContentKey]bool),
		running:   make(map[keptContentKey]bool),
		again:     make(map[keptContentKey]bool),
		asked:     make(map[keptContentKey]bool),
		overLimit: make(map[keptContentKey]bool),

		removeOpened:    make(map[keptContentKey]bool),
		openedRemovedAt: make(map[keptContentKey]time.Time),
		queue:           make(chan keptContentKey, keptContentQueueSize),
	}
	for range keptContentWorkers {
		k.workers.Add(1)
		go k.keptContentWorker(k.kept)
	}
}

// waitKeptContent waits for the background downloads to end, after ctx has.
func (k *ContentKeeper) waitKeptContent() {
	if k != nil {
		k.workers.Wait()
	}
}

// RequestKeptContent asks for an account's mail to be downloaded to keep it,
// when its level says so. It returns at once; the work happens in the
// background, after any run already going for the account. Before
// StartKeptContent it does nothing.
func (k *ContentKeeper) RequestKeptContent(owner, accountID string) {
	k.requestKeptContent(owner, accountID, keptContentRequest{})
}

// RequestKeptContentForUser is RequestKeptContent for a run the person asked
// for. When it ends, with any run asked for while it went, their pages get
// one EventKeptContentDone.
func (k *ContentKeeper) RequestKeptContentForUser(owner, accountID string) {
	k.requestKeptContent(owner, accountID, keptContentRequest{asked: true, removeOpened: true})
}

// DownloadKeptContentOverLimit asks for one run that also downloads the
// account's mail its level keeps but that is over the size limit, as if each
// message were opened. Mail over the limit that comes later waits to be
// asked for again. What it downloads is removed again, like the rest, once
// the level no longer keeps it. An unknown account, or one that keeps only
// what is opened, is sql.ErrNoRows; ErrKeepContentOverLimitOff when the
// owner's policies don't allow it.
func (k *ContentKeeper) DownloadKeptContentOverLimit(ctx context.Context, owner, accountID string) error {
	level, limits, err := k.KeepLevel(ctx, owner, accountID)
	if err != nil {
		return err
	}
	if !level.KeepsAhead() {
		return sql.ErrNoRows
	}
	if !limits.OverLimit {
		return ErrKeepContentOverLimitOff
	}
	k.requestKeptContent(owner, accountID, keptContentRequest{asked: true, overLimit: true})
	return nil
}

// keptContentRequest is what the run asked for does besides the usual, as
// the marks of keptContentState with the same names say.
type keptContentRequest struct {
	asked, overLimit, removeOpened bool
}

func (k *ContentKeeper) requestKeptContent(owner, accountID string, request keptContentRequest) {
	key := keptContentKey{owner: owner, account: accountID}
	k.mu.Lock()
	defer k.mu.Unlock()
	kept := k.kept
	if kept == nil || k.ctx.Err() != nil || owner == "" || accountID == "" {
		return
	}
	mark := func() {
		kept.asked[key] = kept.asked[key] || request.asked
		kept.overLimit[key] = kept.overLimit[key] || request.overLimit
		kept.removeOpened[key] = kept.removeOpened[key] || request.removeOpened
	}
	if kept.running[key] {
		kept.again[key] = true
		mark()
		return
	}
	if kept.queued[key] {
		mark()
		return
	}
	select {
	case kept.queue <- key:
		kept.queued[key] = true
		mark()
	default:
		// Full: the account's next sync asks again.
	}
}

func (k *ContentKeeper) keptContentWorker(kept *keptContentState) {
	defer k.workers.Done()
	for {
		var key keptContentKey
		select {
		case <-k.ctx.Done():
			return
		case key = <-kept.queue:
		}
		for {
			k.mu.Lock()
			delete(kept.queued, key)
			kept.running[key] = true
			options := keptContentOptions{overLimit: kept.overLimit[key]}
			delete(kept.overLimit, key)
			// A run follows every sync, and looking for mail not opened for
			// a while reads the whole account.
			started := time.Now()
			options.removeOpened = kept.removeOpened[key] || started.Sub(kept.openedRemovedAt[key]) >= removeOpenedEvery
			delete(kept.removeOpened, key)
			if options.removeOpened {
				kept.openedRemovedAt[key] = started
			}
			k.mu.Unlock()
			result, err := k.keepContent(k.ctx, key.owner, key.account, options)
			if err != nil && k.ctx.Err() == nil {
				log.Printf("keep mail %s: %v", key.account, err)
			}
			k.mu.Lock()
			delete(kept.running, key)
			again := kept.again[key]
			delete(kept.again, key)
			asked := false
			if !again {
				asked = kept.asked[key]
				delete(kept.asked, key)
			}
			k.mu.Unlock()
			if k.ctx.Err() != nil {
				break
			}
			if asked {
				k.publishKeptContentDone(key.owner, key.account, result, err)
			}
			if !again {
				break
			}
		}
	}
}

// KeepContent removes from disk what an account no longer keeps, then
// downloads what its level keeps and isn't on disk yet, newest first, and
// returns when everything up to the size limit is, when failures in a row
// suggest the server is down, or when ctx ends. An account that keeps mail
// only when opened, or that the person paused, downloads nothing; the sync
// after it is resumed goes on. One message failing is remembered and
// tried again later; it doesn't stop the run.
func (k *ContentKeeper) KeepContent(ctx context.Context, owner, accountID string) (KeptContentResult, error) {
	return k.keepContent(ctx, owner, accountID, keptContentOptions{removeOpened: true})
}

// keptContentOptions is what one run does besides removing what the level no
// longer keeps and downloading what it does.
type keptContentOptions struct {
	// overLimit downloads mail over the size limit too.
	overLimit bool
	// removeOpened removes the mail not opened for longer than the account
	// keeps it.
	removeOpened bool
}

// KeptContentRunReporter is told when a keep-mail run starts downloading
// an account's mail, and returns how to report its progress, as messages
// kept of those the level keeps, and its end: nil when it finished, ctx's
// error when it was stopped, or what failed.
type KeptContentRunReporter func(owner, accountID string) (progress func(kept, wanted int), finish func(error))

// OnKeptContentRun sets what hears about runs that download mail. Runs
// with nothing to download aren't reported: one follows every sync.
func (k *ContentKeeper) OnKeptContentRun(report KeptContentRunReporter) {
	k.runs.Store(&report)
}

// keptContentRun reports one run, once it has mail to download.
type keptContentRun struct {
	report         *KeptContentRunReporter
	owner, account string
	started        bool
	progress       func(kept, wanted int)
	finish         func(error)
}

func (r *keptContentRun) downloading() {
	if r.report == nil || *r.report == nil || r.started {
		return
	}
	r.started = true
	r.progress, r.finish = (*r.report)(r.owner, r.account)
}

func (r *keptContentRun) at(p storage.KeptContentProgress) {
	if r.progress != nil {
		r.progress(p.Kept, p.Wanted)
	}
}

func (r *keptContentRun) end(err error) {
	if r.finish != nil {
		r.finish(err)
	}
}

// keepContent is KeepContent with options.
func (k *ContentKeeper) keepContent(ctx context.Context, owner, accountID string, options keptContentOptions) (KeptContentResult, error) {
	run := &keptContentRun{report: k.runs.Load(), owner: owner, account: accountID}
	result, err := k.keepContentRun(ctx, owner, accountID, options, run)
	run.end(err)
	return result, err
}

func (k *ContentKeeper) keepContentRun(ctx context.Context, owner, accountID string, options keptContentOptions, run *keptContentRun) (KeptContentResult, error) {
	var result KeptContentResult
	level, limits, err := k.KeepLevel(ctx, owner, accountID)
	if err != nil {
		return result, fmt.Errorf("read how much mail to keep: %w", err)
	}
	result.Level = level
	if result.Removed, err = k.removeKeptAhead(ctx, owner, accountID, level); err != nil {
		return result, err
	}
	if options.removeOpened {
		removed, err := k.removeOpened(ctx, owner, accountID, level, limits.MaxMessageBytes)
		result.Removed += removed
		if err != nil {
			return result, err
		}
	}
	if !level.KeepsAhead() {
		return result, nil
	}
	maxBytes := limits.MaxMessageBytes
	// The run's own limit: none, past the usual one, when asked to download
	// what is over it and the policies still allow it; progress still
	// counts against the usual one.
	runMaxBytes := maxBytes
	if options.overLimit && limits.OverLimit {
		runMaxBytes = 0
	}
	inARow := 0
	// A message is tried once per run, so one that downloads without
	// leaving its original on disk can't keep the run going.
	tried := make(map[int64]bool)
	started := time.Now()
	for ctx.Err() == nil && k.ctx.Err() == nil {
		now := time.Now()
		var batch []int64
		err := k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
			paused, err := db.AccountSyncPaused(ctx, accountID)
			if err != nil || paused {
				return err
			}
			batch, err = db.MessagesToKeep(ctx, accountID, level.Since(now), runMaxBytes, now, keptContentBatch)
			return err
		})
		if err != nil {
			return result, err
		}
		fresh := batch[:0]
		for _, id := range batch {
			if !tried[id] {
				fresh = append(fresh, id)
			}
		}
		if len(fresh) == 0 {
			break
		}
		run.downloading()
		for _, id := range fresh {
			if ctx.Err() != nil || k.ctx.Err() != nil {
				break
			}
			tried[id] = true
			err := k.keepBody(ctx, owner, accountID, id, runMaxBytes)
			if err == nil {
				result.Downloaded++
				inARow = 0
				if err := k.keptContentDownloaded(ctx, owner, accountID, id); err != nil {
					return result, err
				}
				continue
			}
			if ctx.Err() != nil || k.ctx.Err() != nil {
				break
			}
			result.Failed++
			retry, temporary := keptContentRetry(err)
			if temporary {
				inARow++
			} else {
				inARow = 0
			}
			if err := k.recordKeptContentFailure(ctx, owner, accountID, id, err, retry); err != nil {
				return result, err
			}
			if inARow >= keptContentFailuresInARow {
				result.Stopped = true
				break
			}
		}
		if err := k.publishKeptContent(ctx, owner, accountID, level, maxBytes, &result, true); err != nil {
			return result, err
		}
		run.at(result.Progress)
		log.Printf("keep mail %s: %d/%d", accountID, result.Progress.Kept, result.Progress.Wanted)
		if result.Stopped {
			break
		}
	}
	if ctx.Err() != nil || k.ctx.Err() != nil {
		return result, errors.Join(ctx.Err(), k.ctx.Err())
	}
	if err := k.publishKeptContent(ctx, owner, accountID, level, maxBytes, &result, false); err != nil {
		return result, err
	}
	if result.Downloaded > 0 || result.Failed > 0 {
		log.Printf("keep mail %s: %d downloaded, %d failed, done in %s", accountID, result.Downloaded, result.Failed, time.Since(started).Round(time.Second))
	}
	return result, nil
}

// ErrKeepContentNotAllowed is a level more than the owner's policies let
// them keep.
var ErrKeepContentNotAllowed = errors.New("keeping this much mail isn't allowed")

// ErrKeepContentOverLimitOff is a download of mail over the size limit that
// the owner's policies don't allow.
var ErrKeepContentOverLimitOff = errors.New("downloading mail over the size limit isn't allowed")

// KeepContentLimits are how much of their mail owner may keep on this
// server, from their policies.
func (k *ContentKeeper) KeepContentLimits(ctx context.Context, owner string) (policy.KeepContentLimits, error) {
	return k.source.Limits(ctx, owner)
}

// KeepLevel is how much of an account's mail is kept: the level its owner
// chose, or less when their policies allow less, with those limits. An
// unknown account is sql.ErrNoRows.
func (k *ContentKeeper) KeepLevel(ctx context.Context, owner, accountID string) (models.KeepContent, policy.KeepContentLimits, error) {
	var chosen models.KeepContent
	err := k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		var err error
		chosen, err = db.AccountKeepContent(ctx, owner, accountID)
		return err
	})
	if err != nil {
		return chosen, policy.KeepContentLimits{}, err
	}
	limits, err := k.KeepContentLimits(ctx, owner)
	if err != nil {
		return chosen, limits, err
	}
	return limits.Level(chosen), limits, nil
}

// keepBody downloads one message to keep it, behind the reader.
func (k *ContentKeeper) keepBody(ctx context.Context, owner, accountID string, msgID, maxBytes int64) error {
	ctx = providerquota.Background(ctx)
	ctx = message.WithDownloadLimit(ctx, maxBytes)
	return k.source.Download(ctx, owner, accountID, msgID)
}

// keptContentRetry is when a message that failed is tried again, and whether
// the failure is likely to pass: a message too big, or one the server no
// longer has, waits a week; anything else waits longer each time.
func keptContentRetry(err error) (func(int) time.Time, bool) {
	now := time.Now()
	var tooLarge *message.TooLargeError
	status, api := providerAPIStatus(err)
	if errors.As(err, &tooLarge) || errors.Is(err, sql.ErrNoRows) || (api && (status == http.StatusNotFound || status == http.StatusGone)) {
		return func(int) time.Time { return now.Add(keptContentRetryLater) }, false
	}
	return func(attempts int) time.Time {
		wait := keptContentFirstRetry
		for i := 1; i < attempts && wait < keptContentLastRetry; i++ {
			wait *= 2
		}
		return now.Add(min(wait, keptContentLastRetry))
	}, true
}

// MailServerUnreachable reports whether err means the mail server couldn't
// be reached, or answered that it can't serve now: a failed or broken
// connection, a timeout, or a 5xx answer from Gmail, Outlook or a JMAP
// server. A refusal, such as a message the server no longer has, is not.
func MailServerUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var netErr net.Error
	var jmapErr *jmap.HTTPError
	if status, api := providerAPIStatus(err); api {
		return status >= 500
	}
	switch {
	case errors.As(err, &jmapErr):
		return jmapErr.StatusCode >= 500
	case errors.As(err, &netErr), errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ECONNRESET),
		errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return true
	}
	return false
}

// KeepsMessageAhead reports whether an account's level keeps a message on
// disk before it is opened: in its period, in a folder that keeps mail, and
// within the size limit. It is false for an account that keeps only what is
// opened. An unknown account is sql.ErrNoRows.
func (k *ContentKeeper) KeepsMessageAhead(ctx context.Context, owner, accountID string, msgID int64) (bool, error) {
	level, limits, err := k.KeepLevel(ctx, owner, accountID)
	if err != nil || !level.KeepsAhead() {
		return false, err
	}
	keeps := false
	err = k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		var err error
		keeps, err = db.KeepContentWantsMessage(ctx, accountID, msgID, level.Since(time.Now()), limits.MaxMessageBytes)
		return err
	})
	return keeps, err
}

func (k *ContentKeeper) recordKeptContentFailure(ctx context.Context, owner, accountID string, msgID int64, failure error, retry func(int) time.Time) error {
	return k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		return db.RecordKeptContentFailure(ctx, accountID, msgID, failure.Error(), retry)
	})
}

// keptContentDownloaded forgets a downloaded message's failures and, unless
// the person opened it, lists it as downloaded ahead.
func (k *ContentKeeper) keptContentDownloaded(ctx context.Context, owner, accountID string, msgID int64) error {
	return k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		if err := db.ForgetKeptContentFailure(ctx, msgID); err != nil {
			return err
		}
		return db.MarkKeptAhead(ctx, accountID, msgID)
	})
}

// Prefetched tells the keeper that a message was downloaded because the
// person may open it next. When the account's level keeps it, it counts as
// downloaded ahead: the keeper would have downloaded it too, and it goes
// again once the level no longer keeps it.
func (k *ContentKeeper) Prefetched(ctx context.Context, owner, accountID string, msgID int64) error {
	keeps, err := k.KeepsMessageAhead(ctx, owner, accountID, msgID)
	if err != nil || !keeps {
		return err
	}
	return k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		return db.MarkKeptAhead(ctx, accountID, msgID)
	})
}

// removeKeptAhead removes the content Gofer downloaded on its own that the
// level no longer keeps, in batches, and returns how many messages it
// changed.
func (k *ContentKeeper) removeKeptAhead(ctx context.Context, owner, accountID string, level models.KeepContent) (int, error) {
	return k.removeInBatches(ctx, owner, accountID, "no longer kept", func(db *storage.DB) (int, error) {
		ids, err := db.KeptAheadToRemove(ctx, accountID, level, time.Now(), keptContentBatch)
		if err != nil || len(ids) == 0 {
			return 0, err
		}
		return db.RemoveKeptAheadContent(ctx, accountID, ids)
	})
}

// removeOpened removes the content of the mail the person hasn't opened for
// longer than the account keeps it, unless its level, up to maxBytes a
// message, keeps it anyway. Content that was saved without them opening it
// counts from when it was first noticed here. It returns how many messages
// it changed: none for an account that always keeps opened mail.
func (k *ContentKeeper) removeOpened(ctx context.Context, owner, accountID string, level models.KeepContent, maxBytes int64) (int, error) {
	now := time.Now()
	var opened models.KeepOpened
	err := k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		var err error
		if opened, err = db.AccountKeepOpened(ctx, owner, accountID); err != nil || opened == models.KeepOpenedAlways {
			return err
		}
		return db.DateFoundContent(ctx, accountID, now)
	})
	if err != nil {
		return 0, fmt.Errorf("remove opened mail: %w", err)
	}
	if opened == models.KeepOpenedAlways {
		return 0, nil
	}
	which := storage.OpenedToRemove{Before: opened.Before(now), Level: level, Since: level.Since(now), MaxBytes: maxBytes}
	return k.removeInBatches(ctx, owner, accountID, fmt.Sprintf("not opened for %d days", opened.Days()), func(db *storage.DB) (int, error) {
		return db.RemoveOpenedContent(ctx, accountID, which, keptContentBatch)
	})
}

// removeInBatches calls remove until it changes no more messages of an
// account, logging how many it has with why, and returns their number.
func (k *ContentKeeper) removeInBatches(ctx context.Context, owner, accountID, why string, remove func(*storage.DB) (int, error)) (int, error) {
	removed := 0
	started := time.Now()
	for ctx.Err() == nil && k.ctx.Err() == nil {
		var changed int
		err := k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
			var err error
			changed, err = remove(db)
			return err
		})
		if err != nil {
			return removed, fmt.Errorf("remove kept mail: %w", err)
		}
		if changed == 0 {
			break
		}
		removed += changed
		log.Printf("keep mail %s: removed %d %s", accountID, removed, why)
	}
	if removed > 0 {
		log.Printf("keep mail %s: removed %d %s, done in %s", accountID, removed, why, time.Since(started).Round(time.Second))
	}
	return removed, nil
}

// publishKeptContent counts how far the account has come into result and
// tells the owner's pages; running is false once the run has ended.
func (k *ContentKeeper) publishKeptContent(ctx context.Context, owner, accountID string, level models.KeepContent, maxBytes int64, result *KeptContentResult, running bool) error {
	err := k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		var err error
		result.Progress, err = db.KeptContentProgress(ctx, accountID, level.Since(time.Now()), maxBytes)
		return err
	})
	if err != nil {
		return err
	}
	if k.source.Events == nil {
		return nil
	}
	p := result.Progress
	k.source.Events.Publish(Event{Type: EventKeptContent, UserID: owner, AccountID: accountID, Current: p.Kept, Total: p.Wanted, Payload: map[string]any{
		"kept_bytes": p.KeptBytes, "wanted_bytes": p.WantedBytes, "too_big": p.TooBig, "failed": p.Failed,
		"running": running, "stopped": result.Stopped,
	}})
	return nil
}

// publishKeptContentDone tells the owner's pages how the runs they asked for
// went, naming the account as they see it.
func (k *ContentKeeper) publishKeptContentDone(owner, accountID string, result KeptContentResult, runErr error) {
	if k.source.Events == nil {
		return
	}
	var name string
	err := k.source.WithAccount(k.ctx, owner, accountID, func(db *storage.DB) error {
		return db.Read().QueryRowContext(k.ctx, `SELECT CASE WHEN display_name <> '' THEN display_name ELSE email_address END FROM accounts WHERE id = ?`, accountID).Scan(&name)
	})
	if err != nil {
		// The account is gone; nobody is waiting for it.
		return
	}
	p := result.Progress
	k.source.Events.Publish(Event{Type: EventKeptContentDone, UserID: owner, AccountID: accountID, Payload: map[string]any{
		"account_name": name, "keeps_ahead": result.Level.KeepsAhead(),
		"kept": p.Kept, "wanted": p.Wanted, "removed": result.Removed,
		"stopped": result.Stopped, "failed": runErr != nil,
	}})
}

// KeptContentRunning reports whether keeping an account's mail is running or
// waiting to run.
func (k *ContentKeeper) KeptContentRunning(owner, accountID string) bool {
	key := keptContentKey{owner: owner, account: accountID}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.kept != nil && (k.kept.running[key] || k.kept.queued[key])
}

// KeptContentStatus is what the Keep mail dialog shows of an account.
type KeptContentStatus struct {
	// Level is how much is kept: the level chosen, within Limits.
	Level models.KeepContent
	// Opened is how long mail stays after it was last opened.
	Opened models.KeepOpened
	// Limits are how much the owner's policies let them keep.
	Limits policy.KeepContentLimits
	// Progress is how much of what Level keeps is on disk; it is empty
	// when Level keeps only what is opened.
	Progress storage.KeptContentProgress
	// Estimates is how much each level that keeps mail ahead would keep.
	Estimates []storage.KeptContentEstimate
	Running   bool
	// Paused is set while the person has the account paused, when nothing is
	// downloaded ahead.
	Paused bool
	// MaxBytes is the largest message kept on its own.
	MaxBytes int64
	// Provider is the account's kind, such as "imap" or "gmail".
	Provider string
}

// KeptContentStatus reads how much of an account is kept and how much each
// level would keep. An unknown account is sql.ErrNoRows.
func (k *ContentKeeper) KeptContentStatus(ctx context.Context, owner, accountID string) (KeptContentStatus, error) {
	status := KeptContentStatus{Running: k.KeptContentRunning(owner, accountID)}
	var err error
	if status.Level, status.Limits, err = k.KeepLevel(ctx, owner, accountID); err != nil {
		return status, err
	}
	status.MaxBytes = status.Limits.MaxMessageBytes
	now := time.Now()
	err = k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		var err error
		if err := db.Read().QueryRowContext(ctx, `SELECT provider FROM accounts WHERE id = ?`, accountID).Scan(&status.Provider); err != nil {
			return err
		}
		if status.Opened, err = db.AccountKeepOpened(ctx, owner, accountID); err != nil {
			return err
		}
		if status.Paused, err = db.AccountSyncPaused(ctx, accountID); err != nil {
			return err
		}
		if status.Estimates, err = db.KeptContentEstimates(ctx, accountID, now, status.MaxBytes); err != nil {
			return err
		}
		if status.Level.KeepsAhead() {
			status.Progress, err = db.KeptContentProgress(ctx, accountID, status.Level.Since(now), status.MaxBytes)
		}
		return err
	})
	return status, err
}

// SetKeepMail changes how much of an account's mail is kept, how long opened
// mail stays, or both, and starts downloading or removing what that asks
// for. A choice Gofer doesn't offer is storage.ErrKeepContentInvalid, and a
// level more than the owner's policies allow ErrKeepContentNotAllowed; an
// unknown account, or Local folders, is sql.ErrNoRows.
func (k *ContentKeeper) SetKeepMail(ctx context.Context, owner, accountID string, change storage.KeepMailChange) error {
	if change.Level != nil {
		limits, err := k.KeepContentLimits(ctx, owner)
		if err != nil {
			return err
		}
		if !limits.Allows(*change.Level) {
			return ErrKeepContentNotAllowed
		}
	}
	err := k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		return db.SetAccountKeepMailGuarded(ctx, owner, accountID, change, nil)
	})
	if err != nil {
		return err
	}
	// The notice at the end of a run says how much of the level's mail is
	// kept, so it only follows a change of the level.
	k.requestKeptContent(owner, accountID, keptContentRequest{asked: change.Level != nil, removeOpened: true})
	return nil
}

// RetryKeptContent tries the messages of an account that couldn't be
// downloaded again now, instead of when they were due.
func (k *ContentKeeper) RetryKeptContent(ctx context.Context, owner, accountID string) error {
	err := k.source.WithAccount(ctx, owner, accountID, func(db *storage.DB) error {
		return db.ForgetKeptContentFailures(ctx, accountID)
	})
	if err != nil {
		return err
	}
	k.RequestKeptContentForUser(owner, accountID)
	return nil
}
