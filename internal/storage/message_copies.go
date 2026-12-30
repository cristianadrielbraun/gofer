package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// A message can be stored from several copies: one in Sent and one in the
// Inbox, or two deliveries of the same mail. The first copy stored gives the
// message its details and its body. Whoever has a message can send a copy
// with the same Message-ID, sender, subject and date but other recipients or
// other text, so a further copy only adds the folder it is in. Its folder
// state has is_further_copy set, and content is never downloaded through it
// while the first copy is there.

// migrateV173ToV174 records which folder states belong to a further copy of
// a message, and the UIDs of further copies in the same IMAP folder. Copies
// stored before count as first ones, since nothing tells which one was.
func migrateV173ToV174(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 174 {
		return nil
	}
	if err := addFurtherCopiesTx(tx); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 174); err != nil {
		return err
	}
	return tx.Commit()
}

// addFurtherCopiesTx adds what tells a message's further copies apart, where
// it is missing. A database without folder states is left as it is.
func addFurtherCopiesTx(tx *sql.Tx) error {
	states, err := tableExistsTx(tx, "message_folder_state")
	if err != nil || !states {
		return err
	}
	present, err := columnExistsTx(tx, "message_folder_state", "is_further_copy")
	if err != nil {
		return err
	}
	if !present {
		if _, err := tx.Exec(`ALTER TABLE message_folder_state ADD COLUMN is_further_copy INTEGER NOT NULL DEFAULT 0 CHECK (is_further_copy IN (0, 1))`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS imap_folder_copies (
			message_id INTEGER NOT NULL,
			folder_id TEXT NOT NULL,
			remote_uid INTEGER NOT NULL CHECK (remote_uid > 0),
			PRIMARY KEY (folder_id, remote_uid),
			FOREIGN KEY (message_id, folder_id) REFERENCES message_folder_state(message_id, folder_id) ON DELETE CASCADE
		)`); err != nil {
		return err
	}
	_, err = tx.Exec(`CREATE INDEX IF NOT EXISTS idx_imap_folder_copies_message ON imap_folder_copies(message_id, folder_id)`)
	return err
}

// syncedCopy says what a synced copy of a stored message may change.
type syncedCopy struct {
	// content is whether the message takes its details from this copy.
	content bool
	// further is whether its folder state belongs to a further copy.
	further bool
	// keepsUID is whether the folder's state stays with another copy there,
	// which has a lower UID, so this one is only recorded beside it.
	keepsUID bool
	// replacedUID is the UID of the copy this one takes the folder's state
	// over from, or 0.
	replacedUID uint32
}

// syncedIMAPCopyTx tells what the copy at folderID and uid may change of the
// stored message messageID. In one folder the copy with the lowest UID comes
// first: it was there before the others, in whatever order they are
// downloaded. A stored draft takes any copy, as in messageIDTakenTx: its UID
// changes with every save, and the mail sent from it replaces it. A copy
// without a UID is one Gofer saves itself.
func syncedIMAPCopyTx(ctx context.Context, tx *sql.Tx, messageID int64, folderID string, uid uint32, isDraft bool) (syncedCopy, error) {
	if isDraft || uid == 0 {
		return syncedCopy{content: true}, nil
	}
	// A copy hidden by a move or delete still waiting for the server counts:
	// it comes back if that is undone.
	var draft, elsewhere bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM message_folder_state WHERE message_id = ? AND is_draft = 1),
		       EXISTS(SELECT 1 FROM message_folder_state WHERE message_id = ? AND folder_id != ? AND is_further_copy = 0)`,
		messageID, messageID, folderID).Scan(&draft, &elsewhere); err != nil {
		return syncedCopy{}, fmt.Errorf("query other copies: %w", err)
	}
	if draft {
		return syncedCopy{content: true}, nil
	}
	var stateUID uint32
	var further bool
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(remote_uid, 0), is_further_copy FROM message_folder_state
		WHERE message_id = ? AND folder_id = ?`, messageID, folderID).Scan(&stateUID, &further)
	if errors.Is(err, sql.ErrNoRows) {
		return syncedCopy{content: !elsewhere, further: elsewhere}, nil
	}
	if err != nil {
		return syncedCopy{}, fmt.Errorf("query folder copy: %w", err)
	}
	c := syncedCopy{content: !further && !elsewhere, further: further}
	switch {
	case stateUID == 0 || stateUID == uid:
	case stateUID < uid:
		return syncedCopy{further: further, keepsUID: true}, nil
	default:
		c.replacedUID = stateUID
	}
	return c, nil
}

// recordIMAPFolderCopyTx records the UID of a further copy in a folder whose
// state has another copy's UID.
func recordIMAPFolderCopyTx(ctx context.Context, tx *sql.Tx, messageID int64, folderID string, uid uint32) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO imap_folder_copies (message_id, folder_id, remote_uid) VALUES (?, ?, ?)
		ON CONFLICT(folder_id, remote_uid) DO UPDATE SET message_id = excluded.message_id`, messageID, folderID, uid)
	if err != nil {
		return fmt.Errorf("record folder copy: %w", err)
	}
	return nil
}

