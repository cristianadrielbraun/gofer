package storage

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// ChoosableFolderRoles are the roles people can give an IMAP folder by hand,
// for servers that report none, or the wrong one. The inbox is always INBOX.
var ChoosableFolderRoles = []string{"sent", "drafts", "trash", "junk", "archive"}

// LocalChoosableFolderRoles are the roles people can give one of their Local
// folders. No server says which folder is the Inbox there, so none is until
// one is chosen. Archive and Trash are the folders Gofer made for them, and
// Local folders send no mail, so they need no Sent or Drafts.
var LocalChoosableFolderRoles = []string{"inbox", "junk"}

// FolderRolesFor returns the roles people can give the folders of an account
// of provider: ChoosableFolderRoles on IMAP, LocalChoosableFolderRoles in
// Local folders, and none elsewhere, where the provider decides.
func FolderRolesFor(provider string) []string {
	switch provider {
	case providers.ProviderIMAP:
		return ChoosableFolderRoles
	case providers.ProviderLocal:
		return LocalChoosableFolderRoles
	}
	return nil
}

// ErrFolderRoleChoice means the roles chosen are not ones that can be chosen,
// name a folder twice, or name a folder that can't take a role: the inbox of
// an IMAP account, Archive, Trash or a folder inside Trash of Local folders,
// or one the account doesn't have.
var ErrFolderRoleChoice = errors.New("those folders cannot be given those roles")

