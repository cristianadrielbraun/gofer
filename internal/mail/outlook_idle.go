package mail

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Outlook accounts sync through Graph, which only tells Gofer about new mail
// through webhooks. When webhooks aren't used, real-time folders watch the
// same mailbox on Microsoft's IMAP server with IDLE, and a change there starts
// the account's Graph sync, as a webhook notification does.

// outlookIMAPHost is Microsoft's IMAP server, for Outlook.com and Microsoft
// 365 mailboxes alike.
const outlookIMAPHost = "outlook.office365.com"

type microsoftIMAPTokenProvider interface {
	GetMicrosoftIMAPTokenForAccount(ctx context.Context, accountID string) (string, error)
}

// outlookIMAPConfig is the Outlook account's configuration for Microsoft's
// IMAP server, which takes the account's address and an OAuth token. Gofer
// names that server itself, so like Microsoft Graph it needs no approval
// when a resolver on the Gofer server answers with a reserved address for
// it.
func outlookIMAPConfig(cfg *models.AccountConfig, email string) *models.AccountConfig {
	imapCfg := *cfg
	imapCfg.IMAPHost = outlookIMAPHost
	imapCfg.IMAPPort = 993
	imapCfg.IMAPTLSMode = "tls"
	imapCfg.IMAPAllowPlaintext, imapCfg.IMAPAllowPrivate = false, true
	imapCfg.Username = email
	imapCfg.AuthMethod = "oauth2"
	return &imapCfg
}

// outlookIMAPPassword asks for a fresh IMAP token for each IDLE connection.
// An account whose sign-in didn't allow IMAP has to sign in again, which the
// watch reports instead of retrying.
func outlookIMAPPassword(tokens TokenProvider, accountID string) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		imapTokens, ok := tokens.(microsoftIMAPTokenProvider)
		if !ok {
			return "", errors.New("outlook IMAP token provider is unavailable")
		}
		token, err := imapTokens.GetMicrosoftIMAPTokenForAccount(ctx, accountID)
		if errors.Is(err, mailauth.ErrMicrosoftIMAPNotGranted) {
			return "", fmt.Errorf("%w: %w", imap.ErrSignInRequired, err)
		}
		return token, err
	}
}

// outlookUsesIDLE reports whether an Outlook account watches its real-time
// folders over IMAP: whenever webhooks don't tell Gofer about its new mail,
// because the server has them off or the account chose IDLE. While the
// choice can't be read, the subscriptions stay as they are and IDLE stays
// off.
func (o *SyncOrchestrator) outlookUsesIDLE(ctx context.Context, accountID string) bool {
	if o.outlookSubs == nil {
		return true
	}
	push, err := o.db.ProviderPushEnabled(ctx, accountID)
	return err == nil && !push
}

// A delegated connection signs in as the shared address with the owner's
// existing IMAP token. Keep personal selections ahead of these extra
// connections and leave all other shared folders to Graph.
const maxOutlookSharedWatches = 2

func (o *SyncOrchestrator) outlookSharedWatchTargets(ctx context.Context, id string, folders []storage.FolderSyncInfo, selected map[string]bool, ranks map[string]int) map[string]outlookSharedAccount {
	var candidates []storage.FolderSyncInfo
	personal := 0
	for _, f := range folders {
		if !selected[f.ID] {
			continue
		}
		if f.GraphMailbox == "" {
			personal++
		} else if f.GraphInbox {
			candidates = append(candidates, f)
		}
	}
	if _, ok := o.tokenProvider.(microsoftIMAPTokenProvider); !ok || len(candidates) == 0 || !sharedGraphEnabled(ctx, o.tokenProvider, id) {
		return nil
	}
	account, boxes, err := o.outlookSharedMailboxes(ctx, id)
	if err != nil || account.owner == "" || account.subject == "" {
		return nil
	}
	limit := imap.IdleMailboxStart()
	if err := o.withSyncStore(ctx, func(db *storage.DB) error {
		learned, found, err := db.GetIdleConnectionLimit(ctx, id)
		if found {
			limit = min(learned.Limit, imap.IdleMailboxCeiling())
		}
		return err
	}); err != nil {
		return nil
	}
	budget := min(maxOutlookSharedWatches, limit-personal)
	inboxes := sharedOutlookInboxes(folders)
	allowed := make(map[string]bool)
	for _, box := range boxes {
		address, err := providers.OutlookSharedAddress(box.Email, account.email)
		if err == nil && address == box.Email && outlookMailboxVerified(box) {
			allowed[address] = true
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		return idleFolderRank(ranks, candidates[i].ID) < idleFolderRank(ranks, candidates[j].ID)
	})
	targets := make(map[string]outlookSharedAccount)
	for _, f := range candidates {
		if len(targets) >= budget {
			break
		}
		if allowed[f.GraphMailbox] && inboxes[f.GraphMailbox].ID == f.ID {
			targets[f.ID] = account
		}
	}
	return targets
}

