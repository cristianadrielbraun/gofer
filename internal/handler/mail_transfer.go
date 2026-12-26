package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A mail transfer copies the messages of chosen folders from one account
// into folders of another. A move then deletes each message from the first
// account once its copy is saved, which puts it in that account's Trash, or
// deletes it there for good when the move is made so.
const (
	mailTransferBatch = 100
	// Deleted messages are sent to the delete action in groups this size.
	mailTransferDeleteBatch = 200
)

type mailTransferFolder struct {
	FolderID string `json:"folder_id"`
	Path     string `json:"path"`
	Role     string `json:"role"`
	RemoteID string `json:"remote_id"`
	Total    int    `json:"total"`

	// MessageIDs, when set, are the only messages of the folder to transfer,
	// as chosen in the message list.
	MessageIDs []int64 `json:"message_ids,omitempty"`
	// Anywhere transfers those messages from whichever folder they are in by
	// then. A rule can copy a message and also archive it, or put it in
	// Trash, before the copy is made.
	Anywhere bool `json:"anywhere,omitempty"`

	// Target, NewName, TargetRemote, TargetFolderID and TargetName say where
	// the messages go, as for an import.
	Target         string `json:"target"`
	NewName        string `json:"new_name,omitempty"`
	TargetRemote   string `json:"target_remote,omitempty"`
	TargetFolderID string `json:"target_folder_id,omitempty"`
	TargetName     string `json:"target_name"`

	LastMessageID int64 `json:"last_message_id"`
	Done          int   `json:"done"`
	Copied        int   `json:"copied"`
	Duplicates    int   `json:"duplicates"`
	Failed        int   `json:"failed"`
	Deleted       int   `json:"deleted"`
	Finished      bool  `json:"finished"`
}

// mailTransferMode is what a transfer does with the messages it copied.
type mailTransferMode string

const (
	// mailTransferCopy leaves them where they were.
	mailTransferCopy mailTransferMode = "copy"
	// mailTransferMove deletes them from the first account, into its Trash.
	mailTransferMove mailTransferMode = "move"
	// mailTransferMoveForGood deletes them from the first account for good.
	mailTransferMoveForGood mailTransferMode = "move-delete"
)

// parseMailTransferMode reads a transfer's mode as a form or request names
// it; anything else is a copy, which changes nothing.
func parseMailTransferMode(value string) mailTransferMode {
	switch mailTransferMode(value) {
	case mailTransferMove, mailTransferMoveForGood:
		return mailTransferMode(value)
	}
	return mailTransferCopy
}

type mailTransferDelete struct {
	ID     int64  `json:"id"`
	Folder string `json:"folder"`
}

type mailTransferJob struct {
	mailJobInfo
	SourceAccountID string `json:"source_account_id"`
	SourceEmail     string `json:"source_email"`
	TargetAccountID string `json:"target_account_id"`
	TargetEmail     string `json:"target_email"`
	TargetProvider  string `json:"target_provider"`
	Move            bool   `json:"move"`
	// ForGood deletes moved messages for good instead of putting them in
	// the first account's Trash.
	ForGood bool                  `json:"for_good,omitempty"`
	Folders []*mailTransferFolder `json:"folders"`
	// PendingDelete holds moved messages whose copies are saved but which
	// are not yet deleted from the first account.
	PendingDelete []mailTransferDelete `json:"pending_delete,omitempty"`
	// Sends says what deleting the moved messages did to sends that were
	// still waiting on them.
	Sends   storage.DeletedSendOutcome `json:"sends"`
	Skipped []mailImportSkip           `json:"skipped,omitempty"`
}

func (j *mailTransferJob) totals() (done, total, copied, duplicates, failed, deleted int) {
	for _, folder := range j.Folders {
		done += folder.Done
		total += folder.Total
		copied += folder.Copied
		duplicates += folder.Duplicates
		failed += folder.Failed
		deleted += folder.Deleted
	}
	if done > total {
		total = done
	}
	return
}

func (j *mailTransferJob) current() *mailTransferFolder {
	for _, folder := range j.Folders {
		if !folder.Finished {
			return folder
		}
	}
	return nil
}

