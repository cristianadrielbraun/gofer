package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/google/uuid"
)

const (
	MessageMutationRead    = "read"
	MessageMutationStarred = "starred"
	MessageMutationMove    = "move"
	MessageMutationDelete  = "delete"
)

const (
	MessageMutationProviderGmail   = "gmail"
	MessageMutationProviderOutlook = "outlook"
	MessageMutationProviderIMAP    = "imap"
	MessageMutationProviderJMAP    = "jmap"
	// MessageMutationProviderLocal is Local folders, whose changes are made
	// here alone and never queued.
	MessageMutationProviderLocal = "local"
)

const (
	MessageMutationPending    = "pending"
	MessageMutationProcessing = "processing"
	MessageMutationFailed     = "failed"
	MessageMutationApplied    = "applied"
)

// DeletedSendOutcome says what deleting messages did to sends that were
// still waiting on them. The JSON names are the ones the page and MCP read.
type DeletedSendOutcome struct {
	// Canceled sends will not go out.
	Canceled int `json:"sends_canceled"`
	// Sending sends were already under way, so the delete went through but
	// could not call them back.
	Sending int `json:"sends_sending"`
	// Uncertain sends won't be tried again, but an earlier try was cut off,
	// so the message may already have gone out.
	Uncertain int `json:"sends_uncertain"`
}

// Add folds another outcome into this one.
func (o *DeletedSendOutcome) Add(other DeletedSendOutcome) {
	o.Canceled += other.Canceled
	o.Sending += other.Sending
	o.Uncertain += other.Uncertain
}

// cancelOutgoingSendsTx calls off the waiting sends of the given messages,
// as discarding their drafts does: a send that is pending, failed or
// ambiguous is canceled and its payload dropped, in the caller's
// transaction. A send already under way is left alone and counted, so the
// caller can say so.
func cancelOutgoingSendsTx(ctx context.Context, tx *sql.Tx, messageIDs []int64) (DeletedSendOutcome, error) {
	var outcome DeletedSendOutcome
	for _, messageID := range messageIDs {
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM outgoing_sends WHERE message_id = ?`, messageID).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return outcome, fmt.Errorf("check send of message %d: %w", messageID, err)
		}
		switch status {
		case OutgoingSendPending, OutgoingSendFailed:
			outcome.Canceled++
		case OutgoingSendAmbiguous:
			outcome.Uncertain++
		case OutgoingSendSending:
			outcome.Sending++
			continue
		default:
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE outgoing_sends SET status = ?, locked_at = NULL, envelope_recipients = '[]', mime_data = NULL, message_json = '', updated_at = CURRENT_TIMESTAMP WHERE message_id = ?`,
			OutgoingSendCanceled, messageID); err != nil {
			return outcome, fmt.Errorf("cancel send of message %d: %w", messageID, err)
		}
	}
	return outcome, nil
}

// cancelFolderSendsTx calls off the waiting sends of the messages that are
// in the given folders and nowhere else, before those folders go into Trash
// or are deleted for good. A message another folder also holds keeps its
// send.
func cancelFolderSendsTx(ctx context.Context, tx *sql.Tx, folderIDs []string) (DeletedSendOutcome, error) {
	if len(folderIDs) == 0 {
		return DeletedSendOutcome{}, nil
	}
	in := `(` + sqlPlaceholders(len(folderIDs)) + `)`
	args := []any{OutgoingSendPending, OutgoingSendFailed, OutgoingSendAmbiguous, OutgoingSendSending}
	args = append(append(args, stringsToAny(folderIDs)...), stringsToAny(folderIDs)...)
	rows, err := tx.QueryContext(ctx, `SELECT send.message_id FROM outgoing_sends send
		WHERE send.message_id IS NOT NULL AND send.status IN (?, ?, ?, ?)
		  AND EXISTS (SELECT 1 FROM message_folder_state s
			WHERE s.message_id = send.message_id AND s.is_deleted = 0 AND s.folder_id IN `+in+`)
		  AND NOT EXISTS (SELECT 1 FROM message_folder_state s
			WHERE s.message_id = send.message_id AND s.is_deleted = 0 AND s.folder_id NOT IN `+in+`)`, args...)
	if err != nil {
		return DeletedSendOutcome{}, fmt.Errorf("find sends in deleted folders: %w", err)
	}
	defer rows.Close()
	var messageIDs []int64
	for rows.Next() {
		var messageID int64
		if err := rows.Scan(&messageID); err != nil {
			return DeletedSendOutcome{}, err
		}
		messageIDs = append(messageIDs, messageID)
	}
	if err := rows.Err(); err != nil {
		return DeletedSendOutcome{}, err
	}
	rows.Close()
	return cancelOutgoingSendsTx(ctx, tx, messageIDs)
}

type MessageMutation struct {
	ID                  string
	AccountID           string
	MessageID           int64
	FolderID            string
	DestinationFolderID string
	SourceUIDValidity   uint32
	ProviderType        string
	Kind                string
	TargetValue         bool
	TargetFlagColor     keywords.FlagColor
	TargetFlagCopy      string
	Status              string
	AttemptCount        int
	LastError           string
	NextAttemptAt       time.Time
}

func (db *DB) PermanentlyDeleteMessageAndQueue(ctx context.Context, messageID int64, folderID string) error {
	return db.PermanentlyDeleteMessagesAndQueue(ctx, []int64{messageID}, folderID)
}

func (db *DB) PermanentlyDeleteMessagesAndQueue(ctx context.Context, messageIDs []int64, folderID string) error {
	_, err := db.permanentlyDeleteMessagesAndQueue(ctx, messageIDs, folderID, "")
	return err
}

func (db *DB) PermanentlyDeleteMessageAndQueueForUser(ctx context.Context, messageID int64, folderID, userID string) error {
	return db.PermanentlyDeleteMessagesAndQueueForUser(ctx, []int64{messageID}, folderID, userID)
}

// PermanentlyDeleteMessageAndQueueForUserOutcome deletes one message for
// good and says what that did to a send still waiting on it.
func (db *DB) PermanentlyDeleteMessageAndQueueForUserOutcome(ctx context.Context, messageID int64, folderID, userID string) (DeletedSendOutcome, error) {
	return db.PermanentlyDeleteMessagesAndQueueForUserOutcome(ctx, []int64{messageID}, folderID, userID)
}

func (db *DB) PermanentlyDeleteMessagesAndQueueForUser(ctx context.Context, messageIDs []int64, folderID, userID string) error {
	_, err := db.PermanentlyDeleteMessagesAndQueueForUserOutcome(ctx, messageIDs, folderID, userID)
	return err
}

// PermanentlyDeleteMessagesAndQueueForUserOutcome deletes the messages for
// good and says what that did to sends still waiting on them.
func (db *DB) PermanentlyDeleteMessagesAndQueueForUserOutcome(ctx context.Context, messageIDs []int64, folderID, userID string) (DeletedSendOutcome, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return DeletedSendOutcome{}, fmt.Errorf("message owner is required")
	}
	return db.permanentlyDeleteMessagesAndQueue(ctx, messageIDs, folderID, userID)
}

// MessageInFolder names one message and a folder that shows it.
type MessageInFolder struct {
	MessageID int64
	FolderID  string
}

// PermanentlyDeleteFromFoldersAndQueueForUser deletes each message for good
// from the folder named with it, all of them or none: one that isn't in its
// folder any more is sql.ErrNoRows, and nothing is deleted.
func (db *DB) PermanentlyDeleteFromFoldersAndQueueForUser(ctx context.Context, messages []MessageInFolder, userID string) (DeletedSendOutcome, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return DeletedSendOutcome{}, fmt.Errorf("message owner is required")
	}
	return db.permanentlyDeleteFromFoldersAndQueue(ctx, messages, userID)
}

