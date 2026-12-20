package handler

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/google/uuid"

	imapclient "github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const imapDraftRevisionHeader = "X-Gofer-Draft-Revision"

func (h *Handler) queueIMAPDraftUpsert(ctx context.Context, accountID string, localMessageID int64, draftKey, folderID, folderRemoteName string, remoteUID, uidValidity uint32, msg *message.OutgoingMessage) error {
	revisionToken := uuid.NewString()
	raw, err := message.BuildMIMEMessageForIMAPDraft(msg, revisionToken)
	if err != nil {
		return err
	}
	_, err = h.db.QueueIMAPDraftUpsert(ctx, storage.QueueIMAPDraftUpsertInput{
		State: storage.IMAPDraftState{
			AccountID: accountID, DraftKey: draftKey, LocalMessageID: localMessageID,
			FolderID: folderID, FolderRemoteName: folderRemoteName,
			RemoteUID: remoteUID, UIDValidity: uidValidity,
		},
		RevisionToken: revisionToken,
		MIMEData:      raw,
		MessageDate:   msg.Date,
	})
	if err == nil {
		h.signalOutgoingWorker()
	}
	return err
}

func (h *Handler) queueIMAPDraftDelete(ctx context.Context, accountID, draftKey string, info *storage.DraftProviderInfo) error {
	if info == nil {
		return nil
	}
	switch strings.TrimSpace(info.AccountProvider) {
	case providers.ProviderGmail, providers.ProviderOutlook, providers.ProviderJMAP:
		// Their drafts are removed through their own APIs, not over IMAP.
		return nil
	}
	if strings.TrimSpace(info.FolderRemoteName) == "" {
		return fmt.Errorf("remote Drafts folder is not available")
	}
	_, err := h.db.QueueIMAPDraftDelete(ctx, storage.IMAPDraftState{
		AccountID: accountID, DraftKey: draftKey, LocalMessageID: info.MessageID,
		FolderID: info.FolderID, FolderRemoteName: info.FolderRemoteName,
		RemoteUID: info.RemoteUID, UIDValidity: info.UIDValidity,
	})
	if err == nil {
		h.signalOutgoingWorker()
	}
	return err
}

// A draft whose From moved it to another Outlook mailbox is removed from the
// mailbox it left. While it stays there, sync brings it back as a second draft
// with the same Message-ID, which Gofer can't tell from the moved one, so a
// failed removal is tried again for a week.
const (
	outlookDraftLeftoverRetry  = 15 * time.Minute
	outlookDraftLeftoverGiveUp = 7 * 24 * time.Hour
)

// removeOutlookDraftLeftover removes a draft left behind in another Outlook
// mailbox, or remembers it to try again later.
func (h *Handler) removeOutlookDraftLeftover(ctx context.Context, leftover storage.OutlookDraftLeftover) {
	err := h.deleteOutlookGraphDraft(ctx, leftover.AccountID, leftover.ProviderMessageID)
	if err == nil {
		if !leftover.Since.IsZero() {
			if err := h.db.ForgetOutlookDraftLeftover(ctx, leftover.AccountID, leftover.ProviderMessageID); err != nil {
				log.Printf("outlook draft leftover account=%s: %v", leftover.AccountID, err)
			}
		}
		return
	}
	if !leftover.Since.IsZero() && time.Since(leftover.Since) > outlookDraftLeftoverGiveUp {
		log.Printf("outlook draft leftover account=%s: giving up: %v", leftover.AccountID, err)
		if err := h.db.ForgetOutlookDraftLeftover(ctx, leftover.AccountID, leftover.ProviderMessageID); err != nil {
			log.Printf("outlook draft leftover account=%s: %v", leftover.AccountID, err)
		}
		return
	}
	log.Printf("outlook draft leftover account=%s: %v; trying again later", leftover.AccountID, err)
	leftover.RetryAt = time.Now().Add(outlookDraftLeftoverRetry)
	if err := h.db.SaveOutlookDraftLeftover(ctx, leftover); err != nil {
		log.Printf("outlook draft leftover account=%s: %v", leftover.AccountID, err)
	}
}

