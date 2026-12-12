package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// DraftWaitingToSendError refuses to save over a draft whose send, SendID,
// is waiting or being sent.
type DraftWaitingToSendError struct{ SendID string }

func (e DraftWaitingToSendError) Error() string {
	return "the draft is waiting to be sent (send " + e.SendID + ")"
}

// refuseWaitingSendTx fails with DraftWaitingToSendError when draft asks to
// refuse a waiting send and its message has one. It runs in the transaction
// that saves the draft, on the store's one write connection, so no send can
// be queued between the check and the save.
func refuseWaitingSendTx(ctx context.Context, tx *sql.Tx, draft DraftMessageInput) error {
	if !draft.RefuseWaitingSend {
		return nil
	}
	var sendID string
	err := tx.QueryRowContext(ctx, `SELECT o.id FROM outgoing_sends o JOIN messages m ON m.id = o.message_id
		WHERE m.account_id = ? AND m.internet_message_id = ? AND o.status IN (?, ?) LIMIT 1`,
		draft.AccountID, draft.InternetMessageID, OutgoingSendPending, OutgoingSendSending).Scan(&sendID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check the draft's sending: %w", err)
	}
	return DraftWaitingToSendError{SendID: sendID}
}