func (db *DB) permanentlyDeleteMessagesAndQueue(ctx context.Context, messageIDs []int64, folderID, userID string) (DeletedSendOutcome, error) {
	folderID = strings.TrimSpace(folderID)
	var messages []MessageInFolder
	for _, messageID := range uniquePositiveInt64s(messageIDs) {
		messages = append(messages, MessageInFolder{MessageID: messageID, FolderID: folderID})
	}
	if len(messages) == 0 {
		return DeletedSendOutcome{}, nil
	}
	if folderID == "" {
		return DeletedSendOutcome{}, fmt.Errorf("delete source folder is required")
	}
	return db.permanentlyDeleteFromFoldersAndQueue(ctx, messages, userID)
}

func (db *DB) permanentlyDeleteFromFoldersAndQueue(ctx context.Context, messages []MessageInFolder, userID string) (DeletedSendOutcome, error) {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return DeletedSendOutcome{}, err
	}
	defer tx.Rollback()
	refreshFolders := map[string]struct{}{}
	var messageIDs, localDeleted []int64
	for _, message := range messages {
		messageID, folderID := message.MessageID, message.FolderID
		messageIDs = append(messageIDs, messageID)
		var accountID, provider string
		var sourceUIDValidity int64
		query := `
			SELECT m.account_id, a.provider, COALESCE(f.uid_validity, 0)
			FROM messages m
			JOIN accounts a ON a.id = m.account_id
			JOIN message_folder_state mfs ON mfs.message_id = m.id
			JOIN folders f ON f.id = mfs.folder_id
			WHERE m.id = ? AND mfs.folder_id = ? AND mfs.is_deleted = 0`
		args := []any{messageID, folderID}
		if userID != "" {
			query += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
			args = append(args, userID)
		}
		if err := tx.QueryRowContext(ctx, query, args...).
			Scan(&accountID, &provider, &sourceUIDValidity); err != nil {
			return DeletedSendOutcome{}, fmt.Errorf("load message %d for permanent delete: %w", messageID, err)
		}
		providerType := messageMutationProviderType(provider)
		if providerType == MessageMutationProviderLocal {
			// Gone at once: no server has to confirm it.
			if _, err := tx.ExecContext(ctx, `DELETE FROM message_folder_state WHERE message_id = ? AND folder_id = ?`, messageID, folderID); err != nil {
				return DeletedSendOutcome{}, fmt.Errorf("delete local message %d: %w", messageID, err)
			}
			refreshFolders[folderID] = struct{}{}
			localDeleted = append(localDeleted, messageID)
			continue
		}
		// Each copy has its own delete; deleting the other copy of mail sent
		// to oneself doesn't take this one over.
		copyFolders, err := copyFoldersTx(ctx, tx, messageID, folderID, "")
		if err != nil {
			return DeletedSendOutcome{}, err
		}
		copyList, copyArgs := folderListSQL(copyFolders)
		var mutationID string
		err = tx.QueryRowContext(ctx, `SELECT id FROM message_mutations WHERE message_id = ? AND kind = ? AND folder_id IN (`+copyList+`) ORDER BY created_at LIMIT 1`,
			append([]any{messageID, MessageMutationDelete}, copyArgs...)...).Scan(&mutationID)
		if err != nil && err != sql.ErrNoRows {
			return DeletedSendOutcome{}, err
		}
		if err == sql.ErrNoRows {
			mutationID = uuid.NewString()
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO message_mutations (
					id, account_id, message_id, folder_id, provider_type, kind, target_value,
					source_uid_validity, status, attempt_count, last_error, locked_at, next_attempt_at,
					action_id, action_kind, action_source, action_rule_id
				) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, 0, '', NULL, CURRENT_TIMESTAMP, ?, ?, ?, ?)`,
				append([]any{mutationID, accountID, messageID, folderID, providerType, MessageMutationDelete,
					sourceUIDValidity, MessageMutationPending}, mailActionArgs(ctx)...)...); err != nil {
				return DeletedSendOutcome{}, fmt.Errorf("queue permanent delete for message %d: %w", messageID, err)
			}
		} else if _, err := tx.ExecContext(ctx, `
			UPDATE message_mutations
			SET account_id = ?, folder_id = ?, provider_type = ?, source_uid_validity = ?,
			    status = ?, attempt_count = 0, last_error = '', locked_at = NULL,
			    next_attempt_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP,
			    action_id = ?, action_kind = ?, action_source = ?, action_rule_id = ?
			WHERE id = ?`, append(append([]any{accountID, folderID, providerType, sourceUIDValidity,
			MessageMutationPending}, mailActionArgs(ctx)...), mutationID)...); err != nil {
			return DeletedSendOutcome{}, fmt.Errorf("update permanent delete for message %d: %w", messageID, err)
		}

		if providerType == MessageMutationProviderIMAP {
			if _, err := tx.ExecContext(ctx, `UPDATE message_folder_state SET is_deleted = 1, synced_at = CURRENT_TIMESTAMP WHERE message_id = ? AND folder_id = ?`, messageID, folderID); err != nil {
				return DeletedSendOutcome{}, err
			}
			refreshFolders[folderID] = struct{}{}
		} else {
			// Deleting a copy leaves the message's other copies. Copies
			// recorded in the same folder go with it.
			copyIDs := `SELECT ` + providerCopyIDSQL("source") + ` FROM message_folder_state source WHERE source.message_id = ? AND source.folder_id = ?
				UNION SELECT remote_message_id FROM message_folder_copies WHERE message_id = ? AND folder_id = ?`
			rows, err := tx.QueryContext(ctx, `SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0 AND `+providerCopyIDSQL("message_folder_state")+` IN (`+copyIDs+`)`, messageID, messageID, folderID, messageID, folderID)
			if err != nil {
				return DeletedSendOutcome{}, err
			}
			for rows.Next() {
				var affectedFolderID string
				if err := rows.Scan(&affectedFolderID); err != nil {
					rows.Close()
					return DeletedSendOutcome{}, err
				}
				refreshFolders[affectedFolderID] = struct{}{}
			}
			if err := rows.Close(); err != nil {
				return DeletedSendOutcome{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE message_folder_state SET is_deleted = 1, synced_at = CURRENT_TIMESTAMP WHERE message_id = ? AND `+providerCopyIDSQL("message_folder_state")+` IN (`+copyIDs+`)`, messageID, messageID, folderID, messageID, folderID); err != nil {
				return DeletedSendOutcome{}, err
			}
		}
	}
	outcome, err := cancelOutgoingSendsTx(ctx, tx, messageIDs)
	if err != nil {
		return DeletedSendOutcome{}, err
	}
	if err := db.deleteFolderlessMessagesTx(ctx, tx, localDeleted); err != nil {
		return DeletedSendOutcome{}, err
	}
	if err := tx.Commit(); err != nil {
		return DeletedSendOutcome{}, err
	}
	for affectedFolderID := range refreshFolders {
		_, _ = db.RefreshFolderUnreadCount(ctx, affectedFolderID)
		_ = db.RefreshFolderThreadState(ctx, affectedFolderID)
	}
	return outcome, nil
}

func (db *DB) MoveMessageAndQueue(ctx context.Context, messageID int64, sourceFolderID, destinationFolderID string) error {
	return db.MoveMessagesAndQueue(ctx, []int64{messageID}, sourceFolderID, destinationFolderID)
}

func (db *DB) MoveMessagesAndQueue(ctx context.Context, messageIDs []int64, sourceFolderID, destinationFolderID string) error {
	_, err := db.moveMessagesAndQueue(ctx, messageIDs, sourceFolderID, destinationFolderID, "")
	return err
}

