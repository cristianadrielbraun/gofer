package storage

import (
	"database/sql"
	"fmt"
)

// mailLoginSetupsTableSQL is the table of the people an administrator set up
// with their mail account, until they first sign in with it: which address
// lets each of them in. The server is the one approved for the address's
// domain then (mail_login_servers), so it isn't kept here. Signing in adds the
// account and turns the row into one of mail_logins.
const mailLoginSetupsTableSQL = `CREATE TABLE IF NOT EXISTS mail_login_setups (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    address TEXT NOT NULL CHECK (instr(address, '@') > 1),
    address_normalized TEXT NOT NULL UNIQUE CHECK (address_normalized = lower(trim(address_normalized)) AND instr(address_normalized, '@') > 1),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
)`

// mailLoginSetupsTriggersSQL keep the setups to webmail users, as
// mailLoginsTriggersSQL does for the login accounts they become.
var mailLoginSetupsTriggersSQL = []string{
	`CREATE TRIGGER IF NOT EXISTS users_management_mail_login_setup_update
BEFORE UPDATE OF user_type ON users
WHEN NEW.user_type = 'management'
 AND EXISTS (SELECT 1 FROM mail_login_setups WHERE user_id = NEW.id)
BEGIN
    SELECT RAISE(ABORT, 'management user cannot be set up with a mail account');
END`,
	`CREATE TRIGGER IF NOT EXISTS mail_login_setups_management_owner_insert
BEFORE INSERT ON mail_login_setups
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot be set up with a mail account');
END`,
	`CREATE TRIGGER IF NOT EXISTS mail_login_setups_management_owner_update
BEFORE UPDATE OF user_id ON mail_login_setups
WHEN EXISTS (SELECT 1 FROM users WHERE id = NEW.user_id AND user_type != 'webmail')
BEGIN
    SELECT RAISE(ABORT, 'management user cannot be set up with a mail account');
END`,
}

// migrateV177ToV178 adds the setups with a mail account, with nobody in them.
func migrateV177ToV178(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin mail login setups migration: %w", err)
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version >= 178 {
		return nil
	}
	if _, err := tx.Exec(mailLoginSetupsTableSQL); err != nil {
		return fmt.Errorf("create mail_login_setups: %w", err)
	}
	// Some historical databases checked by upgrade tests have no users, or
	// don't tell administrators from mail users.
	hasUserType := false
	if exists, err := tableExistsTx(tx, "users"); err != nil {
		return err
	} else if exists {
		if hasUserType, err = columnExistsTx(tx, "users", "user_type"); err != nil {
			return err
		}
	}
	if hasUserType {
		for _, trigger := range mailLoginSetupsTriggersSQL {
			if _, err := tx.Exec(trigger); err != nil {
				return fmt.Errorf("limit setups with a mail account to webmail users: %w", err)
			}
		}
	}
	if err := markSchemaVersion(tx, 178); err != nil {
		return err
	}
	return tx.Commit()
}
