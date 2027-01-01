package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/mail"
	"strings"
	"time"

	goimap "github.com/emersion/go-imap/v2"

	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	imapclient "github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	smtpclient "github.com/cristianadrielbraun/gofer/internal/mail/smtp"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type outgoingAddressSnapshot struct {
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
}

type outgoingAttachmentSnapshot struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Path        string `json:"path,omitempty"`
	Size        int64  `json:"size,omitempty"`
	ContentID   string `json:"content_id,omitempty"`
	Inline      bool   `json:"inline,omitempty"`
}

type outgoingMessageSnapshot struct {
	FromName             string                        `json:"from_name,omitempty"`
	FromEmail            string                        `json:"from_email"`
	ReplyTo              []outgoingAddressSnapshot     `json:"reply_to,omitempty"`
	To                   []outgoingAddressSnapshot     `json:"to"`
	CC                   []outgoingAddressSnapshot     `json:"cc,omitempty"`
	BCC                  []outgoingAddressSnapshot     `json:"bcc,omitempty"`
	Subject              string                        `json:"subject,omitempty"`
	TextBody             string                        `json:"text_body,omitempty"`
	HTMLBody             string                        `json:"html_body,omitempty"`
	CalendarReply        string                        `json:"calendar_reply,omitempty"`
	CalendarNotification *message.CalendarNotification `json:"calendar_notification,omitempty"`
	CalendarForward      string                        `json:"calendar_forward,omitempty"`
	InReplyTo            string                        `json:"in_reply_to,omitempty"`
	References           string                        `json:"references,omitempty"`
	MessageID            string                        `json:"message_id"`
	Date                 time.Time                     `json:"date"`
	Attachments          []outgoingAttachmentSnapshot  `json:"attachments,omitempty"`
	IdentityID           string                        `json:"identity_id,omitempty"`
	// IdentitySMTP sends the message through the identity's own server.
	IdentitySMTP bool `json:"identity_smtp,omitempty"`
	// DraftRevision is the version of the draft Gofer had saved when this was
	// queued, for drafts in Gmail, Outlook and JMAP accounts. Sync can drop
	// such a draft's stored body, so after sending, this version tells whether
	// the draft was saved again since, not the body.
	DraftRevision string `json:"draft_revision,omitempty"`
	// DraftVersion ties the send to the editor's last save. DraftContent
	// fingerprints that saved draft, which can differ from what the user
	// submitted before the next autosave.
	DraftVersion string `json:"draft_version,omitempty"`
	DraftContent string `json:"draft_content,omitempty"`
	KeepDraft    bool   `json:"keep_draft,omitempty"`
}

type sentCopyIMAPClient interface {
	AppendMessage(ctx context.Context, remoteName string, raw []byte, flags []goimap.Flag, date time.Time) (imapclient.AppendResult, error)
	FindUIDByMessageIDWithValidity(ctx context.Context, remoteName, messageID string) (uint32, uint32, error)
	FindUIDByHeaderWithValidity(ctx context.Context, remoteName, headerName, headerValue string) (uint32, uint32, error)
	DeleteMessagesIfUIDValidity(ctx context.Context, folderRemoteName string, uids []uint32, expectedUIDValidity uint32) (bool, error)
	Close() error
}

type sentCopyIMAPClientFactory func(ctx context.Context, cfg *models.AccountConfig, password string) (sentCopyIMAPClient, error)

func snapshotOutgoingMessage(msg *message.OutgoingMessage) outgoingMessageSnapshot {
	return outgoingMessageSnapshot{
		FromName:             msg.FromName,
		FromEmail:            msg.FromEmail,
		ReplyTo:              snapshotOutgoingAddresses(msg.ReplyTo),
		To:                   snapshotOutgoingAddresses(msg.To),
		CC:                   snapshotOutgoingAddresses(msg.CC),
		BCC:                  snapshotOutgoingAddresses(msg.Bcc),
		Subject:              msg.Subject,
		TextBody:             msg.TextBody,
		HTMLBody:             msg.HTMLBody,
		CalendarReply:        msg.CalendarReply,
		CalendarNotification: msg.CalendarNotification,
		CalendarForward:      msg.CalendarForward,
		InReplyTo:            msg.InReplyTo,
		References:           msg.References,
		MessageID:            msg.MessageID,
		Date:                 msg.Date,
		Attachments:          snapshotOutgoingAttachments(msg.Attachments),
		IdentityID:           msg.IdentityID,
		IdentitySMTP:         msg.IdentitySMTP,
	}
}

func (snapshot outgoingMessageSnapshot) outgoingMessage() *message.OutgoingMessage {
	return &message.OutgoingMessage{
		FromName:             snapshot.FromName,
		FromEmail:            snapshot.FromEmail,
		ReplyTo:              restoreOutgoingAddresses(snapshot.ReplyTo),
		To:                   restoreOutgoingAddresses(snapshot.To),
		CC:                   restoreOutgoingAddresses(snapshot.CC),
		Bcc:                  restoreOutgoingAddresses(snapshot.BCC),
		Subject:              snapshot.Subject,
		TextBody:             snapshot.TextBody,
		HTMLBody:             snapshot.HTMLBody,
		CalendarReply:        snapshot.CalendarReply,
		CalendarNotification: snapshot.CalendarNotification,
		CalendarForward:      snapshot.CalendarForward,
		InReplyTo:            snapshot.InReplyTo,
		References:           snapshot.References,
		MessageID:            snapshot.MessageID,
		Date:                 snapshot.Date,
		Attachments:          restoreOutgoingAttachments(snapshot.Attachments),
		IdentityID:           snapshot.IdentityID,
		IdentitySMTP:         snapshot.IdentitySMTP,
	}
}

// sentCopyMIME returns send's MIME data as the sender keeps it in Sent, with
// the Bcc that mail sent over SMTP leaves out.
func (snapshot outgoingMessageSnapshot) sentCopyMIME(send storage.OutgoingSend) ([]byte, error) {
	raw, err := message.WithBcc(send.MIMEData, restoreOutgoingAddresses(snapshot.BCC))
	if err != nil {
		return nil, fmt.Errorf("add Bcc to Sent copy: %w", err)
	}
	return raw, nil
}

// datedForSendingNow returns a scheduled send's MIME data and snapshot with
// the date it goes out when it is sent before its time. One whose time has
// passed keeps its date, as every retry does: an earlier attempt may already
// have delivered it.
func datedForSendingNow(send storage.OutgoingSend) (mimeData, messageJSON []byte, err error) {
	var snapshot outgoingMessageSnapshot
	if err := json.Unmarshal(send.MessageJSON, &snapshot); err != nil {
		return nil, nil, fmt.Errorf("decode outgoing message: %w", err)
	}
	now := time.Now().UTC()
	if !snapshot.Date.After(now) {
		return send.MIMEData, send.MessageJSON, nil
	}
	snapshot.Date = now
	if mimeData, err = message.WithDate(send.MIMEData, now); err != nil {
		return nil, nil, err
	}
	if messageJSON, err = json.Marshal(snapshot); err != nil {
		return nil, nil, fmt.Errorf("encode outgoing message: %w", err)
	}
	return mimeData, messageJSON, nil
}

func snapshotOutgoingAddresses(addresses []*mail.Address) []outgoingAddressSnapshot {
	out := make([]outgoingAddressSnapshot, 0, len(addresses))
	for _, address := range addresses {
		if address != nil && strings.TrimSpace(address.Address) != "" {
			out = append(out, outgoingAddressSnapshot{Name: address.Name, Address: address.Address})
		}
	}
	return out
}