func (db *DB) MoveMessageAndQueueForUser(ctx context.Context, messageID int64, sourceFolderID, destinationFolderID, userID string) error {
	return db.MoveMessagesAndQueueForUser(ctx, []int64{messageID}, sourceFolderID, destinationFolderID, userID)
}

// MoveMessageAndQueueForUserOutcome moves one message and says what that
// did to a send still waiting on it.
func (db *DB) MoveMessageAndQueueForUserOutcome(ctx context.Context, messageID int64, sourceFolderID, destinationFolderID, userID string) (DeletedSendOutcome, error) {
	return db.MoveMessagesAndQueueForUserOutcome(ctx, []int64{messageID}, sourceFolderID, destinationFolderID, userID)
}

func (db *DB) MoveMessagesAndQueueForUser(ctx context.Context, messageIDs []int64, sourceFolderID, destinationFolderID, userID string) error {
	_, err := db.MoveMessagesAndQueueForUserOutcome(ctx, messageIDs, sourceFolderID, destinationFolderID, userID)
	return err
}

// MoveMessagesAndQueueForUserOutcome moves the messages and says what that
// did to sends still waiting on them. Only a move into Trash calls a send
// off; archiving and moving anywhere else keep it.
func (db *DB) MoveMessagesAndQueueForUserOutcome(ctx context.Context, messageIDs []int64, sourceFolderID, destinationFolderID, userID string) (DeletedSendOutcome, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return DeletedSendOutcome{}, fmt.Errorf("message owner is required")
	}
	return db.moveMessagesAndQueue(ctx, messageIDs, sourceFolderID, destinationFolderID, userID)
}

// MessageMove takes messages from one folder of an account to another.
type MessageMove struct {
	MessageIDs                          []int64
	SourceFolderID, DestinationFolderID string
}

// MoveMessageGroupsAndQueueForUser makes every move, or none: a message that
// isn't in its source folder any more is sql.ErrNoRows, and nothing moves. It
// says what moves into Trash did to sends still waiting on the messages.
func (db *DB) MoveMessageGroupsAndQueueForUser(ctx context.Context, moves []MessageMove, userID string) (DeletedSendOutcome, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return DeletedSendOutcome{}, fmt.Errorf("message owner is required")
	}
	return db.moveMessageGroupsAndQueue(ctx, moves, userID)
}

func (db *DB) moveMessagesAndQueue(ctx context.Context, messageIDs []int64, sourceFolderID, destinationFolderID, userID string) (DeletedSendOutcome, error) {
	messageIDs = uniquePositiveInt64s(messageIDs)
	sourceFolderID = strings.TrimSpace(sourceFolderID)
	destinationFolderID = strings.TrimSpace(destinationFolderID)
	if len(messageIDs) == 0 {
		return DeletedSendOutcome{}, nil
	}
	return db.moveMessageGroupsAndQueue(ctx, []MessageMove{{MessageIDs: messageIDs, SourceFolderID: sourceFolderID, DestinationFolderID: destinationFolderID}}, userID)
}

func (db *DB) moveMessageGroupsAndQueue(ctx context.Context, moves []MessageMove, userID string) (DeletedSendOutcome, error) {
	for _, move := range moves {
		if move.SourceFolderID == "" || move.DestinationFolderID == "" || move.SourceFolderID == move.DestinationFolderID {
			return DeletedSendOutcome{}, fmt.Errorf("different source and destination folders are required")
		}
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return DeletedSendOutcome{}, err
	}
	defer tx.Rollback()

	refreshFolders := map[string]struct{}{}
	var outcome DeletedSendOutcome
	for _, move := range moves {
		folders, sends, err := moveMessagesAndQueueTx(ctx, tx, move.MessageIDs, move.SourceFolderID, move.DestinationFolderID, userID)
		if err != nil {
			return DeletedSendOutcome{}, err
		}
		maps.Copy(refreshFolders, folders)
		outcome.Add(sends)
	}

	if err := tx.Commit(); err != nil {
		return DeletedSendOutcome{}, err
	}
	for folderID := range refreshFolders {
		_, _ = db.RefreshFolderUnreadCount(ctx, folderID)
		_ = db.RefreshFolderThreadState(ctx, folderID)
	}
	return outcome, nil
}

