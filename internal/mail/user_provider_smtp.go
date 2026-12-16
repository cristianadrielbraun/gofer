package mail

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"strings"

	"github.com/emersion/go-message/textproto"

	smtpclient "github.com/cristianadrielbraun/gofer/internal/mail/smtp"
	mailtransport "github.com/cristianadrielbraun/gofer/internal/mail/transport"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// outlookSMTPServer is Microsoft's SMTP submission server:
// https://learn.microsoft.com/en-us/exchange/client-developer/legacy-protocols/how-to-authenticate-an-imap-pop-smtp-application-by-using-oauth
var outlookSMTPServer = models.AccountConfig{SMTPHost: "smtp-mail.outlook.com", SMTPPort: 587, SMTPTLSMode: mailtransport.TLSModeStartTLS, AuthMethod: "oauth2"}

type smtpTokenProvider interface {
	MicrosoftNeedsSMTPConsentForAccount(ctx context.Context, accountID string) (bool, error)
	GetMicrosoftSMTPTokenForAccount(ctx context.Context, accountID string) (string, error)
}

// sendOutlookSMTP sends an Outlook message through Microsoft's SMTP server
// when the account's grant allows it. Microsoft bounces what outside apps
// send through Graph from personal accounts (550 5.7.501, reported since
// about 2026-11-30), and not what they send over SMTP (both measured
// 2026-12-12).
// Microsoft files the Sent copy of an SMTP send itself.
//
// It returns false, having sent nothing, when the message should go through
// Graph: the grant does not allow SMTP, or Microsoft says SMTP sign-in is
// turned off for the account (5.7.139), which a work tenant can do and Graph
// still delivers for. Any other failure is the send's answer, a refused
// sign-in included: Graph would accept a personal account's message and then
// bounce it, and Gofer cannot tell the two kinds of account apart. Before
// MAIL FROM nothing was sent, and once DATA is under way the message may have
// been, so it is never sent again another way.
//
// The message is checked before the token is refreshed, which rotates the
// refresh token.
func (p *UserProviderMail) sendOutlookSMTP(ctx context.Context, o *SyncOrchestrator, from string, recipients []string, mime []byte) (UserProviderSendResult, bool) {
	result := UserProviderSendResult{Outcome: models.SendFailed}
	scope := p.scope
	tokens, ok := scope.tokens.(smtpTokenProvider)
	if !ok {
		result.Error = errors.New("SMTP credentials are unavailable")
		return result, true
	}
	needsConsent, err := tokens.MicrosoftNeedsSMTPConsentForAccount(ctx, scope.id)
	if err != nil {
		result.Error, result.Retryable = o.recordOutlookRetry(ctx, err), true
		return result, true
	}
	if needsConsent {
		return result, false
	}
	if scope.account == nil || strings.TrimSpace(scope.account.Email) == "" || strings.TrimSpace(from) == "" || len(recipients) == 0 {
		result.Error = errors.New("the Outlook account's address, the sender or the recipients are missing")
		return result, true
	}
	data, err := withoutBcc(mime)
	if err != nil {
		result.Error = err
		return result, true
	}
	token, err := tokens.GetMicrosoftSMTPTokenForAccount(ctx, scope.id)
	if errors.Is(err, mailauth.ErrMicrosoftSMTPNotGranted) {
		// A sign-in since the read above recorded a grant without it.
		return result, false
	}
	if err != nil {
		result.Error, result.Retryable = o.recordOutlookRetry(ctx, err), true
		return result, true
	}
	if err := scope.call(ctx, func(*storage.DB) error { return nil }); err != nil {
		result.Error, result.Retryable = err, true
		return result, true
	}
	outcome, sent, err := sendOutlookSMTPData(ctx, scope.account.Email, scope.config.Proxy, token, from, recipients, data)
	if !sent {
		log.Printf("outlook send account=%s: SMTP sign-in is turned off (%v), sending through Graph", scope.id, err)
		return result, false
	}
	result.Outcome, result.Error = outcome, err
	result.Retryable = outcome == models.SendFailed && smtpclient.IsRetryable(err)
	return result, true
}

// SendOutlookSMTP sends mime through Microsoft's SMTP server, signed in as
// the Outlook account's address with token, through proxy. Without its Bcc
// header, as withoutBcc says. sent is false, with nothing sent, when
// Microsoft says SMTP sign-in is turned off for the mailbox (5.7.139), and
// the message should go through Graph instead; err then says so. Otherwise
// the outcome and err are the send's answer, and a failure once DATA is
// under way may have sent it.
func SendOutlookSMTP(ctx context.Context, address string, proxy *netguard.Proxy, token, from string, recipients []string, mime []byte) (outcome models.SendResult, sent bool, err error) {
	if strings.TrimSpace(address) == "" || strings.TrimSpace(from) == "" || len(recipients) == 0 {
		return models.SendFailed, true, errors.New("the Outlook account's address, the sender or the recipients are missing")
	}
	data, err := withoutBcc(mime)
	if err != nil {
		return models.SendFailed, true, err
	}
	return sendOutlookSMTPData(ctx, address, proxy, token, from, recipients, data)
}

// sendOutlookSMTPData is SendOutlookSMTP for a message already without its
// Bcc header.
func sendOutlookSMTPData(ctx context.Context, address string, proxy *netguard.Proxy, token, from string, recipients []string, data []byte) (models.SendResult, bool, error) {
	server := outlookSMTPServer
	server.SmtpUsername, server.Proxy = strings.TrimSpace(address), proxy
	client, err := smtpclient.NewClient(ctx, &server, token)
	if smtpclient.IsAuthDisabled(err) {
		return models.SendFailed, false, err
	}
	if err != nil {
		return models.SendFailed, true, err
	}
	defer client.Close()
	outcome, err := client.SendRaw(ctx, from, recipients, data)
	return outcome, true, err
}

// withoutBcc is mime without its Bcc header. Graph takes the blind copies
// from it and leaves it out of what it delivers. An SMTP server is given
// them as recipients, and whether Microsoft's drops the header before
// delivery was not measured.
func withoutBcc(mime []byte) ([]byte, error) {
	reader := bufio.NewReader(bytes.NewReader(mime))
	header, err := textproto.ReadHeader(reader)
	if err != nil {
		return nil, err
	}
	header.Del("Bcc")
	var out bytes.Buffer
	if err := textproto.WriteHeader(&out, header); err != nil {
		return nil, err
	}
	if _, err := io.Copy(&out, reader); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
