package handler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// sendJMAPOutgoingRaw sends a queued message of a JMAP account and returns
// the sent email's id. Failures are marked for the outgoing queue: nothing
// sent and worth retrying, nothing sent for good, or possibly sent.
func (h *Handler) sendJMAPOutgoingRaw(ctx context.Context, cfg *models.AccountConfig, send storage.OutgoingSend) (string, error) {
	password, err := h.accountStore.DecryptPassword(ctx, send.AccountID)
	if err != nil {
		return "", markOutgoingSendRetryable(fmt.Errorf("failed to get credentials: %w", err))
	}
	emailID, err := mail.SendJMAPMessage(ctx, cfg, password, send.EnvelopeFrom, send.EnvelopeRecipients, send.MIMEData, jmapEarlierAttempt(send))
	var notSent *mail.JMAPNotSentError
	switch {
	case err == nil:
		return emailID, nil
	case errors.As(err, &notSent) && notSent.Retryable:
		return "", markOutgoingSendRetryable(err)
	case errors.As(err, &notSent):
		return "", err
	default:
		return "", fmt.Errorf("%w: %v", errOutgoingSendAmbiguous, err)
	}
}

// jmapEarlierAttempt is when an earlier attempt at send could have started,
// or zero on its first attempt. A send is tried no sooner than it is due.
func jmapEarlierAttempt(send storage.OutgoingSend) time.Time {
	if send.AttemptCount <= 1 {
		return time.Time{}
	}
	if send.SendAfter.After(send.CreatedAt) {
		return send.SendAfter
	}
	return send.CreatedAt
}

// jmapSentFolder is the Sent folder the local copy of a message sent over
// JMAP goes in: where the server keeps it. Sent through a shared mailbox's
// JMAP account, that is the Sent of the shared mailbox at the From address
// (SentFolderFor); sent through the login's own, even from a shared
// mailbox's address as the server allows, the account's own Sent.
func jmapSentFolder(ctx context.Context, db *storage.DB, accountID, from, emailID string) (string, error) {
	if mail.JMAPSentThroughShared(emailID) {
		folderID, _, err := db.SentFolderFor(ctx, accountID, from)
		return folderID, err
	}
	folderID, _, err := db.GetFolderIDByRole(ctx, accountID, "sent")
	return folderID, err
}

// cacheJMAPSentMessageID ties the local copy in the Sent folder to the email
// the server keeps there, so syncing finds it instead of adding it again. The
// copy received when the message was also sent to oneself is another email and
// keeps its own id.
func (h *Handler) cacheJMAPSentMessageID(ctx context.Context, accountID, folderID string, msg *message.OutgoingMessage, emailID string) {
	emailID = strings.TrimSpace(emailID)
	if emailID == "" {
		return
	}
	localID, err := h.db.GetMessageLocalIDByInternetIDInternal(ctx, accountID, msg.MessageID)
	if err != nil || localID == 0 {
		return
	}
	if err := h.db.SetFolderCopyProviderID(ctx, localID, folderID, emailID); err != nil {
		log.Printf("jmap sent copy account=%s message=%d: %v", accountID, localID, err)
	}
}