// StartMailTransfers continues transfers that were running when Gofer
// stopped and lets new ones start.
func (h *Handler) StartMailTransfers(ctx context.Context) {
	if h.db == nil || h.mailTransfers != nil {
		return
	}
	h.mailTransfers = newMailJobManager(ctx, "mail transfer", mailJobDirectory(h.db, "mail-transfers"),
		func() *mailTransferJob { return &mailTransferJob{} }, h.runMailTransfer,
		func(job *mailTransferJob) { h.jobs.mailJobChanged(models.AdminJobMailTransfer, job.mailJobInfo) })
	h.startMailRuleTransfers(ctx)
}

var (
	errMailTransferSameAccount = errors.New("same account")
	errMailTransferNoFolders   = errors.New("no folders")
)

// createMailTransfer records which folders go where and starts copying.
func (h *Handler) createMailTransfer(ctx context.Context, owner string, source, target models.Account, mode mailTransferMode, form url.Values) (*mailTransferJob, error) {
	if source.ID == target.ID {
		return nil, errMailTransferSameAccount
	}
	sourceFolders, err := h.mailExportFolders(ctx, owner, source.ID)
	if err != nil {
		return nil, err
	}
	targetFolders, err := h.mailExportFolders(ctx, owner, target.ID)
	if err != nil {
		return nil, err
	}
	targets := map[string]storage.MailExportFolder{}
	for _, folder := range mailImportTargets(target.Provider, targetFolders) {
		targets[folder.ID] = folder
	}
	chosen := map[string]bool{}
	for _, id := range form["folder"] {
		chosen[id] = true
	}
	now := time.Now().UTC()
	job := &mailTransferJob{
		mailJobInfo:     mailJobInfo{ID: newMailJobID(), Owner: owner, State: mailJobRunning, CreatedAt: now, UpdatedAt: now},
		SourceAccountID: source.ID, SourceEmail: source.Email,
		TargetAccountID: target.ID, TargetEmail: target.Email, TargetProvider: target.Provider, Move: mode != mailTransferCopy, ForGood: mode == mailTransferMoveForGood,
	}
	for _, folder := range sourceFolders {
		if !chosen[folder.ID] {
			continue
		}
		entry := &mailTransferFolder{FolderID: folder.ID, Path: folder.Path, Role: folder.Role, RemoteID: folder.RemoteID, Total: folder.Messages}
		entry.Target = form.Get("target:" + folder.ID)
		switch entry.Target {
		case mailImportTargetNew:
			name := strings.Trim(strings.TrimSpace(form.Get("new:"+folder.ID)), "/")
			if name == "" {
				return nil, errMailImportNoFolderName
			}
			entry.NewName, entry.TargetName = name, name
		default:
			destination, found := targets[entry.Target]
			if !found {
				return nil, errMailImportNoTarget
			}
			entry.TargetFolderID, entry.TargetName, entry.TargetRemote = destination.ID, destination.Path, mailImportFolderRemote(target.Provider, destination)
		}
		job.Folders = append(job.Folders, entry)
	}
	if len(job.Folders) == 0 {
		return nil, errMailTransferNoFolders
	}
	if err := h.mailTransfers.save(job); err != nil {
		return nil, err
	}
	h.mailTransfers.start(job)
	return job, nil
}

func (h *Handler) runMailTransfer(ctx context.Context, job *mailTransferJob) {
	err := h.transferMail(ctx, job)
	if ctx.Err() == nil {
		h.syncMailAccount(h.mailTransfers.ctx, job.Owner, job.TargetAccountID)
		if job.Move {
			h.syncMailAccount(h.mailTransfers.ctx, job.Owner, job.SourceAccountID)
		}
	}
	h.mailTransfers.finish(ctx, job, err, mailTransferErrorText)
}

var errMailTransferDelete = errors.New("delete moved messages")

