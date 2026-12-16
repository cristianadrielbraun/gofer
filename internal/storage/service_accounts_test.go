package storage

import (
	"path/filepath"
	"testing"
)

// Schema 162 adds service accounts and their tokens to a database without
// them. Running it again keeps what was added since, and a service
// account's tokens go with it.
func TestMigrateV161ToV162AddsServiceAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := db.Write().Exec(statement); err != nil {
				t.Fatal(statement, err)
			}
		}
	}
	exec(
		`DROP TABLE api_tokens`,
		`DROP TABLE service_accounts`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (161)`,
		`INSERT INTO users (id, username, username_normalized, status, user_type, is_admin) VALUES ('provisioning', 'provisioning', 'provisioning', 'active', 'management', 1)`,
	)
	if err := migrateV161ToV162(db.Write()); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 162 {
		t.Fatalf("schema version = %d, %v", version, err)
	}
	exec(
		`INSERT INTO service_accounts (user_id, description, created_at) VALUES ('provisioning', 'Creates people from the HR system', CURRENT_TIMESTAMP)`,
		`INSERT INTO api_tokens (id, service_account_id, name, token_hash, hint, created_at) VALUES ('t1', 'provisioning', 'Nightly import', 'hash-1', 'a1b2', CURRENT_TIMESTAMP)`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (161)`,
	)
	if err := migrateV161ToV162(db.Write()); err != nil {
		t.Fatal(err)
	}
	count := func(table string) int {
		t.Helper()
		var n int
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if count("service_accounts") != 1 || count("api_tokens") != 1 {
		t.Fatal("a second run lost what was added")
	}
	exec(`DELETE FROM users WHERE id = 'provisioning'`)
	if count("service_accounts") != 0 || count("api_tokens") != 0 {
		t.Fatal("a deleted service account's tokens stayed")
	}
}
