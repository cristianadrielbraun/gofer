package storage

import (
	"context"
	"database/sql"
	"github.com/cristianadrielbraun/gofer/internal/mailrules"
	"log"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// A rule runs on every account's mail, or only on the accounts in
// mail_rule_accounts when mail_rules.accounts_chosen is set. Deleting an
// account takes it out of its rules and leaves the rules; one left with no
// account does nothing until it's given one.
const mailRuleAccountsTableSQL = `CREATE TABLE IF NOT EXISTS mail_rule_accounts (
    rule_id TEXT NOT NULL REFERENCES mail_rules(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    PRIMARY KEY (rule_id, account_id)
);
CREATE INDEX IF NOT EXISTS idx_mail_rule_accounts_account ON mail_rule_accounts(account_id)`

// mail_rule_transfers holds messages a rule moves or copies to a folder of
// another account. Both copy the message first, which a mail transfer does
// in the background; the rule only queues it here. for_good says what
// happens to the original (mailRuleTransferTrash and those after it).
const mailRuleTransfersTableSQL = `CREATE TABLE IF NOT EXISTS mail_rule_transfers (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
    source_account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    source_folder_id TEXT NOT NULL,
    target_folder_id TEXT NOT NULL REFERENCES folders(id) ON DELETE CASCADE,
    for_good INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (message_id, target_folder_id)
);
CREATE INDEX IF NOT EXISTS idx_mail_rule_transfers_user ON mail_rule_transfers(user_id, id)`

// migrateV134ToV135 lets a rule run on several chosen accounts and move mail
// to other accounts. A rule that was for one account keeps that account,
// and no longer goes when the account does.
func migrateV134ToV135(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 135 {
		return nil
	}
	// The new tables refer to these; databases of tests made from very old
	// schemas can lack them.
	exists := true
	for _, table := range []string{"mail_rules", "accounts", "folders", "messages", "users"} {
		present, err := tableExistsTx(tx, table)
		if err != nil {
			return err
		}
		exists = exists && present
	}
	if exists {
		present, err := columnExistsTx(tx, "mail_rules", "accounts_chosen")
		if err != nil {
			return err
		}
		if !present {
			if _, err := tx.Exec(`ALTER TABLE mail_rules ADD COLUMN accounts_chosen INTEGER NOT NULL DEFAULT 0`); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(mailRuleAccountsTableSQL); err != nil {
			return err
		}
		if _, err := tx.Exec(mailRuleTransfersTableSQL); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO mail_rule_accounts (rule_id, account_id)
			SELECT id, account_id FROM mail_rules WHERE account_id IS NOT NULL`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE mail_rules SET accounts_chosen = 1, account_id = NULL WHERE account_id IS NOT NULL`); err != nil {
			return err
		}
	}
	if err := markSchemaVersion(tx, 135); err != nil {
		return err
	}
	return tx.Commit()
}

// mailRuleWatchesSQL holds for the rule in the table named rule when it runs
// on the account named by the expression account.
func mailRuleWatchesSQL(rule, account string) string {
	return `(` + rule + `.accounts_chosen = 0 OR EXISTS (SELECT 1 FROM mail_rule_accounts ra WHERE ra.rule_id = ` + rule + `.id AND ra.account_id = ` + account + `))`
}

// saveMailRuleAccountsTx makes a rule's chosen accounts those given.
func saveMailRuleAccountsTx(ctx context.Context, tx *sql.Tx, ruleID string, accountIDs []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM mail_rule_accounts WHERE rule_id = ?`, ruleID); err != nil {
		return err
	}
	for _, id := range accountIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO mail_rule_accounts (rule_id, account_id) VALUES (?, ?)`, ruleID, id); err != nil {
			return err
		}
	}
	return nil
}

func splitMailRuleAccounts(list string) []string {
	if list == "" {
		return nil
	}
	return strings.Split(list, ",")
}

// What happens to the original of a queued message once it is copied, as
// mail_rule_transfers.for_good holds it.
const (
	mailRuleTransferTrash   = 0
	mailRuleTransferForGood = 1
	mailRuleTransferCopy    = 2
)