func mailTransferErrorText(err error) string {
	switch {
	case errors.Is(err, storage.ErrAccountRoute), errors.Is(err, os.ErrNotExist):
		return i18n.Translate(i18n.English, "jobs.transfer.account_gone")
	case errors.Is(err, errMailImportAccount):
		return i18n.Translate(i18n.English, "jobs.transfer.sign_in")
	case errors.Is(err, errMailTransferDelete):
		return i18n.Translate(i18n.English, "jobs.transfer.delete")
	default:
		return i18n.Translate(i18n.English, "jobs.transfer.stopped", "error", err.Error())
	}
}

func (h *Handler) transferMail(ctx context.Context, job *mailTransferJob) error {
	// Messages copied before a pause are deleted before anything else.
	if err := h.deleteTransferredMessages(ctx, job); err != nil {
		return err
	}
	writer, err := h.mailAccountWriter(ctx, job.Owner, job.TargetAccountID)
	if err != nil {
		log.Printf("mail transfer %s: connect: %v", job.ID, err)
		return errMailImportAccount
	}
	defer writer.close()
	uploads := mailTransferUploads{}
	for {
		folder := job.current()
		if folder == nil {
			return nil
		}
		if err := h.transferMailFolder(ctx, job, folder, writer, uploads); err != nil {
			return err
		}
	}
}

// mailTransferUploads are the messages a transfer saved in the destination
// account since it started or continued, by Message-ID. Gofer may not have
// synced them yet.
type mailTransferUploads map[string][]mailTransferUpload

type mailTransferUpload struct {
	// remote is the folder it went to, and digest its
	// message.ContentDigest.
	remote, digest string
}

func (h *Handler) transferMailFolder(ctx context.Context, job *mailTransferJob, folder *mailTransferFolder, writer mailImportWriter, uploads mailTransferUploads) error {
	m := h.mailTransfers
	if folder.Target == mailImportTargetNew && folder.TargetRemote == "" {
		remote, err := writer.ensureFolder(ctx, folder.NewName)
		if err != nil {
			return fmt.Errorf("create folder %s: %w", folder.NewName, err)
		}
		folder.TargetRemote = remote
		job.UpdatedAt = time.Now().UTC()
		if err := m.save(job); err != nil {
			return err
		}
	}
	existing := map[string]bool{}
	if folder.TargetFolderID != "" {
		err := h.withMailExportAccount(ctx, job.Owner, job.TargetAccountID, func(db *storage.DB) error {
			var err error
			existing, err = db.FolderMessageIDs(ctx, job.TargetAccountID, folder.TargetFolderID)
			return err
		})
		if err != nil {
			return err
		}
	}
	streak := 0
	for {
		var batch []storage.MailExportMessage
		var chosen []int64
		if len(folder.MessageIDs) > 0 {
			chosen = mailTransferNextIDs(folder.MessageIDs, folder.LastMessageID, mailTransferBatch)
		}
		err := h.withMailExportAccount(ctx, job.Owner, job.SourceAccountID, func(db *storage.DB) error {
			var err error
			switch {
			case folder.Anywhere:
				batch, err = db.MailExportMessagesAnywhere(ctx, job.SourceAccountID, chosen)
			case len(folder.MessageIDs) > 0:
				batch, err = db.MailExportMessagesByID(ctx, job.SourceAccountID, folder.FolderID, chosen)
			default:
				batch, err = db.MailExportMessages(ctx, job.SourceAccountID, folder.FolderID, folder.LastMessageID, mailTransferBatch)
			}
			return err
		})
		if err != nil {
			return err
		}
		for _, source := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			saved, subject, err := h.transferMailMessage(ctx, job, folder, source, writer, existing, uploads)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				var tooLarge *message.TooLargeError
				if !errors.As(err, &tooLarge) && !errors.Is(err, errMailImportTooLarge) && !errors.Is(err, mail.ErrImportKeptOther) {
					streak++
					if streak >= mailImportFailureStreak {
						return err
					}
				}
				folder.Failed++
				if len(job.Skipped) < mailImportSkipListMax {
					job.Skipped = append(job.Skipped, mailImportSkip{Source: folder.Path, Subject: subject, Reason: mailExportSkipReason(err)})
				}
			} else {
				streak = 0
			}
			if saved && job.Move {
				job.PendingDelete = append(job.PendingDelete, mailTransferDelete{ID: source.ID, Folder: folder.FolderID})
			}
			folder.Done++
			folder.LastMessageID = source.ID
			// Saved after every message so the transfers page counts up
			// as it goes and a restart picks up at the next message.
			job.UpdatedAt = time.Now().UTC()
			if err := m.save(job); err != nil {
				return err
			}
		}
		if len(folder.MessageIDs) > 0 {
			// Chosen messages that left the folder meanwhile are passed over.
			if len(chosen) > 0 {
				folder.LastMessageID = max(folder.LastMessageID, chosen[len(chosen)-1])
			}
			folder.Done = len(mailTransferNextIDs(folder.MessageIDs, 0, len(folder.MessageIDs))) - len(mailTransferNextIDs(folder.MessageIDs, folder.LastMessageID, len(folder.MessageIDs)))
			if len(chosen) < mailTransferBatch {
				folder.Finished = true
			}
		} else if len(batch) < mailTransferBatch {
			folder.Finished = true
		}
		job.UpdatedAt = time.Now().UTC()
		if err := m.save(job); err != nil {
			return err
		}
		if err := h.deleteTransferredMessages(ctx, job); err != nil {
			return err
		}
		if folder.Finished {
			return nil
		}
	}
}

