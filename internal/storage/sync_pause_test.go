package storage

import (
	"database/sql"
	"errors"
	"maps"
	"testing"
)

func TestMigrateV172ToV173AddsPausedSync(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `ALTER TABLE accounts DROP COLUMN sync_paused; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(172)`)
	if err := migrateV172ToV173(db.Write()); err != nil {
		t.Fatal(err)
	}
	var version, accounts, paused int
	read := func() {
		t.Helper()
		if err := db.Read().QueryRow(`SELECT (SELECT MAX(version) FROM schema_version), COUNT(*), SUM(sync_paused) FROM accounts`).Scan(&version, &accounts, &paused); err != nil {
			t.Fatal(err)
		}
	}
	if read(); version != 173 || accounts == 0 || paused != 0 {
		t.Fatalf("upgraded: version %d, %d accounts, %d paused", version, accounts, paused)
	}
	// Running it again on what it made keeps a choice made since.
	migrationFixtureSQL(t, db, `UPDATE accounts SET sync_paused = 1 WHERE id = 'alice-mail'`)
	migrationFixtureSQL(t, db, `DELETE FROM schema_version WHERE version = 173`)
	for range 2 {
		if err := migrateV172ToV173(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	if read(); version != 173 || paused != 1 {
		t.Fatalf("run again: version %d, %d paused", version, paused)
	}

	// A database without accounts only gets its version.
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO schema_version (version) VALUES (172)`,
	} {
		if _, err := raw.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV172ToV173(raw); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 173 {
		t.Fatalf("version without accounts = %d, %v", version, err)
	}
}

func TestPausingAnAccountsSync(t *testing.T) {
	db := sharedMigrationFixture(t)
	ctx := t.Context()
	check := func(want bool) {
		t.Helper()
		paused, err := db.AccountSyncPaused(ctx, "alice-mail")
		if err != nil || paused != want {
			t.Fatalf("paused = %t, %v; want %t", paused, err, want)
		}
		wanted := map[string]bool{}
		if want {
			wanted["alice-mail"] = true
		}
		if ids, err := db.PausedAccountIDs(ctx, "alice"); err != nil || !maps.Equal(ids, wanted) {
			t.Fatalf("paused accounts = %v, %v; want %v", ids, err, wanted)
		}
		if ids, err := db.PausedAccountIDs(ctx, "bob"); err != nil || len(ids) != 0 {
			t.Fatalf("someone else's paused accounts = %v, %v", ids, err)
		}
		accounts, err := db.GetAccounts(ctx, "alice")
		if err != nil {
			t.Fatal(err)
		}
		for _, account := range accounts {
			if account.SyncPaused != (want && account.ID == "alice-mail") {
				t.Fatalf("account %s paused = %t", account.ID, account.SyncPaused)
			}
		}
	}
	check(false)
	if err := db.SetAccountSyncPausedGuarded(ctx, "alice", "alice-mail", true, nil); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := db.SetAccountSyncPausedGuarded(ctx, "alice", "alice-mail", false, nil); err != nil {
		t.Fatal(err)
	}
	check(false)

	// Someone else's account, one that is unknown or being deleted, and Local
	// folders can't be paused.
	migrationFixtureSQL(t, db, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('alice-local', 'alice', 'local', '')`)
	for _, id := range []string{"bob-mail", "unknown", "alice-local"} {
		if err := db.SetAccountSyncPausedGuarded(ctx, "alice", id, true, nil); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("pausing %s = %v", id, err)
		}
	}
	migrationFixtureSQL(t, db, `UPDATE accounts SET is_deleting = 1 WHERE id = 'alice-mail'`)
	if err := db.SetAccountSyncPausedGuarded(ctx, "alice", "alice-mail", true, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("pausing an account being deleted = %v", err)
	}
	if _, err := db.AccountSyncPaused(ctx, "unknown"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("an unknown account = %v", err)
	}
	refused := errors.New("refused")
	if err := db.SetAccountSyncPausedGuarded(ctx, "bob", "bob-mail", true, func(*sql.Tx) error { return refused }); !errors.Is(err, refused) {
		t.Fatalf("a refusing guard = %v", err)
	}
	if paused, err := db.AccountSyncPaused(ctx, "bob-mail"); err != nil || paused {
		t.Fatalf("paused against its guard = %t, %v", paused, err)
	}
}
