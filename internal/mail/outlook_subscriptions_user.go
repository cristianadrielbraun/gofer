package mail

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// EnableOutlookWebhooks makes each successful sync of an Outlook account keep
// the account subscribed to its mailbox changes, announced at notificationURL.
// key signs each subscription's client state. It is called before Start.
func (s *UserIMAP) EnableOutlookWebhooks(notificationURL string, key []byte) {
	s.outlookSubs = newOutlookSubscriptions(notificationURL, key)
}

// OnOutlookServiceChange sets what refreshes the calendars and contacts of
// the accounts Microsoft announces changes for. It is called before Start.
func (s *UserIMAP) OnOutlookServiceChange(change OutlookServiceChange) {
	s.outlookServiceChange = change
}

// keepOutlookSubscription subscribes or renews after the account's receive
// succeeded, through the sync's orchestrator, so the Graph calls share its
// token refresh and the account's provider retry deadline, and deletes the
// subscriptions of an account set to IMAP IDLE. Besides the mailbox,
// the account is subscribed to the changes of the calendars and contacts it
// syncs. Managed mode has no subscription loop: background syncs come far
// more often than renewals.
func (s *UserIMAP) keepOutlookSubscription(ctx context.Context, o *SyncOrchestrator, scope *userIMAPScope, push bool) {
	if s.outlookSubs == nil || scope.config.Provider != providers.ProviderOutlook || scope.tokens == nil {
		return
	}
	if !push {
		s.outlookSubs.dropAll(ctx, scope.id, scope.tokens, o.outlookJSON)
		return
	}
	now := time.Now().UTC()
	s.outlookSubs.keep(ctx, scope.id, userOutlookSubscriptionToken(scope), o.outlookJSON, now)
	var calendar, contacts bool
	if err := scope.call(ctx, func(db *storage.DB) error {
		var err error
		calendar, contacts, err = db.OutlookPushServices(ctx, scope.id)
		return err
	}); err != nil {
		// Leave the other subscriptions as they are until this can be read.
		return
	}
	s.outlookSubs.keepServices(ctx, scope.id, calendar, contacts, scope.tokens, o.outlookJSON, now)
}

// dropOutlookSubscription deletes the subscription of an account that
// stopped receiving mail.
func (s *UserIMAP) dropOutlookSubscription(ctx context.Context, scope *userIMAPScope) {
	if s.outlookSubs == nil || scope.tokens == nil {
		return
	}
	o := NewSyncOrchestrator(nil, nil, s.blobs, scope.tokens)
	o.imapScope = scope
	s.outlookSubs.dropAll(ctx, scope.id, scope.tokens, o.outlookJSON)
}

func userOutlookSubscriptionToken(scope *userIMAPScope) outlookSubscriptionToken {
	return outlookServiceToken(scope.tokens, scope.id, OutlookPushMail)
}

// ReceiveOutlookNotifications queues a sync of each account Graph announced
// changes for. A sync already running is followed by another, since it may
// have read the changed folder before the change.
func (s *UserIMAP) ReceiveOutlookNotifications(notifications []OutlookNotification) {
	changed := s.outlookSubs.receive(notifications)
	if len(changed) == 0 {
		return
	}
	ids := changed[OutlookPushMail]
	s.mu.Lock()
	if s.closing || s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.workers.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.workers.Done()
		owners, err := s.Routing().ActiveAccountOwners(s.ctx, ids)
		if err != nil {
			if s.ctx.Err() == nil {
				log.Printf("outlook webhook: find account owners: %v", err)
			}
			return
		}
		var activeMail []string
		for accountID, owner := range owners {
			enabled := false
			err := s.Routing().WithAccountForUser(s.ctx, owner, accountID, func(db *storage.DB) error {
				var err error
				enabled, err = db.BackgroundSyncEnabled(s.ctx, accountID)
				return err
			})
			if err != nil {
				if s.ctx.Err() == nil {
					log.Printf("outlook webhook account=%s: check background sync: %v", accountID, err)
				}
				continue
			}
			if !enabled {
				s.outlookSubs.dropAccount(accountID)
				continue
			}
			// A new polling revision makes a running sync schedule another.
			if err := s.Routing().ResetAccountPolling(s.ctx, owner, accountID); err != nil && s.ctx.Err() == nil {
				log.Printf("outlook webhook account=%s: %v", accountID, err)
			}
			activeMail = append(activeMail, accountID)
		}
		if len(activeMail) > 0 {
			s.wakeBackground()
		}
		for _, accountID := range activeMail {
			if err := s.QueueAccount(s.ctx, accountID); err != nil && s.ctx.Err() == nil {
				log.Printf("outlook webhook account=%s: queue sync: %v", accountID, err)
			}
		}
		if s.outlookServiceChange == nil {
			return
		}
		for _, service := range outlookPushServices[1:] {
			if ids := changed[service]; len(ids) > 0 {
				s.outlookServiceChange(s.ctx, service, ids)
			}
		}
	}()
}