func moveMessagesAndQueueTx(ctx context.Context, tx *sql.Tx, messageIDs []int64, sourceFolderID, destinationFolderID, userID string) (map[string]struct{}, DeletedSendOutcome, error) {
	var destinationAccountID, destinationRemoteID, destinationRole, destinationMailbox string
	destinationQuery := "SELECT f.account_id, COALESCE(f.remote_id, ''), CASE WHEN f.shared_mailbox != '' AND f.shared_role != '' THEN f.shared_role ELSE COALESCE(f.role, '') END, f.shared_mailbox FROM folders f"
	destinationArgs := []any{destinationFolderID}
	if userID != "" {
		destinationQuery += ` JOIN accounts a ON a.id = f.account_id`
	}
	destinationQuery += ` WHERE f.id = ?`
	if userID != "" {
		destinationQuery += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
		destinationArgs = append(destinationArgs, userID)
	}
	if err := tx.QueryRowContext(ctx, destinationQuery, destinationArgs...).Scan(&destinationAccountID, &destinationRemoteID, &destinationRole, &destinationMailbox); err != nil {
		return nil, DeletedSendOutcome{}, fmt.Errorf("load destination folder: %w", err)
	}
	if strings.TrimSpace(destinationRemoteID) == "" {
		return nil, DeletedSendOutcome{}, fmt.Errorf("destination folder has no remote identity")
	}

	refreshFolders := map[string]struct{}{sourceFolderID: {}, destinationFolderID: {}}
	for _, messageID := range messageIDs {
		var accountID, provider string
		var isRead, isStarred int
		messageQuery := `
			SELECT m.account_id, a.provider, mfs.is_read, mfs.is_starred, m.graph_mailbox
			FROM messages m
			JOIN accounts a ON a.id = m.account_id
			JOIN message_folder_state mfs ON mfs.message_id = m.id
			WHERE m.id = ? AND mfs.folder_id = ? AND mfs.is_deleted = 0`
		var mailbox string
		messageArgs := []any{messageID, sourceFolderID}
		if userID != "" {
			messageQuery += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
			messageArgs = append(messageArgs, userID)
		}
		if err := tx.QueryRowContext(ctx, messageQuery, messageArgs...).
			Scan(&accountID, &provider, &isRead, &isStarred, &mailbox); err != nil {
			return nil, DeletedSendOutcome{}, fmt.Errorf("load message %d in source folder: %w", messageID, err)
		}
		if provider == "outlook" && mailbox != destinationMailbox {
			return nil, DeletedSendOutcome{}, fmt.Errorf("cannot move a message between Outlook mailboxes")
		}
		if accountID != destinationAccountID {
			return nil, DeletedSendOutcome{}, fmt.Errorf("message %d and destination folder belong to different accounts", messageID)
		}

		providerType := messageMutationProviderType(provider)
		if providerType == MessageMutationProviderLocal {
			if err := moveLocalMessageTx(ctx, tx, messageID, sourceFolderID, destinationFolderID, isRead, isStarred); err != nil {
				return nil, DeletedSendOutcome{}, err
			}
			continue
		}
		// A move continues the one that brought the message to its source
		// folder; a move out of another folder is a change of its own.
		var mutationID, remoteFolderID, status string
		err := tx.QueryRowContext(ctx, `
			SELECT id, folder_id, status
			FROM message_mutations
			WHERE message_id = ? AND kind = ? AND (folder_id = ? OR destination_folder_id = ?)
			ORDER BY created_at LIMIT 1`, messageID, MessageMutationMove, sourceFolderID, sourceFolderID).
			Scan(&mutationID, &remoteFolderID, &status)
		if err != nil && err != sql.ErrNoRows {
			return nil, DeletedSendOutcome{}, err
		}
		if err == sql.ErrNoRows {
			mutationID = uuid.NewString()
			remoteFolderID = sourceFolderID
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO message_mutations (
					id, account_id, message_id, folder_id, provider_type, kind, target_value,
					destination_folder_id, status, attempt_count, last_error, locked_at, next_attempt_at,
					action_id, action_kind, action_source, action_rule_id
				) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, 0, '', NULL, CURRENT_TIMESTAMP, ?, ?, ?, ?)`,
				append([]any{mutationID, accountID, messageID, remoteFolderID, providerType, MessageMutationMove,
					destinationFolderID, MessageMutationPending}, mailActionArgs(ctx)...)...); err != nil {
				return nil, DeletedSendOutcome{}, fmt.Errorf("queue move for message %d: %w", messageID, err)
			}
		} else if remoteFolderID == destinationFolderID && status != MessageMutationProcessing {
			if _, err := tx.ExecContext(ctx, `DELETE FROM message_mutations WHERE id = ?`, mutationID); err != nil {
				return nil, DeletedSendOutcome{}, err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
				UPDATE message_mutations
				SET account_id = ?, provider_type = ?, destination_folder_id = ?, status = ?,
				    attempt_count = 0, last_error = '', locked_at = NULL,
				    next_attempt_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP,
				    action_id = ?, action_kind = ?, action_source = ?, action_rule_id = ?
				WHERE id = ?`, append(append([]any{accountID, providerType, destinationFolderID, MessageMutationPending}, mailActionArgs(ctx)...), mutationID)...); err != nil {
				return nil, DeletedSendOutcome{}, fmt.Errorf("update queued move for message %d: %w", messageID, err)
			}
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE message_folder_state SET is_deleted = 1, synced_at = CURRENT_TIMESTAMP
			WHERE message_id = ? AND folder_id = ?`, messageID, sourceFolderID); err != nil {
			return nil, DeletedSendOutcome{}, fmt.Errorf("hide source folder for message %d: %w", messageID, err)
		}
		preserveRemoteUID := remoteFolderID == destinationFolderID
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO message_folder_state (
				message_id, folder_id, remote_uid, is_read, is_starred, is_flagged, is_draft, is_deleted, synced_at, remote_message_id, is_further_copy
			) VALUES (?, ?, NULL, ?, ?, 0, 0, 0, CURRENT_TIMESTAMP,
				(SELECT NULLIF(source.remote_message_id, '') FROM message_folder_state source WHERE source.message_id = ? AND source.folder_id = ?),
				COALESCE((SELECT source.is_further_copy FROM message_folder_state source WHERE source.message_id = ? AND source.folder_id = ?), 0))
			ON CONFLICT(message_id, folder_id) DO UPDATE SET
				is_further_copy = excluded.is_further_copy,
				remote_uid = CASE WHEN ? THEN message_folder_state.remote_uid ELSE NULL END,
				remote_keywords = CASE WHEN ? THEN message_folder_state.remote_keywords END,
				is_read = excluded.is_read,
				is_starred = excluded.is_starred,
				is_deleted = 0,
				synced_at = CURRENT_TIMESTAMP,
				remote_message_id = COALESCE(excluded.remote_message_id, message_folder_state.remote_message_id)`,
			messageID, destinationFolderID, isRead, isStarred, messageID, sourceFolderID, messageID, sourceFolderID, boolInt(preserveRemoteUID), boolInt(preserveRemoteUID)); err != nil {
			return nil, DeletedSendOutcome{}, fmt.Errorf("show destination folder for message %d: %w", messageID, err)
		}
		// The move takes the source's further copies along.
		if _, err := tx.ExecContext(ctx, `DELETE FROM message_folder_copies WHERE message_id = ? AND folder_id = ?`, messageID, destinationFolderID); err != nil {
			return nil, DeletedSendOutcome{}, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO message_folder_copies (message_id, folder_id, remote_message_id)
			SELECT message_id, ?, remote_message_id FROM message_folder_copies
			WHERE message_id = ? AND folder_id = ? AND remote_message_id != COALESCE((
				SELECT remote_message_id FROM message_folder_state WHERE message_id = ? AND folder_id = ?), '')`,
			destinationFolderID, messageID, sourceFolderID, messageID, destinationFolderID); err != nil {
			return nil, DeletedSendOutcome{}, fmt.Errorf("carry folder copies for message %d: %w", messageID, err)
		}
	}
	// Moving into Trash is a delete by another name, so it calls off a send
	// still waiting on the message, in this same transaction. Archiving and
	// moving anywhere else keep the send.
	var outcome DeletedSendOutcome
	if destinationRole == "trash" {
		var err error
		outcome, err = cancelOutgoingSendsTx(ctx, tx, messageIDs)
		if err != nil {
			return nil, DeletedSendOutcome{}, err
		}
	}
	return refreshFolders, outcome, nil
}

func (db *DB) SetMessageReadAndQueue(ctx context.Context, messageID int64, read bool) error {
	return db.SetMessagesReadAndQueue(ctx, []int64{messageID}, read)
}

func (db *DB) SetMessagesReadAndQueue(ctx context.Context, messageIDs []int64, read bool) error {
	return db.setMessageStateAndQueue(ctx, messageIDs, MessageMutationRead, read, "")
}

func (db *DB) SetMessageReadAndQueueForUser(ctx context.Context, messageID int64, read bool, userID string) error {
	return db.SetMessagesReadAndQueueForUser(ctx, []int64{messageID}, read, userID)
}

func (db *DB) SetMessagesReadAndQueueForUser(ctx context.Context, messageIDs []int64, read bool, userID string) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return fmt.Errorf("message owner is required")
	}
	return db.setMessageStateAndQueue(ctx, messageIDs, MessageMutationRead, read, userID)
}

func (db *DB) SetMessageStarredAndQueue(ctx context.Context, messageID int64, starred bool) error {
	return db.SetMessagesStarredAndQueue(ctx, []int64{messageID}, starred)
}

func (db *DB) SetMessagesStarredAndQueue(ctx context.Context, messageIDs []int64, starred bool) error {
	return db.setMessageStateAndQueue(ctx, messageIDs, MessageMutationStarred, starred, "")
}

func (db *DB) SetMessageStarredAndQueueForUser(ctx context.Context, messageID int64, starred bool, userID string) error {
	return db.SetMessagesStarredAndQueueForUser(ctx, []int64{messageID}, starred, userID)
}

func (db *DB) SetMessagesStarredAndQueueForUser(ctx context.Context, messageIDs []int64, starred bool, userID string) error {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return fmt.Errorf("message owner is required")
	}
	return db.setMessageStateAndQueue(ctx, messageIDs, MessageMutationStarred, starred, userID)
}

func (db *DB) setMessageStateAndQueue(ctx context.Context, messageIDs []int64, kind string, target bool, userID string) error {
	if kind != MessageMutationRead && kind != MessageMutationStarred {
		return fmt.Errorf("unsupported message mutation kind %q", kind)
	}
	messageIDs = uniquePositiveInt64s(messageIDs)
	if len(messageIDs) == 0 {
		return nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	folderSet := make(map[string]struct{})
	for _, messageID := range messageIDs {
		var accountID, provider string
		query := `
			SELECT m.account_id, a.provider
			FROM messages m JOIN accounts a ON a.id = m.account_id
			WHERE m.id = ?`
		args := []any{messageID}
		if userID != "" {
			query += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
			args = append(args, userID)
		}
		if err := tx.QueryRowContext(ctx, query, args...).Scan(&accountID, &provider); err != nil {
			return fmt.Errorf("load message %d for mutation: %w", messageID, err)
		}
		// A caller limited to some mailboxes leaves the copies elsewhere alone.
		reachable, limited, err := reachableCopiesTx(ctx, tx, accountID, messageID)
		if err != nil {
			return err
		}
		providerType := messageMutationProviderType(provider)
		scopes := []string{""}
		if providerType == MessageMutationProviderLocal {
			// Nothing to send anywhere.
			scopes = nil
		} else if limited && providerType != MessageMutationProviderIMAP {
			if scopes, err = reachableProviderCopyScopesTx(ctx, tx, messageID, reachable); err != nil {
				return err
			}
		} else if providerType != MessageMutationProviderIMAP {
			// A message with copies under different provider ids gets the
			// change once per copy, each through a folder it is in.
			copyScopes, err := providerCopyFolderScopesTx(ctx, tx, messageID)
			if err != nil {
				return err
			}
			if len(copyScopes) > 0 {
				scopes = copyScopes
				if _, err := tx.ExecContext(ctx, `DELETE FROM message_mutations WHERE message_id = ? AND kind = ? AND folder_id = ''`, messageID, kind); err != nil {
					return err
				}
			}
		}
		if providerType == MessageMutationProviderIMAP {
			scopes, err = messageMutationFolderScopesTx(ctx, tx, messageID)
			if err != nil {
				return err
			}
			if limited {
				scopes = slices.DeleteFunc(scopes, func(folderID string) bool { return !slices.Contains(reachable, folderID) })
			}
			if len(scopes) == 0 {
				return fmt.Errorf("message %d has no IMAP folder identity", messageID)
			}
		}
		for _, folderID := range scopes {
			var color keywords.FlagColor
			if kind == MessageMutationStarred && target && folderID != "" && SupportsFlagColors(providerType) {
				var starred bool
				if err := tx.QueryRowContext(ctx, `SELECT is_starred FROM message_folder_state WHERE message_id = ? AND folder_id = ?`, messageID, folderID).Scan(&starred); err != nil {
					return err
				}
				if starred {
					continue
				}
				color = MessageMutationResetFlagColor
			}
			if err := queueMessageStateTx(ctx, tx, accountID, messageID, folderID, providerType, kind, target, color, "", 0); err != nil {
				return err
			}
		}
		column := "is_read"
		if kind == MessageMutationStarred {
			column = "is_starred"
		}
		update, updateArgs := `UPDATE message_folder_state SET `+column+` = ? WHERE message_id = ?`, []any{boolInt(target), messageID}
		if limited {
			list, folderArgs := folderListSQL(reachable)
			update += ` AND folder_id IN (` + list + `)`
			updateArgs = append(updateArgs, folderArgs...)
		}
		if _, err := tx.ExecContext(ctx, update, updateArgs...); err != nil {
			return fmt.Errorf("update local %s state for message %d: %w", kind, messageID, err)
		}
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT folder_id FROM message_folder_state WHERE message_id = ?`, messageID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var folderID string
			if err := rows.Scan(&folderID); err != nil {
				rows.Close()
				return err
			}
			folderSet[folderID] = struct{}{}
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for folderID := range folderSet {
		if kind == MessageMutationRead {
			_, _ = db.RefreshFolderUnreadCount(ctx, folderID)
		} else {
			_ = db.RefreshFolderThreadState(ctx, folderID)
		}
	}
	return nil
}

