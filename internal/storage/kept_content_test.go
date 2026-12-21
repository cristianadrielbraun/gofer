package storage

import (
	"database/sql"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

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
	if err := db.SetFolderKeepContent(ctx, "reader", "acct", "box-trash", models.FolderKeepContentOn); err != nil {
		t.Fatal(err)
	}
	if got, err := db.FolderKeepContent(ctx, "reader", "box-trash"); err != nil || got != models.FolderKeepContentOn {
		t.Fatalf("after switching on: %q (%v)", got, err)
	}
	if err := db.SetFolderKeepContent(ctx, "reader", "acct", "box-inbox", "sometimes"); !errors.Is(err, ErrKeepContentInvalid) {
		t.Fatalf("unknown choice: %v, want ErrKeepContentInvalid", err)
	}
	if err := db.SetFolderKeepContent(ctx, "other", "acct", "box-inbox", models.FolderKeepContentOff); !errors.Is(err, sql.ErrNoRows) {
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

// keptContentFixture has, in account acct: new and old mail in the Inbox, new
// mail in Trash, a big new message, one already on disk, and one deleted. It
// returns the message ids by name.
func keptContentFixture(t *testing.T, now time.Time) (*DB, map[string]int64) {
	t.Helper()
	db := newFolderThreadTestDB(t)
	ids := map[string]int64{}
	add := func(name, folder string, age time.Duration, size int64, raw string, deleted int) {
		result, err := db.Write().Exec(`INSERT INTO messages(account_id, subject, date_received, size_bytes, raw_path) VALUES ('acct', ?, ?, ?, ?)`,
			name, keptContentTime(now.Add(-age)), size, raw)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := result.LastInsertId()
		if _, err := db.Write().Exec(`INSERT INTO message_folder_state(message_id, folder_id, remote_uid, is_deleted) VALUES (?, ?, ?, ?)`, id, folder, id, deleted); err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	day := 24 * time.Hour
	add("recent", "box-inbox", 2*day, 1000, "", 0)
	add("newest", "box-inbox", day, 2000, "", 0)
	add("old", "box-inbox", 60*day, 3000, "", 0)
	add("trash", "box-trash", day, 4000, "", 0)
	add("big", "box-inbox", day+time.Hour, 50<<20, "", 0)
	add("stored", "box-archive", 3*day, 5000, "/files/stored.eml", 0)
	add("deleted", "box-inbox", day, 6000, "", 1)
	return db, ids
}

func TestMessagesToKeep(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	db, ids := keptContentFixture(t, now)
	ctx := t.Context()
	limit := int64(25 << 20)
	got, err := keepIDs(db.MessagesToKeep(ctx, "acct", models.KeepContentDays(30).Since(now), limit, now, 10))
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{ids["newest"], ids["recent"]}; !slices.Equal(got, want) {
		t.Fatalf("last 30 days: %v, want newest then recent %v", got, want)
	}
	got, err = keepIDs(db.MessagesToKeep(ctx, "acct", time.Time{}, limit, now, 10))
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{ids["newest"], ids["recent"], ids["old"]}; !slices.Equal(got, want) {
		t.Fatalf("all mail: %v, want %v", got, want)
	}
	if got, err := keepIDs(db.MessagesToKeep(ctx, "acct", time.Time{}, 0, now, 1)); err != nil || !slices.Equal(got, []int64{ids["newest"]}) {
		t.Fatalf("no size limit, one at a time: %v (%v)", got, err)
	}
	if got, err := keepIDs(db.MessagesToKeep(ctx, "acct", time.Time{}, 0, now, 10)); err != nil || !slices.Contains(got, ids["big"]) {
		t.Fatalf("no size limit leaves out the big message: %v (%v)", got, err)
	}

	// Trash switched on is kept like the rest; the Inbox switched off isn't.
	if err := db.SetFolderKeepContent(ctx, "reader", "acct", "box-trash", models.FolderKeepContentOn); err != nil {
		t.Fatal(err)
	}
	if err := db.SetFolderKeepContent(ctx, "reader", "acct", "box-inbox", models.FolderKeepContentOff); err != nil {
		t.Fatal(err)
	}
	if got, err := keepIDs(db.MessagesToKeep(ctx, "acct", time.Time{}, limit, now, 10)); err != nil || !slices.Equal(got, []int64{ids["trash"]}) {
		t.Fatalf("Trash on, Inbox off: %v (%v), want only the Trash message", got, err)
	}
}

func TestKeptContentFailuresWaitToBeTriedAgain(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	db, ids := keptContentFixture(t, now)
	ctx := t.Context()
	var seen []int
	retry := func(attempts int) time.Time {
		seen = append(seen, attempts)
		return now.Add(time.Duration(attempts) * time.Hour)
	}
	for range 2 {
		if err := db.RecordKeptContentFailure(ctx, "acct", ids["newest"], "server said no", retry); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(seen, []int{1, 2}) {
		t.Fatalf("attempts passed on = %v, want 1 then 2", seen)
	}
	pick := func(at time.Time) []int64 {
		got, err := keepIDs(db.MessagesToKeep(ctx, "acct", time.Time{}, 25<<20, at, 10))
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if slices.Contains(pick(now.Add(time.Hour)), ids["newest"]) {
		t.Fatal("failed message tried again before its time")
	}
	if !slices.Contains(pick(now.Add(3*time.Hour)), ids["newest"]) {
		t.Fatal("failed message not tried again once its time came")
	}
	// Another account's message isn't recorded through this one.
	if err := db.RecordKeptContentFailure(ctx, "other-account", ids["recent"], "no", retry); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM kept_content_failures`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("failure rows = %d (%v), want only the account's own", rows, err)
	}
	if err := db.ForgetKeptContentFailure(ctx, ids["newest"]); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(pick(now), ids["newest"]) {
		t.Fatal("forgotten failure still waits")
	}
}

func TestKeptContentProgress(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	db, ids := keptContentFixture(t, now)
	ctx := t.Context()
	if err := db.RecordKeptContentFailure(ctx, "acct", ids["recent"], "no", func(int) time.Time { return now.Add(time.Hour) }); err != nil {
		t.Fatal(err)
	}
	got, err := db.KeptContentProgress(ctx, "acct", time.Time{}, 25<<20)
	if err != nil {
		t.Fatal(err)
	}
	// Wanted: newest, recent, old and stored; Trash and the deleted message
	// aren't kept, and the big one is over the limit.
	want := KeptContentProgress{Kept: 1, Wanted: 4, KeptBytes: 5000, WantedBytes: 11000, TooBig: 1, Failed: 1}
	if got != want {
		t.Fatalf("progress %+v, want %+v", got, want)
	}
	if got.Done() {
		t.Fatal("progress with mail missing counted as done")
	}
	recent, err := db.KeptContentProgress(ctx, "acct", now.Add(-30*24*time.Hour), 25<<20)
	if err != nil {
		t.Fatal(err)
	}
	if recent.Wanted != 3 || recent.Kept != 1 || recent.TooBig != 1 {
		t.Fatalf("last 30 days %+v, want 3 wanted with 1 kept and 1 too big", recent)
	}
}

// keepIDs is the ids of MessagesToKeep's answer.
func keepIDs(messages []MessageToKeep, err error) ([]int64, error) {
	ids := make([]int64, 0, len(messages))
	for _, m := range messages {
		ids = append(ids, m.ID)
	}
	return ids, err
}

// stored gives a message of the fixture content on disk, as a download does:
// bodies, original, an attachment and its text in search.
func storeKeptContentForTest(t *testing.T, db *DB, id int64) {
	t.Helper()
	for _, query := range []string{
		`UPDATE messages SET body_text_path = '/files/body.txt', body_html_path = '/files/body.html', raw_path = '/files/raw.eml' WHERE id = ?`,
		`INSERT INTO attachments(message_id, filename, storage_path) VALUES (?, 'menu.pdf', '/files/menu.pdf')`,
	} {
		if _, err := db.Write().Exec(query, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Write().Exec(`INSERT OR REPLACE INTO message_search(rowid, account_id, thread_key, subject, sender, recipients, snippet, body, attachment_names) VALUES (?, 'acct', '', '', '', '', '', 'pancakes on friday', 'menu.pdf')`, id); err != nil {
		t.Fatal(err)
	}
}

func TestKeptAheadContentIsRemovedWhenNoLongerKept(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	db, ids := keptContentFixture(t, now)
	ctx := t.Context()
	if _, err := db.Write().Exec(`INSERT INTO folders(id, account_id, remote_id, name, role) VALUES ('box-drafts', 'acct', 'Drafts', 'Drafts', 'drafts')`); err != nil {
		t.Fatal(err)
	}
	result, err := db.Write().Exec(`INSERT INTO messages(account_id, subject, date_received) VALUES ('acct', 'draft', ?)`, keptContentTime(now.Add(-90*24*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	ids["draft"], _ = result.LastInsertId()
	if _, err := db.Write().Exec(`INSERT INTO message_folder_state(message_id, folder_id, remote_uid) VALUES (?, 'box-drafts', 99)`, ids["draft"]); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"newest", "old", "trash", "draft"} {
		storeKeptContentForTest(t, db, ids[name])
		if err := db.MarkKeptAhead(ctx, "acct", ids[name]); err != nil {
			t.Fatal(err)
		}
	}
	// "recent" was opened by the person: on disk, never listed.
	storeKeptContentForTest(t, db, ids["recent"])
	if err := db.MarkKeptAhead(ctx, "other-account", ids["recent"]); err != nil {
		t.Fatal(err)
	}

	got, err := db.KeptAheadToRemove(ctx, "acct", models.KeepContentDays(30), now, 10)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{ids["old"], ids["trash"]}; !slices.Equal(got, want) {
		t.Fatalf("last 30 days removes %v, want the old and Trash messages %v", got, want)
	}
	if got, err := db.KeptAheadToRemove(ctx, "acct", models.KeepContentAll, now, 10); err != nil || !slices.Equal(got, []int64{ids["trash"]}) {
		t.Fatalf("everything removes %v (%v), want only Trash", got, err)
	}
	if got, err := db.KeptAheadToRemove(ctx, "acct", models.KeepContentWhenOpened, now, 10); err != nil || !slices.Equal(got, []int64{ids["newest"], ids["old"], ids["trash"]}) {
		t.Fatalf("when opened removes %v (%v), want all downloaded ahead but the draft", got, err)
	}

	// The person opens "old" before the removal runs: it stays.
	if err := db.ForgetKeptAhead(ctx, ids["old"]); err != nil {
		t.Fatal(err)
	}
	removed, err := db.RemoveKeptAheadContent(ctx, "acct", []int64{ids["old"], ids["trash"], ids["recent"]})
	if err != nil || removed != 1 {
		t.Fatalf("removed %d (%v), want only Trash", removed, err)
	}
	for name, want := range map[string]bool{"trash": false, "old": true, "recent": true, "newest": true, "draft": true} {
		var raw, text sql.NullString
		var attachments, matches int
		if err := db.Read().QueryRow(`SELECT raw_path, body_text_path, (SELECT COUNT(*) FROM attachments WHERE message_id = messages.id) FROM messages WHERE id = ?`, ids[name]).Scan(&raw, &text, &attachments); err != nil {
			t.Fatal(err)
		}
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_search WHERE rowid = ? AND message_search MATCH 'pancakes'`, ids[name]).Scan(&matches); err != nil {
			t.Fatal(err)
		}
		if kept := raw.Valid && text.Valid && attachments == 1 && matches == 1; kept != want {
			t.Errorf("%s: content kept = %v (raw %v, text %v, %d attachments, %d search matches), want %v", name, kept, raw, text, attachments, matches, want)
		}
	}
	var listed int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM kept_ahead_messages WHERE message_id = ?`, ids["trash"]).Scan(&listed); err != nil || listed != 0 {
		t.Fatalf("removed message still listed: %d (%v)", listed, err)
	}
	// Taken off the disk, Trash mail is wanted again once Trash is kept.
	if err := db.SetFolderKeepContent(ctx, "reader", "acct", "box-trash", models.FolderKeepContentOn); err != nil {
		t.Fatal(err)
	}
	if got, err := keepIDs(db.MessagesToKeep(ctx, "acct", time.Time{}, 25<<20, now, 10)); err != nil || !slices.Contains(got, ids["trash"]) {
		t.Fatalf("Trash switched on: %v (%v), want its message downloaded again", got, err)
	}
}

func TestKeptAheadMigrationStartsEmpty(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `DROP TABLE kept_ahead_messages; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(168)`)
	for range 2 {
		if err := migrateV168ToV169(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	var version, rows int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 169 {
		t.Fatalf("upgraded schema = %d (%v), want 169", version, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM kept_ahead_messages`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("listed = %d (%v), want an empty table", rows, err)
	}

	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO schema_version (version) VALUES (168)`,
	} {
		if _, err := raw.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV168ToV169(raw); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'kept_ahead_messages'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("table created without messages: %d (%v)", tables, err)
	}
}

func TestKeptContentEstimates(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	db, _ := keptContentFixture(t, now)
	result, err := db.Write().Exec(`INSERT INTO messages(account_id, subject, date_received, size_bytes) VALUES ('acct', 'ancient', ?, 7000)`, keptContentTime(now.Add(-400*24*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := result.LastInsertId()
	if _, err := db.Write().Exec(`INSERT INTO message_folder_state(message_id, folder_id, remote_uid) VALUES (?, 'box-inbox', ?)`, id, id); err != nil {
		t.Fatal(err)
	}
	got, err := db.KeptContentEstimates(t.Context(), "acct", now, 25<<20)
	if err != nil {
		t.Fatal(err)
	}
	// Trash, the deleted copy and the message over the limit never count.
	want := []KeptContentEstimate{
		{models.KeepContentDays(30), 3, 8000},
		{models.KeepContentDays(90), 4, 11000},
		{models.KeepContentDays(365), 4, 11000},
		{models.KeepContentAll, 5, 18000},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("estimates = %+v, want %+v", got, want)
	}
	// Each level counts what it would download, as MessagesToKeep does.
	for _, estimate := range got {
		progress, err := db.KeptContentProgress(t.Context(), "acct", estimate.Level.Since(now), 25<<20)
		if err != nil || progress.Wanted != estimate.Messages || progress.WantedBytes != estimate.Bytes {
			t.Fatalf("%s: progress %+v (%v), estimate %+v", estimate.Level, progress, err, estimate)
		}
	}
}

// Spam is "junk" on some servers, and a shared mailbox's Spam and Trash are
// marked by their shared role: neither is kept without being switched on.
func TestKeptContentLeavesOutJunkAndSharedTrash(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	db, ids := keptContentFixture(t, now)
	for _, query := range []string{
		`INSERT INTO folders(id, account_id, remote_id, name, role) VALUES ('box-junk', 'acct', 'Junk', 'Junk', 'junk')`,
		`INSERT INTO folders(id, account_id, remote_id, name, role, shared_mailbox, shared_role) VALUES ('box-shared-trash', 'acct', 'Shared/Trash', 'Trash', 'custom', 'team@example.com', 'trash')`,
	} {
		if _, err := db.Write().Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	for name, folder := range map[string]string{"junk": "box-junk", "shared trash": "box-shared-trash"} {
		result, err := db.Write().Exec(`INSERT INTO messages(account_id, subject, date_received, size_bytes) VALUES ('acct', ?, ?, 100)`, name, keptContentTime(now.Add(-time.Hour)))
		if err != nil {
			t.Fatal(err)
		}
		ids[name], _ = result.LastInsertId()
		if _, err := db.Write().Exec(`INSERT INTO message_folder_state(message_id, folder_id, remote_uid) VALUES (?, ?, ?)`, ids[name], folder, ids[name]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := keepIDs(db.MessagesToKeep(t.Context(), "acct", time.Time{}, 25<<20, now, 20))
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(got, ids["junk"]) || slices.Contains(got, ids["shared trash"]) {
		t.Fatalf("kept %v, want neither junk %d nor the shared Trash %d", got, ids["junk"], ids["shared trash"])
	}
	if err := db.SetFolderKeepContent(t.Context(), "reader", "acct", "box-junk", models.FolderKeepContentOn); err != nil {
		t.Fatal(err)
	}
	if got, err := keepIDs(db.MessagesToKeep(t.Context(), "acct", time.Time{}, 25<<20, now, 20)); err != nil || !slices.Contains(got, ids["junk"]) {
		t.Fatalf("junk switched on: %v (%v)", got, err)
	}
}

func TestFolderKeptContent(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	db, _ := keptContentFixture(t, now)
	ctx := t.Context()
	if err := db.SetFolderKeepContent(ctx, "reader", "acct", "box-trash", models.FolderKeepContentOn); err != nil {
		t.Fatal(err)
	}
	// The folder has to be in the account named.
	if err := db.SetFolderKeepContent(ctx, "reader", "other-account", "box-inbox", models.FolderKeepContentOff); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("folder of another account: %v, want sql.ErrNoRows", err)
	}
	got, err := db.FolderKeptContent(ctx, "acct", models.KeepContentDays(30).Since(now), 25<<20)
	if err != nil {
		t.Fatal(err)
	}
	// The Inbox's old, big and deleted messages don't count.
	want := map[string]models.FolderKept{
		"box-inbox":   {Wanted: 2, WantedBytes: 3000},
		"box-archive": {Wanted: 1, Kept: 1, WantedBytes: 5000, KeptBytes: 5000},
		"box-trash":   {Choice: models.FolderKeepContentOn, Wanted: 1, WantedBytes: 4000},
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s = %+v, want %+v", id, got[id], w)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("folders = %+v, want %d", got, len(want))
	}
}

// A profile import's folder choices wait for their folders, and are given
// to each as a sync finds it; until then a new export still has them.
func TestFolderKeepContentPresetsWaitForTheirFolders(t *testing.T) {
	ctx := t.Context()
	db := newFolderThreadTestDB(t)
	if err := db.PresetFolderKeepContent(ctx, "acct", map[string]models.FolderKeepContent{
		"Trash":            models.FolderKeepContentOn,  // Here already.
		"INBOX/Newsletter": models.FolderKeepContentOff, // Not synced yet.
		"Projects":         "sometimes",                 // Not a choice.
	}); err != nil {
		t.Fatal(err)
	}
	choice := func(folder string) models.FolderKeepContent {
		t.Helper()
		got, err := db.FolderKeepContent(ctx, "reader", folder)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := choice("box-trash"); got != models.FolderKeepContentOn {
		t.Fatalf("Trash = %q, want on at once", got)
	}
	want := map[string]models.FolderKeepContent{"Trash": models.FolderKeepContentOn, "INBOX/Newsletter": models.FolderKeepContentOff}
	if got, err := db.FolderKeepContentChoices(ctx, "acct"); err != nil || !maps.Equal(got, want) {
		t.Fatalf("choices before the sync = %v (%v), want %v", got, err, want)
	}

	if err := db.UpsertFolders(ctx, []UpsertFolderInput{{ID: "box-news", AccountID: "acct", RemoteID: "INBOX/Newsletter", Name: "Newsletter", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	if got := choice("box-news"); got != models.FolderKeepContentOff {
		t.Fatalf("synced Newsletter = %q, want off", got)
	}
	var waiting int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM folder_keep_content_presets`).Scan(&waiting); err != nil || waiting != 0 {
		t.Fatalf("%d choices still waiting (%v), want none", waiting, err)
	}
	if got, err := db.FolderKeepContentChoices(ctx, "acct"); err != nil || !maps.Equal(got, want) {
		t.Fatalf("choices after the sync = %v (%v), want %v", got, err, want)
	}
	// The folder's own choice stays its own on later syncs.
	if err := db.SetFolderKeepContent(ctx, "reader", "acct", "box-news", models.FolderKeepContentAccount); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{{ID: "box-news", AccountID: "acct", RemoteID: "INBOX/Newsletter", Name: "Newsletter", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	if got := choice("box-news"); got != models.FolderKeepContentAccount {
		t.Fatalf("Newsletter after a later sync = %q, want its own choice", got)
	}
	// Another import replaces the choices: Trash goes back to its role's.
	if err := db.PresetFolderKeepContent(ctx, "acct", map[string]models.FolderKeepContent{"Archive": models.FolderKeepContentOff}); err != nil {
		t.Fatal(err)
	}
	want = map[string]models.FolderKeepContent{"Archive": models.FolderKeepContentOff}
	if got, err := db.FolderKeepContentChoices(ctx, "acct"); err != nil || !maps.Equal(got, want) {
		t.Fatalf("choices after another import = %v (%v), want %v", got, err, want)
	}
}

func TestFolderKeepPresetsMigrationStartsEmpty(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `DROP TABLE folder_keep_content_presets; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(169)`)
	for range 2 {
		if err := migrateV169ToV170(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	var version, rows int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 170 {
		t.Fatalf("upgraded schema = %d (%v), want 170", version, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM folder_keep_content_presets`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("waiting = %d (%v), want an empty table", rows, err)
	}

	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO schema_version (version) VALUES (169)`,
	} {
		if _, err := raw.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV169ToV170(raw); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name = 'folder_keep_content_presets'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("table created without accounts: %d (%v)", tables, err)
	}
}
