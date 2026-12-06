package storage

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// defaultPolicyList is the Default policy's list for key, nil when it sets
// none.
func defaultPolicyList(t *testing.T, db *DB, key string) []string {
	t.Helper()
	tx, err := db.Read().BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	entries, err := defaultPolicyListTx(context.Background(), tx, key)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

// Server exception entries are checked and written one way, so the same
// server always matches.
func TestNormalizeServerException(t *testing.T) {
	for _, test := range []struct{ kind, in, want string }{
		{models.MailSecurityExceptionHTTPDiscovery, " LAB.Example.Test. ", "lab.example.test"},
		{models.MailSecurityExceptionPlaintextTransport, "IMAP://Mail.Lab.Test.:143", "imap://mail.lab.test:143"},
		{models.MailSecurityExceptionPlaintextTransport, "http://jmap.lab.test:8080", "http://jmap.lab.test:8080"},
		{models.MailSecurityExceptionPrivateTarget, "https://127.0.0.1:8443", "https://127.0.0.1:8443"},
		{models.MailSecurityExceptionPrivateTarget, "imap://[FD00::1]:993", "imap://[fd00::1]:993"},
		{models.MailSecurityExceptionPrivateTarget, "proxy://proxy.lab.test:3128", "proxy://proxy.lab.test:3128"},
	} {
		if got, err := NormalizeServerException(test.kind, test.in); err != nil || got != test.want {
			t.Errorf("%s %q = %q, %v; want %q", test.kind, test.in, got, err, test.want)
		}
	}
	for _, bad := range []struct{ kind, in string }{
		{models.MailSecurityExceptionHTTPDiscovery, "lab"},
		{models.MailSecurityExceptionHTTPDiscovery, "https://lab.example.test"},
		{models.MailSecurityExceptionPlaintextTransport, "https://jmap.lab.test:8443"},
		{models.MailSecurityExceptionPlaintextTransport, "imap://mail.lab.test:0"},
		{models.MailSecurityExceptionPlaintextTransport, "imap://mail.lab.test"},
		{models.MailSecurityExceptionPlaintextTransport, "mail.lab.test:143"},
		{models.MailSecurityExceptionPrivateTarget, "imap://mail lab.test:143"},
		{models.MailSecurityExceptionPrivateTarget, "imap://[fe80::1%eth0]:143"},
		{models.MailSecurityExceptionPrivateTarget, "ftp://files.lab.test:21"},
	} {
		if got, err := NormalizeServerException(bad.kind, bad.in); err == nil {
			t.Errorf("%s %q accepted as %q", bad.kind, bad.in, got)
		}
	}
	if got := ServerExceptionEntry("IMAP", "[2001:DB8::1]", 993); got != "imap://[2001:db8::1]:993" {
		t.Errorf("ServerExceptionEntry with an IPv6 address = %q", got)
	}
	if protocol, host, port, err := ParseServerException("imap://[2001:db8::1]:993"); err != nil || protocol != "imap" || host != "2001:db8::1" || port != 993 {
		t.Errorf("ParseServerException = %q %q %d %v", protocol, host, port, err)
	}
}

// Personal mode's exceptions are the Default policy's: adding one saves the
// list sorted and moves the policy on, so caches see it, and taking the
// last one off clears the setting.
func TestDefaultServerExceptionsAddAndRemove(t *testing.T) {
	ctx := context.Background()
	db := newContactsTestDB(t)
	revision := func() int {
		var revision int
		_ = db.Read().QueryRow(`SELECT COALESCE((SELECT revision FROM admin_revisions WHERE name = 'policy'), 0)`).Scan(&revision)
		return revision
	}
	before := revision()
	if err := db.AddPlaintextTransportException(ctx, "smtp", "Mail.Lab.Test", 25, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPlaintextTransportException(ctx, "imap", "mail.lab.test", 143, "owner"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPlaintextTransportException(ctx, "imap", "mail.lab.test", 143, "owner"); err != nil {
		t.Fatal(err)
	}
	if got := defaultPolicyList(t, db, ServerExceptionsUnencryptedKey); strings.Join(got, " ") != "imap://mail.lab.test:143 smtp://mail.lab.test:25" {
		t.Fatalf("Default policy's unencrypted servers = %v", got)
	}
	if after := revision(); after != before+2 {
		t.Errorf("policy revision moved %d times for two changes", after-before)
	}
	var version int
	if err := db.Read().QueryRow(`SELECT version FROM policies WHERE id = 'default'`).Scan(&version); err != nil || version != 2 {
		t.Errorf("Default policy version = %d, %v; want 2", version, err)
	}
	if err := db.AddPlaintextTransportException(ctx, "https", "mail.lab.test", 443, "owner"); err == nil {
		t.Error("an HTTPS server was allowed without encryption")
	}

	for _, entry := range []string{"imap://mail.lab.test:143", "smtp://mail.lab.test:25"} {
		if err := db.RemoveServerException(ctx, models.MailSecurityExceptionPlaintextTransport, entry, "owner"); err != nil {
			t.Fatal(err)
		}
	}
	var stored int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM policy_values WHERE setting_key = ?`, ServerExceptionsUnencryptedKey).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("an empty list is still stored: %d, %v", stored, err)
	}
}

// The exceptions move into the Default policy once, keeping the table's
// rows; one the setting can't hold stays behind.
func TestMigrateV159MovesServerExceptionsIntoTheDefaultPolicy(t *testing.T) {
	db := newContactsTestDB(t)
	for _, statement := range []string{
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (159)`,
		`INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES ('a', 'http_discovery', '', 'lab.example.test', 0)`,
		`INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES ('b', 'plaintext_transport', 'imap', 'mail.lab.test', 143)`,
		`INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES ('c', 'private_target', 'https', '127.0.0.1', 8443)`,
		`INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES ('d', 'private_target', 'imap', 'fd00::1', 993)`,
		`INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES ('e', 'plaintext_transport', 'smtp', 'bad host', 25)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	// A private server the Default policy already allows stays once.
	if _, err := db.Write().Exec(`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, created_by, updated_at, updated_by, version)
		VALUES ('default', 'Default policy', 'default policy', 1, NULL, CURRENT_TIMESTAMP, '', CURRENT_TIMESTAMP, '', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`INSERT INTO policy_values (policy_id, setting_key, value_json, locked, enforced, updated_at, updated_by)
		VALUES ('default', ?, '["https://127.0.0.1:8443"]', 0, 0, CURRENT_TIMESTAMP, '')`, ServerExceptionsPrivateKey); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateV159ToV160(db.Write()); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 160`); err != nil {
			t.Fatal(err)
		}
	}
	for key, want := range map[string]string{
		ServerExceptionsDiscoveryKey:   "lab.example.test",
		ServerExceptionsUnencryptedKey: "imap://mail.lab.test:143",
		ServerExceptionsPrivateKey:     "https://127.0.0.1:8443 imap://[fd00::1]:993",
	} {
		if got := strings.Join(defaultPolicyList(t, db, key), " "); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	var rows int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM mail_security_exceptions`).Scan(&rows); err != nil || rows != 5 {
		t.Errorf("old table rows = %d, %v; want them kept", rows, err)
	}
	if err := migrateV159ToV160(db.Write()); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 160 {
		t.Errorf("schema version = %d, %v", version, err)
	}
}

// A copy made from an older database, with its own exceptions, moves them
// when it's opened; nothing is recorded while there's nothing to move.
func TestCopiedServerExceptionsMoveWhenOpened(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	var moved int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM admin_revisions WHERE name = ?`, serverExceptionsMoved).Scan(&moved); err != nil || moved != 0 {
		t.Fatalf("a move was recorded with nothing to move: %d, %v", moved, err)
	}
	if _, err := db.Write().Exec(`INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES ('copied', 'plaintext_transport', 'smtp', 'mail.lab.test', 25)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = New(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if got := defaultPolicyList(t, db, ServerExceptionsUnencryptedKey); strings.Join(got, " ") != "smtp://mail.lab.test:25" {
		t.Errorf("copied exception after opening = %v", got)
	}
}

func TestMigrateV67ExpandsPrivateTargetExceptions(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "gofer.db")
	raw, err := openDB(dbPath)
	if err != nil {
		t.Fatalf("openDB() error = %v", err)
	}
	if _, err := raw.Exec(`
		CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP);
		INSERT INTO schema_version (version) VALUES (67);
		CREATE TABLE mail_security_exceptions (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL CHECK (kind IN ('http_discovery', 'plaintext_transport')),
			protocol TEXT NOT NULL DEFAULT '',
			host TEXT NOT NULL,
			port INTEGER NOT NULL DEFAULT 0,
			created_by TEXT NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(kind, protocol, host, port)
		);
		CREATE INDEX idx_mail_security_exceptions_lookup ON mail_security_exceptions(kind, protocol, host, port);
		INSERT INTO mail_security_exceptions (id, kind, host, created_by) VALUES ('legacy', 'http_discovery', 'lab.example.test', 'admin');`); err != nil {
		raw.Close()
		t.Fatalf("seed v67 schema: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw DB: %v", err)
	}

	db, err := New(dbPath)
	if err != nil {
		t.Fatalf("New() migration error = %v", err)
	}
	defer db.Close()
	var version int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("migrated schema version = %d, %v; want %d", version, err, CurrentSchemaVersion)
	}
	if got := defaultPolicyList(t, db, ServerExceptionsDiscoveryKey); strings.Join(got, " ") != "lab.example.test" {
		t.Fatalf("legacy exception after migrating = %v, want it in the Default policy", got)
	}
}