// transferMailMessage copies one message unless the folder has it already.
// existing are the Message-IDs of the folder's messages. saved is set when
// the destination has the message afterwards, so a move can delete the
// original.
func (h *Handler) transferMailMessage(ctx context.Context, job *mailTransferJob, folder *mailTransferFolder, source storage.MailExportMessage, writer mailImportWriter, existing map[string]bool, uploads mailTransferUploads) (saved bool, subject string, err error) {
	remoteID := folder.RemoteID
	if folder.Anywhere {
		remoteID = source.FolderRemoteID
	}
	var raw []byte
	err = retryMailJobStep(ctx, func() error {
		var err error
		raw, err = h.readAccountMessage(ctx, job.Owner, job.SourceAccountID, remoteID, source, true)
		return err
	}, func(err error) bool {
		var tooLarge *message.TooLargeError
		return errors.As(err, &tooLarge) || errors.Is(err, mail.ErrRawMessageNotSaved)
	})
	if err != nil {
		return false, "", err
	}
	msg := prepareMailImportMessage(raw, "")
	msg.Read, msg.Flagged, msg.Draft = source.Read, source.Flagged, source.Draft
	if msg.Date.IsZero() {
		msg.Date = source.Date
	}
	var digest string
	if msg.MessageID != "" {
		digest = message.ContentDigest(msg.Raw)
		copied, err := h.mailTransferHasCopy(ctx, job, folder, msg, digest, existing[msg.MessageID], uploads)
		if err != nil {
			return false, msg.Subject, err
		}
		if copied {
			folder.Duplicates++
			return true, msg.Subject, nil
		}
		msg.IDTaken = len(uploads[msg.MessageID]) > 0
		if !msg.IDTaken {
			err := h.withMailExportAccount(ctx, job.Owner, job.TargetAccountID, func(db *storage.DB) error {
				var err error
				msg.IDTaken, err = db.HasMessageID(ctx, job.TargetAccountID, msg.MessageID)
				return err
			})
			if err != nil {
				return false, msg.Subject, err
			}
		}
	}
	if len(msg.Raw) > mailImportMaxMessageBytes {
		return false, msg.Subject, errMailImportTooLarge
	}
	err = retryMailJobStep(ctx, func() error { return writer.upload(ctx, folder.TargetRemote, msg) }, mailImportFinalError)
	if err != nil {
		return false, msg.Subject, err
	}
	folder.Copied++
	if msg.MessageID != "" {
		uploads[msg.MessageID] = append(uploads[msg.MessageID], mailTransferUpload{remote: folder.TargetRemote, digest: digest})
	}
	return true, msg.Subject, nil
}

