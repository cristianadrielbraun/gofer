package storage

import (
	"strings"
	"testing"
)

func TestMigrateV177ToV178AddsMailLoginSetups(t *testing.T) {
	db := newPushSessionDB(t)
	for _, statement := range []string{
		`DROP TRIGGER users_management_mail_login_setup_update`,
		`DROP TABLE mail_login_setups`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (177)`,
	} {
		migrationFixtureSQL(t, db, statement)
	}
	if err := migrateV177ToV178(db.Write()); err != nil {
		t.Fatal(err)
	}
	migrationFixtureSQL(t, db, `INSERT INTO mail_login_setups (user_id, address, address_normalized) VALUES ('alice', 'Alice@Example.com', 'alice@example.com')`)
	// Running it again keeps who was set up since, with the version recorded
	// or not.
	if err := migrateV177ToV178(db.Write()); err != nil {
		t.Fatal(err)
	}
	migrationFixtureSQL(t, db, `DELETE FROM schema_version`)
	if err := migrateV177ToV178(db.Write()); err != nil {
		t.Fatal(err)
	}
	var version, people, triggers int
	if err := db.Read().QueryRow(`SELECT (SELECT MAX(version) FROM schema_version), (SELECT COUNT(*) FROM mail_login_setups),
		(SELECT COUNT(*) FROM sqlite_schema WHERE type = 'trigger' AND name LIKE '%mail_login_setup%')`).Scan(&version, &people, &triggers); err != nil {
		t.Fatal(err)
	}
	if version != 178 || people != 1 || triggers != len(mailLoginSetupsTriggersSQL) {
		t.Fatalf("version %d with %d people and %d triggers, want 178 with 1 and %d", version, people, triggers, len(mailLoginSetupsTriggersSQL))
	}
}

func TestMailLoginSetupsAreForWebmailUsersWithTheirOwnAddress(t *testing.T) {
	db := newPushSessionDB(t)
	migrationFixtureSQL(t, db, `INSERT INTO users (id, username, username_normalized, name, status, user_type, is_admin) VALUES
		('boss', 'boss', 'boss', 'Boss', 'active', 'management', 1),
		('dana', 'dana', 'dana', 'Dana', 'pending', 'webmail', 0)`)
	const insert = `INSERT INTO mail_login_setups (user_id, address, address_normalized) VALUES (?, ?, ?)`
	if _, err := db.Write().Exec(insert, "alice", "Alice@Example.com", "alice@example.com"); err != nil {
		t.Fatal(err)
	}
	for name, statement := range map[string]struct {
		query string
		args  []any
	}{
		"an address someone else has":        {insert, []any{"dana", "alice@example.com", "alice@example.com"}},
		"an address in capitals":             {insert, []any{"dana", "Dana@Example.com", "Dana@Example.com"}},
		"no address":                         {insert, []any{"dana", "dana", "dana"}},
		"an administrator":                   {insert, []any{"boss", "boss@example.com", "boss@example.com"}},
		"passing it on to an administrator":  {`UPDATE mail_login_setups SET user_id = 'boss'`, nil},
		"making the person an administrator": {`UPDATE users SET user_type = 'management', is_admin = 1 WHERE id = 'alice'`, nil},
	} {
		if _, err := db.Write().Exec(statement.query, statement.args...); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	migrationFixtureSQL(t, db, `DELETE FROM users WHERE id = 'alice'`)
	var left int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM mail_login_setups`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("setups after the person is gone = %d, %v", left, err)
	}
	if strings.Contains(mailLoginSetupsTableSQL, "password") {
		t.Fatal("a setup must not keep a password")
	}
}