// OutlookPushStatus reports the account's subscription for the settings page.
// The caller has checked that owner holds the account.
func (s *UserIMAP) OutlookPushStatus(accountID string) OutlookPushStatus {
	return s.outlookSubs.status(accountID, time.Now().UTC())
}

// OutlookServicePushStatus reports the account's calendar or contacts
// subscription for the settings page.
func (s *UserIMAP) OutlookServicePushStatus(accountID string, service OutlookPushService) OutlookPushStatus {
	return s.outlookSubs.statusService(outlookSubscriptionKey{account: accountID, service: service}, time.Now().UTC())
}

// CheckOutlookPushServices makes new calendar and contacts subscriptions for
// the owner's account now, for the ones it syncs, and returns each outcome.
func (s *UserIMAP) CheckOutlookPushServices(ctx context.Context, owner, accountID string) (map[OutlookPushService]error, error) {
	if s.outlookSubs == nil {
		return nil, ErrOutlookPushUnavailable
	}
	var results map[OutlookPushService]error
	err := s.operation(ctx, owner, accountID, 0, 2*outlookSubscriptionTimeout, func(ctx context.Context) error {
		scope, err := s.snapshot(ctx, owner, accountID)
		if err != nil {
			return err
		}
		if scope.config.Provider != providers.ProviderOutlook || scope.tokens == nil {
			return errors.New("only Outlook accounts can use change notifications")
		}
		var bgEnabled, push, calendar, contacts bool
		if err := scope.call(ctx, func(db *storage.DB) error {
			if bgEnabled, err = db.BackgroundSyncEnabled(ctx, accountID); err != nil {
				return err
			}
			if push, err = db.ProviderPushEnabled(ctx, accountID); err != nil {
				return err
			}
			calendar, contacts, err = db.OutlookPushServices(ctx, accountID)
			return err
		}); err != nil {
			return err
		}
		if !bgEnabled {
			return errOutlookPushPaused
		}
		if !push {
			return errOutlookPushOff
		}
		o := NewSyncOrchestrator(nil, nil, s.blobs, scope.tokens)
		o.imapScope = scope
		results = s.outlookSubs.checkServices(ctx, accountID, calendar, contacts, scope.tokens, o.outlookJSON, time.Now().UTC())
		return nil
	})
	return results, err
}

// CheckOutlookPush makes a new subscription for the owner's account now,
// which shows whether Microsoft can reach Gofer.
func (s *UserIMAP) CheckOutlookPush(ctx context.Context, owner, accountID string) error {
	if s.outlookSubs == nil {
		return ErrOutlookPushUnavailable
	}
	return s.operation(ctx, owner, accountID, 0, outlookSubscriptionTimeout, func(ctx context.Context) error {
		scope, err := s.snapshot(ctx, owner, accountID)
		if err != nil {
			return err
		}
		if scope.config.Provider != providers.ProviderOutlook || scope.tokens == nil {
			return errors.New("only Outlook accounts can use change notifications")
		}
		var bgEnabled, push bool
		if err := scope.call(ctx, func(db *storage.DB) error {
			if bgEnabled, err = db.BackgroundSyncEnabled(ctx, accountID); err != nil {
				return err
			}
			push, err = db.ProviderPushEnabled(ctx, accountID)
			return err
		}); err != nil {
			return err
		}
		if !bgEnabled {
			return errOutlookPushPaused
		}
		if !push {
			return errOutlookPushOff
		}
		o := NewSyncOrchestrator(nil, nil, s.blobs, scope.tokens)
		o.imapScope = scope
		return s.outlookSubs.check(ctx, accountID, userOutlookSubscriptionToken(scope), o.outlookJSON, time.Now().UTC())
	})
}
