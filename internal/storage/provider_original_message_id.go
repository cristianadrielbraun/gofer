package storage

import (
	"context"
	"database/sql"
	"fmt"

	mailmessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
)

// findRenamedProviderCopyTx finds the local row a provider copy stands for
// when the provider renamed the message on the way in and kept the submitted
// Message-ID in originalMessageID. Until the copy is adopted the row's
// normalized id is the submitted one; after, it is the provider's, while
// internet_message_id stays the submitted one. Both are tried, so a second copy
// of the same message finds the row too. Both the account and mailbox scope the match.
func findRenamedProviderCopyTx(ctx context.Context, tx *sql.Tx, accountID, originalMessageID, box string) (int64, error) {
	normalized := mailmessage.NormalizeMessageID(originalMessageID)
	if normalized == "" {
		return 0, nil
	}
	var msgID int64
	err := tx.QueryRowContext(ctx,
		`SELECT MIN(id) FROM messages WHERE account_id = ? AND graph_mailbox = ? AND (message_id_normalized = ? OR internet_message_id = ?) HAVING COUNT(*) = 1`,
		accountID, box, normalized, "<"+normalized+">").Scan(&msgID)
	if err != nil && err != sql.ErrNoRows {
		return 0, fmt.Errorf("query renamed provider copy: %w", err)
	}
	return msgID, nil
}

// renamedIMAPSentCopyTx finds the message Gofer sent that a renamed server
// copy stands for. The first copy is looked for only in this Sent folder, before
// its UID is known or when reading that same UID again: a header alone must
// never move a link from another UID. Once linked, the message has the server's
// ID as its normalized one, so a copy with both IDs is found in every folder,
// such as after it was moved to Trash. The caller checks collisions just as it
// does for a copy that kept its Message-ID.
func renamedIMAPSentCopyTx(ctx context.Context, tx *sql.Tx, m *SyncMessage) (string, error) {
	original := mailmessage.NormalizeMessageID(m.OriginalMessageID)
	if original == "" {
		return "", nil
	}
	var saved string
	err := tx.QueryRowContext(ctx, `
		SELECT m.internet_message_id FROM messages m
		WHERE m.account_id = ? AND m.internet_message_id = ? AND (m.message_id_normalized = ? OR EXISTS (
			SELECT 1 FROM message_folder_state s JOIN folders f ON f.id = s.folder_id
			WHERE s.message_id = m.id AND s.folder_id = ? AND (f.role = 'sent' OR f.shared_role = 'sent')
			  AND s.is_draft = 0 AND (s.remote_uid IS NULL OR s.remote_uid = ?)))`,
		m.AccountID, "<"+original+">", mailmessage.NormalizeMessageID(m.MessageID), m.FolderID, m.RemoteUID).Scan(&saved)
	if err != nil && err != sql.ErrNoRows {
		return "", fmt.Errorf("query renamed IMAP Sent copy: %w", err)
	}
	return saved, nil
}
