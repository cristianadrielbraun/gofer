package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
)

// ErrFolderNotManaged means the folder or label isn't one of the owner's,
// or Gofer no longer shows it.
var ErrFolderNotManaged = errors.New("folder can't be changed")

// ManagedFolder is a folder the owner renames or deletes, with what the
// provider knows it by.
type ManagedFolder struct {
	ID               string
	AccountID        string
	ParentID         string
	RemoteID         string
	ProviderRemoteID string
	Name             string
	Role             string
	// Selectable says the folder can hold messages. One that can't is only
	// there for the folders inside it, and folder lists leave it out.
	Selectable bool
	// SharedMailbox is the address of the shared mailbox the folder is in,
	// and SharedRole its role there; "" for the account's own folders.
	SharedMailbox string
	SharedRole    string
	// Messages counts the messages in the folder and the folders under it.
	Messages int
	// Descendants are the folders under it, deepest first.
	Descendants []ManagedFolder
	// InTrash says the folder is inside a Trash, the account's or, in a
	// shared mailbox, that mailbox's, where deleting it deletes it for good.
	InTrash bool
}

// HasRole says whether the folder is one of its mailbox's own folders, such
// as Inbox or Trash, in its account or in its shared mailbox. Those are
// never renamed, moved or deleted.
func (f ManagedFolder) HasRole() bool {
	return f.Role != "custom" || models.SharedRoleIsSpecial(f.SharedRole)
}

