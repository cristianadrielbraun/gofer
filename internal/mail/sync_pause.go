package mail

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// errAccountSyncPaused ends a sync nobody asked for of an account the person
// paused, once what they changed themselves was sent.
var errAccountSyncPaused = errors.New("sync is paused for this account")

// syncPaused reports whether the person paused the account, which Gofer then
// syncs only when they ask.
func (o *SyncOrchestrator) syncPaused(ctx context.Context, accountID string) bool {
	paused, err := o.db.AccountSyncPaused(ctx, accountID)
	return err == nil && paused
}

// SyncPauseChanged applies the account's new choice: pausing stops the sync
// and the real-time watches that run now, and resuming syncs the account at
// once and starts them again.
func (o *SyncOrchestrator) SyncPauseChanged(accountID string) {
	o.outlookSubs.nudge()
	o.RestartAccount(accountID)
}

// RetryLabelChanges sends the account's label changes that failed again, in
// the background: as part of a sync, or on their own while the account is
// paused.
func (o *SyncOrchestrator) RetryLabelChanges(accountID string) {
	ctx := context.Background()
	if !o.syncPaused(ctx, accountID) {
		o.SyncAccount(ctx, accountID)
		return
	}
	go o.sendLabelChanges(ctx, accountID)
}

// sendLabelChanges sends the account's label changes that are due without
// syncing its mail. Every sync does the same for its own account, so while
// one runs it is left to it.
func (o *SyncOrchestrator) sendLabelChanges(ctx context.Context, accountID string) {
	next, err := o.db.NextUserLabelMutationAttempt(ctx, accountID)
	if err != nil {
		log.Printf("label changes %s: %v", accountID, err)
		return
	}
	if next.IsZero() || next.After(time.Now()) {
		return
	}
	if o.IsAccountSyncRunning(accountID) {
		return
	}
	cfg, err := o.accountStore.GetConfig(ctx, accountID)
	if err != nil {
		log.Printf("label changes %s: %v", accountID, err)
		return
	}
	switch {
	case cfg.Provider == providers.ProviderJMAP:
		var password string
		if password, err = o.resolvePassword(ctx, cfg, accountID); err == nil {
			o.replayJMAPLabelMutationQueue(ctx, accountID, cfg, password)
		}
	case o.shouldUseOutlookGraphMail(cfg):
		tokens, ok := o.tokenProvider.(graphMailTokenProvider)
		if !ok {
			err = errors.New("outlook graph mail token provider is unavailable")
			break
		}
		var token string
		if token, err = tokens.GetMicrosoftGraphMailTokenForAccount(ctx, accountID); err == nil {
			o.replayOutlookLabelMutationQueue(ctx, accountID, token)
		}
	case o.shouldUseGmailAPIMail(cfg):
		var token string
		if token, err = o.tokenProvider.GetOAuthTokenForAccount(ctx, accountID); err == nil {
			o.replayGmailLabelMutationQueue(ctx, accountID, token)
		}
	default:
		o.replayIMAPLabelMutationQueue(ctx, accountID)
	}
	if err != nil {
		log.Printf("label changes %s: %v", accountID, err)
	}
}