func (h *Handler) runDueOutlookDraftLeftovers(ctx context.Context) {
	leftovers, err := h.db.DueOutlookDraftLeftovers(ctx, time.Now())
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("outlook draft leftovers: %v", err)
		}
		return
	}
	for _, leftover := range leftovers {
		if ctx.Err() != nil {
			return
		}
		h.removeOutlookDraftLeftover(ctx, leftover)
	}
}

func (h *Handler) runDueIMAPDraftOperations(ctx context.Context) {
	for {
		operations, err := h.db.ClaimDueIMAPDraftOperations(ctx, time.Now(), 5)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("imap-draft: claim operations: %v", err)
			}
			return
		}
		if len(operations) == 0 {
			return
		}
		for _, operation := range operations {
			h.reconcileIMAPDraftOperation(ctx, operation)
		}
	}
}

func (h *Handler) reconcileIMAPDraftOperation(ctx context.Context, operation storage.IMAPDraftOperation) {
	cfg, err := h.accountStore.GetConfig(ctx, operation.State.AccountID)
	if err != nil {
		h.finishIMAPDraftOperation(operation, storage.IMAPDraftStatusFailed, fmt.Errorf("account not found"))
		return
	}
	password, err := h.resolvePassword(ctx, cfg, operation.State.AccountID)
	if err != nil {
		h.finishIMAPDraftOperation(operation, storage.IMAPDraftStatusFailed, fmt.Errorf("get IMAP credentials: %w", err))
		return
	}
	factory := h.sentCopyIMAPFactory
	if factory == nil {
		factory = func(ctx context.Context, cfg *models.AccountConfig, password string) (sentCopyIMAPClient, error) {
			return imapclient.DefaultPool.Get(ctx, cfg, password)
		}
	}
	client, err := factory(ctx, cfg, password)
	if err != nil {
		h.finishIMAPDraftOperation(operation, storage.IMAPDraftStatusFailed, fmt.Errorf("connect to IMAP for draft sync: %w", err))
		return
	}
	defer client.Close()

	if operation.Kind == storage.IMAPDraftOperationDelete {
		h.deleteRemoteIMAPDraft(ctx, client, operation)
		return
	}
	h.upsertRemoteIMAPDraft(ctx, client, operation)
}

func (h *Handler) upsertRemoteIMAPDraft(ctx context.Context, client sentCopyIMAPClient, operation storage.IMAPDraftOperation) {
	var remoteUID, uidValidity uint32
	if operation.Status == storage.IMAPDraftStatusAmbiguous {
		var err error
		remoteUID, uidValidity, err = client.FindUIDByHeaderWithValidity(ctx, operation.State.FolderRemoteName, imapDraftRevisionHeader, operation.RevisionToken)
		if err != nil {
			h.finishIMAPDraftOperation(operation, storage.IMAPDraftStatusAmbiguous, fmt.Errorf("check ambiguous draft revision: %w", err))
			return
		}
	}
	if remoteUID == 0 {
		result, err := client.AppendMessage(ctx, operation.State.FolderRemoteName, operation.MIMEData, []goimap.Flag{goimap.FlagSeen, goimap.FlagDraft}, operation.MessageDate)
		if err != nil {
			status := storage.IMAPDraftStatusFailed
			if imapclient.IsAppendAmbiguous(err) {
				status = storage.IMAPDraftStatusAmbiguous
			}
			h.finishIMAPDraftOperation(operation, status, err)
			return
		}
		remoteUID, uidValidity = result.UID, result.UIDValidity
		if remoteUID == 0 {
			remoteUID, uidValidity, err = client.FindUIDByHeaderWithValidity(ctx, operation.State.FolderRemoteName, imapDraftRevisionHeader, operation.RevisionToken)
			if err != nil || remoteUID == 0 {
				if err == nil {
					err = fmt.Errorf("appended draft revision has no remote UID")
				}
				h.finishIMAPDraftOperation(operation, storage.IMAPDraftStatusAmbiguous, err)
				return
			}
		}
	}

	oldUID := operation.State.RemoteUID
	if oldUID > 0 && oldUID != remoteUID && (operation.State.UIDValidity == 0 || uidValidity == 0 || operation.State.UIDValidity == uidValidity) {
		if _, err := client.DeleteMessagesIfUIDValidity(ctx, operation.State.FolderRemoteName, []uint32{oldUID}, operation.State.UIDValidity); err != nil {
			h.finishIMAPDraftOperation(operation, storage.IMAPDraftStatusAmbiguous, fmt.Errorf("delete replaced draft UID %d: %w", oldUID, err))
			return
		}
	}
	if _, err := h.db.CompleteIMAPDraftUpsert(ctx, operation.ID, remoteUID, uidValidity); err != nil {
		h.finishIMAPDraftOperation(operation, storage.IMAPDraftStatusAmbiguous, fmt.Errorf("save remote draft revision: %w", err))
	}
}