func queueMessageStateTx(ctx context.Context, tx *sql.Tx, accountID string, messageID int64, folderID, provider, kind string, target bool, color keywords.FlagColor, copyID string, epoch uint32) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO message_mutations (
		id, account_id, message_id, folder_id, provider_type, kind, target_value, target_flag_color, target_flag_copy, source_uid_validity,
		status, attempt_count, last_error, locked_at, next_attempt_at, action_id, action_kind, action_source, action_rule_id
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', NULL, CURRENT_TIMESTAMP, ?, ?, ?, ?)
	ON CONFLICT(message_id, kind, folder_id) DO UPDATE SET
		id = CASE WHEN excluded.kind = 'starred' AND message_mutations.status = 'processing'
			THEN excluded.id ELSE message_mutations.id END,
		account_id = excluded.account_id, provider_type = excluded.provider_type,
		target_value = excluded.target_value, target_flag_color = excluded.target_flag_color, target_flag_copy = excluded.target_flag_copy,
		source_uid_validity = excluded.source_uid_validity, status = excluded.status, attempt_count = 0,
		last_error = '', locked_at = NULL, next_attempt_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP,
		action_id = excluded.action_id, action_kind = excluded.action_kind, action_source = excluded.action_source,
		action_rule_id = excluded.action_rule_id`,
		append([]any{uuid.NewString(), accountID, messageID, folderID, provider, kind, target, color, copyID, epoch, MessageMutationPending}, mailActionArgs(ctx)...)...)
	if err != nil {
		return fmt.Errorf("queue %s mutation for message %d: %w", kind, messageID, err)
	}
	return nil
}

func messageMutationFolderScopesTx(ctx context.Context, tx *sql.Tx, messageID int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT mfs.folder_id
		FROM message_folder_state mfs
		JOIN folders f ON f.id = mfs.folder_id
		WHERE mfs.message_id = ? AND mfs.is_deleted = 0 AND COALESCE(f.remote_id, '') != ''`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var folderIDs []string
	for rows.Next() {
		var folderID string
		if err := rows.Scan(&folderID); err != nil {
			return nil, err
		}
		folderIDs = append(folderIDs, folderID)
	}
	return folderIDs, rows.Err()
}

func messageMutationProviderType(provider string) string {
	switch strings.TrimSpace(provider) {
	case MessageMutationProviderGmail:
		return MessageMutationProviderGmail
	case MessageMutationProviderOutlook:
		return MessageMutationProviderOutlook
	case MessageMutationProviderJMAP:
		return MessageMutationProviderJMAP
	case localProvider:
		return MessageMutationProviderLocal
	default:
		return MessageMutationProviderIMAP
	}
}

