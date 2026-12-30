package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// messageCopy is what a newly synced copy says about itself: the sender sets
// every part of it, the Message-ID included.
type messageCopy struct {
	accountID string
	messageID string
	fromEmail string
	subject   string
	date      time.Time
	hasDate   bool
	// box is the shared Outlook mailbox the copy belongs to, empty for the
	// account's own mail: each mailbox stores its own messages.
	box string
}

// messageIDTakenTx reports whether the account already stores a different
// message under the copy's Message-ID. A copy of the same message, as a move,
// a copy to another folder or mail sent to oneself makes, has the same sender,
// subject and date. Anything else only claims the Message-ID, and joining it
// to the stored message would let its sender rewrite how that message shows,
// so it is kept apart instead. A stored draft takes any copy: a draft keeps
// its Message-ID while it is edited and when it is sent.
func messageIDTakenTx(ctx context.Context, tx *sql.Tx, c messageCopy) (bool, error) {
	var (
		fromEmail, subject string
		date               sqliteNullTime
		draftOrUnfiled     bool
	)
	err := tx.QueryRowContext(ctx, `
		SELECT COALESCE(m.from_email, ''), COALESCE(m.subject, ''), m.date_sent,
		       EXISTS(SELECT 1 FROM message_folder_state s WHERE s.message_id = m.id AND s.is_draft = 1)
		       OR NOT EXISTS(SELECT 1 FROM message_folder_state s WHERE s.message_id = m.id)
		FROM messages m WHERE m.account_id = ? AND m.internet_message_id = ? AND m.graph_mailbox = ?`,
		c.accountID, c.messageID, c.box).Scan(&fromEmail, &subject, &date, &draftOrUnfiled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("query message with the same Message-ID: %w", err)
	}
	if draftOrUnfiled {
		return false, nil
	}
	return !c.sameHeaders(fromEmail, subject, date), nil
}

// sameHeaders reports whether a stored message has the copy's sender, subject
// and date. A date that isn't known doesn't count against it.
func (c messageCopy) sameHeaders(fromEmail, subject string, date sqliteNullTime) bool {
	same := strings.EqualFold(strings.TrimSpace(fromEmail), strings.TrimSpace(c.fromEmail)) &&
		storedSubject(subject) == storedSubject(c.subject)
	if same && c.hasDate && date.Valid {
		same = date.Time.UTC().Truncate(time.Second).Equal(c.date.UTC().Truncate(time.Second))
	}
	return same
}

// storedSubject is a subject as compared between copies: Gmail, Outlook and
// JMAP sync store a missing subject as "(no subject)", IMAP as nothing.
func storedSubject(subject string) string {
	subject = strings.TrimSpace(subject)
	if subject == i18n.NoSubject {
		return ""
	}
	return subject
}

// imapCopyStoredTx reports whether a message's copy at folderID and uid is
// already linked to the message stored under messageID: syncing it again
// reads the same copy, whose headers may be read better than last time.
func imapCopyStoredTx(ctx context.Context, tx *sql.Tx, accountID, messageID, folderID string, uid uint32) (bool, error) {
	var found bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM messages m JOIN message_folder_state s ON s.message_id = m.id
			WHERE m.account_id = ? AND m.internet_message_id = ? AND s.folder_id = ?
			  AND (s.remote_uid = ? OR EXISTS(SELECT 1 FROM imap_folder_copies c
				WHERE c.message_id = m.id AND c.folder_id = s.folder_id AND c.remote_uid = ?)))`,
		accountID, messageID, folderID, uid, uid).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("query stored copy: %w", err)
	}
	return found, nil
}
