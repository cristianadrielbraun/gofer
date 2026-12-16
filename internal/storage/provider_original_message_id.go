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
