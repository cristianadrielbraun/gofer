package storage

import (
	"context"
	"database/sql"
	"errors"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// An account can have Gofer download its mail ahead of time and keep it on
// disk: the last 30, 90 or 365 days of it, or all of it. accounts.keep_content
// holds the level and folders.keep_content each folder's own choice; see
// models.KeepContent. kept_content_failures remembers the messages that could
// not be downloaded, so they are tried again later and not on every pass.

const keptContentFailuresTableSQL = `CREATE TABLE IF NOT EXISTS kept_content_failures (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    retry_at DATETIME NOT NULL
)`

const keptContentFailuresIndexSQL = `CREATE INDEX IF NOT EXISTS idx_kept_content_failures_account
    ON kept_content_failures(account_id, retry_at)`

// ErrKeepContentInvalid is a level or folder choice Gofer doesn't offer.
var ErrKeepContentInvalid = errors.New("not a way of keeping mail")

// migrateV167ToV168 adds how much of each account's mail is kept on disk, each
// folder's own choice, and the downloads that failed. Every account starts at
// "when opened", which is how Gofer kept mail before.
func migrateV167ToV168(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 168 {
		return nil
	}
	for _, table := range []string{"accounts", "folders"} {
		exists, err := tableExistsTx(tx, table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		present, err := columnExistsTx(tx, table, "keep_content")
		if err != nil {
			return err
		}
		if !present {
			if _, err := tx.Exec(`ALTER TABLE ` + table + ` ADD COLUMN keep_content TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	messages, err := tableExistsTx(tx, "messages")
	if err != nil {
		return err
	}
	accounts, err := tableExistsTx(tx, "accounts")
	if err != nil {
		return err
	}
	if messages && accounts {
		for _, statement := range []string{keptContentFailuresTableSQL, keptContentFailuresIndexSQL} {
			if _, err := tx.Exec(statement); err != nil {
				return err
			}
		}
	}
	if err := markSchemaVersion(tx, 168); err != nil {
		return err
	}
	return tx.Commit()
}

// AccountKeepContent is how much of one of the owner's accounts is kept on
// disk. An unknown account is sql.ErrNoRows.
func (db *DB) AccountKeepContent(ctx context.Context, userID, accountID string) (models.KeepContent, error) {
	var stored string
	if err := db.Read().QueryRowContext(ctx, `SELECT keep_content FROM accounts
		WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`, accountID, userID).Scan(&stored); err != nil {
		return models.KeepContentWhenOpened, err
	}
	// A value Gofer doesn't know keeps mail as before rather than more.
	level, _ := models.ParseKeepContent(stored)
	return level, nil
}

// SetAccountKeepContentGuarded sets how much of one of the owner's accounts is
// kept on disk. A level Gofer doesn't offer is ErrKeepContentInvalid; an
// unknown account, or Local folders, whose mail is only on disk, is
// sql.ErrNoRows.
func (db *DB) SetAccountKeepContentGuarded(ctx context.Context, userID, accountID string, level models.KeepContent, guard func(*sql.Tx) error) error {
	if _, ok := models.ParseKeepContent(string(level)); !ok {
		return ErrKeepContentInvalid
	}
	return db.updateAccountGuarded(ctx, guard, `UPDATE accounts SET keep_content = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND user_id = ? AND provider != ? AND COALESCE(is_deleting, 0) = 0`, string(level), accountID, userID, localProvider)
}

// SetFolderKeepContent sets a folder's own choice about keeping its mail. The
// folder must belong to one of the owner's accounts, other than Local folders;
// otherwise it is sql.ErrNoRows. A choice Gofer doesn't offer is
// ErrKeepContentInvalid.
func (db *DB) SetFolderKeepContent(ctx context.Context, userID, folderID string, choice models.FolderKeepContent) error {
	if _, ok := models.ParseFolderKeepContent(string(choice)); !ok {
		return ErrKeepContentInvalid
	}
	result, err := db.Write().ExecContext(ctx, `UPDATE folders SET keep_content = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND account_id IN (SELECT id FROM accounts WHERE user_id = ? AND provider != ? AND COALESCE(is_deleting, 0) = 0)`,
		string(choice), folderID, userID, localProvider)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil {
		return err
	} else if changed == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// FolderKeepContent is a folder's own choice about keeping its mail. The
// folder must belong to one of the owner's accounts; otherwise it is
// sql.ErrNoRows.
func (db *DB) FolderKeepContent(ctx context.Context, userID, folderID string) (models.FolderKeepContent, error) {
	var stored string
	if err := db.Read().QueryRowContext(ctx, `SELECT f.keep_content FROM folders f JOIN accounts a ON a.id = f.account_id
		WHERE f.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`, folderID, userID).Scan(&stored); err != nil {
		return models.FolderKeepContentAccount, err
	}
	choice, _ := models.ParseFolderKeepContent(stored)
	return choice, nil
}