func restoreOutgoingAddresses(addresses []outgoingAddressSnapshot) []*mail.Address {
	out := make([]*mail.Address, 0, len(addresses))
	for _, address := range addresses {
		out = append(out, &mail.Address{Name: address.Name, Address: address.Address})
	}
	return out
}

func snapshotOutgoingAttachments(attachments []message.OutgoingAttachment) []outgoingAttachmentSnapshot {
	out := make([]outgoingAttachmentSnapshot, 0, len(attachments))
	for _, attachment := range attachments {
		out = append(out, outgoingAttachmentSnapshot{
			Filename: attachment.Filename, ContentType: attachment.ContentType, Path: attachment.Path,
			Size: attachment.Size, ContentID: attachment.ContentID, Inline: attachment.Inline,
		})
	}
	return out
}

func restoreOutgoingAttachments(attachments []outgoingAttachmentSnapshot) []message.OutgoingAttachment {
	out := make([]message.OutgoingAttachment, 0, len(attachments))
	for _, attachment := range attachments {
		out = append(out, message.OutgoingAttachment{
			Filename: attachment.Filename, ContentType: attachment.ContentType, Path: attachment.Path,
			Size: attachment.Size, ContentID: attachment.ContentID, Inline: attachment.Inline,
		})
	}
	return out
}

func outgoingTransportForConfig(cfg *models.AccountConfig) string {
	if cfg != nil {
		switch strings.TrimSpace(cfg.Provider) {
		case providers.ProviderGmail:
			return storage.OutgoingTransportGmail
		case providers.ProviderOutlook:
			return storage.OutgoingTransportOutlook
		case providers.ProviderJMAP:
			return storage.OutgoingTransportJMAP
		}
	}
	return storage.OutgoingTransportSMTP
}

// outgoingTransportForMessage is how msg goes out from an account set up as
// cfg: through the own server of the identity it names, if it has one, and
// otherwise the account's way.
func outgoingTransportForMessage(cfg *models.AccountConfig, msg *message.OutgoingMessage) string {
	if msg.IdentitySMTP {
		return storage.OutgoingTransportSMTP
	}
	return outgoingTransportForConfig(cfg)
}

func buildOutgoingMIME(transport string, msg *message.OutgoingMessage) ([]byte, error) {
	if transport == storage.OutgoingTransportJMAP {
		return message.BuildMIMEMessageForJMAP(msg)
	}
	if transport == storage.OutgoingTransportGmail || transport == storage.OutgoingTransportOutlook {
		return message.BuildMIMEMessageForGraph(msg)
	}
	return message.BuildMIMEMessage(msg)
}

func (h *Handler) queueOutgoingMessage(ctx context.Context, accountID string, localMessageID int64, draftID string, msg *message.OutgoingMessage, sendAfter time.Time, scheduled bool) (storage.OutgoingSend, error) {
	return h.queueComposeMessage(ctx, composeDraftSaveResult{AccountID: accountID, MessageID: localMessageID, DraftID: draftID}, msg, sendAfter, scheduled)
}

func (h *Handler) queueComposeMessage(ctx context.Context, draft composeDraftSaveResult, msg *message.OutgoingMessage, sendAfter time.Time, scheduled bool) (storage.OutgoingSend, error) {
	accountID, localMessageID, draftID := draft.AccountID, draft.MessageID, strings.TrimSpace(draft.DraftID)
	if h.userMutationState != nil && localMessageID > 0 {
		draft, err := h.db.GetEmailByIDForUser(ctx, fmt.Sprint(localMessageID), h.userMutationState.owner)
		if err != nil || draft == nil || !draft.IsDraft || draft.AccountID != accountID {
			return storage.OutgoingSend{}, errors.New("draft not found")
		}
	}
	cfg, err := h.accountStore.GetConfig(ctx, accountID)
	if err != nil {
		return storage.OutgoingSend{}, fmt.Errorf("account not found")
	}
	if (h.userMutationState != nil || cfg.Provider == providers.ProviderOutlook) && localMessageID > 0 {
		existing, err := h.db.OutgoingSendForMessageInternal(ctx, localMessageID)
		if err != nil {
			return storage.OutgoingSend{}, err
		}
		if existing != nil && (existing.Status == storage.OutgoingSendSent || existing.Status == storage.OutgoingSendSending || existing.Status == storage.OutgoingSendAmbiguous) {
			return storage.OutgoingSend{}, errors.New("use outgoing recovery controls for this message")
		}
	}
	transport := outgoingTransportForMessage(cfg, msg)
	raw, err := buildOutgoingMIME(transport, msg)
	if err != nil {
		return storage.OutgoingSend{}, fmt.Errorf("build outgoing message: %w", err)
	}
	snapshot := snapshotOutgoingMessage(msg)
	if localMessageID > 0 && draftID != "" {
		version, err := h.db.DraftVersion(ctx, accountID, draftID, localMessageID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return storage.OutgoingSend{}, fmt.Errorf("load outgoing draft: %w", err)
		}
		// A send from another tab can be behind a save already in the
		// database. A client with just the draft ID can vouch only for
		// the initial save. Otherwise require the usual content match,
		// except where sync drops the stored body: nothing would match.
		switch {
		case version.Token == "" || draft.Version != "" && !version.Is(draft.Version):
			snapshot.KeepDraft = true
		case version.Provider:
			snapshot.DraftRevision = version.Token
		default:
			snapshot.DraftVersion = version.Token
			if !scheduled && (draft.Version != "" || version.First) {
				if snapshot.DraftContent, err = h.savedDraftContent(ctx, localMessageID); err != nil {
					// The form can still be sent, but leave that draft alone.
					log.Printf("outgoing-send: keeping unreadable draft account=%s draft=%s: %v", accountID, draftID, err)
					snapshot.KeepDraft = true
				}
			}
		}
	}
	snapshotJSON, err := json.Marshal(snapshot)
	if err != nil {
		return storage.OutgoingSend{}, fmt.Errorf("encode outgoing message: %w", err)
	}
	recipients := message.AllRecipients(msg)
	if len(recipients) == 0 {
		return storage.OutgoingSend{}, fmt.Errorf("no recipients")
	}
	queued, err := h.db.QueueOutgoingSend(ctx, storage.QueueOutgoingSendInput{
		AccountID:          accountID,
		MessageID:          localMessageID,
		DraftID:            draftID,
		Transport:          transport,
		EnvelopeFrom:       msg.FromEmail,
		EnvelopeRecipients: recipients,
		MIMEData:           raw,
		MessageJSON:        snapshotJSON,
		SendAfter:          sendAfter,
		IsScheduled:        scheduled,
	})
	if err == nil && h.userMutationState != nil {
		h.userMutationState.wake[accountID] = true
	}
	return queued, err
}

func (h *Handler) signalOutgoingWorker() {
	select {
	case h.outgoingWake <- struct{}{}:
	default:
	}
}

