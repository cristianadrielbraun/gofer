package storage

import (
	"context"
	"database/sql"
	"errors"
)

// Some servers keep reporting an old UIDNEXT for a few minutes after new
// mail arrives, in STATUS and SELECT alike, so a folder looks unchanged
// while it isn't. Gofer remembers each account whose server it caught doing
// this, so its folders are checked for new mail on every poll instead of
// trusting STATUS, also after a restart.
const accountStaleUIDNextTableSQL = `CREATE TABLE IF NOT EXISTS account_stale_uidnext (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    caught_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
)`

// MarkStaleUIDNext remembers that the account's server reported a UIDNEXT
// that was already in use. An unknown account is ignored.
func (db *DB) MarkStaleUIDNext(ctx context.Context, accountID string) error {
	_, err := db.Write().ExecContext(ctx, `INSERT INTO account_stale_uidnext (account_id)
		SELECT ? WHERE EXISTS (SELECT 1 FROM accounts WHERE id = ?)
		ON CONFLICT(account_id) DO NOTHING`, accountID, accountID)
	return err
}

// HasStaleUIDNext reports whether the account's server was caught reporting
// a UIDNEXT that was already in use.
func (db *DB) HasStaleUIDNext(ctx context.Context, accountID string) (bool, error) {
	var one int
	err := db.Read().QueryRowContext(ctx, `SELECT 1 FROM account_stale_uidnext WHERE account_id = ?`, accountID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// migrateV165ToV166 adds the accounts whose servers report stale UIDNEXT.
// None is known yet, so every account starts out trusting STATUS.
func migrateV165ToV166(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 166 {
		return nil
	}
	if _, err := tx.Exec(accountStaleUIDNextTableSQL); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 166); err != nil {
		return err
	}
	return tx.Commit()
}
