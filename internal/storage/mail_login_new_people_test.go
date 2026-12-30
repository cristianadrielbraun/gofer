package storage

import "testing"

func TestMigrateV178ToV179LetsServersTakeNewPeople(t *testing.T) {
	db := newPushSessionDB(t)
	for _, statement := range []string{
		`DROP TABLE mail_login_kept_out`,
		`ALTER TABLE mail_login_servers DROP COLUMN new_people_group_id`,
		`ALTER TABLE mail_login_servers DROP COLUMN new_people`,
		`INSERT INTO mail_login_servers (domain, provider, jmap_session_url, username_format) VALUES ('example.com', 'jmap', 'https://jmap.example.com', 'address')`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (178)`,
	} {
		migrationFixtureSQL(t, db, statement)
	}
	if err := migrateV178ToV179(db.Write()); err != nil {
		t.Fatal(err)
	}
	var newPeople, withGroup int
	if err := db.Read().QueryRow(`SELECT new_people, new_people_group_id IS NOT NULL FROM mail_login_servers`).Scan(&newPeople, &withGroup); err != nil || newPeople != 0 || withGroup != 0 {
		t.Fatalf("the server there was takes new people = %d, in a group = %d, %v", newPeople, withGroup, err)
	}
	// Running it again keeps what was set since, with the version recorded or
	// not.
	migrationFixtureSQL(t, db, `INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('staff', 'Staff', 'staff', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	migrationFixtureSQL(t, db, `UPDATE mail_login_servers SET new_people = 1, new_people_group_id = 'staff'`)
	migrationFixtureSQL(t, db, `INSERT INTO mail_login_kept_out (address_normalized) VALUES ('dana@example.com')`)
	if err := migrateV178ToV179(db.Write()); err != nil {
		t.Fatal(err)
	}
	migrationFixtureSQL(t, db, `DELETE FROM schema_version`)
	if err := migrateV178ToV179(db.Write()); err != nil {
		t.Fatal(err)
	}
	var version, servers, kept int
	if err := db.Read().QueryRow(`SELECT (SELECT MAX(version) FROM schema_version),
		(SELECT COUNT(*) FROM mail_login_servers WHERE new_people = 1 AND new_people_group_id = 'staff'),
		(SELECT COUNT(*) FROM mail_login_kept_out)`).Scan(&version, &servers, &kept); err != nil {
		t.Fatal(err)
	}
	if version != 179 || servers != 1 || kept != 1 {
		t.Fatalf("version %d with %d servers and %d addresses, want 179 with 1 and 1", version, servers, kept)
	}
	if _, err := db.Write().Exec(`DELETE FROM directory_groups WHERE id = 'staff'`); err == nil {
		t.Fatal("a group new people are put in was deleted")
	}
	if _, err := db.Write().Exec(`INSERT INTO mail_login_kept_out (address_normalized) VALUES ('Dana@Example.com')`); err == nil {
		t.Fatal("an address in capitals was accepted")
	}
}