func (h *Handler) StartOutgoingSendWorker(ctx context.Context) {
	// Calendar servers can be slow or unavailable. Their post-delivery saves
	// must never hold up the mail queue or its independent Sent-copy worker.
	go h.runCalendarReplyWorker(ctx)
	go func() {
		if count, err := h.db.MarkInterruptedOutgoingSendsAmbiguous(ctx, "Gofer stopped while this message was being sent. It may have been delivered."); err != nil {
			log.Printf("outgoing-send: recover interrupted sends: %v", err)
		} else if count > 0 {
			log.Printf("outgoing-send: marked %d interrupted send(s) ambiguous", count)
		}
		if count, err := h.db.MarkInterruptedSentCopiesAmbiguous(ctx, "Gofer stopped while copying this message to Sent. The remote copy may already exist."); err != nil {
			log.Printf("outgoing-send: recover interrupted Sent copies: %v", err)
		} else if count > 0 {
			log.Printf("outgoing-send: marked %d interrupted Sent copy operation(s) ambiguous", count)
		}
		if count, err := h.db.MarkInterruptedIMAPDraftOperationsAmbiguous(ctx, "Gofer stopped while syncing this draft. The remote revision may already exist."); err != nil {
			log.Printf("imap-draft: recover interrupted operations: %v", err)
		} else if count > 0 {
			log.Printf("imap-draft: marked %d interrupted operation(s) ambiguous", count)
		}
		h.prepareMigratedOutgoingSends(ctx)
		h.runDueOutgoingSends(ctx)
		h.runDueSentCopies(ctx)
		h.runDueIMAPDraftOperations(ctx)
		h.runDueOutlookDraftLeftovers(ctx)

		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-h.outgoingWake:
				h.runDueOutgoingSends(ctx)
				h.runDueSentCopies(ctx)
				h.runDueIMAPDraftOperations(ctx)
				h.runDueOutlookDraftLeftovers(ctx)
			case <-ticker.C:
				h.runDueOutgoingSends(ctx)
				h.runDueSentCopies(ctx)
				h.runDueIMAPDraftOperations(ctx)
				h.runDueOutlookDraftLeftovers(ctx)
			}
		}
	}()
}

func (h *Handler) prepareMigratedOutgoingSends(ctx context.Context) {
	sends, err := h.db.ListUnpreparedOutgoingSends(ctx)
	if err != nil {
		log.Printf("outgoing-send: list migrated sends: %v", err)
		return
	}
	for _, send := range sends {
		msg, err := h.outgoingMessageFromDraft(ctx, send.MessageID)
		if err != nil {
			_ = h.db.MarkPendingOutgoingSendFailed(ctx, send.ID, err.Error())
			continue
		}
		cfg, err := h.accountStore.GetConfig(ctx, send.AccountID)
		if err != nil {
			_ = h.db.MarkPendingOutgoingSendFailed(ctx, send.ID, "account not found")
			continue
		}
		transport := outgoingTransportForMessage(cfg, msg)
		raw, err := buildOutgoingMIME(transport, msg)
		if err != nil {
			_ = h.db.MarkPendingOutgoingSendFailed(ctx, send.ID, err.Error())
			continue
		}
		snapshotJSON, err := json.Marshal(snapshotOutgoingMessage(msg))
		if err != nil {
			_ = h.db.MarkPendingOutgoingSendFailed(ctx, send.ID, err.Error())
			continue
		}
		if err := h.db.PrepareOutgoingSend(ctx, send.ID, send.DraftID, transport, msg.FromEmail, message.AllRecipients(msg), raw, snapshotJSON); err != nil {
			log.Printf("outgoing-send: prepare migrated send %s: %v", send.ID, err)
		}
	}
}

// runDueOutgoingSends sends every message that is due, until ctx ends. It
// takes one at a time from the queue: a message taken when Gofer is killed is
// reported as possibly delivered, so no other may be waiting for its turn.
func (h *Handler) runDueOutgoingSends(ctx context.Context) {
	for {
		sends, err := h.db.ClaimDueOutgoingSends(ctx, time.Now(), 1)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				log.Printf("outgoing-send: claim due sends: %v", err)
			}
			return
		}
		if len(sends) == 0 {
			return
		}
		for _, send := range sends {
			h.deliverOutgoingSend(ctx, send)
		}
	}
}

// Graph routes the MIME From, while the queue and Sent cache rely on
// the envelope and snapshot. Never deliver if those mailboxes disagree.
func validateOutlookQueuedSender(send storage.OutgoingSend, snapshot outgoingMessageSnapshot) error {
	if !strings.EqualFold(send.EnvelopeFrom, snapshot.FromEmail) {
		return errors.New("conflicting Outlook senders")
	}
	return nil
}

// A previously queued identity may have become a delegated mailbox since
// scheduling. Never submit that message through the identity's SMTP server.
func checkOutlookIdentitySMTP(ctx context.Context, db *storage.DB, send storage.OutgoingSend, snapshot outgoingMessageSnapshot) error {
	if err := validateOutlookQueuedSender(send, snapshot); err != nil {
		return err
	}
	box, err := db.OutlookDeliveryMailbox(ctx, send.AccountID, send.EnvelopeFrom, send.MIMEData)
	if err != nil {
		return err
	}
	if box != "" {
		return errors.New("conflicting Outlook senders")
	}
	return nil
}