// promoteIMAPFolderCopiesTx forgets the further copies whose UIDs left the
// folder, and gives each visible state whose own copy left to the first
// further copy still there, so the message stays. uids is a JSON list.
func promoteIMAPFolderCopiesTx(ctx context.Context, tx *sql.Tx, folderID, uids string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM imap_folder_copies WHERE folder_id = ? AND remote_uid IN (SELECT value FROM json_each(?))`, folderID, uids); err != nil {
		return fmt.Errorf("forget folder copies: %w", err)
	}
	const recorded = `FROM imap_folder_copies c
		WHERE c.message_id = message_folder_state.message_id AND c.folder_id = message_folder_state.folder_id`
	if _, err := tx.ExecContext(ctx, `
		UPDATE message_folder_state SET remote_uid = (SELECT MIN(c.remote_uid) `+recorded+`), remote_keywords = NULL
		WHERE folder_id = ? AND remote_uid IN (SELECT value FROM json_each(?)) AND is_deleted = 0 AND EXISTS (SELECT 1 `+recorded+`)`, folderID, uids); err != nil {
		return fmt.Errorf("promote folder copies: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM imap_folder_copies WHERE folder_id = ? AND remote_uid = (
			SELECT s.remote_uid FROM message_folder_state s
			WHERE s.message_id = imap_folder_copies.message_id AND s.folder_id = imap_folder_copies.folder_id)`, folderID); err != nil {
		return fmt.Errorf("drop promoted folder copies: %w", err)
	}
	return nil
}

// syncedProviderCopyTx tells what a Gmail, Outlook, JMAP or Local folders
// copy may change of the stored message messageID. A folder state without a
// provider id, such as that of mail Gofer just sent, belongs to the copy
// synced into its folder. A copy in several folders is one copy. Folder states
// stay, hidden, once a copy has left, so only visible ones count: the draft a
// sent message was written as doesn't let every later copy replace it.
func syncedProviderCopyTx(ctx context.Context, tx *sql.Tx, messageID int64, folderID, providerMessageID string, isDraft bool) (syncedCopy, error) {
	if isDraft {
		return syncedCopy{content: true}, nil
	}
	var draft, others bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM message_folder_state s WHERE s.message_id = ? AND s.is_deleted = 0 AND s.is_draft = 1),
		       EXISTS(SELECT 1 FROM message_folder_state s
			WHERE s.message_id = ? AND s.is_deleted = 0 AND s.is_further_copy = 0
			  AND `+providerCopyIDSQL("s")+` != ? AND NOT (s.folder_id = ? AND `+providerCopyIDSQL("s")+` = ''))`,
		messageID, messageID, providerMessageID, folderID).Scan(&draft, &others); err != nil {
		return syncedCopy{}, fmt.Errorf("query other provider copies: %w", err)
	}
	if draft {
		return syncedCopy{content: true}, nil
	}
	var known sql.NullBool
	if err := tx.QueryRowContext(ctx, `
		SELECT MIN(s.is_further_copy) FROM message_folder_state s
		WHERE s.message_id = ? AND s.is_deleted = 0
		  AND (`+providerCopyIDSQL("s")+` = ? OR s.folder_id = ? AND `+providerCopyIDSQL("s")+` = '')`,
		messageID, providerMessageID, folderID).Scan(&known); err != nil {
		return syncedCopy{}, fmt.Errorf("query provider copy: %w", err)
	}
	further := others
	if known.Valid {
		further = known.Bool
	}
	return syncedCopy{content: !further && !others, further: further}, nil
}

// addSentCopyBccTx saves the Bcc of a further copy that is in Sent, when the
// message has none: the copy that arrives in the Inbox of someone who wrote
// to themselves doesn't say who the Bcc is, and only the sender's own mail
// is in Sent.
func addSentCopyBccTx(ctx context.Context, tx *sql.Tx, messageID int64, folderID string, bcc []Recipient) error {
	if len(bcc) == 0 {
		return nil
	}
	var missing bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM folders f WHERE f.id = ? AND (f.role = 'sent' OR f.shared_role = 'sent'))
		  AND NOT EXISTS(SELECT 1 FROM message_recipients r WHERE r.message_id = ? AND r.kind = 'bcc')`,
		folderID, messageID).Scan(&missing); err != nil {
		return fmt.Errorf("query stored Bcc: %w", err)
	}
	if !missing {
		return nil
	}
	for _, r := range bcc {
		if _, err := tx.ExecContext(ctx, `INSERT INTO message_recipients (message_id, kind, name, email) VALUES (?, 'bcc', ?, ?)`, messageID, r.Name, r.Email); err != nil {
			return fmt.Errorf("insert bcc: %w", err)
		}
	}
	return nil
}

// clearMessageBodyTx forgets a message's downloaded body and attachments, so
// opening it downloads them again.
func clearMessageBodyTx(ctx context.Context, tx *sql.Tx, messageID int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE message_id = ?`, messageID); err != nil {
		return fmt.Errorf("clear message attachments: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE messages SET body_text_path = NULL, body_html_path = NULL, body_html_original_path = NULL, raw_path = NULL WHERE id = ?`, messageID); err != nil {
		return fmt.Errorf("clear message body: %w", err)
	}
	return nil
}
