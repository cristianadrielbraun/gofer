package storage

import (
	"path/filepath"
	"testing"
)

// Schema 159 gives every administrator there is the super administrator
// role, which is what they could all do before roles. Running it again
// leaves roles as they are, and an administrator's role goes with them.
func TestMigrateV158ToV159MakesAdministratorsSuperAdministrators(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`DROP TABLE admin_role_scope_groups`,
		`DROP TABLE admin_role_assignments`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (158)`,
		`INSERT INTO users (id, username, username_normalized, status, user_type, is_admin) VALUES ('ada-admin', 'ada-admin', 'ada-admin', 'active', 'management', 1)`,
		`INSERT INTO users (id, username, username_normalized, status, user_type, is_admin) VALUES ('pia-pending', 'pia-pending', 'pia-pending', 'pending', 'management', 1)`,
		`INSERT INTO users (id, username, username_normalized, status, user_type, is_admin) VALUES ('dax-disabled', 'dax-disabled', 'dax-disabled', 'disabled', 'management', 1)`,
		`INSERT INTO users (id, username, username_normalized, status, user_type, is_admin) VALUES ('nora', 'nora', 'nora', 'active', 'webmail', 0)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	roles := func() map[string]string {
		t.Helper()
		rows, err := db.Read().Query(`SELECT user_id, role || '/' || scope FROM admin_role_assignments`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		found := map[string]string{}
		for rows.Next() {
			var id, role string
			if err := rows.Scan(&id, &role); err != nil {
				t.Fatal(err)
			}
			found[id] = role
		}
		return found
	}
	var version int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("schema version = %d, %v", version, err)
	}
	got := roles()
	if len(got) != 3 || got["ada-admin"] != "super_admin/everyone" || got["pia-pending"] != "super_admin/everyone" || got["dax-disabled"] != "super_admin/everyone" {
		t.Fatalf("roles after the migration = %v", got)
	}

	for _, statement := range []string{
		`UPDATE admin_role_assignments SET role = 'auditor' WHERE user_id = 'ada-admin'`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (158)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV158ToV159(db.Write()); err != nil {
		t.Fatal(err)
	}
	if got := roles(); got["ada-admin"] != "auditor/everyone" || len(got) != 3 {
		t.Fatalf("roles after a second run = %v", got)
	}
	if _, err := db.Write().Exec(`DELETE FROM users WHERE id = 'pia-pending'`); err != nil {
		t.Fatal(err)
	}
	if _, ok := roles()["pia-pending"]; ok {
		t.Fatal("a deleted administrator's role stayed")
	}
}
