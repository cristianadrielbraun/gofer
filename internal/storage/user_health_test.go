package storage

import (
	"path/filepath"
	"testing"
	"time"
)

// Schema 158 adds the health snapshots, empty, and running it again keeps
// what's there. A person's row goes with them.
func TestMigrateV157ToV158AddsHealthSnapshots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`DROP TABLE user_health`,
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (157)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var version, rows int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != CurrentSchemaVersion {
		t.Fatalf("schema version = %d, %v", version, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM user_health`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows after the migration = %d, %v", rows, err)
	}
	if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized, user_type) VALUES ('nora', 'nora', 'nora', 'webmail')`); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveUserHealth(t.Context(), []UserHealth{{UserID: "nora", Accounts: 3}}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{`DELETE FROM schema_version`, `INSERT INTO schema_version (version) VALUES (157)`} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV157ToV158(db.Write()); err != nil {
		t.Fatal(err)
	}
	snapshots, err := db.ListUserHealth(t.Context())
	if err != nil || snapshots["nora"].Accounts != 3 {
		t.Fatalf("after a second run = %+v, %v", snapshots, err)
	}
	if _, err := db.Write().Exec(`DELETE FROM users WHERE id = 'nora'`); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM user_health`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows after the person is deleted = %d, %v", rows, err)
	}
}

// A person's health counts their mail accounts, not Local folders, their
// latest sync, mail waiting to be sent or that couldn't be, and address
// books and calendars that fail to sync. A snapshot is saved and read back
// as it was, and one for someone deleted meanwhile is skipped.
func TestUserHealthCountsWhatsWrongWithSomeonesMail(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	synced := time.Date(2026, time.March, 1, 8, 30, 0, 0, time.UTC)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users (id, username, username_normalized, user_type) VALUES ('nora', 'nora', 'nora', 'webmail')`, nil},
		{`INSERT INTO accounts (id, user_id, provider, email_address, imap_host, email_sync_enabled, email_sync_error) VALUES ('work', 'nora', 'imap', 'nora@example.com', 'imap.example.com', 1, 'The server refused the password')`, nil},
		{`INSERT INTO accounts (id, user_id, provider, email_address, imap_host, email_sync_enabled, email_sync_error) VALUES ('paused', 'nora', 'imap', 'nora@example.org', 'imap.example.org', 0, 'Paused with an old error')`, nil},
		{`INSERT INTO accounts (id, user_id, provider, email_address) VALUES (?, 'nora', 'local', '')`, []any{LocalFoldersAccountID("nora")}},
		{`INSERT INTO folders (id, account_id, remote_id, name, last_incremental_sync_at) VALUES ('work-inbox', 'work', 'INBOX', 'Inbox', ?)`, []any{synced}},
		{`INSERT INTO folders (id, account_id, remote_id, name, last_full_sync_at) VALUES ('work-sent', 'work', 'Sent', 'Sent', ?)`, []any{synced.Add(-time.Hour)}},
		{`INSERT INTO outgoing_sends (id, account_id, transport, envelope_from, send_after, status) VALUES ('waiting', 'work', 'smtp', 'nora@example.com', CURRENT_TIMESTAMP, 'pending')`, nil},
		{`INSERT INTO outgoing_sends (id, account_id, transport, envelope_from, send_after, status) VALUES ('refused', 'work', 'smtp', 'nora@example.com', CURRENT_TIMESTAMP, 'failed')`, nil},
		{`INSERT INTO outgoing_sends (id, account_id, transport, envelope_from, send_after, status) VALUES ('gone', 'work', 'smtp', 'nora@example.com', CURRENT_TIMESTAMP, 'sent')`, nil},
		{`INSERT INTO account_contact_sync_configs (account_id, user_id, enabled, last_error) VALUES ('work', 'nora', 1, 'Address book not found')`, nil},
		{`INSERT INTO calendar_sources (id, user_id, account_id, provider, remote_id, name) VALUES ('team', 'nora', 'work', 'caldav', 'team', 'Team')`, nil},
		{`INSERT INTO calendar_sync_state (source_id, state, last_error) VALUES ('team', 'failed', 'Calendar not found')`, nil},
	} {
		if _, err := db.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(statement.query, err)
		}
	}
	reading, err := db.ReadUserHealth(ctx, "nora")
	if err != nil {
		t.Fatal(err)
	}
	health := reading.Health
	if health.Accounts != 2 || health.AccountsFailing != 1 || health.OutgoingPending != 1 || health.OutgoingFailed != 1 ||
		health.ContactSyncErrors != 1 || health.CalendarSyncErrors != 1 || health.LastSyncAt == nil || !health.LastSyncAt.Equal(synced) {
		t.Fatalf("Nora's health = %+v", health)
	}
	if len(reading.AccountIDs) != 3 {
		t.Fatalf("accounts whose files are measured = %v, want Local folders too", reading.AccountIDs)
	}

	collected := time.Date(2026, time.March, 1, 9, 0, 0, 0, time.UTC)
	health.UserID, health.DBBytes, health.FileBytes, health.CollectedAt = "nora", 1024, 2048, &collected
	if err := db.SaveUserHealth(ctx, []UserHealth{health, {UserID: "gone-meanwhile", Accounts: 1}}); err != nil {
		t.Fatal(err)
	}
	snapshots, err := db.ListUserHealth(ctx)
	if err != nil {
		t.Fatal(err)
	}
	saved := snapshots["nora"]
	if len(snapshots) != 1 || saved.Accounts != 2 || saved.FileBytes != 2048 || saved.CollectedAt == nil || !saved.CollectedAt.Equal(collected) ||
		saved.LastSyncAt == nil || !saved.LastSyncAt.Equal(synced) || saved.StorageAt != nil {
		t.Fatalf("snapshots = %+v", snapshots)
	}
}
