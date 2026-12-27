package storage

import (
	"context"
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
		out = append(out, strings.TrimSpace(value))
	}
	return out, rows.Err()
}