func uniquePositiveInt64s(values []int64) []int64 {
	seen := make(map[int64]struct{}, len(values))
	out := make([]int64, 0, len(values))
	for _, value := range values {
		if value <= 0 {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// ClaimDueMessageMutations is an internal worker boundary. Authenticated
// handlers may enqueue only through user-scoped mutation methods. Claims
// require both a non-deleting account and an active owning user.
func (db *DB) ClaimDueMessageMutations(ctx context.Context, now time.Time, limit int) ([]MessageMutation, error) {
	return db.claimDueMessageMutations(ctx, "", now, limit)
}

// ClaimDueMessageMutationsForAccount keeps a routed worker inside its account
// activity guard. A user's other accounts can be executing concurrently.
func (db *DB) ClaimDueMessageMutationsForAccount(ctx context.Context, accountID string, now time.Time, limit int) ([]MessageMutation, error) {
	if strings.TrimSpace(accountID) == "" {
		return nil, fmt.Errorf("account is required")
	}
	return db.claimDueMessageMutations(ctx, accountID, now, limit)
}

func (db *DB) claimDueMessageMutations(ctx context.Context, accountID string, now time.Time, limit int) ([]MessageMutation, error) {
	if limit <= 0 {
		limit = 25
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	accountClause := ""
	args := []any{MessageMutationPending, MessageMutationFailed, now.UTC()}
	if accountID != "" {
		accountClause += " AND account_id = ?"
		args = append(args, accountID)
		// A bounded label pass may leave initial spam training behind. Train
		// before moving its source; failed training may still use the existing
		// folder-move fallback and remains queued for retry after that move.
		accountClause += ` AND NOT (provider_type='imap' AND kind='move' AND EXISTS (
			SELECT 1 FROM label_mutation_queue l WHERE l.account_id=message_mutations.account_id
			AND l.message_id=message_mutations.message_id AND l.folder_id=message_mutations.folder_id
			AND l.provider_type='imap_keyword' AND lower(l.label_name) IN ('$junk','$notjunk') AND l.attempts=0))`
	}
	args = append(args, limit)
	rows, err := tx.QueryContext(ctx, messageMutationSelect+`
		WHERE status IN (?, ?) AND next_attempt_at <= ?`+accountClause+`
		  AND EXISTS (
			SELECT 1 FROM accounts a JOIN users u ON u.id = a.user_id
			WHERE a.id = message_mutations.account_id AND COALESCE(a.is_deleting, 0) = 0 AND u.status = 'active'
		  )
		ORDER BY created_at ASC, id ASC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	var mutations []MessageMutation
	for rows.Next() {
		mutation, err := scanMessageMutation(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		mutations = append(mutations, mutation)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := markMessageMutationsProcessingTx(ctx, tx, mutations, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return mutations, nil
}

// markMessageMutationsProcessingTx claims selected rows, counting an attempt.
func markMessageMutationsProcessingTx(ctx context.Context, tx *sql.Tx, mutations []MessageMutation, now time.Time) error {
	for i := range mutations {
		result, err := tx.ExecContext(ctx, `
			UPDATE message_mutations
			SET status = ?, attempt_count = attempt_count + 1, locked_at = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND status = ?
			  AND EXISTS (
				SELECT 1 FROM accounts a JOIN users u ON u.id = a.user_id
				WHERE a.id = message_mutations.account_id AND COALESCE(a.is_deleting, 0) = 0 AND u.status = 'active'
			  )`, MessageMutationProcessing, now.UTC(), mutations[i].ID, mutations[i].Status)
		if err != nil {
			return err
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return fmt.Errorf("message mutation %s was claimed concurrently", mutations[i].ID)
		}
		mutations[i].AttemptCount++
	}
	return nil
}

// MessageMutationBatchable reports whether a claimed change can travel with
// others in one provider request: any read, starred or permanent delete.
// Moves change a message's identity and go one by one.
// ClaimMessageMutationBatch finds the ones that can join it.
func MessageMutationBatchable(m MessageMutation) bool {
	if m.Kind != MessageMutationRead && m.Kind != MessageMutationStarred && m.Kind != MessageMutationDelete {
		return false
	}
	switch m.ProviderType {
	case MessageMutationProviderIMAP:
		// An IMAP change is scoped to the folder its request selects.
		return m.FolderID != ""
	case MessageMutationProviderJMAP, MessageMutationProviderGmail, MessageMutationProviderOutlook:
		return true
	}
	return false
}

// ClaimMessageMutationBatch claims up to limit further due changes of the
// same kind, value and color as lead, in the same account and folder scope
// and against the same IMAP UIDVALIDITY, so they can go to the provider
// in one request. Each row is its message's latest intent, so sending them
// together keeps every message's order.
func (db *DB) ClaimMessageMutationBatch(ctx context.Context, lead MessageMutation, now time.Time, limit int) ([]MessageMutation, error) {
	if !MessageMutationBatchable(lead) || limit <= 0 {
		return nil, nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, messageMutationSelect+`
		WHERE status IN (?, ?) AND next_attempt_at <= ? AND id != ?
		  AND account_id = ? AND provider_type = ? AND kind = ? AND target_value = ? AND folder_id = ?
		  AND source_uid_validity = ? AND target_flag_color = ?
		  AND EXISTS (
			SELECT 1 FROM accounts a JOIN users u ON u.id = a.user_id
			WHERE a.id = message_mutations.account_id AND COALESCE(a.is_deleting, 0) = 0 AND u.status = 'active'
		  )
		ORDER BY created_at ASC, id ASC LIMIT ?`,
		MessageMutationPending, MessageMutationFailed, now.UTC(), lead.ID,
		lead.AccountID, lead.ProviderType, lead.Kind, boolInt(lead.TargetValue), lead.FolderID, lead.SourceUIDValidity, lead.TargetFlagColor, limit)
	if err != nil {
		return nil, err
	}
	var mutations []MessageMutation
	for rows.Next() {
		mutation, err := scanMessageMutation(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		mutations = append(mutations, mutation)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := markMessageMutationsProcessingTx(ctx, tx, mutations, now); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return mutations, nil
}

// HasQueuedMessageMove reports whether a move of the message is waiting to
// be sent to the server.
func (db *DB) HasQueuedMessageMove(ctx context.Context, messageID int64) (bool, error) {
	var queued bool
	err := db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM message_mutations WHERE message_id = ? AND kind = 'move' AND status IN ('pending', 'processing'))`, messageID).Scan(&queued)
	return queued, err
}

func (db *DB) MarkInterruptedMessageMutationsPending(ctx context.Context) (int64, error) {
	return db.markInterruptedMessageMutationsPending(ctx, "")
}

// RecoverMessageMutationsForAccount must be called while serialized with that
// account's replay. It does not reset another account's live claims.
func (db *DB) RecoverMessageMutationsForAccount(ctx context.Context, accountID string) (int64, error) {
	if strings.TrimSpace(accountID) == "" {
		return 0, fmt.Errorf("account is required")
	}
	return db.markInterruptedMessageMutationsPending(ctx, accountID)
}

func (db *DB) markInterruptedMessageMutationsPending(ctx context.Context, accountID string) (int64, error) {
	result, err := db.Write().ExecContext(ctx, `
		UPDATE message_mutations
		SET status = ?, locked_at = NULL, next_attempt_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE status = ? AND (? = '' OR account_id = ?)`, MessageMutationPending, MessageMutationProcessing, accountID, accountID)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// NextMessageMutationAttempt allows central discovery to wake a queued retry
// without reopening every user's file. Processing rows are crash-recoverable.
func (db *DB) NextMessageMutationAttempt(ctx context.Context, accountID string) (time.Time, error) {
	var next time.Time
	err := db.Read().QueryRowContext(ctx, `SELECT next_attempt_at FROM message_mutations
		WHERE account_id=? AND status IN (?, ?, ?) ORDER BY next_attempt_at LIMIT 1`,
		accountID, MessageMutationPending, MessageMutationFailed, MessageMutationProcessing).Scan(&next)
	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	return next, err
}

func (db *DB) CompleteMessageMutation(ctx context.Context, id string) error {
	_, err := db.Write().ExecContext(ctx, `
		UPDATE message_mutations
		SET status = ?, last_error = '', locked_at = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ?`, MessageMutationApplied, id, MessageMutationProcessing)
	return err
}

func (db *DB) CompleteMessageDeleteMutation(ctx context.Context, id string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var messageID int64
	var folderID string
	if err := tx.QueryRowContext(ctx, `SELECT message_id, folder_id FROM message_mutations WHERE id = ? AND kind = ? AND status = ?`, id, MessageMutationDelete, MessageMutationProcessing).
		Scan(&messageID, &folderID); err != nil {
		return err
	}
	if err := deleteCopyMutationsTx(ctx, tx, messageID, id, folderID); err != nil {
		return err
	}
	if err := dropFolderCopiesTx(ctx, tx, messageID, folderID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE message_mutations
		SET status = ?, last_error = '', locked_at = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ?`, MessageMutationApplied, id, MessageMutationProcessing); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) ConfirmProviderMessageDeleted(ctx context.Context, accountID, providerMessageID string) error {
	accountID = strings.TrimSpace(accountID)
	providerMessageID = strings.TrimSpace(providerMessageID)
	if accountID == "" || providerMessageID == "" {
		return nil
	}
	// A delete belongs to the copy in the folder it was made in.
	_, err := db.Write().ExecContext(ctx, `
		DELETE FROM message_mutations
		WHERE kind = ? AND status = ? AND account_id = ? AND (
			EXISTS (
				SELECT 1 FROM message_folder_state mfs
				WHERE mfs.message_id = message_mutations.message_id AND mfs.folder_id = message_mutations.folder_id
				  AND `+providerCopyIDSQL("mfs")+` = ?
			)
			OR (folder_id = '' AND EXISTS (
				SELECT 1 FROM message_folder_state mfs
				WHERE mfs.message_id = message_mutations.message_id AND mfs.remote_message_id = ?
			))
		)`, MessageMutationDelete, MessageMutationApplied, accountID, providerMessageID, providerMessageID)
	return err
}

func (db *DB) ConfirmMessageDeleteMutation(ctx context.Context, id string) error {
	_, err := db.Write().ExecContext(ctx, `DELETE FROM message_mutations WHERE id = ? AND kind = ? AND status = ?`, id, MessageMutationDelete, MessageMutationApplied)
	return err
}

func (db *DB) AdvanceMessageMoveMutation(ctx context.Context, id, destinationFolderID, providerMessageID string, destinationUID uint32) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := advanceMessageMoveMutationTx(ctx, tx, id, destinationFolderID, providerMessageID, destinationUID); err != nil {
		return err
	}
	return tx.Commit()
}

func advanceMessageMoveMutationTx(ctx context.Context, tx *sql.Tx, id, destinationFolderID, providerMessageID string, destinationUID uint32) error {
	destinationFolderID = strings.TrimSpace(destinationFolderID)
	if strings.TrimSpace(id) == "" || destinationFolderID == "" {
		return fmt.Errorf("move mutation and destination folder are required")
	}
	var messageID int64
	var providerType, previousFolderID string
	if err := tx.QueryRowContext(ctx, `
		SELECT message_id, provider_type, folder_id FROM message_mutations WHERE id = ? AND kind = ?`, id, MessageMutationMove).
		Scan(&messageID, &providerType, &previousFolderID); err != nil {
		return err
	}
	if providerMessageID = strings.TrimSpace(providerMessageID); providerMessageID != "" {
		if err := replaceProviderCopyIDTx(ctx, tx, messageID, previousFolderID, destinationFolderID, providerMessageID); err != nil {
			return err
		}
	}
	if destinationUID > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM message_folder_state WHERE folder_id = ? AND remote_uid = ? AND message_id != ?`, destinationFolderID, destinationUID, messageID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE message_folder_state
			SET remote_keywords = CASE WHEN remote_uid = ? THEN remote_keywords ELSE
				(SELECT source.remote_keywords FROM message_folder_state source WHERE source.message_id = ? AND source.folder_id = ?) END,
				remote_uid = ?, synced_at = CURRENT_TIMESTAMP WHERE message_id = ? AND folder_id = ?`,
			destinationUID, messageID, previousFolderID, destinationUID, messageID, destinationFolderID); err != nil {
			return err
		}
	}
	if providerType == MessageMutationProviderIMAP && previousFolderID != destinationFolderID {
		for _, kind := range []string{MessageMutationRead, MessageMutationStarred} {
			var destinationMutationID string
			err := tx.QueryRowContext(ctx, `SELECT id FROM message_mutations WHERE message_id = ? AND kind = ? AND folder_id = ?`, messageID, kind, destinationFolderID).Scan(&destinationMutationID)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
			if err == nil {
				if _, err := tx.ExecContext(ctx, `DELETE FROM message_mutations WHERE message_id = ? AND kind = ? AND folder_id = ?`, messageID, kind, previousFolderID); err != nil {
					return err
				}
			} else if _, err := tx.ExecContext(ctx, `UPDATE message_mutations SET folder_id = ?, source_uid_validity = 0, updated_at = CURRENT_TIMESTAMP WHERE message_id = ? AND kind = ? AND folder_id = ?`, destinationFolderID, messageID, kind, previousFolderID); err != nil {
				return err
			}
		}
	}
	// Another copy of the message can have reached the destination first, as
	// when a Gmail message in a label and in All Mail goes to Trash. Its move
	// already speaks for the message in that folder, so this one is done and
	// goes, instead of failing on the one-move-per-folder rule after the
	// server has moved the copy.
	var arrivedID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM message_mutations WHERE message_id = ? AND kind = ? AND folder_id = ? AND id != ?`,
		messageID, MessageMutationMove, destinationFolderID, id).Scan(&arrivedID)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, `DELETE FROM message_mutations WHERE id = ?`, id)
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE message_mutations SET folder_id = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, destinationFolderID, id); err != nil {
		return err
	}
	return nil
}

func (db *DB) FinishMessageMutationWithError(ctx context.Context, id, errorText string, nextAttempt time.Time) error {
	_, err := db.Write().ExecContext(ctx, `
		UPDATE message_mutations
		SET status = ?, last_error = ?, locked_at = NULL, next_attempt_at = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ?`, MessageMutationFailed, errorText, nextAttempt.UTC(), id, MessageMutationProcessing)
	return err
}

func (db *DB) DiscardMessageMutation(ctx context.Context, id string) error {
	_, err := db.Write().ExecContext(ctx, `DELETE FROM message_mutations WHERE id = ? AND status = ?`, id, MessageMutationProcessing)
	return err
}

func (db *DB) GetMessageMutationInternal(ctx context.Context, id string) (MessageMutation, error) {
	return scanMessageMutation(db.Read().QueryRowContext(ctx, messageMutationSelect+` WHERE id = ?`, id))
}

// GetMessageMutationInfoForReplay resolves the current remote identity and
// keeps a scoped JMAP color edit tied to its queued Email ID even if the
// folder now displays another copy. A change queued for one folder is for the
// copy there (ForFolderCopy).
func (db *DB) GetMessageMutationInfoForReplay(ctx context.Context, mutation MessageMutation) (*MessageMutationInfo, error) {
	info, err := db.messageMutationInfoForReplay(ctx, mutation)
	if info != nil && mutation.FolderID != "" && mutation.TargetFlagCopy == "" {
		own := info.ForFolderCopy()
		info = &own
	}
	return info, err
}

func (db *DB) messageMutationInfoForReplay(ctx context.Context, mutation MessageMutation) (*MessageMutationInfo, error) {
	switch {
	case mutation.Kind == MessageMutationMove || mutation.Kind == MessageMutationDelete:
		return db.GetMessageMutationInfoIncludingDeletedInFolder(ctx, mutation.MessageID, mutation.FolderID)
	case mutation.ProviderType == MessageMutationProviderJMAP && mutation.TargetFlagCopy != "":
		info, err := db.GetMessageMutationInfoInternal(ctx, mutation.MessageID)
		if info != nil {
			info.RemoteMessageID = mutation.TargetFlagCopy
			info.FolderCopyIDs = nil
		}
		return info, err
	case mutation.FolderID == "":
		return db.GetMessageMutationInfoInternal(ctx, mutation.MessageID)
	case mutation.ProviderType == MessageMutationProviderIMAP && mutation.IsScopedFlagColor():
		// A pending move hides the source. The queued color can use it until
		// advanceMessageMoveMutationTx switches the queue to the new folder.
		return db.getMessageMutationInfo(ctx, mutation.MessageID, `mfs.folder_id = ? AND
			(mfs.is_deleted = 0 OR EXISTS (SELECT 1 FROM message_mutations q WHERE q.message_id = mfs.message_id
			AND q.folder_id = mfs.folder_id AND q.kind = 'move' AND q.status != 'applied'))`,
			[]any{mutation.FolderID}, "", true)
	default:
		return db.GetMessageMutationInfoInFolder(ctx, mutation.MessageID, mutation.FolderID)
	}
}

// resolveMessageMutationTargetsTx keeps queued read and starred changes over
// what a sync saw. A change queued in another folder of the same provider copy
// counts too.
func resolveMessageMutationTargetsTx(ctx context.Context, tx *sql.Tx, messageID int64, folderID, providerMessageID string, read, starred *bool, snapshot []string) error {
	rows, err := tx.QueryContext(ctx, messageMutationSelect+`
		WHERE message_id = ? AND ((target_flag_copy != '' AND target_flag_copy = ?)
		  OR (target_flag_copy = '' AND (folder_id = '' OR folder_id = ? OR (? != '' AND folder_id IN (
			SELECT copy_state.folder_id FROM message_folder_state copy_state
			WHERE copy_state.message_id = ? AND copy_state.remote_message_id = ?
		)))))`, messageID, providerMessageID, folderID, providerMessageID, messageID, providerMessageID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var mutations []MessageMutation
	for rows.Next() {
		mutation, err := scanMessageMutation(rows)
		if err != nil {
			return err
		}
		mutations = append(mutations, mutation)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, mutation := range mutations {
		var incoming *bool
		switch mutation.Kind {
		case MessageMutationRead:
			incoming = read
		case MessageMutationStarred:
			incoming = starred
		case MessageMutationMove:
			if mutation.Status == MessageMutationApplied && mutation.DestinationFolderID == folderID {
				if _, err := tx.ExecContext(ctx, `DELETE FROM message_mutations WHERE id = ? AND status = ?`, mutation.ID, MessageMutationApplied); err != nil {
					return err
				}
			}
			continue
		}
		if incoming == nil {
			continue
		}
		bits, checkBits := mutation.FlagBitsTarget()
		if mutation.Status == MessageMutationApplied && *incoming == mutation.TargetValue &&
			(!checkBits || (snapshot != nil && keywords.FlagBits(snapshot) == bits)) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM message_mutations WHERE id = ? AND status = ?`, mutation.ID, MessageMutationApplied); err != nil {
				return err
			}
			continue
		}
		*incoming = mutation.TargetValue
	}
	return nil
}

// protectProviderMoveFolderTx reports whether a synced copy may show in a
// folder while changes queued for it are pending: not while it is being
// deleted, nor in a folder it is being moved out of. An empty
// providerMessageID is read from the folder's state.
func protectProviderMoveFolderTx(ctx context.Context, tx *sql.Tx, messageID int64, folderID, providerMessageID string) (bool, error) {
	copyFolders, err := copyFoldersTx(ctx, tx, messageID, folderID, providerMessageID)
	if err != nil {
		return false, err
	}
	copyList, copyArgs := folderListSQL(copyFolders)
	var deletePending int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM message_mutations WHERE message_id = ? AND kind = ? AND folder_id IN (`+copyList+`))`,
		append([]any{messageID, MessageMutationDelete}, copyArgs...)...).Scan(&deletePending); err != nil {
		return false, err
	}
	if deletePending != 0 {
		return false, nil
	}
	var destinationFolderID string
	moveArgs := append([]any{messageID, MessageMutationMove}, copyArgs...)
	err = tx.QueryRowContext(ctx, `
		SELECT destination_folder_id
		FROM message_mutations
		WHERE message_id = ? AND kind = ? AND (folder_id IN (`+copyList+`) OR destination_folder_id IN (`+copyList+`))
		ORDER BY created_at LIMIT 1`, append(moveArgs, copyArgs...)...).Scan(&destinationFolderID)
	if err == sql.ErrNoRows {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if folderID == destinationFolderID {
		return true, nil
	}
	var deleted int
	err = tx.QueryRowContext(ctx, `SELECT is_deleted FROM message_folder_state WHERE message_id = ? AND folder_id = ?`, messageID, folderID).Scan(&deleted)
	if err == sql.ErrNoRows {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return deleted == 0, nil
}

func refreshIMAPMutationUIDValidityTx(ctx context.Context, tx *sql.Tx, messageID int64, folderID string) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE message_mutations
		SET source_uid_validity = COALESCE((SELECT uid_validity FROM folders WHERE id = ?), source_uid_validity),
		    updated_at = CURRENT_TIMESTAMP
		WHERE message_id = ? AND folder_id = ? AND
		  (kind = 'delete' OR (kind = 'starred' AND target_flag_color != 0 AND source_uid_validity = 0))
		  AND provider_type = ? AND status IN (?, ?)`, folderID, messageID, folderID,
		MessageMutationProviderIMAP, MessageMutationPending, MessageMutationFailed)
	return err
}

// resolveProviderMoveFoldersTx settles the queued moves of one provider copy
// against the folders a sync saw it in: a move the server shows done is
// confirmed, and one still pending keeps the copy where Gofer moved it.
func resolveProviderMoveFoldersTx(ctx context.Context, tx *sql.Tx, messageID int64, providerMessageID string, observed, desired map[string]bool) error {
	copyFolders, err := copyFoldersTx(ctx, tx, messageID, "", providerMessageID)
	if err != nil {
		return err
	}
	for folderID := range observed {
		copyFolders = append(copyFolders, folderID)
	}
	list, folderArgs := folderListSQL(copyFolders)
	args := append([]any{messageID, MessageMutationMove}, folderArgs...)
	args = append(args, folderArgs...)
	rows, err := tx.QueryContext(ctx, messageMutationSelect+`
		WHERE message_id = ? AND kind = ? AND (folder_id IN (`+list+`) OR destination_folder_id IN (`+list+`))
		ORDER BY created_at`, args...)
	if err != nil {
		return err
	}
	var mutations []MessageMutation
	for rows.Next() {
		mutation, err := scanMessageMutation(rows)
		if err != nil {
			rows.Close()
			return err
		}
		mutations = append(mutations, mutation)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(mutations) == 0 {
		return nil
	}
	rows, err = tx.QueryContext(ctx, `SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 1 AND folder_id IN (`+list+`)`,
		append([]any{messageID}, folderArgs...)...)
	if err != nil {
		return err
	}
	var tombstones []string
	for rows.Next() {
		var folderID string
		if err := rows.Scan(&folderID); err != nil {
			rows.Close()
			return err
		}
		tombstones = append(tombstones, folderID)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, mutation := range mutations {
		confirmed := mutation.Status == MessageMutationApplied && observed[mutation.DestinationFolderID]
		for _, folderID := range tombstones {
			if observed[folderID] {
				confirmed = false
			}
		}
		if confirmed {
			if _, err := tx.ExecContext(ctx, `DELETE FROM message_mutations WHERE id = ? AND status = ?`, mutation.ID, MessageMutationApplied); err != nil {
				return err
			}
			continue
		}
		desired[mutation.DestinationFolderID] = true
		for _, folderID := range tombstones {
			delete(desired, folderID)
		}
	}
	return nil
}

const messageMutationSelect = `SELECT
	id, account_id, message_id, folder_id, destination_folder_id, source_uid_validity, provider_type, kind, target_value, target_flag_color, target_flag_copy,
	status, attempt_count, last_error, next_attempt_at
	FROM message_mutations`

func scanMessageMutation(row rowScanner) (MessageMutation, error) {
	var mutation MessageMutation
	var target int
	var sourceUIDValidity int64
	var nextAttempt sqliteNullTime
	if err := row.Scan(
		&mutation.ID, &mutation.AccountID, &mutation.MessageID, &mutation.FolderID, &mutation.DestinationFolderID, &sourceUIDValidity,
		&mutation.ProviderType, &mutation.Kind, &target, &mutation.TargetFlagColor, &mutation.TargetFlagCopy, &mutation.Status,
		&mutation.AttemptCount, &mutation.LastError, &nextAttempt,
	); err != nil {
		return MessageMutation{}, err
	}
	mutation.TargetValue = target != 0
	if sourceUIDValidity > 0 {
		mutation.SourceUIDValidity = uint32(sourceUIDValidity)
	}
	if nextAttempt.Valid {
		mutation.NextAttemptAt = nextAttempt.Time
	}
	return mutation, nil
}