func (h *Handler) deliverOutgoingSend(parent context.Context, send storage.OutgoingSend) {
	var snapshot outgoingMessageSnapshot
	if err := json.Unmarshal(send.MessageJSON, &snapshot); err != nil {
		h.finishOutgoingSend(send, storage.OutgoingSendFailed, fmt.Errorf("decode outgoing message: %w", err))
		return
	}
	msg := snapshot.outgoingMessage()
	cfg, err := h.accountStore.GetConfig(parent, send.AccountID)
	if err != nil {
		if h.requeueStoppedSend(parent, send) {
			return
		}
		h.finishOutgoingSend(send, storage.OutgoingSendFailed, fmt.Errorf("account not found"))
		return
	}
	// A message scheduled, or held for undo, from a shared mailbox that was
	// turned off since isn't sent from it either. It stays failed, to be
	// retried once the mailbox is on again.
	if off, err := h.db.SharedMailboxOff(parent, send.AccountID, send.EnvelopeFrom); err != nil {
		if h.requeueStoppedSend(parent, send) {
			return
		}
		err = fmt.Errorf("check the shared mailbox: %w", err)
		if send.AttemptCount < outgoingSendMaxAttempts {
			h.finishOutgoingSendRetry(send, markOutgoingSendRetryable(err))
		} else {
			h.finishOutgoingSend(send, storage.OutgoingSendFailed, err)
		}
		return
	} else if off {
		h.finishOutgoingSend(send, storage.OutgoingSendFailed, errComposeSharedMailboxOff)
		return
	}

	sendCtx, cancel := outgoingSendContext(parent)
	defer cancel()
	unlock, err := h.beforeCalendarReplySend(sendCtx, send, msg)
	defer unlock()
	if err != nil {
		if h.requeueStoppedSend(parent, send) {
			return
		}
		if errors.Is(err, errOutgoingSendRetryable) && send.AttemptCount < outgoingSendMaxAttempts {
			h.finishOutgoingSendRetry(send, err)
		} else {
			h.finishOutgoingSend(send, storage.OutgoingSendFailed, err)
		}
		return
	}
	status := storage.OutgoingSendFailed
	var providerMessageID, providerToken string
	outlookSMTP := false
	switch send.Transport {
	case storage.OutgoingTransportGmail:
		providerMessageID, providerToken, err = h.sendGmailAPIRaw(sendCtx, cfg, send.MIMEData)
	case storage.OutgoingTransportOutlook:
		if err = validateOutlookQueuedSender(send, snapshot); err != nil {
			break
		}
		var box string
		box, err = h.db.OutlookDeliveryMailbox(sendCtx, send.AccountID, send.EnvelopeFrom, send.MIMEData)
		if err != nil {
			break
		}
		if box == "" {
			outlookSMTP, err = h.sendOutlookSMTPRaw(sendCtx, cfg, send)
		}
		if !outlookSMTP {
			providerToken, err = h.sendOutlookGraphRaw(sendCtx, cfg, box, send.MIMEData)
		}
	case storage.OutgoingTransportJMAP:
		providerMessageID, err = h.sendJMAPOutgoingRaw(sendCtx, cfg, send)
	case storage.OutgoingTransportSMTP:
		if cfg.Provider == providers.ProviderOutlook {
			if err = checkOutlookIdentitySMTP(sendCtx, h.db, send, snapshot); err != nil {
				break
			}
		}
		if snapshot.IdentitySMTP {
			err = h.sendIdentitySMTPOutgoingRaw(sendCtx, send, snapshot.IdentityID)
		} else {
			err = h.sendSMTPOutgoingRaw(sendCtx, cfg, send)
		}
	default:
		err = fmt.Errorf("unsupported outgoing transport %q", send.Transport)
	}
	if err != nil {
		if errors.Is(err, storage.ErrOutlookLookup) {
			err = markOutgoingSendRetryable(storage.ErrOutlookLookup)
		}
		if errors.Is(err, errOutgoingSendAmbiguous) {
			status = storage.OutgoingSendAmbiguous
		} else if h.requeueStoppedSend(parent, send) {
			return
		} else if errors.Is(err, errOutgoingSendReconnect) {
			h.finishOutgoingSend(send, status, err)
			return
		} else if errors.Is(err, errOutgoingSendRetryable) && send.AttemptCount < outgoingSendMaxAttempts {
			h.finishOutgoingSendRetry(send, err)
			return
		} else if errors.Is(err, errOutgoingSendRetryable) {
			err = fmt.Errorf("send failed after %d attempts: %s", send.AttemptCount, outgoingSendErrorText(err))
		}
		h.finishOutgoingSend(send, status, err)
		return
	}

	if send.Transport == storage.OutgoingTransportJMAP {
		// The copy goes where the server kept it, which depends on the
		// JMAP account the message went out through.
		if folderID, err := jmapSentFolder(parent, h.db, send.AccountID, msg.FromEmail, providerMessageID); err != nil {
			log.Printf("outgoing-send: find JMAP Sent folder for %s: %v", send.ID, err)
		} else {
			h.saveSentMessageSnapshotIn(parent, send.AccountID, folderID, msg, send.MIMEData)
			h.cacheJMAPSentMessageID(parent, send.AccountID, folderID, msg, providerMessageID)
		}
	} else {
		h.saveSentMessageSnapshot(parent, send.AccountID, msg, send.MIMEData)
	}
	if send.Transport == storage.OutgoingTransportGmail {
		h.cacheGmailSentMessageID(parent, send.AccountID, msg, providerToken, providerMessageID)
	}
	// Microsoft renames a message sent over SMTP, so Graph can't find its
	// Sent copy by the Message-ID yet. Sync matches the copy instead.
	if send.Transport == storage.OutgoingTransportOutlook && !outlookSMTP {
		h.cacheOutlookSentMessageID(parent, send.AccountID, msg, providerToken)
	}
	needsSentCopy := send.Transport == storage.OutgoingTransportSMTP
	if err := h.db.CompleteOutgoingSend(parent, send.ID, msg.MessageID, needsSentCopy); err != nil {
		log.Printf("outgoing-send: complete %s: %v", send.ID, err)
		return
	}
	h.cleanupDeliveredDraft(parent, send)
	extra := map[string]any{}
	// Without a Sent folder the copy can't be kept; the page says so instead
	// of only "Message sent".
	if needsSentCopy {
		folderID, _, err := h.db.SentFolderFor(parent, send.AccountID, send.EnvelopeFrom)
		noteMissingSent(extra, folderID, err)
	}
	if send.Transport == storage.OutgoingTransportGmail {
		if warning := mailpkg.GmailFromWarning(send.MIMEData, h.gmailSentFrom(sendCtx, providerToken, providerMessageID)); warning != "" {
			extra["from_warning"] = warning
			// The alias is likely gone from Gmail: take it out of the From menu.
			if h.syncer != nil {
				if err := h.syncer.RefreshProviderIdentities(parent, send.AccountID); err != nil {
					log.Printf("outgoing-send: refresh identities %s after a changed From: %v", send.AccountID, err)
				}
			}
		}
	}
	h.publishOutgoingResultWithPayload(send, "sent", "", extra)
}

// noteMissingSent tells the page, in a send result's payload, that no copy
// of the message could be kept for want of a Sent folder (folderID "" with no
// error), or of one in the shared mailbox it was sent as. Then the page names
// that mailbox, and where one of its folders can be chosen, which.
func noteMissingSent(payload map[string]any, folderID string, err error) {
	var shared *storage.SharedFolderMissingError
	switch {
	case errors.As(err, &shared):
		payload["missing_folder"], payload["missing_folder_shared"] = "sent", true
		if shared.Choosable {
			payload["missing_folder_mailbox"] = shared.Mailbox
		}
	case err == nil && folderID == "":
		payload["missing_folder"] = "sent"
	}
}

// runDueSentCopies saves due Sent copies one at a time. Copies that have not
// started stay queued if Gofer stops, rather than being marked as possibly saved.
func (h *Handler) runDueSentCopies(ctx context.Context) {
	for {
		sends, err := h.db.ClaimDueSentCopies(ctx, time.Now(), 1)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				log.Printf("outgoing-send: claim due Sent copies: %v", err)
			}
			return
		}
		if len(sends) == 0 {
			return
		}
		for _, send := range sends {
			h.reconcileSentCopy(ctx, send)
		}
	}
}

func (h *Handler) reconcileSentCopy(parent context.Context, send storage.OutgoingSend) {
	// A message sent as a shared mailbox is kept in that mailbox's Sent.
	folderID, remoteName, err := h.db.SentFolderFor(parent, send.AccountID, send.EnvelopeFrom)
	var sharedMissing *storage.SharedFolderMissingError
	if errors.As(err, &sharedMissing) {
		h.finishSentCopy(send, storage.SentCopyFailed, errors.New(models.NoSharedSentFolderError))
		return
	}
	if err != nil {
		h.finishSentCopy(send, storage.SentCopyFailed, fmt.Errorf("load Sent folder: %w", err))
		return
	}
	if folderID == "" {
		h.finishSentCopy(send, storage.SentCopyFailed, errors.New(models.NoSentFolderError))
		return
	}
	if remoteName == "" {
		h.finishSentCopy(send, storage.SentCopyFailed, fmt.Errorf("remote Sent folder is not available"))
		return
	}
	cfg, err := h.accountStore.GetConfig(parent, send.AccountID)
	if err != nil {
		h.finishSentCopy(send, storage.SentCopyFailed, fmt.Errorf("account not found"))
		return
	}
	if cfg.Provider != providers.ProviderIMAP {
		// Sent through an identity's own server; the provider files it.
		h.fileProviderSentCopy(parent, send, cfg, folderID)
		return
	}
	password, err := h.resolvePassword(parent, cfg, send.AccountID)
	if err != nil {
		h.finishSentCopy(send, storage.SentCopyFailed, fmt.Errorf("get IMAP credentials: %w", err))
		return
	}
	factory := h.sentCopyIMAPFactory
	if factory == nil {
		factory = func(ctx context.Context, cfg *models.AccountConfig, password string) (sentCopyIMAPClient, error) {
			return imapclient.DefaultPool.Get(ctx, cfg, password)
		}
	}
	client, err := factory(parent, cfg, password)
	if err != nil {
		h.finishSentCopy(send, storage.SentCopyFailed, fmt.Errorf("connect to IMAP for Sent copy: %w", err))
		return
	}
	defer client.Close()

	var snapshot outgoingMessageSnapshot
	if err := json.Unmarshal(send.MessageJSON, &snapshot); err != nil {
		h.finishSentCopy(send, storage.SentCopyFailed, fmt.Errorf("decode Sent copy message: %w", err))
		return
	}
	messageID := strings.TrimSpace(snapshot.MessageID)
	if messageID == "" {
		messageID = strings.TrimSpace(send.SentMessageID)
	}

	if send.SentCopyStatus == storage.SentCopyAmbiguous {
		uid, uidValidity, err := client.FindUIDByMessageIDWithValidity(parent, remoteName, messageID)
		if err != nil {
			h.finishSentCopy(send, storage.SentCopyAmbiguous, fmt.Errorf("check ambiguous Sent copy: %w", err))
			return
		}
		if uid > 0 {
			h.completeSentCopy(parent, send, folderID, uid, uidValidity)
			return
		}
	}

	raw, err := snapshot.sentCopyMIME(send)
	if err != nil {
		h.finishSentCopy(send, storage.SentCopyFailed, err)
		return
	}
	result, err := client.AppendMessage(parent, remoteName, raw, []goimap.Flag{goimap.FlagSeen}, snapshot.Date)
	if err != nil {
		status := storage.SentCopyFailed
		if imapclient.IsAppendAmbiguous(err) {
			status = storage.SentCopyAmbiguous
		}
		h.finishSentCopy(send, status, err)
		return
	}
	uid := result.UID
	if uid == 0 {
		if foundUID, foundUIDValidity, findErr := client.FindUIDByMessageIDWithValidity(parent, remoteName, messageID); findErr == nil {
			uid = foundUID
			if result.UIDValidity == 0 {
				result.UIDValidity = foundUIDValidity
			}
		} else {
			log.Printf("outgoing-send: find appended Sent copy account=%s message=%s: %v", send.AccountID, messageID, findErr)
		}
	}
	h.completeSentCopy(parent, send, folderID, uid, result.UIDValidity)
}

