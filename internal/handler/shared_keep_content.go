package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// keepMessageTimeout bounds the download of one message to keep it, so a
// server that stops answering doesn't hold up the rest.
const keepMessageTimeout = 2 * time.Minute

// contentKeeper keeps people's mail on this server: the managed mode's
// worker, or the one StartKeepMail started. It is nil when neither runs.
func (h *Handler) contentKeeper() *mail.ContentKeeper {
	if h.userIMAP != nil {
		return h.userIMAP.ContentKeeper
	}
	return h.sharedKeeper
}

// StartKeepMail starts keeping mail on this server for the open and personal
// modes, until ctx ends: accounts' levels can be chosen, and what they keep
// is downloaded after each sync. After a sync, the account's mail may also be
// due for its check against rules on its age (StartMailRuleAgeChecks). It is
// called once, before the routes are registered and before sync starts.
func (h *Handler) StartKeepMail(ctx context.Context) {
	h.sharedKeeper = mail.NewContentKeeper(ctx, mail.KeptContentSource{
		WithAccount: h.withSharedAccount,
		Limits: func(ctx context.Context, owner string) (policy.KeepContentLimits, error) {
			return policy.KeepContentForUser(ctx, h.db, owner)
		},
		Download: h.keepMessage,
		Events:   h.syncer.Events(),
	})
	h.sharedKeeper.StartKeptContent()
	h.syncer.OnAccountSynced(func(accountID string) {
		owner, err := h.db.GetAccountUserID(ctx, accountID)
		if err != nil {
			log.Printf("account %s synced: find its owner: %v", accountID, err)
			return
		}
		h.sharedKeeper.RequestKeptContent(owner, accountID)
		h.mailRuleAges.add(owner, accountID)
	})
}

// withSharedAccount runs work with the shared database when owner has the
// account; otherwise, or while it is being deleted, it is sql.ErrNoRows.
func (h *Handler) withSharedAccount(ctx context.Context, owner, accountID string, work func(*storage.DB) error) error {
	var owned bool
	if err := h.db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0)`, accountID, owner).Scan(&owned); err != nil {
		return err
	}
	if !owned {
		return sql.ErrNoRows
	}
	return work(h.db)
}

// keepMessage downloads one message to keep it. It waits for a download of
// the same message that is already going, such as one the reader asked for,
// and holds back later ones, so neither replaces what the other saved.
func (h *Handler) keepMessage(ctx context.Context, owner, _ string, msgID int64) error {
	ctx, cancel := context.WithTimeout(ctx, keepMessageTimeout)
	defer cancel()
	release, err := h.claimBodyFetch(ctx, msgID)
	if err != nil {
		return err
	}
	defer release()
	return h.syncer.KeepMessage(ctx, owner, msgID)
}

// claimBodyFetch waits until no one else downloads or saves the message, and
// then makes others wait until release is called.
func (h *Handler) claimBodyFetch(ctx context.Context, msgID int64) (release func(), err error) {
	for {
		h.bodyFetchMu.Lock()
		going, busy := h.bodyFetches[msgID]
		if !busy {
			done := make(chan struct{})
			h.bodyFetches[msgID] = done
			h.bodyFetchMu.Unlock()
			return func() {
				h.bodyFetchMu.Lock()
				delete(h.bodyFetches, msgID)
				close(done)
				h.bodyFetchMu.Unlock()
			}, nil
		}
		h.bodyFetchMu.Unlock()
		select {
		case <-going:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// messageOpenedTimeout bounds how long recording that a message was opened
// waits for other writes. The person is waiting for the message meanwhile.
const messageOpenedTimeout = 2 * time.Second

// messageOpened records that owner opened a message: it is no longer mail
// Gofer downloaded on its own, and stays on this server for as long as its
// account keeps opened mail. Failing to is only logged: the message itself is
// fine, and downloads again if it is removed too early.
func (h *Handler) messageOpened(ctx context.Context, owner string, msgID int64) {
	ctx, cancel := context.WithTimeout(ctx, messageOpenedTimeout)
	defer cancel()
	err := h.withUserDB(ctx, owner, func(db *storage.DB) error { return db.MarkOpened(ctx, msgID, time.Now()) })
	if err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("keep mail: message %d was opened: %v", msgID, err)
	}
}
