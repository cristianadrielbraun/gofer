package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	smtpclient "github.com/cristianadrielbraun/gofer/internal/mail/smtp"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// outlookSMTPSend is mail.SendOutlookSMTP. Tests stand in for Microsoft's
// server with it.
var outlookSMTPSend = mailpkg.SendOutlookSMTP

// sendOutlookSMTPRaw sends a queued Outlook message through Microsoft's SMTP
// server when the account's grant allows it, as managed mode does: Microsoft
// bounces what outside apps send through Graph from personal accounts, and
// not what they send over SMTP. Microsoft files the Sent copy itself.
//
// handled is false, with nothing sent, when the message should go through
// Graph: the grant does not allow SMTP, or Microsoft says SMTP sign-in is
// turned off for the mailbox, which a work tenant can do. Any other failure
// is the send's answer, since Graph would accept a personal account's
// message and then bounce it, and a message that may have gone out is never
// sent again another way.
func (h *Handler) sendOutlookSMTPRaw(ctx context.Context, cfg *models.AccountConfig, send storage.OutgoingSend) (handled bool, err error) {
	credentials := h.mailCredentials()
	if credentials == nil {
		return false, nil
	}
	needsConsent, err := credentials.MicrosoftNeedsSMTPConsentForAccount(ctx, cfg.AccountID)
	if err != nil {
		return true, markOutgoingSendRetryable(err)
	}
	if needsConsent {
		return false, nil
	}
	address, err := h.db.GetAccountEmail(ctx, cfg.AccountID)
	if err != nil {
		return true, markOutgoingSendRetryable(fmt.Errorf("read the account's address: %w", err))
	}
	// The message is checked before the token is refreshed, which rotates
	// the refresh token.
	if strings.TrimSpace(address) == "" || strings.TrimSpace(send.EnvelopeFrom) == "" || len(send.EnvelopeRecipients) == 0 {
		return true, errors.New("the Outlook account's address, the sender or the recipients are missing")
	}
	token, err := credentials.GetMicrosoftSMTPTokenForAccount(ctx, cfg.AccountID)
	if errors.Is(err, mailauth.ErrMicrosoftSMTPNotGranted) {
		return false, nil
	}
	if err != nil {
		if isPermanentOAuthError(err) {
			return true, markOutgoingSendReconnect(err)
		}
		return true, markOutgoingSendRetryable(err)
	}
	outcome, sent, err := outlookSMTPSend(ctx, address, cfg.Proxy, token, send.EnvelopeFrom, send.EnvelopeRecipients, send.MIMEData)
	if !sent {
		log.Printf("outlook send account=%s: SMTP sign-in is turned off (%v), sending through Graph", cfg.AccountID, err)
		return false, nil
	}
	switch {
	case outcome == models.SendAmbiguous && err != nil:
		return true, fmt.Errorf("%w: %v", errOutgoingSendAmbiguous, err)
	case outcome == models.SendAmbiguous:
		return true, errOutgoingSendAmbiguous
	case err != nil && smtpclient.IsRetryable(err):
		return true, markOutgoingSendRetryable(err)
	case err != nil:
		return true, err
	case outcome != models.SendSuccess:
		return true, errors.New("failed to send message")
	}
	return true, nil
}
