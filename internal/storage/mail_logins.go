package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// mailLoginsTableSQL is the table of login accounts: the mail account whose
// address and password also sign someone in, one for each person. It's in
// the system database, because at sign-in there's only an address, and the
// accounts are in each person's own database. It keeps the server and the
// username it was turned on for, so an account that is changed since stops
// signing its owner in, and never a password.
//
// account_id has no foreign key: the account isn't in this database.
const mailLoginsTableSQL = `CREATE TABLE IF NOT EXISTS mail_logins (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL UNIQUE CHECK (account_id <> ''),
    address TEXT NOT NULL CHECK (instr(address, '@') > 1),
    address_normalized TEXT NOT NULL UNIQUE CHECK (address_normalized = lower(trim(address_normalized)) AND instr(address_normalized, '@') > 1),
    provider TEXT NOT NULL CHECK (provider IN ('imap', 'jmap')),
    username TEXT NOT NULL CHECK (username <> ''),
    imap_host TEXT NOT NULL DEFAULT '',
    imap_port INTEGER NOT NULL DEFAULT 0,
    imap_tls_mode TEXT NOT NULL DEFAULT '',
    jmap_session_url TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_used_at DATETIME,
    CHECK (
        (provider = 'imap' AND imap_host <> '' AND imap_port > 0 AND imap_tls_mode <> '' AND jmap_session_url = '')
        OR (provider = 'jmap' AND jmap_session_url <> '' AND imap_host = '' AND imap_port = 0 AND imap_tls_mode = '')
    )
)`

// mailLoginsTriggersSQL keep login accounts to webmail users, as
// auth_identities does for Google, Microsoft and organization sign-ins.
var mailLoginsTriggersSQL = []string{
	`CREATE TRIGGER IF NOT EXISTS users_management_mail_login_update
BEFORE UPDATE OF user_type ON users
WHEN NEW.user_type = 'management'
 AND EXISTS (SELECT 1 FROM mail_logins WHERE user_id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own a login account');
END`,
	`CREATE TRIGGER IF NOT EXISTS mail_logins_management_owner_insert
BEFORE INSERT ON mail_logins
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own a login account');
END`,
	`CREATE TRIGGER IF NOT EXISTS mail_logins_management_owner_update
BEFORE UPDATE OF user_id ON mail_logins
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot own a login account');
END`,
}

const sessionColumns = `id, user_id, token_hash, auth_version, authentication_method, assurance_level,
	user_agent, authenticated_at, last_used_at, idle_expires_at, absolute_expires_at,
	step_up_at, step_up_method, revoked_at, revoked_by, revocation_reason, created_at`

// migrateV175ToV176 adds the login accounts, and makes the sessions table
// again so a session can say it started with a mail account's password.
// Everyone stays signed in. A policy that allowed every way to sign in goes
// on allowing every way, and one that chose only some stays as it is.
func migrateV175ToV176(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version >= 176 {
		return nil
	}
	return addMailLogins(db, 176)
}