func (h *Handler) deleteRemoteIMAPDraft(ctx context.Context, client sentCopyIMAPClient, operation storage.IMAPDraftOperation) {
	if operation.State.RemoteUID > 0 {
		if _, err := client.DeleteMessagesIfUIDValidity(ctx, operation.State.FolderRemoteName, []uint32{operation.State.RemoteUID}, operation.State.UIDValidity); err != nil {
			h.finishIMAPDraftOperation(operation, storage.IMAPDraftStatusFailed, fmt.Errorf("delete remote draft UID %d: %w", operation.State.RemoteUID, err))
			return
		}
	}
	if err := h.db.CompleteIMAPDraftDelete(ctx, operation.ID); err != nil {
		h.finishIMAPDraftOperation(operation, storage.IMAPDraftStatusFailed, fmt.Errorf("complete remote draft deletion: %w", err))
	}
}

func (h *Handler) finishIMAPDraftOperation(operation storage.IMAPDraftOperation, status string, err error) {
	errText := "Failed to sync draft with IMAP."
	if err != nil {
		errText = err.Error()
	}
	nextAttempt := time.Now().Add(sentCopyRetryDelay(operation.AttemptCount))
	if dbErr := h.db.FinishIMAPDraftOperationWithError(context.Background(), operation.ID, status, errText, nextAttempt); dbErr != nil {
		log.Printf("imap-draft: finish operation %s: %v", operation.ID, dbErr)
		return
	}
	log.Printf("imap-draft: operation %s %s; retry at %s: %s", operation.ID, status, nextAttempt.Format(time.RFC3339), errText)
}

// moveDraftOutOfOldFolder finishes moving a draft saved to another Drafts
// folder than it was in, as when its From changes between a shared mailbox
// and the account's own address: the old folder no longer shows it, and its
// copy on the server there is deleted. The deletion is queued under a key of
// its own, since the draft's own key now follows its new folder. It reports
// whether the draft moved.
func (h *Handler) moveDraftOutOfOldFolder(ctx context.Context, account *models.Account, draftKey string, messageID int64, previous *storage.DraftProviderInfo, folderID string) bool {
	if previous == nil || previous.FolderID == "" || previous.FolderID == folderID || !previous.InDraftsFolder {
		return false
	}
	if err := h.db.RemoveDraftFromFolder(ctx, messageID, previous.FolderID); err != nil {
		log.Printf("imap-draft: take draft %s out of folder %s: %v", draftKey, previous.FolderID, err)
	}
	h.publishMutation(account.ID, previous.FolderID)
	if strings.TrimSpace(account.Provider) != providers.ProviderIMAP || previous.RemoteUID == 0 || previous.FolderRemoteName == "" {
		return true
	}
	if _, err := h.db.QueueIMAPDraftDelete(ctx, storage.IMAPDraftState{
		AccountID: account.ID, DraftKey: draftKey + " moved from " + previous.FolderID,
		FolderID: previous.FolderID, FolderRemoteName: previous.FolderRemoteName,
		RemoteUID: previous.RemoteUID, UIDValidity: previous.UIDValidity,
	}); err != nil {
		log.Printf("imap-draft: queue deletion of moved draft %s: %v", draftKey, err)
		return true
	}
	h.signalOutgoingWorker()
	return true
}
