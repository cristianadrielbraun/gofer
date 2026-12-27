package storage

import (
	"context"
	"fmt"
	"strings"
)

// folderPlaceOrderSQL orders the folders a message is filed in, most telling
// first: Inbox, Sent and Archive before the user's own folders, and Spam and
// Trash last. alias is the folders table.
func folderPlaceOrderSQL(alias string) string {
	return `CASE ` + alias + `.role
				WHEN 'inbox' THEN 0 WHEN 'sent' THEN 1 WHEN 'archive' THEN 2
				WHEN 'custom' THEN 3 WHEN 'drafts' THEN 4 WHEN 'spam' THEN 5
				WHEN 'junk' THEN 5 WHEN 'trash' THEN 6 ELSE 7 END,
				` + alias + `.sort_order, ` + alias + `.name, ` + alias + `.id`
}

// threadItemFolderSQL chooses one live copy per expanded message. Prefer
// a visible copy when the message also remains in a disabled mailbox.
// The conversation summary must use the same choice as its children.
func threadItemFolderSQL(message string) string {
	return `(SELECT f.id FROM message_folder_state copy
		JOIN folders f ON f.id = copy.folder_id AND f.account_id = ` + message + `.account_id
		WHERE copy.message_id = ` + message + `.id AND copy.is_deleted = 0
		ORDER BY ` + sharedMailboxOnSQL("f") + ` DESC, ` + folderPlaceOrderSQL("f") + ` LIMIT 1)`
}

// MessageCopy is a message as one folder shows it. Mail sent to oneself is one
// message with two of them, in Sent and in the Inbox.
type MessageCopy struct {
	Subject    string
	AccountID  string
	FolderID   string
	FolderName string
	// FolderRole is the folder's role as it acts: a shared mailbox's Trash
	// is Trash.
	FolderRole string
	// SharedMailbox is the shared mailbox the folder is in, or "" for the
	// account's own.
	SharedMailbox string
	// CopyID is the provider's ID of the copy, or "" for one it hasn't named
	// or on a server without them.
	CopyID string
	// OneEmail is set when JMAP has this copy and another one, in any mailbox,
	// as one email in several folders: deleting it for good takes it from all.
	OneEmail bool
	// Unsynced is set while this copy can't be told from another one: neither
	// has an ID yet, or both have the same one on Outlook, where a message is
	// in one folder and the next sync of it leaves only that one.
	Unsynced bool
}

// MessageCopiesForUser lists the folders that show one of the user's
// messages: those of the account's own mailbox first, and in each mailbox the
// Inbox first. A shared mailbox turned off is left out. A message that isn't
// the user's has none.
func (db *DB) MessageCopiesForUser(ctx context.Context, messageID int64, userID string) ([]MessageCopy, error) {
	role := effectiveFolderRoleSQL("f")
	rows, err := db.Read().QueryContext(ctx, `SELECT COALESCE(m.subject, ''), m.account_id, f.id, f.name, COALESCE(`+role+`, ''), f.shared_mailbox,
			a.provider, `+providerCopyIDSQL("s")+`, EXISTS (
				SELECT 1 FROM message_folder_state other
				WHERE other.message_id = s.message_id AND other.folder_id != s.folder_id AND other.is_deleted = 0
				  AND (`+providerCopyIDSQL("other")+` = `+providerCopyIDSQL("s")+` OR other.remote_message_id IN (
					SELECT remote_message_id FROM message_folder_copies WHERE message_id = s.message_id AND folder_id = s.folder_id)))
		FROM message_folder_state s
		JOIN messages m ON m.id = s.message_id
		JOIN folders f ON f.id = s.folder_id
		JOIN accounts a ON a.id = m.account_id
		WHERE s.message_id = ? AND s.is_deleted = 0 AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
		  AND COALESCE(f.discovery_state, 'active') = 'active' AND `+sharedMailboxOnSQL("f")+`
		ORDER BY f.shared_mailbox, COALESCE(`+role+`, '') != 'inbox', `+folderPlaceOrderSQL("f"), messageID, userID)
	if err != nil {
		return nil, fmt.Errorf("list message copies: %w", err)
	}
	defer rows.Close()
	var copies []MessageCopy
	for rows.Next() {
		var c MessageCopy
		var provider string
		var sharesID bool
		if err := rows.Scan(&c.Subject, &c.AccountID, &c.FolderID, &c.FolderName, &c.FolderRole, &c.SharedMailbox, &provider, &c.CopyID, &sharesID); err != nil {
			return nil, err
		}
		switch messageMutationProviderType(provider) {
		case MessageMutationProviderJMAP:
			c.OneEmail = sharesID && c.CopyID != ""
			c.Unsynced = sharesID && c.CopyID == ""
		case MessageMutationProviderOutlook:
			c.Unsynced = sharesID
		}
		copies = append(copies, c)
	}
	return copies, rows.Err()
}

// ThreadItemFolder is a folder a conversation's message is filed in.
type ThreadItemFolder struct {
	Name, Role string
}

// ThreadItemFoldersElsewhere names, for each of the conversation's messages
// that isn't filed where the list is, the folder it is filed in instead, so
// an expanded conversation can say where a reply in Sent lives. here is the
// list's folder, or a unified folder such as "inbox", which any folder of
// that role counts as. Lists that aren't a folder, like Starred, name none.
func (db *DB) ThreadItemFoldersElsewhere(ctx context.Context, userID, here string, messageIDs []string) (map[string]ThreadItemFolder, error) {
	here = strings.TrimSpace(here)
	if here == "" || len(messageIDs) == 0 || here == "starred" || here == "scheduled" {
		return nil, nil
	}
	unified := isUnifiedFolderID(here)
	if !unified {
		var known bool
		if err := db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM folders f JOIN accounts a ON a.id = f.account_id
			WHERE f.id = ? AND a.user_id = ?)`, here, userID).Scan(&known); err != nil || !known {
			return nil, err
		}
	}
	args := []any{userID}
	marks := make([]string, 0, len(messageIDs))
	for _, id := range messageIDs {
		marks = append(marks, "?")
		args = append(args, id)
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT s.message_id, f.id, f.name, COALESCE(f.role, '')
		FROM message_folder_state s
		JOIN folders f ON f.id = s.folder_id
		JOIN accounts a ON a.id = f.account_id
		WHERE s.is_deleted = 0 AND a.user_id = ? AND `+sharedMailboxOnSQL("f")+` AND s.message_id IN (`+strings.Join(marks, ", ")+`)
		ORDER BY s.message_id, `+folderPlaceOrderSQL("f"), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	first := make(map[string]ThreadItemFolder)
	inHere := make(map[string]bool)
	for rows.Next() {
		var messageID, folderID string
		var folder ThreadItemFolder
		if err := rows.Scan(&messageID, &folderID, &folder.Name, &folder.Role); err != nil {
			return nil, err
		}
		if folderID == here || unified && unifiedFolderHasRole(here, folder.Role) {
			inHere[messageID] = true
		}
		if _, ok := first[messageID]; !ok {
			first[messageID] = folder
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for messageID := range inHere {
		delete(first, messageID)
	}
	return first, nil
}
