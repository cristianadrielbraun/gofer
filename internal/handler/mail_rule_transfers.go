package handler

import (
	"context"
	"log"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Rules that move or copy mail to another account's folder queue it; this
// worker starts a mail transfer for each source account and folder they
// name, which copies the messages and, for a move, then deletes them where
// they were.
const mailRuleTransferBatch = 500

// mailRuleTransferRetry is how long queued mail that couldn't start yet
// waits for the next try.
const mailRuleTransferRetry = 15 * time.Second

// startMailRuleTransfers listens for rules that queued moves or copies, and
// on start picks up the ones left from before.
func (h *Handler) startMailRuleTransfers(ctx context.Context) {
	wake := make(chan string, 64)
	storage.MailRuleTransfersQueued = func(owner string) {
		select {
		case wake <- owner:
		default:
		}
	}
	go func() {
		// Owners with mail left in the queue, which nothing else wakes the
		// worker for.
		waiting := map[string]bool{}
		start := func(owner string) {
			left, err := h.startQueuedMailRuleTransfers(ctx, owner)
			if err != nil {
				log.Printf("mail rules: queued mail of %s: %v", owner, err)
				return
			}
			if left {
				waiting[owner] = true
			} else {
				delete(waiting, owner)
			}
		}
		var owners []string
		var err error
		if h.userStorage != nil {
			owners, err = h.userStorage.MailRuleTransferOwners(ctx)
		} else if h.db != nil {
			owners, err = h.db.MailRuleTransferOwners(ctx)
		}
		if err != nil {
			log.Printf("mail rules: find queued mail: %v", err)
		}
		for _, owner := range owners {
			start(owner)
		}
		var retry <-chan time.Time
		for {
			if retry == nil && len(waiting) > 0 {
				retry = time.After(mailRuleTransferRetry)
			}
			select {
			case <-ctx.Done():
				return
			case owner := <-wake:
				start(owner)
			case <-retry:
				retry = nil
				for owner := range waiting {
					start(owner)
				}
			}
		}
	}()
}

// startQueuedMailRuleTransfers starts transfers for the owner's queued moves
// and copies and takes them off the queue. One that can't start is logged
// and dropped: the message stays where it is. left reports whether some stay
// in the queue because they have to wait: a copy for the message to be
// readable, and a move for a copy of the same message, since transfers run
// side by side and the move could delete the original first.
func (h *Handler) startQueuedMailRuleTransfers(ctx context.Context, owner string) (left bool, err error) {
	type key struct {
		source, target string
		mode           mailTransferMode
	}
	var after int64
	for {
		var queued []storage.MailRuleTransfer
		err := h.withProfileStore(ctx, owner, func(_ *config.AccountStore, db *storage.DB) error {
			var err error
			queued, err = db.ListMailRuleTransfers(ctx, owner, after, mailRuleTransferBatch)
			return err
		})
		if err != nil {
			return left, err
		}
		if len(queued) == 0 {
			return left, nil
		}
		after = queued[len(queued)-1].ID
		copying, err := h.mailBeingCopied(owner, queued)
		if err != nil {
			return left, err
		}
		groups := map[key]map[string][]int64{}
		var order []key
		ids := make([]int64, 0, len(queued))
		for _, t := range queued {
			if t.Waits || (!t.Copy && copying[t.MessageID]) {
				left = true
				continue
			}
			k := key{t.SourceAccountID, t.TargetFolderID, mailTransferMove}
			switch {
			case t.Copy:
				k.mode = mailTransferCopy
			case t.ForGood:
				k.mode = mailTransferMoveForGood
			}
			if groups[k] == nil {
				groups[k] = map[string][]int64{}
				order = append(order, k)
			}
			groups[k][t.SourceFolderID] = append(groups[k][t.SourceFolderID], t.MessageID)
			ids = append(ids, t.ID)
		}
		for _, k := range order {
			if err := h.startMailRuleTransfer(ctx, owner, k.source, k.target, k.mode, groups[k]); err != nil {
				log.Printf("mail rules: %s mail of %s from %s to folder %s: %v", k.mode, owner, k.source, k.target, err)
			}
		}
		err = h.withProfileStore(ctx, owner, func(_ *config.AccountStore, db *storage.DB) error {
			return db.DeleteMailRuleTransfers(ctx, owner, ids)
		})
		if err != nil {
			return left, err
		}
		if len(queued) < mailRuleTransferBatch || ctx.Err() != nil {
			return left, nil
		}
	}
}

// mailBeingCopied returns the messages that the owner's running or paused
// copies still have to read. It looks only when a move is queued.
func (h *Handler) mailBeingCopied(owner string, queued []storage.MailRuleTransfer) (map[int64]bool, error) {
	moves := false
	for _, t := range queued {
		moves = moves || !t.Copy
	}
	if !moves || h.mailTransfers == nil {
		return nil, nil
	}
	jobs, err := h.mailTransfers.jobs(owner)
	if err != nil {
		return nil, err
	}
	copying := map[int64]bool{}
	for _, job := range jobs {
		if job.Move || (job.State != mailJobRunning && job.State != mailJobPaused) {
			continue
		}
		for _, folder := range job.Folders {
			for _, id := range mailTransferNextIDs(folder.MessageIDs, folder.LastMessageID, len(folder.MessageIDs)) {
				copying[id] = true
			}
		}
	}
	return copying, nil
}

func (h *Handler) startMailRuleTransfer(ctx context.Context, owner, sourceID, targetFolderID string, mode mailTransferMode, ids map[string][]int64) error {
	if h.mailTransfers == nil {
		return errMailRuleTransfersUnavailable
	}
	source, ok, err := h.mailExportAccount(ctx, owner, sourceID)
	if err != nil {
		return err
	}
	if !ok || mailTransferSourceProblem(source) != "" {
		return errMailRuleTransferSource
	}
	target, destination, found, err := h.mailTransferDestination(ctx, owner, targetFolderID)
	if err != nil {
		return err
	}
	if !found || mailImportAccountProblem(target) != "" {
		return errMailRuleTransferTarget
	}
	_, err = h.mailTransferMessages(ctx, owner, source, target, destination, ids, mode, true)
	return err
}

type mailRuleTransferError string

func (e mailRuleTransferError) Error() string { return string(e) }

const (
	errMailRuleTransfersUnavailable = mailRuleTransferError("mail transfers are not available")
	errMailRuleTransferSource       = mailRuleTransferError("the account the mail is in can't be read")
	errMailRuleTransferTarget       = mailRuleTransferError("the folder can't take mail")
)
