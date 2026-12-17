package storage

import (
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestAccountBackgroundSyncQueriesAndLocalSubscriptions(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "bg_sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO users(id, username, username_normalized) VALUES ('owner', 'owner', 'owner');
		INSERT INTO accounts(id, user_id, provider, email_address, display_name, sort_order, background_sync_enabled) VALUES
			('acc_imap', 'owner', 'imap', 'imap@example.test', 'IMAP', 0, 1),
			('acc_gmail', 'owner', 'gmail', 'gmail@example.test', 'Gmail', 1, 1),
			('acc_local', 'owner', 'local', 'local@gofer.local', 'Local folders', 2, 0);
		INSERT INTO calendar_sources(id, user_id, account_id, provider, remote_id, name, is_selected, refresh_minutes) VALUES
			('cal_imap', 'owner', 'acc_imap', 'caldav', 'remote_imap', 'Work Calendar', 1, 0),
			('cal_ics', 'owner', 'acc_local', 'ics', 'https://calendar.example.test/team.ics', 'Team ICS', 1, 30);
	`); err != nil {
		t.Fatal(err)
	}

	// Local folders cannot have background sync paused, and BackgroundSyncEnabled
	// always keeps Local folders enabled so independent ICS subscriptions refresh.
	if err := db.SetAccountBackgroundSyncEnabled(ctx, "owner", "acc_local", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("SetAccountBackgroundSyncEnabled(local) = %v, want sql.ErrNoRows", err)
	}
	if enabled, err := db.BackgroundSyncEnabled(ctx, "acc_local"); err != nil || !enabled {
		t.Fatalf("BackgroundSyncEnabled(local) = %t, %v; want true, nil", enabled, err)
	}

	if err := db.SetAccountBackgroundSyncEnabled(ctx, "owner", "acc_imap", false); err != nil {
		t.Fatalf("SetAccountBackgroundSyncEnabled(acc_imap, false) = %v", err)
	}
	if enabled, err := db.BackgroundSyncEnabled(ctx, "acc_imap"); err != nil || enabled {
		t.Fatalf("BackgroundSyncEnabled(acc_imap) = %t, %v; want false, nil", enabled, err)
	}
	if enabled, err := db.BackgroundSyncEnabled(ctx, "acc_gmail"); err != nil || !enabled {
		t.Fatalf("BackgroundSyncEnabled(acc_gmail) = %t, %v; want true, nil", enabled, err)
	}

	bgIDs, err := db.GetBackgroundEmailSyncAccountIDs(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(bgIDs, []string{"acc_gmail"}) {
		t.Fatalf("GetBackgroundEmailSyncAccountIDs = %v, want [acc_gmail]", bgIDs)
	}
	allOwnerIDs, err := db.GetEmailSyncAccountIDs(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(allOwnerIDs, []string{"acc_gmail", "acc_imap"}) {
		t.Fatalf("GetEmailSyncAccountIDs = %v, want [acc_gmail acc_imap]", allOwnerIDs)
	}
	gmailBgIDs, err := db.GetProviderBackgroundEmailSyncAccountIDs(ctx, "owner", "gmail")
	if err != nil || !slices.Equal(gmailBgIDs, []string{"acc_gmail"}) {
		t.Fatalf("GetProviderBackgroundEmailSyncAccountIDs(gmail) = %v, %v; want [acc_gmail]", gmailBgIDs, err)
	}

	// Instance background calendar sources skip paused connected accounts while
	// keeping independent ICS calendar subscriptions on Local folders.
	uiCals, err := db.ListSelectedCalendarSources(ctx, "owner")
	if err != nil || len(uiCals) != 2 {
		t.Fatalf("ListSelectedCalendarSources = %d, %v; want 2", len(uiCals), err)
	}
	bgCals, err := db.ListInstanceCalendarSyncSources(ctx)
	if err != nil || len(bgCals) != 1 || bgCals[0].ID != "cal_ics" {
		t.Fatalf("ListInstanceCalendarSyncSources = %+v, %v; want only cal_ics", bgCals, err)
	}
}

func TestMigrateV167ToV168Idempotent(t *testing.T) {
	raw, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "v167.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()

	if _, err := raw.Exec(`
		CREATE TABLE schema_version (version INTEGER PRIMARY KEY);
		INSERT INTO schema_version (version) VALUES (167);
		CREATE TABLE users (id TEXT PRIMARY KEY);
		CREATE TABLE accounts (
			id TEXT PRIMARY KEY,
			user_id TEXT REFERENCES users(id),
			provider TEXT NOT NULL,
			email_address TEXT NOT NULL,
			display_name TEXT NOT NULL
		);
		INSERT INTO users (id) VALUES ('u1');
		INSERT INTO accounts (id, user_id, provider, email_address, display_name)
		VALUES ('a1', 'u1', 'imap', 'alex@example.com', 'Alex');
	`); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := migrateV167ToV168(raw); err != nil {
			t.Fatalf("migrateV167ToV168 error = %v", err)
		}
	}

	var version, bgEnabled int
	if err := raw.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 168 {
		t.Fatalf("version = %d, want 168", version)
	}
	if err := raw.QueryRow(`SELECT background_sync_enabled FROM accounts WHERE id = 'a1'`).Scan(&bgEnabled); err != nil {
		t.Fatal(err)
	}
	if bgEnabled != 1 {
		t.Fatalf("background_sync_enabled = %d, want 1", bgEnabled)
	}
}

func TestAccountRoutingParksPausedBackgroundSchedulesAndFencesRevisions(t *testing.T) {
	_, _, r := newAccountRoutingTest(t, 1)
	account := createRoutingTestAccount(t, r, "alice")
	now := time.Now()
	far := now.Add(365 * 24 * time.Hour)

	rev, err := r.PollRevision(t.Context(), "alice", account.AccountID)
	if err != nil {
		t.Fatalf("PollRevision = %d, %v", rev, err)
	}
	if err := r.ParkAccountPolling(t.Context(), "alice", account.AccountID, far); err != nil {
		t.Fatalf("ParkAccountPolling = %v", err)
	}
	if ok, err := r.DeferAccountPoll(t.Context(), "alice", account.AccountID, rev, now.Add(5*time.Minute)); err != nil || ok {
		t.Fatalf("stale DeferAccountPoll after ParkAccountPolling = %v, %v; want false, nil", ok, err)
	}

	if err := r.ParkActivePolling(t.Context(), "alice", account.AccountID, now, far); err != nil {
		t.Fatalf("ParkActivePolling = %v", err)
	}
	activeDue, err := r.ListActivePollAccounts(t.Context(), []ActivePollOwner{{UserID: "alice", Since: now.Add(10 * time.Minute)}}, "", now.Add(10*time.Minute), 16)
	if err != nil || len(activeDue) != 0 {
		t.Fatalf("ListActivePollAccounts while parked = %+v, %v; want none", activeDue, err)
	}

	for _, svc := range []ScheduledAccountService{ScheduledContacts, ScheduledCalendar} {
		svcRev, svcReserved, err := r.ReserveServiceAccount(t.Context(), "alice", account.AccountID, svc, now, now.Add(time.Minute), false)
		if err != nil || !svcReserved {
			t.Fatalf("ReserveServiceAccount(%s) = %d, %v, %v", svc, svcRev, svcReserved, err)
		}
		if err := r.ParkServiceAccount(t.Context(), "alice", account.AccountID, svc, far); err != nil {
			t.Fatalf("ParkServiceAccount(%s) = %v", svc, err)
		}
		if ok, err := r.CompleteServiceAccount(t.Context(), "alice", account.AccountID, svc, svcRev, now.Add(5*time.Minute)); err != nil || ok {
			t.Fatalf("stale CompleteServiceAccount(%s) after park = %v, %v; want false, nil", svc, ok, err)
		}
		due, err := r.ListDueServiceAccounts(t.Context(), svc, "", now.Add(48*time.Hour), 16, false)
		if err != nil || len(due) != 0 {
			t.Fatalf("ListDueServiceAccounts(%s) while parked = %+v, %v; want none", svc, due, err)
		}
	}
}
