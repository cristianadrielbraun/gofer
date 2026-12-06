package storage

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// Accounts from before connect as on the default, and there is no default
// proxy, so nothing changes until an administrator saves one.
func TestOutboundProxiesMigration(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "migration.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Write().Exec(`INSERT INTO users(id,username,username_normalized) VALUES('owner','owner','owner');
 INSERT INTO accounts(id,user_id,provider,email_address) VALUES('acc_a','owner','imap','ana@example.test');
 DROP TABLE outbound_proxy_users; DROP TABLE outbound_proxy_policy; DROP INDEX idx_outbound_proxies_name;
 DROP INDEX idx_outbound_proxies_default; DROP TABLE outbound_proxies; ALTER TABLE accounts DROP COLUMN proxy_id;
 DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(140);`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateV140ToV141(db.Write()); err != nil {
			t.Fatal(err)
		}
		if err := migrateV141ToV142(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	choice, err := db.GetAccountProxyChoice(ctx, "acc_a")
	if err != nil || choice != AccountProxyDefault {
		t.Fatalf("account proxy after migration = %q, %v; want the default", choice, err)
	}
	var defaults int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM policy_values WHERE setting_key = ?`, DefaultProxyKey).Scan(&defaults); err != nil || defaults != 0 {
		t.Fatalf("default proxies after migration: %d, %v; want none", defaults, err)
	}
	if err := db.SaveOutboundProxy(ctx, OutboundProxy{ID: NewOutboundProxyID(), Name: "Office", Type: "http", Host: "proxy.example.test", Port: 3128}, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOutboundProxy(ctx, OutboundProxy{ID: NewOutboundProxyID(), Name: "Bad", Type: "https", Host: "proxy.example.test", Port: 3128}, "admin"); err == nil {
		t.Fatal("the table accepted an https proxy")
	}
	if err := db.SaveOutboundProxy(ctx, OutboundProxy{ID: AccountProxyDirect, Name: "Direct", Type: "http", Host: "proxy.example.test", Port: 3128}, "admin"); err == nil {
		t.Fatal("a proxy took the id that means a direct connection")
	}
}

// Schema 142 keeps the proxies schema 141 saved, as the administrator's and
// for everyone, and makes names unique per owner.
func TestOutboundProxiesMigrationKeepsSavedProxies(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "migration.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Write().Exec(`INSERT INTO users(id,username,username_normalized) VALUES('ana','ana','ana'),('ben','ben','ben');
 DROP TABLE outbound_proxy_users; DROP TABLE outbound_proxy_policy; DROP INDEX idx_outbound_proxies_name;
 DROP INDEX idx_outbound_proxies_default; DROP TABLE outbound_proxies;`); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{outboundProxiesTableSQLv141, outboundProxiesDefaultIndexSQL,
		`INSERT INTO outbound_proxies (id, name, type, host, port, is_default) VALUES ('office', 'Office', 'http', 'proxy.example.test', 3128, 1)`,
		`DELETE FROM schema_version`, `INSERT INTO schema_version(version) VALUES(141)`} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := migrateV141ToV142(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	office, err := db.GetOutboundProxy(ctx, "office")
	if err != nil || office.OwnerUserID != "" {
		t.Fatalf("proxy after migration = %+v, %v", office, err)
	}
	var everyone, isDefault bool
	if err := db.Read().QueryRow(`SELECT everyone, is_default FROM outbound_proxies WHERE id = 'office'`).Scan(&everyone, &isDefault); err != nil || !everyone || !isDefault {
		t.Fatalf("office after migration: for everyone %v, default %v, %v", everyone, isDefault, err)
	}
	// Two people may each name a proxy Office; one person may not twice.
	if err := db.SetPeopleMayAddOutboundProxies(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOutboundProxy(ctx, OutboundProxy{ID: "ana-office", Name: "Office", Type: "http", Host: "a.example.test", Port: 1, OwnerUserID: "ana"}, "ana"); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOutboundProxy(ctx, OutboundProxy{ID: "ana-again", Name: "Office", Type: "http", Host: "b.example.test", Port: 1, OwnerUserID: "ana"}, "ana"); !errors.Is(err, ErrOutboundProxyNameTaken) {
		t.Fatalf("second proxy of ana's named Office: %v", err)
	}
	if err := db.SaveOutboundProxy(ctx, OutboundProxy{ID: "ben-office", Name: "Office", Type: "http", Host: "c.example.test", Port: 1, OwnerUserID: "ben"}, "ben"); err != nil {
		t.Fatalf("ben's proxy named Office: %v", err)
	}
}

// Schema 143 lets a private target exception approve a proxy, keeping the
// exceptions there were.
func TestMailSecurityExceptionsMigrationAllowsProxies(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "migration.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	old := strings.Replace(mailSecurityExceptionsTableSQL, "'smtp', 'proxy')", "'smtp')", 1)
	for _, statement := range []string{`DROP INDEX idx_mail_security_exceptions_lookup`, `DROP TABLE mail_security_exceptions`, old,
		`INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES ('kept', 'private_target', 'imap', '192.168.1.10', 993)`,
		`DELETE FROM schema_version`, `INSERT INTO schema_version(version) VALUES(142)`} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	insertProxy := `INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES ('proxy', 'private_target', 'proxy', '192.168.1.5', 3128)`
	if _, err := db.Write().ExecContext(ctx, insertProxy); err == nil {
		t.Fatal("the old table accepted a proxy exception")
	}
	for range 2 {
		if err := migrateV142ToV143(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	var kept int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_security_exceptions WHERE id = 'kept'`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("kept exception = %d, %v", kept, err)
	}
	if _, err := db.Write().ExecContext(ctx, insertProxy); err != nil {
		t.Fatal(err)
	}
}