// fileProviderSentCopy files a message sent through an identity's own server
// in a Gmail or JMAP account's Sent, and links the local Sent copy to it.
func (h *Handler) fileProviderSentCopy(ctx context.Context, send storage.OutgoingSend, cfg *models.AccountConfig, folderID string) {
	var snapshot outgoingMessageSnapshot
	if err := json.Unmarshal(send.MessageJSON, &snapshot); err != nil {
		h.finishSentCopy(send, storage.SentCopyFailed, fmt.Errorf("decode Sent copy message: %w", err))
		return
	}
	raw, err := snapshot.sentCopyMIME(send)
	if err != nil {
		h.finishSentCopy(send, storage.SentCopyFailed, err)
		return
	}
	var providerID string
	switch cfg.Provider {
	case providers.ProviderGmail:
		var token string
		if h.mailCredentials() == nil {
			err = errors.New("google oauth not configured")
		} else if token, err = h.mailCredentials().GetOAuthTokenForAccount(ctx, send.AccountID); err == nil {
			request := func(ctx context.Context, method, endpoint string, body, out any) error {
				return doGoogleJSON(ctx, method, endpoint, token, body, out)
			}
			threadID := mailpkg.GmailReplyThreadID(ctx, h.db, send.AccountID, send.MIMEData)
			providerID, err = mailpkg.FileGmailSentCopy(ctx, gmailAPIBaseURL, request, raw, snapshot.MessageID, threadID)
		}
	case providers.ProviderJMAP:
		var password string
		if password, err = h.accountStore.DecryptPassword(ctx, send.AccountID); err == nil {
			providerID, err = mailpkg.FileJMAPSentCopy(ctx, cfg, password, raw, snapshot.MessageID, snapshot.Date)
		}
	default:
		err = fmt.Errorf("Gofer can't keep a Sent copy in a %s account", cfg.Provider)
	}
	if err != nil {
		// Filing looks for an earlier copy first, so trying again is safe.
		h.finishSentCopy(send, storage.SentCopyAmbiguous, err)
		return
	}
	if localID, err := h.db.GetMessageLocalIDByInternetIDInternal(ctx, send.AccountID, snapshot.MessageID); err == nil && localID > 0 {
		if err := h.db.SetFolderCopyProviderID(ctx, localID, folderID, providerID); err != nil {
			log.Printf("outgoing-send: link Sent copy account=%s message=%d: %v", send.AccountID, localID, err)
		}
	}
	h.completeSentCopy(ctx, send, folderID, 0, 0)
}

func (h *Handler) completeSentCopy(ctx context.Context, send storage.OutgoingSend, folderID string, uid, uidValidity uint32) {
	if uid > 0 {
		localID, err := h.db.GetMessageLocalIDByInternetIDInternal(ctx, send.AccountID, send.SentMessageID)
		if err == nil && localID > 0 {
			storedUIDValidity, validityErr := h.db.GetStoredUIDValidity(ctx, folderID)
			if validityErr != nil {
				log.Printf("outgoing-send: read Sent UID validity account=%s: %v", send.AccountID, validityErr)
			} else if uidValidity > 0 && storedUIDValidity > 0 && uidValidity != storedUIDValidity {
				log.Printf("outgoing-send: skip Sent UID link account=%s uidvalidity=%d stored=%d", send.AccountID, uidValidity, storedUIDValidity)
			} else if err := h.db.SetMessageFolderRemoteUID(ctx, localID, folderID, uid); err != nil {
				log.Printf("outgoing-send: link Sent UID account=%s message=%d uid=%d: %v", send.AccountID, localID, uid, err)
			}
		}
	}
	if err := h.db.CompleteSentCopy(ctx, send.ID, uid, uidValidity); err != nil {
		log.Printf("outgoing-send: complete Sent copy %s: %v", send.ID, err)
		nextAttempt := h.outgoingNowUTC().Add(sentCopyRetryDelayWithJitter(send.SentCopyAttempts, h.outgoingRandomValue()))
		if retryErr := h.db.FinishSentCopyWithError(context.Background(), send.ID, storage.SentCopyAmbiguous, "The remote Sent copy exists, but Gofer could not save its result: "+err.Error(), nextAttempt); retryErr != nil {
			log.Printf("outgoing-send: schedule Sent copy reconciliation %s: %v", send.ID, retryErr)
		}
	}
}

func (h *Handler) finishSentCopy(send storage.OutgoingSend, status string, err error) {
	errText := "Failed to copy message to the remote Sent folder."
	if err != nil {
		errText = sanitizeOutgoingErrorText(err.Error())
	}
	nextAttempt := h.outgoingNowUTC().Add(sentCopyRetryDelayWithJitter(send.SentCopyAttempts, h.outgoingRandomValue()))
	if dbErr := h.db.FinishSentCopyWithError(context.Background(), send.ID, status, errText, nextAttempt); dbErr != nil {
		log.Printf("outgoing-send: finish Sent copy %s: %v", send.ID, dbErr)
		return
	}
	log.Printf("outgoing-send: Sent copy %s %s; retry at %s: %s", send.ID, status, nextAttempt.Format(time.RFC3339), errText)
}

func sentCopyRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 7 {
		attempt = 7
	}
	return 30 * time.Second * time.Duration(1<<(attempt-1))
}

var errOutgoingSendAmbiguous = errors.New("outgoing send status is ambiguous")
var errOutgoingSendRetryable = errors.New("outgoing send can be retried")
var errOutgoingSendReconnect = errors.New("outgoing account authorization requires reconnect")

const outgoingSendMaxAttempts = 12

func markOutgoingSendRetryable(err error) error {
	return markOutgoingSendRetryablePreserving(err)
}

func outgoingSendErrorText(err error) string {
	if err == nil {
		return "Temporary send failure."
	}
	return sanitizeOutgoingErrorText(strings.TrimSpace(strings.TrimPrefix(err.Error(), errOutgoingSendRetryable.Error()+":")))
}

func providerSendStatusRetryable(status int) bool {
	return status == http.StatusRequestTimeout ||
		status == http.StatusTooEarly ||
		status == http.StatusTooManyRequests ||
		status >= http.StatusInternalServerError
}

func outgoingSendRetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 8 {
		attempt = 8
	}
	delay := 30 * time.Second * time.Duration(1<<(attempt-1))
	if delay > time.Hour {
		return time.Hour
	}
	return delay
}

func (h *Handler) sendSMTPOutgoingRaw(ctx context.Context, cfg *models.AccountConfig, send storage.OutgoingSend) error {
	startedAt := time.Now()
	queueWait := time.Duration(0)
	if !send.CreatedAt.IsZero() {
		queueWait = time.Since(send.CreatedAt)
		if queueWait < 0 {
			queueWait = 0
		}
	}
	password, err := h.resolvePassword(ctx, cfg, send.AccountID)
	if err != nil {
		h.recordSMTPDelivery(models.SendFailed, smtpclient.DeliveryTiming{Total: time.Since(startedAt), QueueWait: queueWait})
		return fmt.Errorf("failed to get credentials")
	}
	smtpPassword := password
	if cfg.SmtpUsername != "" {
		if decrypted, err := h.accountStore.DecryptSmtpPassword(ctx, send.AccountID); err == nil && decrypted != "" {
			smtpPassword = decrypted
		}
	}
	return h.deliverSMTPOutgoing(ctx, cfg, smtpPassword, send, startedAt, queueWait)
}

// sendIdentitySMTPOutgoingRaw sends a queued message through the own SMTP
// server of the identity it is sent as, with the server and password the
// identity has now.
func (h *Handler) sendIdentitySMTPOutgoingRaw(ctx context.Context, send storage.OutgoingSend, identityID string) error {
	startedAt := time.Now()
	identities, err := h.db.ListAccountIdentitiesInternal(ctx, send.AccountID)
	if err != nil {
		return markOutgoingSendRetryable(err)
	}
	cfg, password, err := identitySMTPRoute(ctx, h.accountStore, identities, identityID)
	if err != nil {
		return err
	}
	return h.deliverSMTPOutgoing(ctx, cfg, password, send, startedAt, 0)
}

func (h *Handler) deliverSMTPOutgoing(ctx context.Context, cfg *models.AccountConfig, smtpPassword string, send storage.OutgoingSend, startedAt time.Time, queueWait time.Duration) error {
	result, err, timing := smtpclient.SendRawMessageWithTiming(ctx, cfg, smtpPassword, send.EnvelopeFrom, send.EnvelopeRecipients, send.MIMEData)
	timing.Total = time.Since(startedAt)
	timing.QueueWait = queueWait
	h.recordSMTPDelivery(result, timing)
	h.recordSharedSenderResult(ctx, send, result, err)
	if err != nil {
		if result == models.SendAmbiguous {
			return fmt.Errorf("%w: %v", errOutgoingSendAmbiguous, err)
		}
		if smtpclient.IsRetryable(err) {
			return markOutgoingSendRetryable(err)
		}
		return err
	}
	if result == models.SendAmbiguous {
		return errOutgoingSendAmbiguous
	}
	if result != models.SendSuccess {
		return fmt.Errorf("failed to send message")
	}
	return nil
}

type smtpDeliveryProfileState struct {
	Samples     int
	Successes   int
	Failures    int
	Ambiguous   int
	Connections int
	Messages    int
	ConnectAuth time.Duration
	Data        time.Duration
	Total       time.Duration
	QueueWait   time.Duration
}

func (h *Handler) recordSMTPDelivery(result models.SendResult, timing smtpclient.DeliveryTiming) {
	h.smtpProfileMu.Lock()
	defer h.smtpProfileMu.Unlock()
	h.smtpProfile.Samples++
	switch result {
	case models.SendSuccess:
		h.smtpProfile.Successes++
	case models.SendAmbiguous:
		h.smtpProfile.Ambiguous++
	default:
		h.smtpProfile.Failures++
	}
	if timing.ConnectionEstablished {
		h.smtpProfile.Connections++
	}
	if timing.MessagesPerConnection > 0 {
		h.smtpProfile.Messages += timing.MessagesPerConnection
	}
	h.smtpProfile.ConnectAuth += timing.ConnectAuth
	h.smtpProfile.Data += timing.Data
	h.smtpProfile.Total += timing.Total
	h.smtpProfile.QueueWait += timing.QueueWait
}

func (h *Handler) smtpDeliveryProfile() models.MailSMTPAdminProfile {
	h.smtpProfileMu.RLock()
	defer h.smtpProfileMu.RUnlock()
	profile := h.smtpProfile
	return models.MailSMTPAdminProfile{
		Samples:          profile.Samples,
		Successes:        profile.Successes,
		Failures:         profile.Failures,
		Ambiguous:        profile.Ambiguous,
		Connections:      profile.Connections,
		Messages:         profile.Messages,
		AvgConnectAuthMs: averageDurationMilliseconds(profile.ConnectAuth, profile.Samples),
		AvgDataMs:        averageDurationMilliseconds(profile.Data, profile.Samples),
		AvgTotalMs:       averageDurationMilliseconds(profile.Total, profile.Samples),
		AvgQueueWaitMs:   averageDurationMilliseconds(profile.QueueWait, profile.Samples),
	}
}

func averageDurationMilliseconds(total time.Duration, samples int) int64 {
	if samples <= 0 {
		return 0
	}
	return total.Milliseconds() / int64(samples)
}

// requeueStoppedSend puts a send back in the queue when it didn't go out
// because Gofer is stopping (ctx has ended), and reports whether that was the
// case. The next start sends it right away. Only call it for a send that
// certainly wasn't delivered, never for an ambiguous one.
func (h *Handler) requeueStoppedSend(ctx context.Context, send storage.OutgoingSend) bool {
	if ctx.Err() == nil {
		return false
	}
	if err := h.db.FinishOutgoingSendWithRetry(context.Background(), send.ID, send.LastError, h.outgoingNowUTC()); err != nil {
		log.Printf("outgoing-send: requeue %s while stopping: %v", send.ID, err)
	}
	return true
}

func (h *Handler) finishOutgoingSendRetry(send storage.OutgoingSend, err error) {
	errText := "Temporary send failure."
	if err != nil {
		errText = outgoingSendErrorText(err)
	}
	now := h.outgoingNowUTC()
	delay := outgoingSendRetryDelayWithJitter(send.AttemptCount, h.outgoingRandomValue())
	nextAttempt := now.Add(delay)
	if providerRetryAt, ok := retryAfterAt(err, now); ok && providerRetryAt.After(nextAttempt) {
		nextAttempt = providerRetryAt
		delay = nextAttempt.Sub(now)
	}
	if dbErr := h.db.FinishOutgoingSendWithRetry(context.Background(), send.ID, errText, nextAttempt); dbErr != nil {
		log.Printf("outgoing-send: schedule retry %s: %v", send.ID, dbErr)
		return
	}
	log.Printf("outgoing-send: retry %s attempt=%d at=%s: %s", send.ID, send.AttemptCount, nextAttempt.Format(time.RFC3339), errText)
	h.publishOutgoingResultWithPayload(send, "retrying", errText, map[string]any{
		"attempt":          send.AttemptCount,
		"next_attempt_at":  nextAttempt.Format(time.RFC3339),
		"retry_in_seconds": retryInSeconds(delay),
	})
}

func (h *Handler) finishOutgoingSend(send storage.OutgoingSend, status string, err error) {
	errText := "Failed to send message."
	if err != nil {
		errText = sanitizeOutgoingErrorText(err.Error())
	}
	if dbErr := h.db.FinishOutgoingSendWithError(context.Background(), send.ID, status, errText); dbErr != nil {
		log.Printf("outgoing-send: finish %s: %v", send.ID, dbErr)
	}
	eventStatus := "failed"
	if status == storage.OutgoingSendAmbiguous {
		eventStatus = "ambiguous"
	}
	h.publishOutgoingResult(send, eventStatus, errText)
}

