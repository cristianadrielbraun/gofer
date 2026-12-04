package handler

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The health collector keeps a row per person from their own store:
// missing rows first, then rows older than the interval, and people marked
// to refresh at once. Files are measured once a day, or when the accounts
// change, and a store that can't be read keeps its row as it was.
func TestHealthCollectorKeepsARowPerPerson(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	ctx := t.Context()
	now := time.Date(2026, time.March, 2, 9, 0, 0, 0, time.UTC)
	f.admin.health.now = func() time.Time { return now }
	collect := func() (int, map[string]storage.UserHealth) {
		t.Helper()
		done, err := f.admin.collectDueHealth(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := f.system.ListUserHealth(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return done, rows
	}
	people, err := f.system.ListAdminWebmailUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}

	done, rows := collect()
	if done != len(people) || len(rows) != len(people) {
		t.Fatalf("first fill checked %d people, %d rows, want %d", done, len(rows), len(people))
	}
	alice := rows["alice"]
	if alice.Accounts != 1 || alice.AccountsFailing != 0 || alice.MailOpsPending+alice.MailOpsFailed != 1 ||
		alice.DBBytes == 0 || alice.FileBytes == 0 || alice.StorageAt == nil || alice.CollectedAt == nil || !alice.CollectedAt.Equal(now) {
		t.Fatalf("Alice's row = %+v", alice)
	}
	if unused := rows["unused"]; unused.Accounts != 0 || unused.DBBytes != 0 || unused.CollectedAt == nil {
		t.Fatalf("a person without a store = %+v", unused)
	}

	// Her account starts failing and a file is added: nothing is due yet.
	if err := f.h.withUserDB(ctx, "alice", func(db *storage.DB) error {
		_, err := db.Write().Exec(`UPDATE accounts SET email_sync_enabled = 1, email_sync_error = 'The server refused the password' WHERE id = ?`, f.accounts["alice"].ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(f.h.blobStore.AccountDir(f.accounts["alice"].ID), "extra.bin")
	if err := os.WriteFile(extra, make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if done, rows := collect(); done != 0 || rows["alice"].AccountsFailing != 0 {
		t.Fatalf("with nothing due: checked %d, Alice failing %d", done, rows["alice"].AccountsFailing)
	}
	// Marked, her row is read again at once, and her files aren't measured
	// again the same day.
	f.admin.markHealthStale("alice")
	if done, rows := collect(); done != 1 || rows["alice"].AccountsFailing != 1 || rows["alice"].FileBytes != alice.FileBytes {
		t.Fatalf("marked: checked %d, Alice = %+v", done, rows["alice"])
	}
	// After the interval everyone is read again; after a day her files
	// are measured again.
	now = now.Add(healthInterval)
	if done, _ := collect(); done != len(people) {
		t.Fatalf("after the interval checked %d, want %d", done, len(people))
	}
	now = now.Add(healthStorageInterval)
	if _, rows := collect(); rows["alice"].FileBytes != alice.FileBytes+4096 {
		t.Fatalf("a day later her files = %d, want %d", rows["alice"].FileBytes, alice.FileBytes+4096)
	}

	// Mailboxes the allowed mail lists refuse are counted.
	if _, err := f.system.Write().Exec(`UPDATE sessions SET step_up_at=CURRENT_TIMESTAMP,step_up_method='totp' WHERE user_id='administrator'`); err != nil {
		t.Fatal(err)
	}
	current, err := policy.Get(ctx, f.system.Read(), policy.DefaultID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.manager.SetPolicyValues(ctx, auth.SetPolicyValuesOptions{
		ActorUserID: "administrator", ActorSessionID: f.session.ID, PolicyID: policy.DefaultID, Version: current.Version,
		Changes: []policy.ValueChange{{Key: policy.MailAllowedServers.Key, JSON: json.RawMessage(`["imap.allowed.example"]`)}},
		Impact:  auth.PolicyImpactChoice{Confirmed: true},
	}); err != nil {
		t.Fatal(err)
	}
	f.admin.markHealthStale("alice")
	if _, rows := collect(); rows["alice"].RefusedMailboxes != 1 {
		t.Fatalf("refused mailboxes = %d, want 1", rows["alice"].RefusedMailboxes)
	}

	// A store that can't be read keeps its row, marked with when.
	before := rows["alice"]
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	failed := f.admin.collectHealth(canceled, before, now)
	if failed.CollectFailedAt == nil || !failed.CollectFailedAt.Equal(now) || failed.Accounts != before.Accounts || failed.FileBytes != before.FileBytes {
		t.Fatalf("a failed read = %+v, want %+v marked", failed, before)
	}
}
