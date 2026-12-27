package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// An account's mail is in its own mailbox and in the shared mailboxes it
// opens. The queries here tell those apart for a caller that may reach only
// some of them, such as a limited MCP token. They name a mailbox as folders
// do: "" is the account's own, any other a shared mailbox's address.

// SharedMailboxAddresses returns the addresses, lower-cased, of every shared
// mailbox an account has or had: active, turned off and no longer shared.
func (db *DB) SharedMailboxAddresses(ctx context.Context, accountID string) ([]string, error) {
	addresses, err := db.queryStrings(ctx, `
		SELECT LOWER(email) FROM shared_mailboxes WHERE account_id = ?
		UNION
		SELECT LOWER(shared_mailbox) FROM folders WHERE account_id = ? AND shared_mailbox != ''
		ORDER BY 1`, accountID, accountID)
	if err != nil {
		return nil, fmt.Errorf("list shared mailbox addresses: %w", err)
	}
	return addresses, nil
}

// DraftMailboxes returns the mailboxes an account's draft is in now, each
// once. A draft moved to another mailbox is only in that one. An unknown
// draft, and one in no folder, are in none.
func (db *DB) DraftMailboxes(ctx context.Context, accountID, internetMessageID string) ([]string, error) {
	if internetMessageID == "" {
		return nil, nil
	}
	mailboxes, err := db.queryStrings(ctx, `
		SELECT DISTINCT LOWER(f.shared_mailbox)
		FROM messages m
		JOIN message_folder_state mfs ON mfs.message_id = m.id AND mfs.is_deleted = 0
		JOIN folders f ON f.id = mfs.folder_id
		WHERE m.account_id = ? AND m.internet_message_id = ?
		ORDER BY 1`, accountID, internetMessageID)
	if err != nil {
		return nil, fmt.Errorf("find a draft's mailboxes: %w", err)
	}
	return mailboxes, nil
}

// MessageMailboxes returns the mailboxes a message has a copy in, each once.
func (db *DB) MessageMailboxes(ctx context.Context, messageID int64) ([]string, error) {
	mailboxes, err := db.queryStrings(ctx, `
		SELECT DISTINCT LOWER(f.shared_mailbox)
		FROM message_folder_state mfs JOIN folders f ON f.id = mfs.folder_id
		WHERE mfs.message_id = ? AND mfs.is_deleted = 0
		ORDER BY 1`, messageID)
	if err != nil {
		return nil, fmt.Errorf("find a message's mailboxes: %w", err)
	}
	return mailboxes, nil
}

// TagsInMailboxes returns the names, lower-cased, of the tags on an account's
// messages that have a copy in one of mailboxes.
func (db *DB) TagsInMailboxes(ctx context.Context, accountID string, mailboxes []string) (map[string]bool, error) {
	tags := map[string]bool{}
	if len(mailboxes) == 0 {
		return tags, nil
	}
	list, args := folderListSQL(mailboxes)
	names, err := db.queryStrings(ctx, `
		SELECT l.name FROM labels l
		WHERE l.account_id = ? AND EXISTS (
			SELECT 1 FROM message_labels ml
			JOIN message_folder_state mfs ON mfs.message_id = ml.message_id AND mfs.is_deleted = 0
			JOIN folders f ON f.id = mfs.folder_id
			WHERE ml.label_id = l.id AND LOWER(f.shared_mailbox) IN (`+list+`))`, append([]any{accountID}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("find the tags used in some mailboxes: %w", err)
	}
	for _, name := range names {
		tags[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return tags, nil
}

// GetMessageMutationInfoInMailboxesForUser is GetMessageMutationInfoForUser
// for the message's copy in one of mailboxes. It is nil for a message with no
// copy there.
func (db *DB) GetMessageMutationInfoInMailboxesForUser(ctx context.Context, messageID int64, mailboxes []string, userID string) (*MessageMutationInfo, error) {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" || len(mailboxes) == 0 {
		return nil, nil
	}
	list, args := folderListSQL(mailboxes)
	return db.getMessageMutationInfo(ctx, messageID, "LOWER(f.shared_mailbox) IN ("+list+")", args, userID, false)
}

type mailboxLimitKey struct{}

// WithMailboxLimit returns ctx for a caller that may reach only the mailboxes
// mailboxesOf gives for an account. Marking messages read or starred with it
// changes, here and on the server, only their copies in those mailboxes;
// without it, every copy of a message is changed together.
func WithMailboxLimit(ctx context.Context, mailboxesOf func(accountID string) []string) context.Context {
	return context.WithValue(ctx, mailboxLimitKey{}, mailboxesOf)
}

// reachableCopiesTx returns the folders of a message's copies in the
// mailboxes ctx is limited to (WithMailboxLimit). limited is false when the
// change is to every copy: ctx has no limit, or no copy is outside it.
func reachableCopiesTx(ctx context.Context, tx *sql.Tx, accountID string, messageID int64) (folders []string, limited bool, err error) {
	mailboxesOf, ok := ctx.Value(mailboxLimitKey{}).(func(string) []string)
	if !ok {
		return nil, false, nil
	}
	allowed := map[string]bool{}
	for _, mailbox := range mailboxesOf(accountID) {
		allowed[strings.ToLower(mailbox)] = true
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT mfs.folder_id, LOWER(f.shared_mailbox), mfs.is_deleted
		FROM message_folder_state mfs JOIN folders f ON f.id = mfs.folder_id
		WHERE mfs.message_id = ? ORDER BY mfs.folder_id`, messageID)
	if err != nil {
		return nil, false, fmt.Errorf("find the copies of message %d: %w", messageID, err)
	}
	defer rows.Close()
	live := false
	for rows.Next() {
		var folderID, mailbox string
		var deleted bool
		if err := rows.Scan(&folderID, &mailbox, &deleted); err != nil {
			return nil, false, err
		}
		switch {
		case allowed[mailbox]:
			folders = append(folders, folderID)
			live = live || !deleted
		case !deleted:
			limited = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if !live {
		return nil, false, fmt.Errorf("message %d has no copy in the mailboxes that may be changed", messageID)
	}
	if !limited {
		return nil, false, nil
	}
	return folders, true, nil
}

// reachableProviderCopyScopesTx is providerCopyFolderScopesTx for the copies
// in folders alone, even when there is only one: a change queued for the
// whole message would reach the copies elsewhere.
func reachableProviderCopyScopesTx(ctx context.Context, tx *sql.Tx, messageID int64, folders []string) ([]string, error) {
	list, args := folderListSQL(folders)
	args = append([]any{messageID}, args...)
	scopes, err := queryStringsTx(ctx, tx, `
		SELECT MIN(folder_id) FROM message_folder_state
		WHERE message_id = ? AND folder_id IN (`+list+`) AND is_deleted = 0 AND COALESCE(remote_message_id, '') != ''
		GROUP BY remote_message_id
		UNION
		SELECT c.folder_id FROM message_folder_copies c
		JOIN message_folder_state mfs ON mfs.message_id = c.message_id AND mfs.folder_id = c.folder_id
		WHERE c.message_id = ? AND c.folder_id IN (`+list+`) AND mfs.is_deleted = 0
		ORDER BY 1`, append(args, args...)...)
	if err != nil {
		return nil, fmt.Errorf("find the provider copies of message %d: %w", messageID, err)
	}
	if len(scopes) == 0 {
		// Its id is all that tells this copy from the others on the server.
		return nil, fmt.Errorf("the mail server hasn't named this copy of message %d yet: try again after the next sync", messageID)
	}
	return scopes, nil
}

// queryStrings returns the one text column of a query's rows.
func (db *DB) queryStrings(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}
