package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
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

// People are marked to refresh when something changes what their row
// shows: an account's sync starts or stops failing, mail couldn't be sent,
// the allowed mail lists refuse or let in one of their mailboxes, or an
// account is added or removed. Syncs that go on as before, and mail that
// was sent, mark no one.
func TestHealthEventsMarkWhoseMailChanged(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer f.admin.WaitHealthCollector()
	defer cancel()
	marked := func() []string {
		t.Helper()
		state := &f.admin.health
		state.mu.Lock()
		defer state.mu.Unlock()
		var owners []string
		for owner := range state.stale {
			owners = append(owners, owner)
		}
		sort.Strings(owners)
		state.stale = nil
		return owners
	}
	expect := func(step string, want ...string) {
		t.Helper()
		if got := marked(); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s marked %v, want %v", step, got, want)
		}
	}
	alice, bob := f.accounts["alice"].ID, f.accounts["bob"].ID
	status := func(owner, account, value string) mail.Event {
		return mail.Event{Type: mail.EventAccountSyncStatus, UserID: owner, AccountID: account, Payload: map[string]any{"status": value}}
	}

	// Through the events the sync and the senders publish.
	f.admin.watchHealthEvents(ctx)
	f.admin.syncer.Events().Publish(status("alice", alice, "error"))
	deadline := time.Now().Add(5 * time.Second)
	for {
		state := &f.admin.health
		state.mu.Lock()
		done := state.stale["alice"]
		state.mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	expect("a published sync failure", "alice")

	for _, step := range []struct {
		name  string
		event mail.Event
		want  []string
	}{
		{"the same failure again", status("alice", alice, "error"), nil},
		{"the sync working again", status("alice", alice, "ok"), []string{"alice"}},
		{"a sync that goes on working", status("alice", alice, "ok"), nil},
		{"a first sync that works", status("bob", bob, "ok"), nil},
		{"a sync progress report", mail.Event{Type: mail.EventAccountSyncStatus, UserID: "bob", AccountID: bob, Payload: map[string]any{"current": 3}}, nil},
		{"a failure naming only the account", status("", bob, "error"), []string{"bob"}},
		{"mail sent", mail.Event{Type: mail.EventSendResult, AccountID: bob, Status: storage.OutgoingSendSent}, nil},
		{"a send to try again", mail.Event{Type: mail.EventSendResult, UserID: "bob", AccountID: bob, Status: "retrying"}, nil},
		{"mail that couldn't be sent", mail.Event{Type: mail.EventSendResult, AccountID: alice, Status: storage.OutgoingSendFailed}, []string{"alice"}},
		{"mail that may not have been sent", mail.Event{Type: mail.EventSendResult, UserID: "bob", AccountID: bob, Status: storage.OutgoingSendAmbiguous}, []string{"bob"}},
		{"an account Gofer has no record of", status("", "unknown-account", "error"), nil},
	} {
		f.admin.healthEvent(ctx, step.event)
		expect(step.name, step.want...)
	}

	// Refused mailboxes: only the people whose refusals changed.
	refusal := func(owner, account string) mailAllowlistRefusal {
		r := mailAllowlistRefusal{owner: owner}
		r.ID = account
		return r
	}
	f.admin.markRefusalChanges([]mailAllowlistRefusal{refusal("alice", alice)}, []mailAllowlistRefusal{refusal("alice", alice), refusal("bob", bob)})
	expect("bob's mailbox refused", "bob")
	f.admin.markRefusalChanges([]mailAllowlistRefusal{refusal("alice", alice), refusal("bob", bob)}, []mailAllowlistRefusal{refusal("bob", bob)})
	expect("alice's mailbox let in again", "alice")

	// An account added or removed, from the handler of people's own stores.
	f.h.healthMark = f.admin.markHealthStale
	f.h.healthAccountChanged(ctx, bob)
	expect("bob's account added", "bob")
	f.h.healthChanged("alice")
	expect("alice's account removed", "alice")
}

// A fill longer than one batch, such as the first after an upgrade, shows
// on the Jobs page with its progress, and leaves it when it finishes
// cleanly. A short one isn't listed.
func TestHealthFillShowsOnTheJobsPage(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	ctx := t.Context()
	var published []models.AdminJob
	f.admin.jobs = newAdminJobs(func(job models.AdminJob) { published = append(published, job) })
	if _, err := f.admin.collectDueHealth(ctx, false); err != nil {
		t.Fatal(err)
	}
	if len(published) != 0 {
		t.Fatalf("a short fill was listed: %+v", published)
	}
	now := time.Now().UTC()
	for i := range healthBatch + 10 {
		id := fmt.Sprintf("crowd-%03d", i)
		if _, err := f.system.Write().Exec(`INSERT INTO users (id, username, username_normalized, name, status, auth_version, user_type, is_admin, created_at, updated_at)
			VALUES (?, ?, ?, '', 'active', 1, 'webmail', 0, ?, ?)`, id, id, id, now, now); err != nil {
			t.Fatal(err)
		}
	}
	done, err := f.admin.collectDueHealth(ctx, false)
	if err != nil || done != healthBatch+10 {
		t.Fatalf("fill = %d, %v", done, err)
	}
	var progress []int
	for i, job := range published {
		// The total follows the first event at once.
		if job.Kind != models.AdminJobHealthCheck || (i > 0 && job.Total != done) {
			t.Fatalf("published %+v", job)
		}
		progress = append(progress, job.Done)
	}
	last := published[len(published)-1]
	if last.State != models.AdminJobDone || !slices.Contains(progress, healthBatch) || last.Done != done {
		t.Fatalf("the fill's job went %v, ending %+v", progress, last)
	}
	if listed := f.admin.jobs.list(); len(listed) != 0 {
		t.Fatalf("a clean fill stayed listed: %+v", listed)
	}

	// Ended by shutdown, or by an error, it stays listed and says which.
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	shutdown := f.admin.jobs.start(models.AdminJobHealthCheck, "", "", "", nil, true)
	f.admin.jobs.finishBackground(stopped, shutdown, context.Canceled)
	broken := f.admin.jobs.start(models.AdminJobHealthCheck, "", "", "", nil, true)
	f.admin.jobs.finishBackground(ctx, broken, errors.New("database is locked"))
	if got, _ := f.admin.jobs.get(shutdown); got.State != models.AdminJobStopped {
		t.Errorf("a fill ended by shutdown = %+v", got)
	}
	if got, _ := f.admin.jobs.get(broken); got.State != models.AdminJobFailed || got.Error != "database is locked" {
		t.Errorf("a fill ended by an error = %+v", got)
	}
}