// mailTransferHasCopy reports whether the destination folder has this very
// message. Different messages can have the same Message-ID, so the messages
// under it are read and compared: a move deletes the original of a message
// the folder has. One that can't be read counts as different, as a second
// copy is better than none. known says that the folder has a message with
// this Message-ID.
func (h *Handler) mailTransferHasCopy(ctx context.Context, job *mailTransferJob, folder *mailTransferFolder, msg mailImportMessage, digest string, known bool, uploads mailTransferUploads) (bool, error) {
	if slices.Contains(uploads[msg.MessageID], mailTransferUpload{remote: folder.TargetRemote, digest: digest}) {
		return true, nil
	}
	if !known {
		return false, nil
	}
	for _, find := range []func(*storage.DB) ([]storage.MailExportMessage, error){
		func(db *storage.DB) ([]storage.MailExportMessage, error) {
			return db.FolderMessagesUnderID(ctx, job.TargetAccountID, folder.TargetFolderID, msg.MessageID)
		},
		// Only one message of an account is stored under a Message-ID, so
		// an earlier copy of this one may be under an ID Gofer made up.
		func(db *storage.DB) ([]storage.MailExportMessage, error) {
			return db.FolderMessagesUnderMadeUpID(ctx, job.TargetAccountID, folder.TargetFolderID, msg.Subject, msg.Date)
		},
	} {
		var found []storage.MailExportMessage
		err := h.withMailExportAccount(ctx, job.Owner, job.TargetAccountID, func(db *storage.DB) error {
			var err error
			found, err = find(db)
			return err
		})
		if err != nil {
			return false, err
		}
		for _, candidate := range found {
			raw, err := h.readAccountMessage(ctx, job.Owner, job.TargetAccountID, candidate.FolderRemoteID, candidate, true)
			if ctx.Err() != nil {
				return false, ctx.Err()
			}
			if err == nil && message.ContentDigest(raw) == digest {
				return true, nil
			}
		}
	}
	return false, nil
}

// deleteTransferredMessages deletes moved messages from the first account,
// through the same action as deleting them in the message list.
func (h *Handler) deleteTransferredMessages(ctx context.Context, job *mailTransferJob) error {
	for len(job.PendingDelete) > 0 {
		folderID := job.PendingDelete[0].Folder
		var ids []int64
		count := 0
		for count < len(job.PendingDelete) && count < mailTransferDeleteBatch && job.PendingDelete[count].Folder == folderID {
			ids = append(ids, job.PendingDelete[count].ID)
			count++
		}
		deleted, sends, err := h.deleteFolderMessages(ctx, job.Owner, folderID, ids, job.ForGood)
		job.Sends.Add(sends)
		if err != nil {
			log.Printf("mail transfer %s: delete: %v", job.ID, err)
			return errMailTransferDelete
		}
		for _, folder := range job.Folders {
			if folder.FolderID == folderID {
				folder.Deleted += deleted
			}
		}
		job.PendingDelete = job.PendingDelete[count:]
		job.UpdatedAt = time.Now().UTC()
		if err := h.mailTransfers.save(job); err != nil {
			return err
		}
	}
	return nil
}

// deleteFolderMessages deletes messages from a folder the way the message
// list does, and returns how many it deleted and what that did to sends still
// waiting on them. Messages already gone from the folder are skipped.
func (h *Handler) deleteFolderMessages(ctx context.Context, owner, folderID string, ids []int64, forGood bool) (int, storage.DeletedSendOutcome, error) {
	status, sends, err := h.deleteMessagesAs(ctx, owner, folderID, ids, forGood)
	if err != nil {
		return 0, sends, err
	}
	if status == http.StatusOK {
		return len(ids), sends, nil
	}
	if len(ids) == 1 {
		return 0, sends, nil
	}
	// One message that is gone refuses the whole group, so delete the rest
	// one at a time.
	deleted := 0
	for _, id := range ids {
		status, one, err := h.deleteMessagesAs(ctx, owner, folderID, []int64{id}, forGood)
		sends.Add(one)
		if err != nil {
			return deleted, sends, err
		}
		if status == http.StatusOK {
			deleted++
		}
	}
	return deleted, sends, nil
}