// ManagedFolderForUser returns one of the owner's folders with the folders
// under it. A folder Gofer no longer shows gives ErrFolderNotManaged.
func (db *DB) ManagedFolderForUser(ctx context.Context, userID, folderID string) (ManagedFolder, error) {
	var folder ManagedFolder
	var parentID sql.NullString
	var provider string
	err := db.Read().QueryRowContext(ctx, `
		SELECT a.provider, f.id, f.account_id, f.parent_id, COALESCE(f.remote_id, ''), COALESCE(f.provider_remote_id, ''), f.name, f.role, COALESCE(f.selectable, 1), f.shared_mailbox, f.shared_role
		FROM folders f
		JOIN accounts a ON a.id = f.account_id
		WHERE f.id = ? AND a.user_id = ?
		  AND COALESCE(f.discovery_state, 'active') = 'active'
		  AND (a.provider!='outlook' OR f.shared_mailbox='' OR f.selectable=1)`,
		strings.TrimSpace(folderID), strings.TrimSpace(userID),
	).Scan(&provider, &folder.ID, &folder.AccountID, &parentID, &folder.RemoteID, &folder.ProviderRemoteID, &folder.Name, &folder.Role, &folder.Selectable, &folder.SharedMailbox, &folder.SharedRole)
	if errors.Is(err, sql.ErrNoRows) {
		return ManagedFolder{}, ErrFolderNotManaged
	}
	if err != nil {
		return ManagedFolder{}, err
	}
	if provider == providers.ProviderOutlook {
		box, id := providers.GraphObject(folder.ProviderRemoteID)
		if box != folder.SharedMailbox {
			return ManagedFolder{}, ErrFolderNotManaged
		}
		if box != "" {
			active, err := db.OutlookSenderMailbox(ctx, folder.AccountID, box)
			if err != nil || active != box || id == "" {
				return ManagedFolder{}, ErrFolderNotManaged
			}
		}
	}
	folder.ParentID = parentID.String
	if err := db.Read().QueryRowContext(ctx, `
		WITH RECURSIVE up(id, parent_id, role, shared_role) AS (
			SELECT id, parent_id, role, shared_role FROM folders WHERE id = ?
			UNION ALL
			SELECT f.id, f.parent_id, f.role, f.shared_role FROM folders f JOIN up ON f.id = up.parent_id
		)
		SELECT EXISTS(SELECT 1 FROM up WHERE id != ? AND (role = 'trash' OR shared_role = 'trash'))`, folder.ParentID, folder.ID).Scan(&folder.InTrash); err != nil {
		return ManagedFolder{}, err
	}
	rows, err := db.Read().QueryContext(ctx, `
		WITH RECURSIVE tree(id, depth) AS (
			SELECT id, 0 FROM folders WHERE id = ?
			UNION ALL
			SELECT f.id, tree.depth + 1 FROM folders f JOIN tree ON f.parent_id = tree.id
			WHERE COALESCE(f.discovery_state, 'active') = 'active'
		)
		SELECT f.id, f.account_id, COALESCE(f.parent_id, ''), COALESCE(f.remote_id, ''), COALESCE(f.provider_remote_id, ''), f.name, f.role, COALESCE(f.selectable, 1), f.shared_mailbox, f.shared_role,
		       (SELECT COUNT(*) FROM message_folder_state s WHERE s.folder_id = f.id AND s.is_deleted = 0)
		FROM tree JOIN folders f ON f.id = tree.id
		ORDER BY tree.depth DESC, f.id`, folder.ID)
	if err != nil {
		return ManagedFolder{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var entry ManagedFolder
		var messages int
		if err := rows.Scan(&entry.ID, &entry.AccountID, &entry.ParentID, &entry.RemoteID, &entry.ProviderRemoteID, &entry.Name, &entry.Role, &entry.Selectable, &entry.SharedMailbox, &entry.SharedRole, &messages); err != nil {
			return ManagedFolder{}, err
		}
		folder.Messages += messages
		if entry.ID != folder.ID {
			folder.Descendants = append(folder.Descendants, entry)
		}
	}
	return folder, rows.Err()
}

// FolderNameTaken says whether another folder under parentID, or at the top
// when it's "", is already called name, ignoring case.
func (db *DB) FolderNameTaken(ctx context.Context, accountID, parentID, name, exceptID string) (bool, error) {
	var taken bool
	err := db.Read().QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM folders
		WHERE account_id = ? AND COALESCE(parent_id, '') = ? AND id != ?
		  AND lower(name) = lower(?) AND COALESCE(discovery_state, 'active') = 'active'
          AND (? <> '' OR NOT EXISTS (SELECT 1 FROM accounts WHERE id=? AND provider='outlook')
               OR shared_mailbox=COALESCE((SELECT shared_mailbox FROM folders WHERE id=? AND account_id=?),'')))`,
		accountID, parentID, exceptID, name, parentID, accountID, exceptID, accountID).Scan(&taken)
	return taken, err
}

// AddIMAPFolder saves a folder just made on the server, so it shows before
// the next sync, and returns its ID. parentID is "" for a top folder.
func (db *DB) AddIMAPFolder(ctx context.Context, accountID, parentID, mailbox, name string, sortOrder int) (string, error) {
	ids, err := db.IMAPFolderIDs(ctx, accountID)
	if err != nil {
		return "", err
	}
	if id, ok := ids[mailbox]; ok {
		return id, db.restoreFolder(ctx, id)
	}
	taken := make(map[string]bool, len(ids))
	for _, id := range ids {
		taken[id] = true
	}
	id := NewIMAPFolderID(accountID, mailbox, taken)
	if id == "" {
		return "", fmt.Errorf("folder %q has no ID", mailbox)
	}
	return id, db.UpsertFolders(ctx, []UpsertFolderInput{{
		ID: id, AccountID: accountID, ParentID: parentID, RemoteID: mailbox,
		Name: name, Icon: "folder", Role: "custom", Selectable: true, SortOrder: sortOrder,
	}})
}

// AddProviderFolder saves a folder just made on Outlook or JMAP, by the
// provider's id for it, and returns its ID. path is its name after its
// parents', separated by "/".
func (db *DB) AddProviderFolder(ctx context.Context, accountID, providerKind, parentID, providerID, path, name string, sortOrder int) (string, error) {
	var mailbox string
	if providerKind == FolderDiscoveryOutlook {
		mailbox, _ = providers.GraphObject(providerID)
	}
	id := FolderIDForIdentity(accountID, providerKind, providerID)
	if id == "" {
		return "", fmt.Errorf("folder %q has no ID", name)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{{
		ID: id, AccountID: accountID, ParentID: parentID, RemoteID: path, ProviderRemoteID: providerID, SharedMailbox: mailbox,
		Name: name, Icon: "folder", Role: "custom", Selectable: true, SortOrder: sortOrder,
	}}); err != nil {
		return "", err
	}
	return id, db.restoreFolder(ctx, id)
}

// restoreFolder shows again a folder made anew where one had been removed.
// Its old sync state went with it.
func (db *DB) restoreFolder(ctx context.Context, id string) error {
	_, err := db.Write().ExecContext(ctx, `UPDATE folders
		SET discovery_state = 'active', missing_since = NULL, selectable = 1, sync_error = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND COALESCE(discovery_state, 'active') != 'active'`, id)
	return err
}

// NextFolderSortOrder returns a sort order placing a new folder after an
// account's others.
func (db *DB) NextFolderSortOrder(ctx context.Context, accountID string) (int, error) {
	var order int
	err := db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(MAX(sort_order), 99) + 1 FROM folders WHERE account_id = ?`, accountID).Scan(&order)
	return order, err
}

