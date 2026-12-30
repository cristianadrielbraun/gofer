package storage

import (
	"context"
	"database/sql"
)

// A paused account keeps everything Gofer already has, and its reading,
// sending, moving and deleting go on. Only what Gofer does by itself stops:
// asking the provider for new mail, contacts and calendar changes. The person
// can still sync the account by hand. accounts.sync_paused holds the choice.

// migrateV172ToV173 lets people pause an account's sync. No account starts
// paused.
func migrateV172ToV173(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 173 {
		return nil
	}
	if err := addSyncPausedTx(tx); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 173); err != nil {
		return err
	}
	return tx.Commit()
}

func addSyncPausedTx(tx *sql.Tx) error {
	accounts, err := tableExistsTx(tx, "accounts")
	if err != nil || !accounts {
		return err
	}
	present, err := columnExistsTx(tx, "accounts", "sync_paused")
	if err != nil || present {
		return err
	}
	_, err = tx.Exec(`ALTER TABLE accounts ADD COLUMN sync_paused INTEGER NOT NULL DEFAULT 0 CHECK (sync_paused IN (0, 1))`)
	return err
}

// AccountSyncPaused reports whether the account's sync is paused. An unknown
// account is sql.ErrNoRows.
func (db *DB) AccountSyncPaused(ctx context.Context, accountID string) (bool, error) {
	var paused bool
	err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(sync_paused, 0) FROM accounts WHERE id = ?`, accountID).Scan(&paused)
	return paused, err
}

// PausedAccountIDs lists the user's accounts whose sync is paused.
func (db *DB) PausedAccountIDs(ctx context.Context, userID string) (map[string]bool, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT id FROM accounts WHERE user_id = ? AND COALESCE(sync_paused, 0) = 1`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	paused := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		paused[id] = true
	}
	return paused, rows.Err()
}

// SetAccountSyncPausedGuarded pauses or resumes the sync of the user's
// account, running guard inside the transaction. An account that isn't
// theirs, is being deleted or is Local folders, which has nothing to sync, is
// sql.ErrNoRows.
func (db *DB) SetAccountSyncPausedGuarded(ctx context.Context, userID, accountID string, paused bool, guard func(*sql.Tx) error) error {
	return db.updateAccountGuarded(ctx, guard, `UPDATE accounts SET sync_paused = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0 AND provider != 'local'`,
		paused, accountID, userID)
}