func (h *Handler) publishOutgoingResult(send storage.OutgoingSend, status, errText string) {
	h.publishOutgoingResultWithPayload(send, status, errText, nil)
}

func (h *Handler) publishOutgoingResultWithPayload(send storage.OutgoingSend, status, errText string, extra map[string]any) {
	if h.syncer == nil {
		return
	}
	payload := map[string]any{"send_id": send.ID}
	for key, value := range extra {
		payload[key] = value
	}
	event := mailpkg.Event{Type: mailpkg.EventSendResult, AccountID: send.AccountID, Status: status, Error: errText, Payload: payload}
	h.syncer.Events().Publish(event)
}

func (h *Handler) cleanupDeliveredDraft(ctx context.Context, send storage.OutgoingSend) {
	if strings.TrimSpace(send.DraftID) == "" {
		return
	}
	draftProvider, err := h.db.GetDraftProviderInfoInternal(ctx, send.AccountID, send.DraftID)
	if err != nil {
		log.Printf("outgoing-send: read draft account=%s draft=%s: %v", send.AccountID, send.DraftID, err)
		return
	}
	folderID, err := h.discardDeliveredDraft(ctx, send)
	if err != nil {
		log.Printf("outgoing-send: delete delivered draft account=%s draft=%s: %v", send.AccountID, send.DraftID, err)
		return
	}
	if folderID == "" {
		return
	}
	h.publishMutation(send.AccountID, folderID)
	if send.Transport == storage.OutgoingTransportSMTP {
		h.signalOutgoingWorker()
	}
	if draftProvider == nil || draftProvider.MessageID != send.MessageID || strings.TrimSpace(draftProvider.ProviderMessageID) == "" {
		return
	}
	// The draft is in the account it was written in, also when the message
	// went out through the server of one of its identities.
	var deleteErr error
	switch draftProvider.AccountProvider {
	case providers.ProviderGmail:
		deleteErr = h.deleteGmailAPIDraft(ctx, send.AccountID, draftProvider.ProviderMessageID)
	case providers.ProviderOutlook:
		h.retireOutlookDraft(ctx, send.AccountID, draftProvider.ProviderMessageID)
	case providers.ProviderJMAP:
		deleteErr = h.deleteJMAPDraft(ctx, send.AccountID, send.DraftID, draftProvider.ProviderMessageID)
	}
	if deleteErr != nil {
		log.Printf("outgoing-send: delete provider draft account=%s draft=%s: %v", send.AccountID, send.DraftID, deleteErr)
	}
}