// RenameFolder records a folder renamed on the server, from oldRemote to
// newRemote: an IMAP mailbox name, or a path for Outlook and JMAP. The
// folders under it, whose remote names start with its own and the
// delimiter, change with it. Every folder keeps its ID.
func (db *DB) RenameFolder(ctx context.Context, accountID, folderID, oldRemote, newRemote, name string, delimiter rune) error {
	_, err := db.moveFolder(ctx, accountID, folderID, nil, oldRemote, newRemote, name, delimiter)
	return err
}

// MoveFolder records a folder moved on the server to under parentID, or to
// the top when it's "", as RenameFolder records a rename. A move into Trash
// deletes the messages in the folder and the folders under it, so it calls
// off the sends still waiting on them and says what became of those.
func (db *DB) MoveFolder(ctx context.Context, accountID, folderID, parentID, oldRemote, newRemote, name string, delimiter rune) (DeletedSendOutcome, error) {
	return db.moveFolder(ctx, accountID, folderID, &parentID, oldRemote, newRemote, name, delimiter)
}

func (db *DB) moveFolder(ctx context.Context, accountID, folderID string, parentID *string, oldRemote, newRemote, name string, delimiter rune) (DeletedSendOutcome, error) {
	var sends DeletedSendOutcome
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return sends, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE folders SET remote_id = ?, name = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND account_id = ?`, newRemote, name, folderID, accountID); err != nil {
		return sends, fmt.Errorf("rename folder: %w", err)
	}
	if parentID != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE folders SET parent_id = NULLIF(?, '') WHERE id = ? AND account_id = ?`,
			*parentID, folderID, accountID); err != nil {
			return sends, fmt.Errorf("move folder: %w", err)
		}
		if sends, err = cancelTrashedFolderSendsTx(ctx, tx, accountID, folderID); err != nil {
			return DeletedSendOutcome{}, err
		}
	}
	if delimiter != 0 {
		oldPrefix := oldRemote + string(delimiter)
		length := utf8.RuneCountInString(oldPrefix)
		if _, err := tx.ExecContext(ctx, `UPDATE folders
			SET remote_id = ? || substr(remote_id, ?), updated_at = CURRENT_TIMESTAMP
			WHERE account_id = ? AND id != ? AND substr(remote_id, 1, ?) = ?`,
			newRemote+string(delimiter), length+1, accountID, folderID, length, oldPrefix); err != nil {
			return DeletedSendOutcome{}, fmt.Errorf("rename subfolders: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return DeletedSendOutcome{}, err
	}
	return sends, nil
}

// cancelTrashedFolderSendsTx calls off the sends waiting on messages in a
// folder that is now inside a Trash, and in the folders under it. Anywhere
// else the folder keeps them.
func cancelTrashedFolderSendsTx(ctx context.Context, tx *sql.Tx, accountID, folderID string) (DeletedSendOutcome, error) {
	var inTrash bool
	if err := tx.QueryRowContext(ctx, `
		WITH RECURSIVE up(id, parent_id, role, shared_role) AS (
			SELECT id, parent_id, role, shared_role FROM folders WHERE id = ? AND account_id = ?
			UNION
			SELECT f.id, f.parent_id, f.role, f.shared_role FROM folders f JOIN up ON f.id = up.parent_id
		)
		SELECT EXISTS(SELECT 1 FROM up WHERE id != ? AND (role = 'trash' OR shared_role = 'trash'))`, folderID, accountID, folderID).Scan(&inTrash); err != nil {
		return DeletedSendOutcome{}, fmt.Errorf("find the moved folder's Trash: %w", err)
	}
	if !inTrash {
		return DeletedSendOutcome{}, nil
	}
	rows, err := tx.QueryContext(ctx, `
		WITH RECURSIVE tree(id) AS (
			SELECT id FROM folders WHERE id = ? AND account_id = ?
			UNION
			SELECT f.id FROM folders f JOIN tree ON f.parent_id = tree.id
		)
		SELECT id FROM tree`, folderID, accountID)
	if err != nil {
		return DeletedSendOutcome{}, fmt.Errorf("find the moved folder's subfolders: %w", err)
	}
	folderIDs, err := scanFolderIDs(rows)
	if err != nil {
		return DeletedSendOutcome{}, err
	}
	return cancelFolderSendsTx(ctx, tx, folderIDs)
}

// TrashFolder returns the Trash a folder of the account goes into: for one
// in a shared mailbox, that mailbox's own, or a *SharedFolderMissingError
// when it has none, never the account's; for any other, the account's, or
// ErrFolderNotManaged when it has none.
func (db *DB) TrashFolder(ctx context.Context, userID, accountID, folderID string) (ManagedFolder, error) {
	id, _, err := db.FolderIDByRoleNear(ctx, accountID, folderID, "trash")
	if err != nil {
		return ManagedFolder{}, err
	}
	if id == "" {
		return ManagedFolder{}, ErrFolderNotManaged
	}
	return db.ManagedFolderForUser(ctx, userID, id)
}

// FoldersInTrash returns the folders directly inside the owner's Trash
// folders: the one named, or every account's for the unified Trash.
func (db *DB) FoldersInTrash(ctx context.Context, userID, trashID string) ([]string, error) {
	query := `SELECT f.id FROM folders f
		JOIN folders t ON t.id = f.parent_id
		JOIN accounts a ON a.id = t.account_id
		WHERE a.user_id = ? AND (t.role = 'trash' OR (t.shared_mailbox != '' AND t.shared_role = 'trash'))
		  AND COALESCE(f.discovery_state, 'active') = 'active'
		  AND COALESCE(t.discovery_state, 'active') = 'active'`
	args := []any{strings.TrimSpace(userID)}
	if trashID != "trash" {
		query += ` AND t.id = ?`
		args = append(args, strings.TrimSpace(trashID))
	} else {
		// The unified Trash takes in a shared mailbox's as emptying it does.
		query += ` AND (t.shared_mailbox = '' OR (` + sharedMailboxOnSQL("t") + ` AND ` + sharedMailboxesInUnifiedSQL("t") + ` AND ` + sharedMailboxSettingOnSQL("t", sharedmailbox.KeyEmptyWithUnified) + `))`
	}
	rows, err := db.Read().QueryContext(ctx, query+` ORDER BY f.id`, args...)
	if err != nil {
		return nil, err
	}
	return scanFolderIDs(rows)
}

// RemoveDeletedFolders drops folders deleted on the server at once, with
// their messages, rather than after the wait a folder that vanished gets.
// It calls off the sends still waiting on those messages and says what
// became of them.
func (db *DB) RemoveDeletedFolders(ctx context.Context, accountID, providerKind string, folderIDs []string) (DeletedSendOutcome, error) {
	if len(folderIDs) == 0 {
		return DeletedSendOutcome{}, nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return DeletedSendOutcome{}, err
	}
	defer tx.Rollback()
	args := append([]any{accountID}, stringsToAny(folderIDs)...)
	rows, err := tx.QueryContext(ctx, `SELECT id FROM folders WHERE account_id = ? AND id IN (`+sqlPlaceholders(len(folderIDs))+`)`, args...)
	if err != nil {
		return DeletedSendOutcome{}, err
	}
	owned, err := scanFolderIDs(rows)
	if err != nil {
		return DeletedSendOutcome{}, err
	}
	// Before the folders go: a send whose message is gone could no longer be
	// found, and would still go out.
	sends, err := cancelFolderSendsTx(ctx, tx, owned)
	if err != nil {
		return DeletedSendOutcome{}, err
	}
	if err := removeFoldersTx(ctx, tx, owned, providerKind, "folder deleted"); err != nil {
		return DeletedSendOutcome{}, err
	}
	if err := tx.Commit(); err != nil {
		return DeletedSendOutcome{}, err
	}
	return sends, nil
}

// ProviderLabelForUser returns one of the owner's provider labels, such as
// a Gmail label, by its local ID.
func (db *DB) ProviderLabelForUser(ctx context.Context, userID, labelID string) (models.Label, error) {
	var label models.Label
	err := db.Read().QueryRowContext(ctx, `
		SELECT l.id, l.account_id, l.name, l.provider_id, l.provider_type
		FROM labels l JOIN accounts a ON a.id = l.account_id
		WHERE l.id = ? AND a.user_id = ? AND l.is_system = 0 AND l.provider_id != ''`,
		strings.TrimSpace(labelID), strings.TrimSpace(userID),
	).Scan(&label.ID, &label.AccountID, &label.Name, &label.ProviderID, &label.ProviderType)
	if errors.Is(err, sql.ErrNoRows) {
		return models.Label{}, ErrFolderNotManaged
	}
	return label, err
}

// RenameProviderLabels gives provider labels new names, by provider id.
func (db *DB) RenameProviderLabels(ctx context.Context, accountID, providerType string, names map[string]string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for providerID, name := range names {
		if _, err := tx.ExecContext(ctx, `UPDATE labels SET name = ?, updated_at = CURRENT_TIMESTAMP
			WHERE account_id = ? AND provider_type = ? AND provider_id = ?`, name, accountID, providerType, providerID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteProviderLabels forgets provider labels deleted on the server, and
// drops queued changes that would put them back.
func (db *DB) DeleteProviderLabels(ctx context.Context, accountID, providerType string, providerIDs []string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, providerID := range providerIDs {
		var name string
		err := tx.QueryRowContext(ctx, `SELECT name FROM labels WHERE account_id = ? AND provider_type = ? AND provider_id = ?`,
			accountID, providerType, providerID).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM label_mutation_queue
			WHERE account_id = ? AND provider_type = ? AND lower(label_name) = lower(?)`, accountID, providerType, name); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM labels WHERE account_id = ? AND provider_type = ? AND provider_id = ?`,
			accountID, providerType, providerID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProviderLabels returns an account's labels from one provider.
func (db *DB) ProviderLabels(ctx context.Context, accountID, providerType string) ([]models.Label, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT l.id, l.account_id, l.name, l.provider_id, l.provider_type,
		 COALESCE(tag_color.value,''), COALESCE(tag_style.value,''), CAST(tag_order.value AS INTEGER),
		 COALESCE(tag_visible.value, '') = 'false' FROM labels l
		JOIN accounts a ON a.id=l.account_id
		LEFT JOIN app_settings tag_color ON tag_color.user_id=a.user_id AND tag_color.key='tag_color:' || l.id
		LEFT JOIN app_settings tag_style ON tag_style.user_id=a.user_id AND tag_style.key='tag_style:' || l.id
		LEFT JOIN app_settings tag_order ON tag_order.user_id=a.user_id AND tag_order.key='tag_order:' || l.id
		LEFT JOIN app_settings tag_visible ON tag_visible.user_id=a.user_id AND tag_visible.key='tag_visible:' || l.id
		WHERE l.account_id = ? AND l.provider_type = ? AND l.provider_id != '' AND l.is_system = 0
		ORDER BY lower(l.name)`, accountID, providerType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var labels []models.Label
	places := map[string]sql.NullInt64{}
	for rows.Next() {
		var label models.Label
		var place sql.NullInt64
		if err := rows.Scan(&label.ID, &label.AccountID, &label.Name, &label.ProviderID, &label.ProviderType, &label.AppearanceColor, &label.IconStyle, &place, &label.Hidden); err != nil {
			return nil, err
		}
		places[label.ID] = place
		labels = append(labels, label)
	}
	sortByUserOrder(labels, func(l models.Label) sql.NullInt64 { return places[l.ID] })
	return labels, rows.Err()
}

// AccountTags returns an account's tags as the sidebar lists them, in the
// user's order, hidden ones included, for its Folders dialog. An account
// that isn't the user's has none.
func (db *DB) AccountTags(ctx context.Context, userID, accountID string) ([]models.Label, error) {
	accounts := []models.Account{{ID: strings.TrimSpace(accountID)}}
	if err := db.attachAccountLabels(ctx, userID, accounts); err != nil {
		return nil, err
	}
	return accounts[0].Labels, nil
}

// AccountFolderTree returns an account's folders as the sidebar shows them,
// with the folders inside each.
func (db *DB) AccountFolderTree(ctx context.Context, accountID string) ([]models.Folder, error) {
	return db.getFolders(ctx, strings.TrimSpace(accountID))
}