// Exceptions made before schema 115 survive the table rebuild, and the
// rebuilt table accepts HTTP plaintext exceptions.
func TestMigrateV115KeepsExceptionsAndAllowsHTTPPlaintext(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Write().Exec(`DROP TABLE mail_security_exceptions;
CREATE TABLE mail_security_exceptions (
	id TEXT PRIMARY KEY,
	kind TEXT NOT NULL CHECK (kind IN ('http_discovery', 'plaintext_transport', 'private_target')),
	protocol TEXT NOT NULL DEFAULT '',
	host TEXT NOT NULL CHECK (host <> ''),
	port INTEGER NOT NULL DEFAULT 0,
	created_by TEXT NOT NULL DEFAULT '',
	created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
	CHECK (
		(kind = 'http_discovery' AND protocol = '' AND port = 0)
		OR
		(kind = 'plaintext_transport' AND protocol IN ('imap', 'smtp') AND port BETWEEN 1 AND 65535)
		OR
		(kind = 'private_target' AND protocol IN ('http', 'https', 'imap', 'smtp') AND port BETWEEN 1 AND 65535)
	),
	UNIQUE(kind, protocol, host, port)
);
INSERT INTO mail_security_exceptions (id, kind, protocol, host, port, created_by) VALUES ('old-imap', 'plaintext_transport', 'imap', 'mail.lab.test', 143, 'admin');
DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(114);`); err != nil {
		t.Fatal(err)
	}
	insertHTTP := `INSERT INTO mail_security_exceptions (id, kind, protocol, host, port) VALUES ('http', 'plaintext_transport', 'http', 'jmap.lab.test', 8080)`
	if _, err := db.Write().ExecContext(ctx, insertHTTP); err == nil {
		t.Fatal("old table accepted an HTTP plaintext exception")
	}
	if err := migrateV114ToV115(db.Write()); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_security_exceptions WHERE id = 'old-imap'`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("old exception after migration = %d, %v", kept, err)
	}
	if _, err := db.Write().ExecContext(ctx, insertHTTP); err != nil {
		t.Fatalf("HTTP plaintext exception after migration: %v", err)
	}
}

func TestMailSecurityExceptionUsedBy(t *testing.T) {
	imapPlain := DiagnosticTransportAccount{IMAPHost: "mail.lab.test", IMAPPort: 143, IMAPTLSMode: "plaintext", SMTPHost: "mail.lab.test", SMTPPort: 465, SMTPTLSMode: "tls"}
	jmapPlain := DiagnosticTransportAccount{JMAPSessionURL: "http://JMAP.lab.test:8080/.well-known/jmap"}
	jmapTLS := DiagnosticTransportAccount{JMAPSessionURL: "https://jmap.lab.test/.well-known/jmap"}
	// An IMAP account on the same host and port as an HTTP exception.
	imapOnHTTPPort := DiagnosticTransportAccount{IMAPHost: "jmap.lab.test", IMAPPort: 8080, IMAPTLSMode: "tls"}
	// An IMAP account whose contacts and calendars sync over DAV.
	davPlain := DiagnosticTransportAccount{IMAPHost: "mail.lab.test", IMAPPort: 993, CardDAVURL: "http://dav.lab.test:5232/", CalDAVURL: "https://cal.lab.test/dav/"}
	plaintext := func(protocol, host string, port int) models.MailSecurityException {
		return models.MailSecurityException{Kind: models.MailSecurityExceptionPlaintextTransport, Protocol: protocol, Host: host, Port: port}
	}
	private := func(protocol, host string, port int) models.MailSecurityException {
		return models.MailSecurityException{Kind: models.MailSecurityExceptionPrivateTarget, Protocol: protocol, Host: host, Port: port}
	}
	cases := []struct {
		name    string
		item    models.MailSecurityException
		account DiagnosticTransportAccount
		want    bool
	}{
		{"plaintext IMAP", plaintext("imap", "mail.lab.test", 143), imapPlain, true},
		{"plaintext SMTP over TLS", plaintext("smtp", "mail.lab.test", 465), imapPlain, false},
		{"private SMTP over TLS", private("smtp", "mail.lab.test", 465), imapPlain, true},
		{"plaintext HTTP JMAP", plaintext("http", "jmap.lab.test", 8080), jmapPlain, true},
		{"private HTTP JMAP", private("http", "jmap.lab.test", 8080), jmapPlain, true},
		{"private HTTPS for an HTTP URL", private("https", "jmap.lab.test", 8080), jmapPlain, false},
		{"private HTTPS default port", private("https", "jmap.lab.test", 443), jmapTLS, true},
		{"plaintext HTTP for an HTTPS URL", plaintext("http", "jmap.lab.test", 443), jmapTLS, false},
		{"HTTPS target is not IMAP", private("https", "jmap.lab.test", 8080), imapOnHTTPPort, false},
		{"plaintext HTTP CardDAV", plaintext("http", "dav.lab.test", 5232), davPlain, true},
		{"private HTTPS CalDAV", private("https", "cal.lab.test", 443), davPlain, true},
		{"plaintext HTTP for an HTTPS CalDAV URL", plaintext("http", "cal.lab.test", 443), davPlain, false},
		{"HTTP discovery uses no account", models.MailSecurityException{Kind: models.MailSecurityExceptionHTTPDiscovery, Host: "jmap.lab.test"}, jmapPlain, false},
	}
	for _, tc := range cases {
		if got := MailSecurityExceptionUsedBy(tc.item, tc.account); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMailSecurityExceptionsListHTTPAccounts(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO users(id,username,username_normalized) VALUES('owner','owner','owner');
INSERT INTO accounts(id,user_id,provider,email_address,imap_host,imap_port,jmap_session_url) VALUES
 ('jmap','owner','jmap','robin@example.test','',0,'http://jmap.lab.test:8080/.well-known/jmap'),
 ('imap','owner','imap','sam@example.test','jmap.lab.test',8080,''),
 ('dav','owner','imap','lena@example.test','mail.lab.test',993,'');
INSERT INTO account_contact_sync_configs(account_id,user_id,provider,enabled,base_url) VALUES('dav','owner','carddav',1,'http://jmap.lab.test:8080/dav/');`); err != nil {
		t.Fatal(err)
	}
	accounts, err := db.TransportAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []models.MailSecurityException{
		{Kind: models.MailSecurityExceptionPlaintextTransport, Protocol: "http", Host: "jmap.lab.test", Port: 8080},
		{Kind: models.MailSecurityExceptionPrivateTarget, Protocol: "https", Host: "jmap.lab.test", Port: 8080},
	} {
		var ids []string
		for _, account := range accounts {
			if MailSecurityExceptionUsedBy(item, account) {
				ids = append(ids, account.ID)
			}
		}
		slices.Sort(ids)
		switch item.Protocol {
		case "http":
			if strings.Join(ids, ",") != "dav,jmap" {
				t.Errorf("HTTP plaintext exception accounts = %v, want the CardDAV and JMAP accounts", ids)
			}
		case "https":
			if len(ids) != 0 {
				t.Errorf("HTTPS private target accounts = %v, want none", ids)
			}
		}
	}
}
