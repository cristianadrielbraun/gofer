package handler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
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

// An Outlook draft that Gofer replaced, sent or discarded, or whose From moved
// it to another mailbox, is removed from Outlook. Left there, it shows up as an
// old copy, so a removal that fails is tried again for a week.
const (
	outlookDraftLeftoverRetry  = 15 * time.Minute
	outlookDraftLeftoverGiveUp = 7 * 24 * time.Hour
)

// retireOutlookDraft removes a draft Gofer is done with from Outlook, or
// remembers it to try again later. An empty providerID is a draft that Outlook
// never had. An account that is turned off or being deleted keeps its drafts.
func (h *Handler) retireOutlookDraft(ctx context.Context, account, providerID string) {
	providerID = strings.TrimSpace(providerID)
	if providerID == "" || h.mailCredentials() == nil {
		return
	}
	subject, err := h.db.OutlookDraftAccount(ctx, account)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("outlook draft leftover account=%s: %v", account, err)
		}
		return
	}
	h.removeOutlookDraftLeftover(ctx, storage.OutlookDraftLeftover{
		AccountID: account, ProviderMessageID: providerID, Subject: subject, Since: time.Now(),
	})
}

// removeOutlookDraftLeftover tries to remove a draft left behind in Outlook and
// says whether that is settled: it is gone, it may no longer be removed, or
// Outlook refused for good. Any other failure is remembered to try again later.
func (h *Handler) removeOutlookDraftLeftover(ctx context.Context, leftover storage.OutlookDraftLeftover) bool {
	err := h.deleteOutlookDraft(ctx, &leftover)
	if err == nil || outlookAPIStatus(err, http.StatusNotFound) {
		return true
	}
	if outlookAPIStatus(err, http.StatusForbidden) {
		log.Printf("outlook draft leftover account=%s: giving up: %v", leftover.AccountID, err)
		return true
	}
	log.Printf("outlook draft leftover account=%s: %v; trying again later", leftover.AccountID, err)
	leftover.RetryAt = time.Now().Add(outlookDraftLeftoverRetry)
	if err := h.db.SaveOutlookDraftLeftover(ctx, leftover); err != nil {
		log.Printf("outlook draft leftover account=%s: %v", leftover.AccountID, err)
	}
	return false
}

// deleteOutlookDraft deletes a draft left behind in Outlook. It leaves alone
// one that may no longer be removed, one that was sent from Outlook meanwhile,
// which keeps its ID, and, on a later try, one that was edited there since it
// was left behind. It notes in leftover which version of the draft it tried to
// delete, for that later try to compare.
func (h *Handler) deleteOutlookDraft(ctx context.Context, leftover *storage.OutlookDraftLeftover) error {
	if !h.outlookDraftRemovable(ctx, *leftover) {
		return nil
	}
	box, _ := providers.GraphObject(leftover.ProviderMessageID)
	token, err := h.outlookMailboxToken(ctx, leftover.AccountID, box)
	if err != nil {
		return err
	}
	endpoint := outlookGraphBaseURL + providers.GraphMessagePath(leftover.ProviderMessageID)
	var current struct {
		IsDraft   bool      `json:"isDraft"`
		ChangeKey string    `json:"changeKey"`
		Modified  time.Time `json:"lastModifiedDateTime"`
	}
	if err := h.doOutlookJSON(ctx, http.MethodGet, endpoint+"?$select=isDraft,changeKey,lastModifiedDateTime", token, nil, &current); err != nil {
		return err
	}
	if !current.IsDraft {
		return nil
	}
	if leftover.ChangeKey != "" {
		if current.ChangeKey != leftover.ChangeKey {
			return nil
		}
	} else if !leftover.RetryAt.IsZero() && current.Modified.After(leftover.Since) {
		// No try has read the draft yet, so only the time tells. When
		// Outlook's clock is ahead of Gofer's, this can keep an old copy
		// nobody edited, which is better than deleting somebody's edit.
		return nil
	}
	leftover.ChangeKey = current.ChangeKey
	// The mailbox may have been turned off while Outlook answered.
	if !h.outlookDraftRemovable(ctx, *leftover) {
		return nil
	}
	return h.doOutlookJSON(ctx, http.MethodDelete, endpoint, token, nil, nil)
}

// outlookDraftRemovable says whether a draft left behind may still be removed:
// not for longer than a week, only while the account is signed in to the same
// Microsoft account, and in a shared mailbox only while that is turned on and
// Microsoft still allows it.
func (h *Handler) outlookDraftRemovable(ctx context.Context, leftover storage.OutlookDraftLeftover) bool {
	if time.Since(leftover.Since) >= outlookDraftLeftoverGiveUp || h.mailCredentials() == nil {
		return false
	}
	subject, err := h.db.OutlookDraftAccount(ctx, leftover.AccountID)
	if err != nil || subject != leftover.Subject {
		return false
	}
	box, _ := providers.GraphObject(leftover.ProviderMessageID)
	if box == "" {
		return true
	}
	active, err := h.db.OutlookSenderMailbox(ctx, leftover.AccountID, box)
	return err == nil && box == active && h.mailCredentials().MicrosoftSharedEnabled(ctx, leftover.AccountID)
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
		if !h.removeOutlookDraftLeftover(ctx, leftover) {
			continue
		}
		if err := h.db.ForgetOutlookDraftLeftover(ctx, leftover.AccountID, leftover.ProviderMessageID); err != nil {
			log.Printf("outlook draft leftover account=%s: %v", leftover.AccountID, err)
		}
	}
}

// runDueIMAPDraftOperations syncs due drafts one at a time. Drafts that have not
// started stay queued if Gofer stops, rather than being marked as possibly synced.
func (h *Handler) runDueIMAPDraftOperations(ctx context.Context) {
	for {
		operations, err := h.db.ClaimDueIMAPDraftOperations(ctx, time.Now(), 1)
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
