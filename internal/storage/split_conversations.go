package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// conversationPart is a conversation of one account.
type conversationPart struct {
	accountID, threadID string
}

// GetSplitConversationForUser is GetThreadMessagesForUser with the rest of a
// conversation that is partly in Local folders, as when somebody empties
// their mailbox into them while it goes on. Conversations are kept per
// account, so that rest is one of its own there. Its messages are marked
// OtherPart, sorted in by date, and left out when the conversation asked for
// has the same one, as after a copy.
func (db *DB) GetSplitConversationForUser(ctx context.Context, accountID, threadID, userID string) ([]models.ThreadItem, error) {
	items, err := db.GetThreadMessagesForUser(ctx, accountID, threadID, userID)
	if err != nil || len(items) == 0 {
		return items, err
	}
	parts, err := db.otherConversationParts(ctx, accountID, threadID, strings.TrimSpace(userID))
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return items, nil
	}
	// Different mail can have the same Message-ID, so the subject counts too.
	type identity struct{ messageID, subject string }
	seen := make(map[identity]bool, len(items))
	for _, item := range items {
		seen[identity{item.NormalizedMessageID, item.Subject}] = true
	}
	for _, part := range parts {
		others, err := db.GetThreadMessagesForUser(ctx, part.accountID, part.threadID, userID)
		if err != nil {
			return nil, err
		}
		for _, item := range others {
			id := identity{item.NormalizedMessageID, item.Subject}
			if item.NormalizedMessageID != "" && seen[id] {
				continue
			}
			seen[id] = true
			item.OtherPart = true
			items = append(items, item)
		}
	}
	slices.SortStableFunc(items, func(a, b models.ThreadItem) int { return a.ReceivedAt.Compare(b.ReceivedAt) })
	return items, nil
}

// otherConversationPartsSQL takes the account, its conversation and the user.
// The conversation is read first, on its own, and the join order is fixed, so
// that every other lookup is by Message-ID.
const otherConversationPartsSQL = `
	WITH here AS MATERIALIZED (
		SELECT id, message_id_normalized AS message_id, normalized_subject AS subject
		FROM messages WHERE account_id = ?1 AND thread_id = ?2
	), named AS (
		SELECT message_id, subject FROM here WHERE message_id != ''
		UNION
		SELECT r.referenced_message_id, here.subject FROM here CROSS JOIN message_references r ON r.message_id = here.id
	), others AS (
		SELECT other.id FROM accounts own JOIN accounts other ON other.user_id = own.user_id AND other.id != own.id
		WHERE own.id = ?1 AND own.user_id = ?3 AND COALESCE(other.is_deleting, 0) = 0
		  AND (own.provider = 'local' OR (other.provider = 'local' AND other.hidden = 0))
	)
	SELECT m.account_id, m.thread_id
	FROM others CROSS JOIN named CROSS JOIN messages m
	WHERE m.account_id = others.id AND m.message_id_normalized = named.message_id
	  AND m.normalized_subject = named.subject AND COALESCE(m.thread_id, '') != ''
	UNION
	SELECT m.account_id, m.thread_id
	FROM named CROSS JOIN message_references r CROSS JOIN messages m
	WHERE r.referenced_message_id = named.message_id AND m.id = r.message_id
	  AND m.account_id IN (SELECT id FROM others)
	  AND m.normalized_subject = named.subject AND COALESCE(m.thread_id, '') != ''
	ORDER BY 1, 2`

// otherConversationParts finds the conversations that continue one of the
// user's in another account: in Local folders for a mail account's, and in
// every mail account for one in Local folders. Two mail accounts are never
// joined, and Local folders only while they are shown. Two conversations
// belong together when they have the same message, or a message of one
// refers to one of the other, or to a message neither has, and the subject
// of both messages is the same. The subject alone joins nothing.
func (db *DB) otherConversationParts(ctx context.Context, accountID, threadID, userID string) ([]conversationPart, error) {
	rows, err := db.Read().QueryContext(ctx, otherConversationPartsSQL, accountID, threadID, userID)
	if err != nil {
		return nil, fmt.Errorf("find the other parts of a conversation: %w", err)
	}
	defer rows.Close()
	var parts []conversationPart
	for rows.Next() {
		var part conversationPart
		if err := rows.Scan(&part.accountID, &part.threadID); err != nil {
			return nil, fmt.Errorf("scan the other parts of a conversation: %w", err)
		}
		parts = append(parts, part)
	}
	return parts, rows.Err()
}
