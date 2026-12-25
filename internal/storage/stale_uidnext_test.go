package storage

import (
	"testing"
)

// An account's server is remembered once caught with a stale UIDNEXT, and
// only that account's.
func TestStaleUIDNextIsKeptPerAccount(t *testing.T) {
	db := newFolderThreadTestDB(t)
	ctx := t.Context()
	if caught, err := db.HasStaleUIDNext(ctx, "acct"); err != nil || caught {
		t.Fatalf("before anything was caught: %v, %v", caught, err)
	}
	for range 2 {
		if err := db.MarkStaleUIDNext(ctx, "acct"); err != nil {
			t.Fatal(err)
		}
	}
	if caught, err := db.HasStaleUIDNext(ctx, "acct"); err != nil || !caught {
		t.Fatalf("after it was caught: %v, %v", caught, err)
	}
	if err := db.MarkStaleUIDNext(ctx, "no-such-account"); err != nil {
		t.Fatal(err)
	}
	if caught, err := db.HasStaleUIDNext(ctx, "no-such-account"); err != nil || caught {
		t.Fatalf("unknown account: %v, %v", caught, err)
	}
}

func TestStaleUIDNextMigrationAddsTheEmptyTableOnce(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `DROP TABLE account_stale_uidnext;
		DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(165)`)
	for range 2 {
		if err := migrateV165ToV166(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	var version, rows int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 166 {
		t.Fatalf("upgraded schema = %d (%v), want 166", version, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM account_stale_uidnext`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("stale UIDNEXT accounts = %d (%v), want an empty table", rows, err)
	}
	if err := db.MarkStaleUIDNext(t.Context(), "alice-mail"); err != nil {
		t.Fatal(err)
	}
	if caught, err := db.HasStaleUIDNext(t.Context(), "alice-mail"); err != nil || !caught {
		t.Fatalf("after migrating: %v, %v", caught, err)
	}
}