// savedDraftContent fingerprints everything a saved draft holds, so that a
// change to it that came without a new version still shows. The draft may be
// unfinished: unlike a message to send, it needs no recipients.
func (h *Handler) savedDraftContent(ctx context.Context, localMessageID int64) (string, error) {
	email, err := h.db.GetEmailByIDInternal(ctx, fmt.Sprint(localMessageID))
	if err != nil {
		return "", fmt.Errorf("load saved draft: %w", err)
	}
	if email == nil || !email.IsDraft {
		return "", errors.New("saved draft no longer exists")
	}
	data, err := json.Marshal([]any{
		contactsToAddressList([]models.Contact{email.From}),
		contactsToAddressList(email.To), contactsToAddressList(email.CC), contactsToAddressList(email.BCC),
		email.Subject, email.InReplyTo, email.References,
		unixLineBreaks(email.TextBody), unixLineBreaks(email.HTMLBody),
		snapshotOutgoingAttachments(outgoingAttachmentsFromStored(email.Attachments)),
	})
	if err != nil {
		return "", fmt.Errorf("encode saved draft: %w", err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func (h *Handler) discardDeliveredDraft(ctx context.Context, send storage.OutgoingSend) (string, error) {
	if send.DraftID == "" || send.MessageID <= 0 {
		return "", nil
	}
	version, err := h.db.DraftVersion(ctx, send.AccountID, send.DraftID, send.MessageID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read delivered draft: %w", err)
	}
	if !h.matchesDraftVersion(ctx, send, version) {
		return "", nil
	}
	return h.db.DiscardDeliveredDraft(ctx, send, version.Token)
}

func (h *Handler) deliveredSnapshotMatchesDraft(ctx context.Context, send storage.OutgoingSend) bool {
	version, err := h.db.DraftVersion(ctx, send.AccountID, send.DraftID, send.MessageID)
	return err == nil && h.matchesDraftVersion(ctx, send, version)
}

func (h *Handler) matchesDraftVersion(ctx context.Context, send storage.OutgoingSend, version storage.DraftVersion) bool {
	var delivered outgoingMessageSnapshot
	if err := json.Unmarshal(send.MessageJSON, &delivered); err != nil || delivered.KeepDraft {
		return false
	}
	if delivered.DraftRevision != "" {
		return version.Provider && version.Is(delivered.DraftRevision)
	}
	if delivered.DraftVersion != "" && !version.Is(delivered.DraftVersion) {
		return false
	}
	if delivered.DraftContent != "" {
		// What was sent may be ahead of the draft in any field, so the
		// draft is compared with itself as it was saved, not with the send.
		content, err := h.savedDraftContent(ctx, send.MessageID)
		return err == nil && content == delivered.DraftContent
	}
	delivered.DraftVersion = ""
	current, err := h.outgoingMessageFromDraft(ctx, send.MessageID)
	if err != nil {
		return false
	}
	current.MessageID = delivered.MessageID
	current.Date = delivered.Date
	// The draft keeps no way of sending, so only what was sent is compared.
	current.IdentityID, current.IdentitySMTP = delivered.IdentityID, delivered.IdentitySMTP
	// Line breaks don't count. A draft read back from the server has CRLF, as
	// MIME carries text, while the compose form sends the same text with LF.
	current.TextBody, current.HTMLBody = unixLineBreaks(current.TextBody), unixLineBreaks(current.HTMLBody)
	delivered.TextBody, delivered.HTMLBody = unixLineBreaks(delivered.TextBody), unixLineBreaks(delivered.HTMLBody)
	// Text-only compose adds a generated HTML view at delivery. That view is
	// equivalent to the unchanged draft's text, not a newer unsent edit.
	if current.HTMLBody == "" && current.TextBody != "" {
		generated := "<html><body><pre style=\"white-space:pre-wrap;font-family:sans-serif\">" + template.HTMLEscapeString(current.TextBody) + "</pre></body></html>"
		if delivered.HTMLBody == generated {
			current.HTMLBody = generated
		}
	}
	currentJSON, err := json.Marshal(snapshotOutgoingMessage(current))
	if err != nil {
		return false
	}
	deliveredJSON, err := json.Marshal(delivered)
	return err == nil && bytes.Equal(currentJSON, deliveredJSON)
}

// unixLineBreaks turns CRLF and lone CR line breaks into LF.
func unixLineBreaks(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

func (h *Handler) outgoingMessageFromDraft(ctx context.Context, localMessageID int64) (*message.OutgoingMessage, error) {
	if localMessageID <= 0 {
		return nil, fmt.Errorf("scheduled draft no longer exists")
	}
	email, err := h.db.GetEmailByIDInternal(ctx, fmt.Sprintf("%d", localMessageID))
	if err != nil {
		return nil, err
	}
	if email == nil || !email.IsDraft {
		return nil, fmt.Errorf("scheduled draft no longer exists")
	}
	to, toErr := contactAddresses(email.To)
	cc, ccErr := contactAddresses(email.CC)
	bcc, bccErr := contactAddresses(email.BCC)
	if errors.Join(toErr, ccErr, bccErr) != nil || len(to)+len(cc)+len(bcc) == 0 {
		return nil, fmt.Errorf("scheduled draft has no valid recipients")
	}
	htmlBody := strings.TrimSpace(email.HTMLBody)
	if htmlBody != "" && !strings.Contains(strings.ToLower(htmlBody), "<html") {
		htmlBody = "<html><body>" + htmlBody + "</body></html>"
	}
	inReplyTo, references := h.validComposeThreadHeaders(ctx, email.AccountID, email.From.Email, email.Subject, email.InReplyTo, email.References)
	// A draft is sent as the identity its From names, if the account still
	// has it, as the account for its own address, or else as a one-time From.
	sender := composeSender{Name: email.From.Name, Email: email.From.Email}
	if account, err := h.accountStore.GetAccountByID(ctx, email.AccountID); err == nil && account != nil {
		identities, err := h.db.ListAccountIdentitiesInternal(ctx, email.AccountID)
		if err != nil {
			return nil, err
		}
		sender, _ = draftSender(account, identities, email.From.Name, email.From.Email)
	}
	msg := &message.OutgoingMessage{
		To: to, CC: cc, Bcc: bcc,
		Subject: email.Subject, TextBody: email.TextBody, HTMLBody: htmlBody,
		InReplyTo: inReplyTo, References: references, MessageID: message.NewMessageID(),
		Date: time.Now().UTC(), Attachments: outgoingAttachmentsFromStored(email.Attachments),
	}
	sender.apply(msg)
	return msg, nil
}

func (h *Handler) refreshPendingOutgoingSend(ctx context.Context, saved composeDraftSaveResult) error {
	if saved.Published || h.userMutationState != nil {
		return nil // Draft publication updated its waiting snapshot atomically.
	}
	if mcpDraftSave(ctx) {
		// The save refused a draft with a send waiting, so a send waiting
		// now was queued after it, from its own form, and is not the save's.
		return nil
	}
	existing, err := h.db.OutgoingSendForMessageInternal(ctx, saved.MessageID)
	if err != nil || existing == nil || existing.Status != storage.OutgoingSendPending {
		return err
	}
	msg, err := h.outgoingMessageFromDraft(ctx, saved.MessageID)
	if err != nil {
		return err
	}
	if saved.Sender != nil {
		// The form says how to send it, which the draft alone can't.
		saved.Sender.apply(msg)
	}

	// A retry must keep the same delivery identity. The draft contents can
	// change while it is waiting, but changing Message-ID would make the next
	// attempt look like a different message to the provider.
	var snapshot outgoingMessageSnapshot
	if err := json.Unmarshal(existing.MessageJSON, &snapshot); err == nil {
		if strings.TrimSpace(snapshot.MessageID) != "" {
			msg.MessageID = snapshot.MessageID
		}
		if !snapshot.Date.IsZero() {
			msg.Date = snapshot.Date
		}
	}
	cfg, err := h.accountStore.GetConfig(ctx, saved.AccountID)
	if err != nil {
		return fmt.Errorf("account not found")
	}
	transport := outgoingTransportForMessage(cfg, msg)
	raw, err := buildOutgoingMIME(transport, msg)
	if err != nil {
		return fmt.Errorf("build outgoing message: %w", err)
	}
	waiting := snapshotOutgoingMessage(msg)
	switch cfg.Provider {
	case providers.ProviderGmail, providers.ProviderOutlook, providers.ProviderJMAP:
		waiting.DraftRevision = saved.Version
	default:
		waiting.DraftVersion = saved.Version
	}
	snapshotJSON, err := json.Marshal(waiting)
	if err != nil {
		return fmt.Errorf("encode outgoing message: %w", err)
	}
	recipients := message.AllRecipients(msg)
	if len(recipients) == 0 {
		return fmt.Errorf("no recipients")
	}
	return h.db.PrepareOutgoingSend(ctx, existing.ID, saved.DraftID, transport, msg.FromEmail, recipients, raw, snapshotJSON)
}

// saveSentMessageSnapshot keeps a local copy of a sent message in the Sent
// folder of the mailbox it is from (SentFolderFor); none when there is no
// such folder.
func (h *Handler) saveSentMessageSnapshot(ctx context.Context, accountID string, msg *message.OutgoingMessage, raw []byte) {
	sentFolderID, _, err := h.db.SentFolderFor(ctx, accountID, msg.FromEmail)
	if err != nil {
		return
	}
	h.saveSentMessageSnapshotIn(ctx, accountID, sentFolderID, msg, raw)
}

// saveSentMessageSnapshotIn is saveSentMessageSnapshot in sentFolderID. raw
// may be the message as it went out, without its Bcc: the copy has it.
func (h *Handler) saveSentMessageSnapshotIn(ctx context.Context, accountID, sentFolderID string, msg *message.OutgoingMessage, raw []byte) {
	if sentFolderID == "" {
		return
	}
	h.saveSentMessageRecordIn(ctx, accountID, sentFolderID, msg)
	localID, err := h.db.SentMessageID(ctx, accountID, msg.MessageID, sentFolderID)
	if err != nil || localID == 0 {
		return
	}
	raw, err = message.WithBcc(raw, msg.Bcc)
	if err != nil {
		log.Printf("outgoing-send: add Bcc to sent MIME account=%s message=%s: %v", accountID, msg.MessageID, err)
		return
	}
	parsed, err := message.ParseMessage(ctx, bytes.NewReader(raw), h.blobStore, accountID, localID)
	if err != nil {
		log.Printf("outgoing-send: store sent MIME account=%s message=%s: %v", accountID, msg.MessageID, err)
		return
	}
	textPath, htmlPath := "", ""
	if parsed.TextBody != "" {
		textPath, _ = h.blobStore.StoreBodyText(ctx, accountID, localID, []byte(parsed.TextBody))
	}
	if len(parsed.HTMLBody) > 0 {
		htmlPath, _ = h.blobStore.StoreBodyHTML(ctx, accountID, localID, message.SanitizeHTML(parsed.HTMLBody))
	}
	_ = h.db.UpdateMessageBodyInternal(ctx, localID, textPath, htmlPath, parsed.RawPath, parsed.Snippet, parsed.Size)
	attachments := make([]storage.AttachmentRow, 0, len(parsed.Attachments))
	for _, attachment := range parsed.Attachments {
		attachments = append(attachments, storage.AttachmentRow{
			Filename: attachment.Filename, ContentType: attachment.ContentType, SizeBytes: attachment.Size,
			ContentID: attachment.ContentID, Inline: attachment.Inline, StoragePath: attachment.BlobPath,
		})
	}
	_ = h.db.ReplaceAttachmentsInternal(ctx, localID, attachments)
	h.deleteComposeAttachmentPaths(outgoingAttachmentPaths(msg.Attachments))
	h.publishMutation(accountID, sentFolderID)
}

// recordSharedSenderResult notes on a shared mailbox's identity whether the
// server took mail from its address: accepted once a message went out, or
// refused when the server turned the sender down for good. Other failures
// say nothing about the sender. The identity is kept either way.
func (h *Handler) recordSharedSenderResult(ctx context.Context, send storage.OutgoingSend, result models.SendResult, err error) {
	accepted := err == nil && result == models.SendSuccess
	if !accepted && !smtpclient.IsSenderRefused(err) {
		return
	}
	if dbErr := h.db.RecordSharedSenderResult(ctx, send.AccountID, send.EnvelopeFrom, accepted, smtpclient.SenderRefusalReply(err)); dbErr != nil {
		log.Printf("outgoing-send: record sender result %s: %v", send.ID, dbErr)
	}
}
