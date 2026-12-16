package storage

import (
	"database/sql"
	"fmt"
)

// serviceAccountTablesSQL holds service accounts and their API tokens. A
// service account is an administrator (a management user with a role) that
// nobody signs in as; service_accounts marks it and keeps what a person
// would see about it. Its tokens are stored as SHA-256 hashes, with the
// last four characters as a hint to tell them apart; expires_at is NULL
// for a token that never expires.
const serviceAccountTablesSQL = `
CREATE TABLE IF NOT EXISTS service_accounts (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    description TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL,
    created_by TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS api_tokens (
    id TEXT PRIMARY KEY,
    service_account_id TEXT NOT NULL REFERENCES service_accounts(user_id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    token_hash TEXT NOT NULL UNIQUE,
    hint TEXT NOT NULL,
    created_at DATETIME NOT NULL,
    created_by TEXT NOT NULL DEFAULT '',
    expires_at DATETIME,
    last_used_at DATETIME,
    last_used_client TEXT NOT NULL DEFAULT '',
    revoked_at DATETIME,
    revoked_by TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS api_tokens_service_account ON api_tokens(service_account_id);
`

// migrateV161ToV162 adds service accounts and their API tokens. Nothing
// existing changes.
func migrateV161ToV162(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 162 {
		return nil
	}
	if _, err := tx.Exec(serviceAccountTablesSQL); err != nil {
		return fmt.Errorf("create the service accounts: %w", err)
	}
	if err := markSchemaVersion(tx, 162); err != nil {
		return err
	}
	return tx.Commit()
}