// migrateV129ToV130 lets people choose an IMAP account's Sent, Drafts, Trash,
// Spam and Archive folders. Nothing is chosen at first, so every folder keeps
// the role the server reports.
func migrateV129ToV130(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 130 {
		return nil
	}
	exists, err := tableExistsTx(tx, "folders")
	if err != nil {
		return err
	}
	if exists {
		present, err := columnExistsTx(tx, "folders", "role_choice")
		if err != nil {
			return err
		}
		if !present {
			if _, err := tx.Exec(`ALTER TABLE folders ADD COLUMN role_choice TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	if err := markSchemaVersion(tx, 130); err != nil {
		return err
	}
	return tx.Commit()
}

// FolderRoleChoices returns the roles chosen by hand for an account's
// folders, by the folder's remote name.
func (db *DB) FolderRoleChoices(ctx context.Context, accountID string) (map[string]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT remote_id, role_choice FROM folders
		WHERE account_id = ? AND role_choice != '' AND COALESCE(remote_id, '') != ''`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	choices := map[string]string{}
	for rows.Next() {
		var remoteID, role string
		if err := rows.Scan(&remoteID, &role); err != nil {
			return nil, err
		}
		choices[remoteID] = role
	}
	return choices, rows.Err()
}

// SetFolderRoleChoices replaces the roles chosen by hand for the own folders
// of one of the owner's IMAP accounts, or for their Local folders. choices
// maps a role from FolderRolesFor to the ID of the folder given it. On IMAP a
// role left out goes back to the folder the server reports. A chosen role
// moves to its folder at once; the next folder sync renames the folders and
// gives a role left out back to the server's. A shared mailbox's folder can't
// be chosen: it never stands for the account's own Sent or Trash. In Local
// folders, which nothing syncs, the change is complete at once and a role
// left out is no folder's.
func (db *DB) SetFolderRoleChoices(ctx context.Context, userID, accountID string, choices map[string]string) error {
	return db.SetFolderRoleChoicesIn(ctx, userID, accountID, map[string]map[string]string{"": choices})
}

// SetFolderRoleChoicesIn is SetFolderRoleChoices for several sets of folders
// at once, saved together: the account's own, under "", and each shared
// mailbox's, under its address, whose roles are the ones its folders have
// inside that mailbox and whose choices name only its folders. Sets left out,
// such as a shared mailbox the user turned off, keep their choices.
func (db *DB) SetFolderRoleChoicesIn(ctx context.Context, userID, accountID string, choices map[string]map[string]string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var provider string
	err = tx.QueryRowContext(ctx, `SELECT provider FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`, accountID, userID).Scan(&provider)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(FolderRolesFor(provider)) == 0) {
		return ErrFolderRoleChoice
	}
	if err != nil {
		return err
	}
	if provider == providers.ProviderLocal {
		// Local folders have no shared mailboxes.
		if err := setLocalFolderRolesTx(ctx, tx, accountID, choices[""]); err != nil {
			return err
		}
		return tx.Commit()
	}
	for mailbox, set := range choices {
		if err := setFolderRoleChoicesTx(ctx, tx, accountID, mailbox, set); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// setFolderRoleChoicesTx saves the choices of one set of an account's
// folders: its own when mailbox is "", else that shared mailbox's.
func setFolderRoleChoicesTx(ctx context.Context, tx *sql.Tx, accountID, mailbox string, choices map[string]string) error {
	// Within a shared mailbox the role is the folder's role there
	// (shared_role); the account's own folders keep theirs in role.
	column, inbox := "role", "role != 'inbox'"
	if mailbox != "" {
		column, inbox = "shared_role", "shared_role NOT IN ('inbox', 'root', 'namespace')"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE folders SET role_choice = '', updated_at = CURRENT_TIMESTAMP WHERE account_id = ? AND shared_mailbox = ? AND role_choice != ''`, accountID, mailbox); err != nil {
		return err
	}
	chosen := map[string]bool{}
	for role, folderID := range choices {
		if !slices.Contains(ChoosableFolderRoles, role) || chosen[folderID] {
			return ErrFolderRoleChoice
		}
		chosen[folderID] = true
		result, err := tx.ExecContext(ctx, `
			UPDATE folders SET role_choice = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND account_id = ? AND shared_mailbox = ? AND selectable = 1 AND `+inbox+` AND COALESCE(remote_id, '') != ''
			  AND COALESCE(discovery_state, 'active') = 'active'`, role, folderID, accountID, mailbox)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrFolderRoleChoice
		}
		if _, err := tx.ExecContext(ctx, `UPDATE folders SET `+column+` = 'custom', updated_at = CURRENT_TIMESTAMP WHERE account_id = ? AND shared_mailbox = ? AND `+column+` = ? AND id != ?`, accountID, mailbox, role, folderID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE folders SET `+column+` = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, role, folderID); err != nil {
			return err
		}
	}
	return nil
}

// localFolderRoleIcons are the icons of the roles a Local folder can be
// given, as sync gives them to other accounts' folders.
var localFolderRoleIcons = map[string]string{"inbox": "inbox", "junk": "alert-circle"}

// setLocalFolderRolesTx gives the roles in choices to Local folders, and
// takes them from the folders that had them before. With no sync to do it
// later, it also sets what follows from a role: the folder's icon, and its
// place, with the special folders first as in other accounts. A folder that
// loses its role goes after the others, like a new one.
func setLocalFolderRolesTx(ctx context.Context, tx *sql.Tx, accountID string, choices map[string]string) error {
	chosen := map[string]bool{}
	for role, folderID := range choices {
		if !slices.Contains(LocalChoosableFolderRoles, role) || chosen[folderID] {
			return ErrFolderRoleChoice
		}
		chosen[folderID] = true
	}
	for _, role := range LocalChoosableFolderRoles {
		if _, err := tx.ExecContext(ctx, `
			UPDATE folders SET role = 'custom', role_choice = '', icon = 'folder', updated_at = CURRENT_TIMESTAMP,
			  sort_order = (SELECT MAX(sort_order) + 1 FROM folders WHERE account_id = ?)
			WHERE account_id = ? AND role = ? AND id != ?`, accountID, accountID, role, choices[role]); err != nil {
			return err
		}
	}
	for role, folderID := range choices {
		// A folder in Trash is on its way out: emptying Trash deletes it.
		result, err := tx.ExecContext(ctx, `
			WITH RECURSIVE above(id, parent_id, role) AS (
				SELECT id, parent_id, role FROM folders WHERE id = ?
				UNION
				SELECT f.id, f.parent_id, f.role FROM folders f JOIN above ON f.id = above.parent_id
			)
			UPDATE folders SET role = ?, role_choice = ?, icon = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND account_id = ? AND role IN ('custom', ?) AND selectable = 1
			  AND COALESCE(discovery_state, 'active') = 'active'
			  AND NOT EXISTS (SELECT 1 FROM above WHERE role = 'trash')`,
			folderID, role, role, localFolderRoleIcons[role], folderID, accountID, role)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n != 1 {
			return ErrFolderRoleChoice
		}
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE folders SET sort_order = CASE role WHEN 'inbox' THEN -4 WHEN 'archive' THEN -3 WHEN 'junk' THEN -2 ELSE -1 END
		WHERE account_id = ? AND role IN ('inbox', 'archive', 'junk', 'trash')`, accountID)
	return err
}

// FolderRoleFolder is a folder of an account as the folder roles dialog
// needs it: its role now, the role chosen for it by hand, and whether it can
// hold mail. A shared mailbox's folder names the mailbox, and its role there
// is SharedRole; Role is then "custom".
type FolderRoleFolder struct {
	ID            string
	RemoteID      string
	Role          string
	RoleChoice    string
	Selectable    bool
	SharedMailbox string
	SharedRole    string
}

// ListFolderRoleFolders returns an account's listed folders by remote name.
func (db *DB) ListFolderRoleFolders(ctx context.Context, accountID string) ([]FolderRoleFolder, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT f.id, f.remote_id, f.role, f.role_choice, f.selectable, f.shared_mailbox, f.shared_role FROM folders f
		WHERE f.account_id = ? AND COALESCE(f.remote_id, '') != '' AND COALESCE(f.discovery_state, 'active') = 'active'
		  AND `+sharedMailboxOnSQL("f")+`
		ORDER BY f.remote_id COLLATE NOCASE, f.remote_id`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var folders []FolderRoleFolder
	for rows.Next() {
		var f FolderRoleFolder
		if err := rows.Scan(&f.ID, &f.RemoteID, &f.Role, &f.RoleChoice, &f.Selectable, &f.SharedMailbox, &f.SharedRole); err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	return folders, rows.Err()
}

// MissingFolderRoles returns the roles in ChoosableFolderRoles that none of
// an IMAP account's folders has. It returns none for other accounts, and for
// an account whose folders haven't been listed yet, which has no inbox.
func (db *DB) MissingFolderRoles(ctx context.Context, accountID, provider string) ([]string, error) {
	if provider != providers.ProviderIMAP {
		return nil, nil
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT DISTINCT role FROM folders
		WHERE account_id = ? AND selectable = 1 AND COALESCE(discovery_state, 'active') = 'active'`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	present := map[string]bool{}
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			return nil, err
		}
		present[role] = true
	}
	if err := rows.Err(); err != nil || !present["inbox"] {
		return nil, err
	}
	var missing []string
	for _, role := range ChoosableFolderRoles {
		if !present[role] {
			missing = append(missing, role)
		}
	}
	return missing, nil
}