// The IMAP reader never waits for Graph. A burst before a read becomes one
// wake, and changes during the read retain a single follow-up.
type outlookSharedWatch struct {
	idleWatcher
	wake    chan struct{}
	check   func(context.Context) error
	allowed func(context.Context) bool
	onPause func()
}

func (w *outlookSharedWatch) notify() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *outlookSharedWatch) Run(ctx context.Context) {
	// A managed sync reconciles watches when access returns. A single
	// store starts them once, so keep only the timer while access is off.
	validate := time.NewTicker(30 * time.Second)
	defer validate.Stop()
	for {
		w.watch(ctx, validate.C)
		if ctx.Err() != nil || w.onPause == nil {
			return
		}
		w.onPause()
		for {
			select {
			case <-ctx.Done():
				return
			case <-validate.C:
			}
			if w.allowed(ctx) {
				break
			}
		}
	}
}

func (w *outlookSharedWatch) watch(ctx context.Context, validate <-chan time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); w.idleWatcher.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-validate:
			if !w.allowed(ctx) {
				return
			}
		case <-w.wake:
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			select {
			case <-w.wake:
			default:
			}
			if !w.allowed(ctx) {
				return
			}
			checkCtx, stop := context.WithTimeout(ctx, gmailAPIPollRequestTimeout)
			err := w.check(checkCtx)
			stop()
			if err != nil && ctx.Err() == nil {
				log.Printf("outlook: shared Inbox wake failed: %v", err)
			}
			if !w.allowed(ctx) {
				return
			}
		}
	}
}

func (o *SyncOrchestrator) newOutlookSharedWatch(cfg *models.AccountConfig, account outlookSharedAccount, box string, check func(context.Context) error, status func(imap.IdleWatcherStatus)) idleWatcher {
	w := &outlookSharedWatch{wake: make(chan struct{}, 1), check: check}
	w.allowed = func(ctx context.Context) bool {
		_, err := o.currentOutlookMailbox(ctx, account, box)
		return err == nil
	}
	healthy := false
	report := func(s imap.IdleWatcherStatus) {
		if s.Healthy && !healthy {
			// Cover the gap before SELECT and after a reconnect.
			w.notify()
		}
		healthy = s.Healthy
		status(s)
	}
	if o.imapScope == nil {
		w.onPause = func() { report(imap.IdleWatcherStatus{}) }
	}
	cfg = outlookIMAPConfig(cfg, box)
	if o.idleWatcherFactory != nil {
		w.idleWatcher = o.idleWatcherFactory(cfg, "", "INBOX", w.notify, report)
	} else {
		w.idleWatcher = imap.NewIdleWatcher(cfg, "", "INBOX", w.notify, report)
	}
	if idle, ok := w.idleWatcher.(*imap.IdleWatcher); ok {
		password := outlookIMAPPassword(o.tokenProvider, account.id)
		idle.WithPasswordSource(func(ctx context.Context) (string, error) {
			if !w.allowed(ctx) {
				return "", errSharedGraphAccess
			}
			token, err := password(ctx)
			if err == nil && !w.allowed(ctx) {
				return "", errSharedGraphAccess
			}
			return token, err
		})
	}
	return w
}
