package storage

import "testing"

func TestMigrateV176ToV177AddsMailLoginServers(t *testing.T) {
	db := newPushSessionDB(t)
	for _, statement := range []string{
		`DROP TABLE mail_login_servers`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (176)`,
	} {
		migrationFixtureSQL(t, db, statement)
	}
	if err := migrateV176ToV177(db.Write()); err != nil {
		t.Fatal(err)
	}
	migrationFixtureSQL(t, db, `INSERT INTO mail_login_servers (domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username_format)
		VALUES ('example.com', 'imap', 'mail.example.com', 993, 'tls', 'mail.example.com', 465, 'tls', 'address')`)
	// Running it again keeps what was added since, with the version recorded
	// or not.
	if err := migrateV176ToV177(db.Write()); err != nil {
		t.Fatal(err)
	}
	migrationFixtureSQL(t, db, `DELETE FROM schema_version`)
	if err := migrateV176ToV177(db.Write()); err != nil {
		t.Fatal(err)
	}
	var version, servers int
	if err := db.Read().QueryRow(`SELECT (SELECT MAX(version) FROM schema_version), (SELECT COUNT(*) FROM mail_login_servers)`).Scan(&version, &servers); err != nil {
		t.Fatal(err)
	}
	if version != 177 || servers != 1 {
		t.Fatalf("version %d with %d servers, want 177 with 1", version, servers)
	}
}

func TestMailLoginServersTakeOneWholeServerForADomain(t *testing.T) {
	db := newPushSessionDB(t)
	const imap = `INSERT INTO mail_login_servers (domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username_format)
		VALUES (?, 'imap', 'mail.example.com', 993, 'tls', ?, 465, 'tls', ?)`
	const jmap = `INSERT INTO mail_login_servers (domain, provider, imap_host, jmap_session_url, username_format)
		VALUES (?, 'jmap', ?, 'https://jmap.example.org/session', 'local')`
	if _, err := db.Write().Exec(imap, "example.com", "mail.example.com", "address"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(jmap, "example.org", ""); err != nil {
		t.Fatal(err)
	}
	for name, insert := range map[string]struct {
		query string
		args  []any
	}{
		"the same domain twice":          {imap, []any{"example.com", "mail.example.com", "address"}},
		"a domain in capitals":           {imap, []any{"Example.net", "mail.example.com", "address"}},
		"an address for a domain":        {imap, []any{"alex@example.net", "mail.example.com", "address"}},
		"an IMAP server without SMTP":    {imap, []any{"example.net", "", "address"}},
		"an unknown username":            {imap, []any{"example.net", "mail.example.com", "nickname"}},
		"JMAP together with an IMAP one": {jmap, []any{"example.net", "mail.example.com"}},
	} {
		if _, err := db.Write().Exec(insert.query, insert.args...); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