func (h *Handler) deleteMessagesAs(ctx context.Context, owner, folderID string, ids []int64, forGood bool) (int, storage.DeletedSendOutcome, error) {
	var sends storage.DeletedSendOutcome
	targets := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		targets = append(targets, map[string]string{"id": strconv.FormatInt(id, 10)})
	}
	body, err := json.Marshal(map[string]any{"targets": targets, "folder_id": folderID, "for_good": forGood})
	if err != nil {
		return 0, sends, err
	}
	req, err := http.NewRequestWithContext(auth.ContextWithUser(ctx, &auth.User{ID: owner, Username: owner}), http.MethodPost, "/api/messages/delete", bytes.NewReader(body))
	if err != nil {
		return 0, sends, err
	}
	req.Header.Set("Content-Type", "application/json")
	response := &userMutationResponse{header: make(http.Header)}
	if h.userIMAP != nil {
		h.userMessageMutationHandler(func(local *Handler) http.HandlerFunc { return local.handleDeleteMessages })(response, req)
	} else {
		h.handleDeleteMessages(response, req)
	}
	switch {
	case response.status == 0, response.status == http.StatusOK:
		if err := json.Unmarshal(response.body.Bytes(), &sends); err != nil {
			// The messages are deleted, so the transfer goes on without it.
			log.Printf("mail transfer: read delete answer: %v", err)
		}
		return http.StatusOK, sends, nil
	case response.status == http.StatusNotFound:
		return response.status, sends, nil
	}
	return response.status, sends, fmt.Errorf("delete answered %d: %s", response.status, strings.TrimSpace(response.body.String()))
}

// mailTransferNextIDs returns up to limit of the sorted ids after afterID.
func mailTransferNextIDs(ids []int64, afterID int64, limit int) []int64 {
	start := sort.Search(len(ids), func(i int) bool { return ids[i] > afterID })
	end := min(len(ids), start+limit)
	return ids[start:end]
}

// mailTransferMessages starts a transfer of messages chosen in the message
// list, or by a rule, into one folder of another account. ids maps each of
// the first account's folders to the messages chosen in it. With anywhere
// set, a message that left its folder since is found where it is now; it is
// only for copies, as a move deletes messages from the folder named.
func (h *Handler) mailTransferMessages(ctx context.Context, owner string, source, target models.Account, destination storage.MailExportFolder, ids map[string][]int64, mode mailTransferMode, anywhere bool) (*mailTransferJob, error) {
	if source.ID == target.ID {
		return nil, errMailTransferSameAccount
	}
	folders, err := h.mailExportFolders(ctx, owner, source.ID)
	if err != nil {
		return nil, err
	}
	targetRemote := mailImportFolderRemote(target.Provider, destination)
	now := time.Now().UTC()
	job := &mailTransferJob{
		mailJobInfo:     mailJobInfo{ID: newMailJobID(), Owner: owner, State: mailJobRunning, CreatedAt: now, UpdatedAt: now},
		SourceAccountID: source.ID, SourceEmail: source.Email,
		TargetAccountID: target.ID, TargetEmail: target.Email, TargetProvider: target.Provider, Move: mode != mailTransferCopy, ForGood: mode == mailTransferMoveForGood,
	}
	for _, folder := range folders {
		chosen := ids[folder.ID]
		if len(chosen) == 0 {
			continue
		}
		chosen = append([]int64(nil), chosen...)
		slices.Sort(chosen)
		chosen = slices.Compact(chosen)
		job.Folders = append(job.Folders, &mailTransferFolder{
			FolderID: folder.ID, Path: folder.Path, Role: folder.Role, RemoteID: folder.RemoteID, Total: len(chosen), MessageIDs: chosen,
			Anywhere: anywhere && mode == mailTransferCopy, Target: destination.ID, TargetFolderID: destination.ID, TargetRemote: targetRemote, TargetName: destination.Path,
		})
	}
	if len(job.Folders) == 0 {
		return nil, errMailTransferNoFolders
	}
	if err := h.mailTransfers.save(job); err != nil {
		return nil, err
	}
	h.mailTransfers.start(job)
	return job, nil
}
