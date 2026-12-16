package mail

import (
	"context"
	"errors"
	"fmt"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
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