// MailRuleTransfersQueued, when set, is told the owner whose rules queued
// moves or copies to another account, for them to start.
var MailRuleTransfersQueued func(owner string)

// otherAccount reports whether a move's folder is in another account than
// the message's. A folder saved before rules could name other accounts'
// folders has no account and is in the message's.
func (r *mailRuleRunner) otherAccount(target models.MailRuleFolderTarget) bool {
	return target.FolderID != "" && target.AccountID != "" && target.AccountID != r.accountID
}

// transferNeedless is needless for a move or a copy to another account's
// folder.
func (r *mailRuleRunner) transferNeedless(m *mailRuleMessage, arrival string, kind string, target models.MailRuleFolderTarget) (mailrules.Note, bool) {
	copies := kind == models.MailRuleActionCopy
	folder, _, err := r.otherFolder(context.Background(), target)
	if err != nil {
		switch {
		case copies && target.Path == "":
			return mailrules.NewNote("copy_chosen_folder_gone"), true
		case copies:
			return mailrules.NewNote("copy_folder_gone", "folder", target.Path), true
		case target.Path == "":
			return mailrules.NewNote("chosen_folder_gone"), true
		}
		return mailrules.NewNote("folder_gone", "folder", target.Path), true
	}
	// A move is still to be done when only a copy is on its way there.
	var queued bool
	if err := r.db.Read().QueryRow(`SELECT EXISTS(SELECT 1 FROM mail_rule_transfers WHERE message_id = ? AND target_folder_id = ? AND (? OR for_good != ?))`,
		m.id, folder.id, copies, mailRuleTransferCopy).Scan(&queued); err == nil && queued {
		return mailrules.NewNote("on_its_way", "folder", folder.name, "role", folder.role), true
	}
	if copies {
		// A transfer leaves out a message the folder has already, so a
		// run by hand doesn't count it either.
		if r.copyIsIn(m, target.AccountID, folder.id) {
			return mailrules.NewNote("already_in", "folder", folder.name, "role", folder.role), true
		}
		if !m.hasMessageID && r.takesCopies(arrival) {
			return mailrules.NewNote("copy_of_copy"), true
		}
		return mailrules.Note{}, false
	}
	return mailrules.NewNote("in_no_folder"), r.source(m, arrival) == ""
}

// copyIsIn reports whether another account's folder has a message with this
// one's Message-ID, sender, subject and date. A message with only its
// Message-ID is a different one. The daily check finds the same mail again
// every day, so there a message without a Message-ID is known by the rest.
func (r *mailRuleRunner) copyIsIn(m *mailRuleMessage, accountID, folderID string) bool {
	where, id := `m.message_id_normalized = ?`, m.normalizedID
	if r.aged && !m.hasMessageID {
		where, id = `lower(m.from_email) = lower(?) AND (m.message_id_normalized = '' OR m.message_id_normalized LIKE '%@sync.gofer')`, m.fromEmail
	}
	rows, err := r.db.Read().Query(`SELECT COALESCE(m.from_email, ''), COALESCE(m.subject, ''), m.date_sent
		FROM messages m JOIN message_folder_state s ON s.message_id = m.id
		WHERE m.account_id = ? AND s.folder_id = ? AND s.is_deleted = 0 AND `+where,
		accountID, folderID, id)
	if err != nil {
		return false
	}
	defer rows.Close()
	c := messageCopy{fromEmail: m.fromEmail, subject: m.subject, date: m.dateSent.Time, hasDate: m.dateSent.Valid}
	for rows.Next() {
		var fromEmail, subject string
		var date sqliteNullTime
		if err := rows.Scan(&fromEmail, &subject, &date); err != nil {
			return false
		}
		if c.sameHeaders(fromEmail, subject, date) {
			return true
		}
	}
	return false
}

