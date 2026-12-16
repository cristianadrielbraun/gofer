package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	mailmessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
)

// AttachmentFlagProvider names, in label_sync_state, how far an account's
// one-time correction of has_attachments has come.
const AttachmentFlagProvider = "attachment_flags"

// showsAttachments reports whether the mail view lists any of the files, which
// is what has_attachments says.
func showsAttachments(rows []AttachmentRow) bool {
	for _, a := range rows {
		if mailmessage.ShownAsAttachment(a.Filename, a.ContentType, a.Inline) {
			return true
		}
	}
	return false
}

// CorrectStoredAttachmentFlags sets has_attachments from the stored attachments
// of up to limit messages with an id above after. It returns the last id it
// looked at, 0 when there are no more. It reads on the read connections and
// takes the writer only for the messages whose flag changes, so a sign-in or
// any other write isn't kept waiting while it reads (#201). A flag changed in
// the meantime, by opening the message, is left as it is.
func (db *DB) CorrectStoredAttachmentFlags(ctx context.Context, accountID string, after int64, limit int) (int64, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT m.id, COALESCE(m.has_attachments, 0), a.filename, a.content_type, a.inline
		FROM (
			SELECT DISTINCT stored.message_id AS id, messages.has_attachments
			FROM attachments stored CROSS JOIN messages ON messages.id = stored.message_id
			WHERE messages.account_id = ? AND stored.message_id > ?
			ORDER BY stored.message_id LIMIT ?
		) m JOIN attachments a ON a.message_id = m.id
		ORDER BY m.id`, accountID, after, limit)
	if err != nil {
		return 0, fmt.Errorf("list stored attachments: %w", err)
	}
	var last int64
	flags := map[int64]bool{}
	files := map[int64][]AttachmentRow{}
	for rows.Next() {
		var flag bool
		var a AttachmentRow
		if err := rows.Scan(&last, &flag, &a.Filename, &a.ContentType, &a.Inline); err != nil {
			rows.Close()
			return 0, err
		}
		flags[last] = flag
		files[last] = append(files[last], a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	changed := map[int64]bool{}
	for id, flag := range flags {
		if shown := showsAttachments(files[id]); shown != flag {
			changed[id] = shown
		}
	}
	if len(changed) == 0 {
		return last, nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	for id, shown := range changed {
		if _, err := tx.ExecContext(ctx, `UPDATE messages SET has_attachments = ? WHERE id = ? AND COALESCE(has_attachments, 0) = ?`, shown, id, !shown); err != nil {
			return 0, fmt.Errorf("correct has_attachments: %w", err)
		}
	}
	return last, tx.Commit()
}

// AttachmentCandidate is a message whose provider says it may have a file.
// Position orders candidates newest first and resumes after one of them.
type AttachmentCandidate struct {
	ProviderMessageID string
	Position          string
}

// ListAttachmentCandidates returns the messages among providerMessageIDs that
// are stored without an attachment and were never opened, newest first. A
// message that was opened has its own files stored. Those up to the position
// after are left out.
func (db *DB) ListAttachmentCandidates(ctx context.Context, accountID string, providerMessageIDs []string, after string, limit int) ([]AttachmentCandidate, error) {
	encoded, err := json.Marshal(providerMessageIDs)
	if err != nil {
		return nil, err
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT remote_message_id, position FROM (
			SELECT s.remote_message_id, COALESCE(CAST(m.date_received AS TEXT), '') || printf('/%020d', m.id) AS position
			FROM message_folder_state s
			JOIN messages m ON m.id = s.message_id
			WHERE s.remote_message_id IN (SELECT value FROM json_each(?))
			  AND m.account_id = ? AND s.is_deleted = 0 AND `+unopenedWithoutAttachmentSQL+`
		)
		WHERE ? = '' OR position < ?
		GROUP BY position
		ORDER BY position DESC LIMIT ?`, string(encoded), accountID, after, after, limit)
	if err != nil {
		return nil, fmt.Errorf("list attachment candidates: %w", err)
	}
	defer rows.Close()
	var candidates []AttachmentCandidate
	for rows.Next() {
		var c AttachmentCandidate
		if err := rows.Scan(&c.ProviderMessageID, &c.Position); err != nil {
			return nil, err
		}
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

const unopenedWithoutAttachmentSQL = `COALESCE(m.has_attachments, 0) = 0 AND COALESCE(m.raw_path, '') = '' AND COALESCE(m.body_text_path, '') = ''`

// SaveAttachmentCheck flags the messages found to have an attachment and saves
// the position the check got to. A message opened or removed in the meantime
// is left as it is.
func (db *DB) SaveAttachmentCheck(ctx context.Context, accountID string, withAttachment []string, cursor string) error {
	encoded, err := json.Marshal(withAttachment)
	if err != nil {
		return err
	}
	if len(withAttachment) > 0 {
		if _, err := db.Write().ExecContext(ctx, `
			UPDATE messages AS m SET has_attachments = 1
			WHERE m.account_id = ? AND `+unopenedWithoutAttachmentSQL+` AND m.id IN (
				SELECT message_id FROM message_folder_state
				WHERE remote_message_id IN (SELECT value FROM json_each(?))
			)`, accountID, string(encoded)); err != nil {
			return fmt.Errorf("flag messages with attachments: %w", err)
		}
	}
	return db.SaveLabelSyncCursor(ctx, accountID, AttachmentFlagProvider, "messages", strings.TrimSpace(cursor))
}
