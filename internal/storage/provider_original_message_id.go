package storage

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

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

// outlookSentCopyWindow is how far apart the times of a message Gofer sent and
// of Outlook's copy of it may be, for clocks that differ and mail that waits
// at Microsoft before it goes out.
const outlookSentCopyWindow = 10 * time.Minute

// outlookSentCopyMaxDelay is how long a message may have waited in Gofer
// between being written and going out, as when sending was retried.
const outlookSentCopyMaxDelay = 24 * time.Hour

// findUnnamedOutlookSentCopyTx finds the message Gofer sent that a copy in an
// Outlook Sent folder stands for, when Outlook gave the copy a new Message-ID
// and doesn't say which one it was sent with. What is left to go by is a
// message of Gofer's own in the same folder whose copy Outlook hasn't named
// yet, with the same sender, subject and recipients and about the same time.
// Unless exactly one fits it gives 0, and the copy is kept as a message of its
// own: joining the wrong one would make a later delete reach other mail.
func findUnnamedOutlookSentCopyTx(ctx context.Context, tx *sql.Tx, m ProviderSyncMessage, box string) (int64, error) {
	if m.IsDraft || m.DateSent.IsZero() || strings.TrimSpace(m.OriginalInternetMessageID) != "" ||
		strings.HasSuffix(mailmessage.NormalizeMessageID(m.InternetMessageID), "@gofer") {
		return 0, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT m.id, m.subject, m.date_sent, m.created_at FROM messages m
		JOIN message_folder_state s ON s.message_id = m.id
		JOIN folders f ON f.id = s.folder_id
		WHERE s.folder_id = ? AND `+effectiveFolderRoleSQL("f")+` = 'sent'
		  AND s.is_deleted = 0 AND s.is_draft = 0 AND COALESCE(s.remote_uid, 0) = 0 AND `+providerCopyIDSQL("s")+` = ''
		  AND s.message_date BETWEEN ? AND ?
		  AND m.account_id = ? AND m.graph_mailbox = ? AND m.internet_message_id LIKE '%@gofer>'
		  AND m.from_email = ? COLLATE NOCASE`,
		m.FolderID, formatDBTime(m.DateSent.Add(-outlookSentCopyMaxDelay)), formatDBTime(m.DateSent.Add(outlookSentCopyWindow)),
		m.AccountID, box, strings.TrimSpace(m.FromEmail))
	if err != nil {
		return 0, fmt.Errorf("query sent message without an Outlook copy: %w", err)
	}
	defer rows.Close()
	near := func(at sqliteNullTime) bool {
		return at.Valid && at.Time.Sub(m.DateSent).Abs() <= outlookSentCopyWindow
	}
	var candidates []int64
	for rows.Next() {
		var id int64
		var subject string
		var sent, created sqliteNullTime
		if err := rows.Scan(&id, &subject, &sent, &created); err != nil {
			return 0, fmt.Errorf("read sent message without an Outlook copy: %w", err)
		}
		// The message has the time it was written with, and its row the time
		// it went out: a retried or held one can have waited in between.
		if storedSubject(subject) == storedSubject(m.Subject) && (near(sent) || near(created)) {
			candidates = append(candidates, id)
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read sent messages without an Outlook copy: %w", err)
	}
	var found int64
	for _, id := range candidates {
		same, err := sameVisibleRecipientsTx(ctx, tx, id, m)
		if err != nil {
			return 0, err
		}
		if !same {
			continue
		}
		if found != 0 {
			return 0, nil
		}
		found = id
	}
	return found, nil
}

// sameVisibleRecipientsTx reports whether a stored message has the copy's To
// and Cc addresses. Bcc isn't compared, since a copy can come without it.
func sameVisibleRecipientsTx(ctx context.Context, tx *sql.Tx, messageID int64, m ProviderSyncMessage) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT kind, email FROM message_recipients WHERE message_id = ? AND kind IN ('to', 'cc')`, messageID)
	if err != nil {
		return false, fmt.Errorf("query sent message recipients: %w", err)
	}
	defer rows.Close()
	address := func(kind, email string) string { return kind + " " + strings.ToLower(strings.TrimSpace(email)) }
	var stored, copied []string
	for rows.Next() {
		var kind, email string
		if err := rows.Scan(&kind, &email); err != nil {
			return false, fmt.Errorf("read sent message recipients: %w", err)
		}
		stored = append(stored, address(kind, email))
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read sent message recipients: %w", err)
	}
	for _, r := range m.ToRecipients {
		copied = append(copied, address("to", r.Email))
	}
	for _, r := range m.CCRecipients {
		copied = append(copied, address("cc", r.Email))
	}
	// Outlook lists someone added twice once.
	slices.Sort(stored)
	slices.Sort(copied)
	return slices.Equal(slices.Compact(stored), slices.Compact(copied)), nil
}
