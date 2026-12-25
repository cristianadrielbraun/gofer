package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailrules"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Rules on the age of mail act on mail that is already here, once it is old
// enough. After an account syncs, its mail is checked against them, unless it
// was within the last day (storage.BeginMailRuleAgeCheck). One worker does the
// checks in turn, a batch at a time.
const mailRuleAgeBatch = 500

// mailRuleAgeAccount is an account to check, with its owner.
type mailRuleAgeAccount struct{ owner, account string }

// mailRuleAgeChecks are the accounts waiting for the worker, each once.
type mailRuleAgeChecks struct {
	mu      sync.Mutex
	waiting []mailRuleAgeAccount
	wake    chan struct{}
}

func newMailRuleAgeChecks() *mailRuleAgeChecks {
	return &mailRuleAgeChecks{wake: make(chan struct{}, 1)}
}

// add has the worker look at an account that just synced.
func (c *mailRuleAgeChecks) add(owner, accountID string) {
	account := mailRuleAgeAccount{owner, accountID}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Contains(c.waiting, account) {
		c.waiting = append(c.waiting, account)
	}
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *mailRuleAgeChecks) next() (mailRuleAgeAccount, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.waiting) == 0 {
		return mailRuleAgeAccount{}, false
	}
	account := c.waiting[0]
	c.waiting = c.waiting[1:]
	return account, true
}

// StartMailRuleAgeChecks starts the worker that checks the mail of accounts
// that synced against rules on age, until ctx ends. It is called once, after
// StartMailTransfers: mail on its way to another account is left alone.
func (h *Handler) StartMailRuleAgeChecks(ctx context.Context) {
	checks := h.mailRuleAges
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-checks.wake:
			}
			for ctx.Err() == nil {
				next, ok := checks.next()
				if !ok {
					break
				}
				if err := h.checkMailRuleAges(ctx, next.owner, next.account, time.Now()); err != nil && ctx.Err() == nil {
					log.Printf("mail rules: check old mail of %s: %v", next.account, err)
				}
			}
		}
	}()
}

// checkMailRuleAges checks an account's mail against its owner's rules on age,
// if it is due. Mail on its way to another account is left alone: it still
// shows where it was until the transfer is done with it.
func (h *Handler) checkMailRuleAges(ctx context.Context, owner, accountID string, now time.Time) error {
	if h.mailRuleRuns.turningOn(owner) {
		// That run goes through the same mail. The next sync asks again.
		return nil
	}
	due := false
	err := h.withUserDB(ctx, owner, func(db *storage.DB) error {
		var err error
		due, err = db.BeginMailRuleAgeCheck(ctx, accountID, now)
		return err
	})
	if err != nil || !due {
		return err
	}
	moving, err := h.mailInTransfers(owner, nil)
	if err != nil {
		return err
	}
	release, err := h.waitMailRuleRunSlot(ctx)
	if err != nil {
		return err
	}
	defer release()
	check := storage.MailRuleAgeCheck{Now: now}
	for {
		err := h.withMailRuleStore(ctx, owner, func(db *storage.DB, allow func(string) bool) ([]storage.FolderRef, error) {
			if !allow(accountID) {
				check.Done = true
				return nil, nil
			}
			return db.CheckMailRuleAges(ctx, accountID, &check, moving, mailRuleAgeBatch)
		})
		if err != nil {
			return err
		}
		if check.Done {
			break
		}
		if err := h.restBetweenMailRuleBatches(ctx); err != nil {
			return err
		}
	}
	if check.Changed > 0 || check.Failed > 0 {
		log.Printf("mail rules: old mail of %s: %d messages changed, %d failed", accountID, check.Changed, check.Failed)
	}
	return nil
}

// mailInTransfers returns the messages that the owner's running or paused
// transfers are not done with, of the transfers wanted, or of all when it is
// nil: those still to be read, and those of a move, which stay in the first
// account until it deletes them.
func (h *Handler) mailInTransfers(owner string, wanted func(*mailTransferJob) bool) (map[int64]bool, error) {
	if h.mailTransfers == nil {
		return nil, nil
	}
	jobs, err := h.mailTransfers.jobs(owner)
	if err != nil {
		return nil, err
	}
	messages := map[int64]bool{}
	for _, job := range jobs {
		if (job.State != mailJobRunning && job.State != mailJobPaused) || (wanted != nil && !wanted(job)) {
			continue
		}
		for _, folder := range job.Folders {
			ids := folder.MessageIDs
			if !job.Move {
				ids = mailTransferNextIDs(ids, folder.LastMessageID, len(ids))
			}
			for _, id := range ids {
				messages[id] = true
			}
		}
	}
	return messages, nil
}

// turningOn reports whether a rule on the age of mail that the owner just
// turned on is changing the mail that is here.
func (r *mailRuleRuns) turningOn(owner string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, job := range r.jobs {
		if job.owner == owner && job.data.TurnOn && job.data.State == models.MailRuleRunRunning {
			return true
		}
	}
	return false
}

// errMailRuleChanged is a rule that was changed after its mail was counted.
var errMailRuleChanged = errors.New("the rule changed since its mail was counted")

// turnOnMailRule turns on the rule on age that a job counted the mail of. A
// rule changed since then is errMailRuleChanged: it could do something else to
// other mail than its owner was shown. A rule that is gone is sql.ErrNoRows.
func (h *Handler) turnOnMailRule(ctx context.Context, job *mailRuleRunJob) error {
	counted := h.mailRuleRuns.snapshot(job).Rule
	return h.withMailRuleStore(ctx, job.owner, func(db *storage.DB, _ func(string) bool) ([]storage.FolderRef, error) {
		rule, err := db.GetMailRule(ctx, job.owner, counted.ID)
		if err != nil {
			return nil, err
		}
		if !mailrules.ChangesSameMail(rule, counted) {
			return nil, errMailRuleChanged
		}
		return nil, db.SetMailRuleEnabledGuarded(ctx, job.owner, rule.ID, true, func(tx *sql.Tx) error {
			if h.userStorage == nil {
				return nil
			}
			return h.userStorage.ValidateUser(ctx, job.owner)
		})
	})
}
