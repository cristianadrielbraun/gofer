package storage

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// An owner sets how much of their own accounts is kept, never of someone
// else's and never of Local folders, whose mail is only on disk anyway. Only
// the offered levels are taken.
func TestAccountKeepContent(t *testing.T) {
	db := newFolderThreadTestDB(t)
	ctx := t.Context()
	for _, query := range []string{
		`INSERT INTO users(id, username, username_normalized) VALUES ('other', 'other', 'other')`,
		`INSERT INTO accounts(id, user_id, provider, email_address) VALUES ('local', 'reader', 'local', 'local@gofer.local')`,
	} {
		if _, err := db.Write().ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := db.AccountKeepContent(ctx, "reader", "acct"); err != nil || got != models.KeepContentWhenOpened {
		t.Fatalf("new account keeps %q (%v), want when opened", got, err)
	}
	for _, level := range []models.KeepContent{models.KeepContentDays(90), models.KeepContentAll, models.KeepContentWhenOpened} {
		if err := db.SetAccountKeepContentGuarded(ctx, "reader", "acct", level, nil); err != nil {
			t.Fatalf("set %q: %v", level, err)
		}
		if got, err := db.AccountKeepContent(ctx, "reader", "acct"); err != nil || got != level {
			t.Fatalf("after setting %q: %q (%v)", level, got, err)
		}
	}
	for _, level := range []models.KeepContent{"days:7", "days:", "everything"} {
		if err := db.SetAccountKeepContentGuarded(ctx, "reader", "acct", level, nil); !errors.Is(err, ErrKeepContentInvalid) {
			t.Errorf("level %q: %v, want ErrKeepContentInvalid", level, err)
		}
	}
	if err := db.SetAccountKeepContentGuarded(ctx, "other", "acct", models.KeepContentAll, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another owner's account: %v, want sql.ErrNoRows", err)
	}
	if _, err := db.AccountKeepContent(ctx, "other", "acct"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read by another owner: %v, want sql.ErrNoRows", err)
	}
	if err := db.SetAccountKeepContentGuarded(ctx, "reader", "local", models.KeepContentAll, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Local folders: %v, want sql.ErrNoRows", err)
	}
	// A value written by hand or by a newer Gofer keeps mail as before.
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET keep_content = 'days:7' WHERE id = 'acct'`); err != nil {
		t.Fatal(err)
	}
	if got, err := db.AccountKeepContent(ctx, "reader", "acct"); err != nil || got != models.KeepContentWhenOpened {
		t.Fatalf("unknown stored level read as %q (%v), want when opened", got, err)
	}
}

func TestFolderKeepContent(t *testing.T) {
	db := newFolderThreadTestDB(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO users(id, username, username_normalized) VALUES ('other', 'other', 'other')`); err != nil {
		t.Fatal(err)
	}
	if got, err := db.FolderKeepContent(ctx, "reader", "box-trash"); err != nil || got != models.FolderKeepContentAccount {
		t.Fatalf("new folder: %q (%v), want following the account", got, err)
	}
	if err := db.SetFolderKeepContent(ctx, "reader", "box-trash", models.FolderKeepContentOn); err != nil {
		t.Fatal(err)
	}
	if got, err := db.FolderKeepContent(ctx, "reader", "box-trash"); err != nil || got != models.FolderKeepContentOn {
		t.Fatalf("after switching on: %q (%v)", got, err)
	}
	if err := db.SetFolderKeepContent(ctx, "reader", "box-inbox", "sometimes"); !errors.Is(err, ErrKeepContentInvalid) {
		t.Fatalf("unknown choice: %v, want ErrKeepContentInvalid", err)
	}
	if err := db.SetFolderKeepContent(ctx, "other", "box-inbox", models.FolderKeepContentOff); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another owner's folder: %v, want sql.ErrNoRows", err)
	}
	if _, err := db.FolderKeepContent(ctx, "other", "box-inbox"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("read by another owner: %v, want sql.ErrNoRows", err)
	}
}

// Upgrading leaves every account and folder keeping mail as before, and can
// run twice.
func TestKeptContentMigrationKeepsMailAsBefore(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `DROP TABLE kept_content_failures;
		ALTER TABLE accounts DROP COLUMN keep_content; ALTER TABLE folders DROP COLUMN keep_content;
		DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(167)`)
	migrationFixtureSQL(t, db, `INSERT INTO folders(id, account_id, remote_id, name, role) VALUES ('alice-inbox', 'alice-mail', 'INBOX', 'Inbox', 'inbox')`)
	for range 2 {
		if err := migrateV167ToV168(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	var version, failures int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 168 {
		t.Fatalf("upgraded schema = %d (%v), want 168", version, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM kept_content_failures`).Scan(&failures); err != nil || failures != 0 {
		t.Fatalf("failures = %d (%v), want an empty table", failures, err)
	}
	if got, err := db.AccountKeepContent(t.Context(), "alice", "alice-mail"); err != nil || got != models.KeepContentWhenOpened {
		t.Fatalf("upgraded account keeps %q (%v), want when opened", got, err)
	}
	if got, err := db.FolderKeepContent(t.Context(), "alice", "alice-inbox"); err != nil || got != models.FolderKeepContentAccount {
		t.Fatalf("upgraded folder: %q (%v), want following the account", got, err)
	}
	if err := db.SetAccountKeepContentGuarded(t.Context(), "alice", "alice-mail", models.KeepContentDays(30), nil); err != nil {
		t.Fatal(err)
	}
}

// A database from before accounts existed only gets its version.
func TestKeptContentMigrationWithoutMailTables(t *testing.T) {
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO schema_version (version) VALUES (167)`,
	} {
		if _, err := raw.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV167ToV168(raw); err != nil {
		t.Fatal(err)
	}
	var version, tables int
	if err := raw.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 168 {
		t.Fatalf("upgraded schema = %d (%v), want 168", version, err)
	}
	if err := raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'kept_content_failures'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("failures table created without accounts: %d (%v)", tables, err)
	}
}