// addMailLogins does what migrateV175ToV176 describes, and marks the database
// as version. It can run again.
func addMailLogins(db *sql.DB, version int) (returnErr error) {
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Close()
	var definition string
	err = conn.QueryRowContext(ctx, `SELECT sql FROM sqlite_schema WHERE type = 'table' AND name = 'sessions'`).Scan(&definition)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read the sessions table: %w", err)
	}
	// Some historical databases checked by upgrade tests have no sessions or
	// don't keep their method, and a table made from the current schema
	// already takes the new one.
	rebuild := strings.Contains(definition, "authentication_method") && !strings.Contains(definition, "'mail_password'")
	if rebuild {
		// Dropping the old table would otherwise delete or unlink what
		// refers to its rows.
		if _, err := conn.ExecContext(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
			return fmt.Errorf("disable foreign keys: %w", err)
		}
		if _, err := conn.ExecContext(ctx, `PRAGMA legacy_alter_table = ON`); err != nil {
			_, _ = conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
			return fmt.Errorf("enable legacy alter table mode: %w", err)
		}
		defer func() {
			_, legacyErr := conn.ExecContext(ctx, `PRAGMA legacy_alter_table = OFF`)
			_, foreignKeysErr := conn.ExecContext(ctx, `PRAGMA foreign_keys = ON`)
			if returnErr == nil {
				if legacyErr != nil {
					returnErr = fmt.Errorf("disable legacy alter table mode: %w", legacyErr)
				} else if foreignKeysErr != nil {
					returnErr = fmt.Errorf("restore foreign keys: %w", foreignKeysErr)
				}
			}
		}()
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin login accounts migration: %w", err)
	}
	defer tx.Rollback()
	if rebuild {
		if err := rebuildSessionsForMailPassword(tx, definition); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(mailLoginsTableSQL); err != nil {
		return fmt.Errorf("create mail_logins: %w", err)
	}
	hasUserType := false
	if exists, err := tableExistsTx(tx, "users"); err != nil {
		return err
	} else if exists {
		if hasUserType, err = columnExistsTx(tx, "users", "user_type"); err != nil {
			return err
		}
	}
	if hasUserType {
		for _, trigger := range mailLoginsTriggersSQL {
			if _, err := tx.Exec(trigger); err != nil {
				return fmt.Errorf("limit login accounts to webmail users: %w", err)
			}
		}
	}
	if exists, err := tableExistsTx(tx, "policy_values"); err != nil {
		return err
	} else if exists {
		if _, err := tx.Exec(`UPDATE policy_values SET value_json = '["google","mail","microsoft","oidc","passkey","password"]'
			WHERE setting_key = 'auth.sign_in_methods' AND value_json = '["google","microsoft","oidc","passkey","password"]'`); err != nil {
			return fmt.Errorf("keep policies that allow every way to sign in: %w", err)
		}
	}
	if err := markSchemaVersion(tx, version); err != nil {
		return err
	}
	return tx.Commit()
}

// rebuildSessionsForMailPassword makes the sessions table again with
// mail_password among its methods, from its own definition, with the same
// rows, indexes and triggers. Foreign keys have to be off, and the old
// rename on, or what refers to the table would follow the one dropped.
func rebuildSessionsForMailPassword(tx *sql.Tx, definition string) error {
	const last = `'federated_oidc')`
	if strings.Count(definition, last) != 2 {
		return errors.New("the sessions table isn't one this version knows")
	}
	open := strings.Index(definition, "(")
	if open < 0 {
		return errors.New("the sessions table isn't one this version knows")
	}
	replacement := `CREATE TABLE sessions ` + strings.ReplaceAll(definition[open:], last, `'federated_oidc', 'mail_password')`)

	rows, err := tx.Query(`SELECT sql FROM sqlite_schema
		WHERE tbl_name = 'sessions' AND type IN ('index', 'trigger') AND sql IS NOT NULL ORDER BY type, name`)
	if err != nil {
		return fmt.Errorf("read the sessions table's indexes: %w", err)
	}
	defer rows.Close()
	var attached []string
	for rows.Next() {
		var statement string
		if err := rows.Scan(&statement); err != nil {
			return err
		}
		attached = append(attached, statement)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()

	var before, after int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&before); err != nil {
		return err
	}
	for _, statement := range append([]string{
		`ALTER TABLE sessions RENAME TO sessions_v175`,
		replacement,
		`INSERT INTO sessions (` + sessionColumns + `) SELECT ` + sessionColumns + ` FROM sessions_v175`,
		`DROP TABLE sessions_v175`,
	}, attached...) {
		if _, err := tx.Exec(statement); err != nil {
			return fmt.Errorf("make the sessions table again: %w", err)
		}
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&after); err != nil {
		return err
	}
	if after != before {
		return fmt.Errorf("the new sessions table has %d of %d sessions", after, before)
	}
	return nil
}
