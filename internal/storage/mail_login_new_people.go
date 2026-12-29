package storage

import (
	"database/sql"
	"fmt"
)

// mailLoginServersNewPeopleSQL are the columns that let anyone with a mailbox
// on an approved mail server become a new person by signing in with it, and
// the group they're put in, NULL for none. A group in use can't be deleted:
// people would go on joining without its policies.
var mailLoginServersNewPeopleSQL = []struct{ name, definition string }{
	{"new_people", `INTEGER NOT NULL DEFAULT 0 CHECK (new_people IN (0, 1))`},
	{"new_people_group_id", `TEXT REFERENCES directory_groups(id) ON DELETE RESTRICT`},
}

// mailLoginKeptOutTableSQL is the table of the addresses that can't make a new
// person that way: those of deleted people and of withdrawn invitations.
// Inviting someone with the address takes it out again.
const mailLoginKeptOutTableSQL = `CREATE TABLE IF NOT EXISTS mail_login_kept_out (
    address_normalized TEXT PRIMARY KEY CHECK (address_normalized = lower(trim(address_normalized)) AND instr(address_normalized, '@') > 1),
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
)`

// migrateV178ToV179 lets approved mail servers take new people, off for the
// ones there are, and adds the addresses kept out, with none in it.
func migrateV178ToV179(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("begin new people migration: %w", err)
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version >= 179 {
		return nil
	}
	// Some historical databases checked by upgrade tests don't have it.
	if _, err := tx.Exec(mailLoginServersTableSQL); err != nil {
		return fmt.Errorf("create mail_login_servers: %w", err)
	}
	for _, column := range mailLoginServersNewPeopleSQL {
		if has, err := columnExistsTx(tx, "mail_login_servers", column.name); err != nil {
			return err
		} else if has {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE mail_login_servers ADD COLUMN ` + column.name + ` ` + column.definition); err != nil {
			return fmt.Errorf("add mail_login_servers.%s: %w", column.name, err)
		}
	}
	if _, err := tx.Exec(mailLoginKeptOutTableSQL); err != nil {
		return fmt.Errorf("create mail_login_kept_out: %w", err)
	}
	if err := markSchemaVersion(tx, 179); err != nil {
		return err
	}
	return tx.Commit()
}
