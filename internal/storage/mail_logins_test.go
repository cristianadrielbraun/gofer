package storage

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// newMailLoginsV175DB is a database as version 175 had it: no login
// accounts, and sessions that can't say they started with one.
func newMailLoginsV175DB(t *testing.T) *DB {
	t.Helper()
	db := newPushSessionDB(t)
	for _, statement := range []string{
		`DROP TRIGGER IF EXISTS users_management_mail_login_update`,
		`DROP TABLE IF EXISTS mail_logins`,
		`DROP TABLE sessions`,
		fmt.Sprintf(sessionsV79Table, "sessions"),
		`CREATE INDEX idx_sessions_user ON sessions(user_id)`,
		`CREATE INDEX idx_sessions_active_user ON sessions(user_id, revoked_at, absolute_expires_at)`,
		`CREATE INDEX idx_sessions_cleanup ON sessions(revoked_at, idle_expires_at, absolute_expires_at)`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (175)`,
	} {
		migrationFixtureSQL(t, db, statement)
	}
	return db
}

const insertMailLogin = `INSERT INTO mail_logins (user_id, account_id, address, address_normalized, provider, username, imap_host, imap_port, imap_tls_mode)
	VALUES (?, ?, ?, ?, 'imap', 'alex', 'mail.example.com', 993, 'tls')`

func TestMigrateV175ToV176AddsLoginAccountsAndKeepsSessions(t *testing.T) {
	db := newMailLoginsV175DB(t)
	insertPushSession(t, db, "laptop", "alice")
	insertPushSession(t, db, "phone", "alice")
	revokePushSession(t, db, "phone")
	migrationFixtureSQL(t, db, `INSERT INTO auth_challenges (id, user_id, session_id, challenge_hash, purpose, origin, expires_at)
		VALUES ('verify', 'alice', 'laptop', lower(hex(randomblob(32))), 'step_up', 'https://gofer.example', '2030-01-01')`)
	migrationFixtureSQL(t, db, `INSERT INTO auth_events (id, subject_user_id, session_id, event_type, success)
		VALUES ('signed-in', 'alice', 'laptop', 'login_succeeded', 1)`)
	migrationFixtureSQL(t, db, `CREATE TRIGGER synthetic_guard BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'kept'); END`)
	for policy, methods := range map[string]string{"every": `["google","microsoft","oidc","passkey","password"]`, "some": `["passkey","password"]`} {
		if _, err := db.Write().Exec(`INSERT INTO policies (id, name, name_normalized, priority, created_at, updated_at) VALUES (?, ?, ?, (SELECT COUNT(*) FROM policies) + 1, '2026-01-01', '2026-01-01')`, policy, policy, policy); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().Exec(`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, 'auth.sign_in_methods', ?, '2026-01-01')`, policy, methods); err != nil {
			t.Fatal(err)
		}
	}
	sessions := func() string {
		t.Helper()
		var all string
		if err := db.Read().QueryRow(`SELECT group_concat(id || token_hash || user_id || authenticated_at || idle_expires_at || COALESCE(revoked_at, '') || revocation_reason, '|')
			FROM (SELECT * FROM sessions ORDER BY id)`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := sessions()

	check := func() {
		t.Helper()
		var version int
		if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 176 {
			t.Fatalf("version = %d, %v", version, err)
		}
		if after := sessions(); after != before {
			t.Fatalf("sessions changed:\n%s\n%s", before, after)
		}
		var methods string
		if err := db.Read().QueryRow(`SELECT group_concat(policy_id || value_json, ' ') FROM (SELECT * FROM policy_values ORDER BY policy_id)`).Scan(&methods); err != nil ||
			methods != `every["google","mail","microsoft","oidc","passkey","password"] some["passkey","password"]` {
			t.Fatalf("policies = %s, %v", methods, err)
		}
		var linked int
		if err := db.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM auth_challenges WHERE session_id = 'laptop')
			+ (SELECT COUNT(*) FROM auth_events WHERE session_id = 'laptop')`).Scan(&linked); err != nil || linked != 2 {
			t.Fatalf("rows that refer to a session = %d, %v; want 2", linked, err)
		}
		var attached string
		if err := db.Read().QueryRow(`SELECT group_concat(name) FROM (SELECT name FROM sqlite_schema
			WHERE tbl_name = 'sessions' AND type IN ('index', 'trigger') AND sql IS NOT NULL ORDER BY name)`).Scan(&attached); err != nil {
			t.Fatal(err)
		}
		if attached != "idx_sessions_active_user,idx_sessions_cleanup,idx_sessions_user,synthetic_guard" {
			t.Fatalf("indexes and triggers = %s", attached)
		}
		var foreignKeys, legacyAlter int
		if err := db.Write().QueryRow(`PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil || foreignKeys != 1 {
			t.Fatalf("foreign_keys = %d, %v", foreignKeys, err)
		}
		if err := db.Write().QueryRow(`PRAGMA legacy_alter_table`).Scan(&legacyAlter); err != nil || legacyAlter != 0 {
			t.Fatalf("legacy_alter_table = %d, %v", legacyAlter, err)
		}
		var broken int
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&broken); err != nil || broken != 0 {
			t.Fatalf("broken foreign keys = %d, %v", broken, err)
		}
	}
	if err := migrateV175ToV176(db.Write()); err != nil {
		t.Fatal(err)
	}
	check()
	if _, err := db.Write().Exec(insertMailLogin, "alice", "alice-mail", "Alex@Example.com", "alex@example.com"); err != nil {
		t.Fatal(err)
	}
	// Running it again keeps what was added since.
	if err := migrateV175ToV176(db.Write()); err != nil {
		t.Fatal(err)
	}
	migrationFixtureSQL(t, db, `DELETE FROM schema_version`)
	if err := migrateV175ToV176(db.Write()); err != nil {
		t.Fatal(err)
	}
	check()
	var logins int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM mail_logins`).Scan(&logins); err != nil || logins != 1 {
		t.Fatalf("login accounts = %d, %v", logins, err)
	}

	// Both of a session's methods take the new one, and still nothing else.
	setMethod := `UPDATE sessions SET authentication_method = ?, step_up_method = ?, step_up_at = CURRENT_TIMESTAMP WHERE id = 'laptop'`
	if _, err := db.Write().Exec(setMethod, "mail_password", "mail_password"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(setMethod, "guess", "password"); err == nil {
		t.Fatal("a session took an unknown method")
	}

	// A database without people or sessions only gets the table.
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO schema_version (version) VALUES (175)`,
	} {
		if _, err := raw.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV175ToV176(raw); err != nil {
		t.Fatal(err)
	}
	if exists, err := tableExists(raw, "mail_logins"); err != nil || !exists {
		t.Fatalf("mail_logins = %t, %v", exists, err)
	}
}

func TestLoginAccountsBelongToOnePersonAndNeverToAnAdministrator(t *testing.T) {
	db := newMailLoginsV175DB(t)
	if err := migrateV175ToV176(db.Write()); err != nil {
		t.Fatal(err)
	}
	migrationFixtureSQL(t, db, `INSERT INTO users (id, username, username_normalized, user_type, is_admin) VALUES ('admin', 'admin', 'admin', 'management', 1)`)
	if _, err := db.Write().Exec(insertMailLogin, "alice", "alice-mail", "alex@example.com", "alex@example.com"); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]any{
		"a second one for a person": {"alice", "other-mail", "sam@example.com", "sam@example.com"},
		"an address already used":   {"bob", "bob-mail", "ALEX@example.com", "alex@example.com"},
		"an account already used":   {"bob", "alice-mail", "sam@example.com", "sam@example.com"},
		"no address":                {"bob", "bob-mail", "sam", "sam"},
		"an administrator":          {"admin", "admin-mail", "admin@example.com", "admin@example.com"},
	} {
		if _, err := db.Write().Exec(insertMailLogin, args...); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := db.Write().Exec(`INSERT INTO mail_logins (user_id, account_id, address, address_normalized, provider, username, imap_host, jmap_session_url)
		VALUES ('bob', 'bob-mail', 'sam@example.com', 'sam@example.com', 'jmap', 'sam', 'mail.example.com', 'https://mail.example.com/jmap')`); err == nil {
		t.Error("a JMAP login account with an IMAP server was accepted")
	}
	if _, err := db.Write().Exec(`UPDATE users SET user_type = 'management', is_admin = 1 WHERE id = 'alice'`); err == nil || !strings.Contains(err.Error(), "login account") {
		t.Errorf("making someone with a login account an administrator = %v", err)
	}
	migrationFixtureSQL(t, db, `DELETE FROM users WHERE id = 'alice'`)
	var logins int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM mail_logins`).Scan(&logins); err != nil || logins != 0 {
		t.Fatalf("login accounts after deleting the person = %d, %v", logins, err)
	}
}