// takesCopies reports whether one of the owner's rules copies mail to a
// folder of this account. Rules that copy the mail of two accounts to each
// other stop at the message the other account has already, by its Message-ID;
// one without a Message-ID isn't known again, so it isn't copied on from a
// folder that takes copies, or it would go back and forth for good.
func (r *mailRuleRunner) takesCopies(folderID string) bool {
	if r.copyFolders == nil {
		r.copyFolders = map[string]bool{}
		rules, err := queryMailRules(context.Background(), r.db.Read(), `
			SELECT `+mailRuleColumns+` FROM mail_rules WHERE user_id = ? AND enabled = 1`, r.owner)
		if err != nil {
			log.Printf("mail rules: folders %s copies mail to: %v", r.owner, err)
		}
		for _, rule := range rules {
			for _, action := range rule.Actions {
				if action.Kind != models.MailRuleActionCopy || action.Folder == nil || action.Folder.AccountID != r.accountID {
					continue
				}
				if folder, ok := r.findFolder(*action.Folder); ok {
					r.copyFolders[folder.id] = true
				}
			}
		}
	}
	return r.copyFolders[folderID]
}

// otherFolder finds a folder of another of the owner's accounts, by ID or by
// the name it had when the rule was saved, and names its account.
func (r *mailRuleRunner) otherFolder(ctx context.Context, target models.MailRuleFolderTarget) (mailRuleFolder, string, error) {
	var folder mailRuleFolder
	var account string
	err := r.db.Read().QueryRowContext(ctx, `
		SELECT f.id, f.name, f.role, COALESCE(f.remote_id, ''),
		       CASE WHEN a.email_address != '' THEN a.email_address ELSE a.display_name END
		FROM folders f JOIN accounts a ON a.id = f.account_id
		WHERE a.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
		  AND COALESCE(f.discovery_state, 'active') = 'active' AND f.selectable = 1
		  AND (f.id = ? OR (? != '' AND f.remote_id = ?))
		ORDER BY f.id = ? DESC LIMIT 1`,
		target.AccountID, r.owner, target.FolderID, target.Path, target.Path, target.FolderID).
		Scan(&folder.id, &folder.name, &folder.role, &folder.remoteID, &account)
	return folder, account, err
}

// queueTransfer sets a message aside to be moved or copied to another
// account's folder. A move copies it there and then deletes it here.
func (r *mailRuleRunner) queueTransfer(ctx context.Context, m *mailRuleMessage, arrival string, action models.MailRuleAction, target models.MailRuleFolderTarget) (mailrules.Note, error) {
	verb, doing, original := "move", "moving_to", mailRuleTransferTrash
	switch {
	case action.Kind == models.MailRuleActionCopy:
		verb, doing, original = "copy", "copying_to", mailRuleTransferCopy
	case action.ForGood:
		original = mailRuleTransferForGood
	}
	folder, account, err := r.otherFolder(ctx, target)
	if err != nil {
		return mailrules.NewNote(verb), err
	}
	// A move to a folder an earlier rule copies the message to takes the
	// copy's place: it copies the message there too.
	if _, err := r.db.Write().ExecContext(ctx, `
		INSERT INTO mail_rule_transfers (user_id, message_id, source_account_id, source_folder_id, target_folder_id, for_good)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(message_id, target_folder_id) DO UPDATE SET for_good = excluded.for_good
			WHERE mail_rule_transfers.for_good = ? AND excluded.for_good != ?`,
		r.owner, m.id, r.accountID, r.source(m, arrival), folder.id, original, mailRuleTransferCopy, mailRuleTransferCopy); err != nil {
		return mailrules.NewNote(verb), err
	}
	r.transfers = true
	return mailrules.NewNote(doing, "folder", folder.name, "role", folder.role, "account", account), nil
}

// MailRuleTransfer is a message a rule moves or copies to another account's
// folder.
type MailRuleTransfer struct {
	ID              int64
	MessageID       int64
	SourceAccountID string
	SourceFolderID  string
	TargetFolderID  string
	// Copy leaves the original where it is; otherwise it goes once it is
	// copied, for good when ForGood is set and to its account's Trash when
	// not.
	Copy    bool
	ForGood bool
	// Waits is set on a message that can't start yet: a copy of a message
	// a rule also moved within its IMAP account, which can't be read until
	// the server has moved it, or a move of a message that is still to be
	// copied elsewhere, which would take the original away first. A copy
	// waits a day at most; it then starts, and the transfer says what is
	// wrong with it.
	Waits bool
}

