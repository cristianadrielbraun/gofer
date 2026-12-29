package storage

import (
	"database/sql"
	"fmt"
)

// mailLoginServersTableSQL is the table of the mail servers people sign in
// with: for each address domain, the server an administrator approved and
// how its usernames are made from the address. It's in the system database,
// as the login accounts are.
const mailLoginServersTableSQL = `CREATE TABLE IF NOT EXISTS mail_login_servers (
    domain TEXT PRIMARY KEY CHECK (domain <> '' AND domain = lower(trim(domain)) AND instr(domain, '@') = 0),
    provider TEXT NOT NULL CHECK (provider IN ('imap', 'jmap')),
    imap_host TEXT NOT NULL DEFAULT '',
    imap_port INTEGER NOT NULL DEFAULT 0,
    imap_tls_mode TEXT NOT NULL DEFAULT '',
    smtp_host TEXT NOT NULL DEFAULT '',
    smtp_port INTEGER NOT NULL DEFAULT 0,
    smtp_tls_mode TEXT NOT NULL DEFAULT '',
    jmap_session_url TEXT NOT NULL DEFAULT '',
    username_format TEXT NOT NULL CHECK (username_format IN ('address', 'local')),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CHECK (
        (provider = 'imap' AND imap_host <> '' AND imap_port > 0 AND imap_tls_mode <> ''
            AND smtp_host <> '' AND smtp_port > 0 AND smtp_tls_mode <> '' AND jmap_session_url = '')
        OR (provider = 'jmap' AND jmap_session_url <> '' AND imap_host = '' AND imap_port = 0 AND imap_tls_mode = ''
            AND smtp_host = '' AND smtp_port = 0 AND smtp_tls_mode = '')
    )
)`

// migrateV176ToV177 adds the approved mail servers, with none in it: until
// an administrator adds one, login accounts work as they did.
func migrateV176ToV177(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin mail login servers migration: %w", err)
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version >= 177 {
		return nil
	}
	if _, err := tx.Exec(mailLoginServersTableSQL); err != nil {
		return fmt.Errorf("create mail_login_servers: %w", err)
	}
	if err := markSchemaVersion(tx, 177); err != nil {
		return err
	}
	return tx.Commit()
}
