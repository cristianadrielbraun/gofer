package storage

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The System health page adds up the snapshots of the people the collector
// reads: someone without one yet is "not checked", someone whose store
// couldn't be read since is counted (and not someone read fine after a
// failure), and administrators and people being
// deleted aren't counted at all.
func TestSummarizeUserHealth(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()

	empty, err := db.SummarizeUserHealth(ctx)
	if err != nil || empty.People != 0 || empty.OldestCollectedAt != nil {
		t.Fatalf("nobody = %+v, %v", empty, err)
	}

	for _, statement := range []string{
		`INSERT INTO users (id, username, username_normalized, user_type) VALUES ('nora', 'nora', 'nora', 'webmail')`,
		`INSERT INTO users (id, username, username_normalized, user_type) VALUES ('omar', 'omar', 'omar', 'webmail')`,
		`INSERT INTO users (id, username, username_normalized, user_type) VALUES ('pia', 'pia', 'pia', 'webmail')`,
		`INSERT INTO users (id, username, username_normalized, user_type, deletion_pending) VALUES ('quinn', 'quinn', 'quinn', 'webmail', 1)`,
		`INSERT INTO users (id, username, username_normalized, user_type, is_admin) VALUES ('root', 'root', 'root', 'management', 1)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	early := time.Date(2026, time.March, 1, 8, 0, 0, 0, time.UTC)
	late := early.Add(30 * time.Minute)
	measured := early.Add(-24 * time.Hour)
	if err := db.SaveUserHealth(ctx, []UserHealth{
		{UserID: "nora", Accounts: 3, AccountsFailing: 2, OutgoingPending: 1, OutgoingFailed: 2, MailOpsPending: 4, MailOpsFailed: 3, DBBytes: 1000, FileBytes: 5000, StorageAt: &measured, CollectedAt: &late, CollectFailedAt: &early},
		{UserID: "omar", Accounts: 1, RefusedMailboxes: 1, MailOpsPending: 1, ContactSyncErrors: 2, DBBytes: 200, CollectedAt: &early, CollectFailedAt: &late},
		{UserID: "quinn", Accounts: 9, AccountsFailing: 9, MailOpsFailed: 9, DBBytes: 9000},
	}); err != nil {
		t.Fatal(err)
	}

	summary, err := db.SummarizeUserHealth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := UserHealthSummary{People: 3, NotChecked: 1, CollectFailing: 1, Accounts: 4, AccountsFailing: 2, PeopleFailing: 1,
		RefusedMailboxes: 1, OutgoingPending: 1, OutgoingFailed: 2, PeopleOutgoingFailing: 1,
		MailOpsPending: 5, MailOpsFailed: 3, PeopleMailOpsFailing: 1,
		ContactSyncErrors: 2, PeopleContactsFailing: 1, DBBytes: 1200, FileBytes: 5000}
	got := summary
	got.OldestCollectedAt, got.OldestStorageAt = nil, nil
	if got != want {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
	if summary.OldestCollectedAt == nil || !summary.OldestCollectedAt.Equal(early) || summary.OldestStorageAt == nil || !summary.OldestStorageAt.Equal(measured) {
		t.Fatalf("oldest snapshot %v, oldest measurement %v", summary.OldestCollectedAt, summary.OldestStorageAt)
	}
}

// A database's size counts its write-ahead log; a missing file is nothing.
func TestDatabaseFileBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "people.db")
	if got := DatabaseFileBytes(path); got != 0 {
		t.Fatalf("missing database = %d bytes", got)
	}
	for file, size := range map[string]int{path: 4096, path + "-wal": 512, path + "-shm": 32768} {
		if err := os.WriteFile(file, make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := DatabaseFileBytes(path); got != 4608 {
		t.Fatalf("database with its log = %d bytes, want 4608", got)
	}
}

// The people whose mail operations need a look come most affected first,
// failed operations and unsent mail together, up to the limit, with how
// many there are in all; people the collector doesn't read are left out.
func TestListUserHealthPeople(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	for _, statement := range []string{
		`INSERT INTO users (id, username, username_normalized, user_type) VALUES ('ana', 'Ana', 'ana', 'webmail')`,
		`INSERT INTO users (id, username, username_normalized, user_type) VALUES ('ben', 'Ben', 'ben', 'webmail')`,
		`INSERT INTO users (id, username, username_normalized, user_type) VALUES ('cleo', 'Cleo', 'cleo', 'webmail')`,
		`INSERT INTO users (id, username, username_normalized, user_type) VALUES ('dev', 'Dev', 'dev', 'webmail')`,
		`INSERT INTO users (id, username, username_normalized, user_type, deletion_pending) VALUES ('eli', 'Eli', 'eli', 'webmail', 1)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SaveUserHealth(ctx, []UserHealth{
		{UserID: "ana", MailOpsFailed: 1, MailOpsPending: 7},
		{UserID: "ben", MailOpsFailed: 2, OutgoingFailed: 3},
		{UserID: "cleo", OutgoingFailed: 1, ContactSyncErrors: 1},
		{UserID: "dev", MailOpsPending: 4, ContactSyncErrors: 2},
		{UserID: "eli", MailOpsFailed: 50},
	}); err != nil {
		t.Fatal(err)
	}
	people, total, err := db.ListUserHealthPeople(ctx, UserHealthNeedMailOps, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []UserHealthPerson{{UserID: "ben", Username: "Ben", MailOpsFailed: 2, OutgoingFailed: 3}, {UserID: "ana", Username: "Ana", MailOpsFailed: 1}}
	if total != 3 || len(people) != 2 || people[0] != want[0] || people[1] != want[1] {
		t.Fatalf("people = %+v of %d, want %+v of 3", people, total, want)
	}
	contacts, total, err := db.ListUserHealthPeople(ctx, UserHealthNeedContacts, 5)
	if err != nil {
		t.Fatal(err)
	}
	wantContacts := []UserHealthPerson{{UserID: "dev", Username: "Dev", ContactSyncErrors: 2}, {UserID: "cleo", Username: "Cleo", OutgoingFailed: 1, ContactSyncErrors: 1}}
	if total != 2 || len(contacts) != 2 || contacts[0] != wantContacts[0] || contacts[1] != wantContacts[1] {
		t.Fatalf("people with contact errors = %+v of %d, want %+v", contacts, total, wantContacts)
	}
	if _, _, err := db.ListUserHealthPeople(ctx, "anything", 2); err == nil {
		t.Fatal("an unknown need lists people")
	}
}