// ListMailRuleTransfers returns up to limit of the owner's queued moves and
// copies to another account, oldest first, after the one with ID after (0
// for the first).
func (db *DB) ListMailRuleTransfers(ctx context.Context, owner string, after int64, limit int) ([]MailRuleTransfer, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT t.id, t.message_id, t.source_account_id, t.source_folder_id, t.target_folder_id, t.for_good,
			CASE WHEN t.for_good = ? THEN
				a.provider = 'imap' AND COALESCE(m.raw_path, '') = '' AND t.created_at > datetime('now', '-1 day')
				AND COALESCE((SELECT s.remote_uid FROM message_folder_state s JOIN folders f ON f.id = s.folder_id AND f.account_id = m.account_id
					WHERE s.message_id = m.id AND s.is_deleted = 0 ORDER BY f.id LIMIT 1), 0) = 0
			ELSE EXISTS (SELECT 1 FROM mail_rule_transfers c WHERE c.message_id = t.message_id AND c.for_good = ?) END
		FROM mail_rule_transfers t JOIN messages m ON m.id = t.message_id JOIN accounts a ON a.id = t.source_account_id
		WHERE t.user_id = ? AND t.id > ? ORDER BY t.id LIMIT ?`, mailRuleTransferCopy, mailRuleTransferCopy, owner, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var transfers []MailRuleTransfer
	for rows.Next() {
		var t MailRuleTransfer
		var original int
		if err := rows.Scan(&t.ID, &t.MessageID, &t.SourceAccountID, &t.SourceFolderID, &t.TargetFolderID, &original, &t.Waits); err != nil {
			return nil, err
		}
		t.Copy, t.ForGood = original == mailRuleTransferCopy, original == mailRuleTransferForGood
		transfers = append(transfers, t)
	}
	return transfers, rows.Err()
}

// DeleteMailRuleTransfers takes started or dropped moves off the queue.
func (db *DB) DeleteMailRuleTransfers(ctx context.Context, owner string, ids []int64) error {
	for _, id := range ids {
		if _, err := db.Write().ExecContext(ctx, `DELETE FROM mail_rule_transfers WHERE id = ? AND user_id = ?`, id, owner); err != nil {
			return err
		}
	}
	return nil
}

// MailRuleTransferOwners returns the users with queued moves or copies to
// another account.
func (db *DB) MailRuleTransferOwners(ctx context.Context) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT DISTINCT user_id FROM mail_rule_transfers`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var owners []string
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			return nil, err
		}
		owners = append(owners, owner)
	}
	return owners, rows.Err()
}

func announceMailRuleTransfers(owner string) {
	if MailRuleTransfersQueued != nil {
		MailRuleTransfersQueued(owner)
	}
}

// MailRuleTransferOwners returns the users whose own stores hold queued moves
// or copies to another account.
func (r *AccountRouting) MailRuleTransferOwners(ctx context.Context) ([]string, error) {
	rows, err := r.System().Read().QueryContext(ctx, `
		SELECT DISTINCT d.user_id FROM gofer_account_directory d JOIN users u ON u.id = d.user_id
		WHERE d.state = 'active' AND u.status = 'active' AND u.deletion_pending = 0 ORDER BY d.user_id`)
	if err != nil {
		return nil, err
	}
	var users []string
	for rows.Next() {
		var user string
		if err := rows.Scan(&user); err != nil {
			rows.Close()
			return nil, err
		}
		users = append(users, user)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var owners []string
	for _, user := range users {
		var queued bool
		err := r.WithExistingUser(ctx, user, func(db *DB) error {
			return db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mail_rule_transfers WHERE user_id = ?)`, user).Scan(&queued)
		})
		if err != nil {
			continue
		}
		if queued {
			owners = append(owners, user)
		}
	}
	return owners, nil
}
