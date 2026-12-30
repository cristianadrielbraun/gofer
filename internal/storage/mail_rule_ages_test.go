package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func useSchemaBeforeMailRuleAges(t *testing.T, db *DB) {
	t.Helper()
	migrationFixtureSQL(t, db, `DROP TABLE mail_rule_age_checks`)
	migrationFixtureSQL(t, db, `DROP TABLE mail_rule_runs`)
	migrationFixtureSQL(t, db, `CREATE TABLE mail_rule_runs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		rule_id TEXT NOT NULL DEFAULT '',
		rule_name TEXT NOT NULL DEFAULT '',
		account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
		message_id INTEGER NOT NULL DEFAULT 0,
		subject TEXT NOT NULL DEFAULT '',
		from_email TEXT NOT NULL DEFAULT '',
		source TEXT NOT NULL CHECK (source IN ('arrival', 'manual')),
		status TEXT NOT NULL CHECK (status IN ('applied', 'skipped', 'failed')),
		detail TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`)
	migrationFixtureSQL(t, db, `CREATE INDEX idx_mail_rule_runs_user ON mail_rule_runs(user_id, id)`)
}

func TestMigrateV171ToV172RecordsDailyChecks(t *testing.T) {
	db := sharedMigrationFixture(t)
	useSchemaBeforeMailRuleAges(t, db)
	migrationFixtureSQL(t, db, `INSERT INTO mail_rule_runs (id, user_id, rule_id, rule_name, account_id, message_id, subject, from_email, source, status, detail, created_at)
		VALUES (7, 'alice', 'rul_1', 'Bakery', 'alice-mail', 101, 'Rye is back', 'news@harbor-bakery.example', 'arrival', 'applied', 'archived', '2026-11-02 08:00:00'),
			(9, 'bob', 'rul_2', 'Clinic', 'bob-mail', 0, '', '', 'manual', 'skipped', 'nothing', '2026-11-03 08:00:00')`)
	entries := func() string {
		t.Helper()
		var all string
		if err := db.Read().QueryRow(`SELECT group_concat(id || user_id || rule_id || rule_name || account_id || message_id || subject || from_email || source || status || detail || CAST(created_at AS TEXT), '|')
			FROM (SELECT * FROM mail_rule_runs ORDER BY id)`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	before := entries()
	migrationFixtureSQL(t, db, `DELETE FROM schema_version`)
	migrationFixtureSQL(t, db, `INSERT INTO schema_version(version) VALUES(171)`)
	if err := migrateV171ToV172(db.Write()); err != nil {
		t.Fatal(err)
	}
	// Running it again on what it made leaves it as it is.
	migrationFixtureSQL(t, db, `DELETE FROM schema_version WHERE version = 172`)
	for range 2 {
		if err := migrateV171ToV172(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	var version, left, indexes int
	if err := db.Read().QueryRow(`SELECT (SELECT MAX(version) FROM schema_version), (SELECT COUNT(*) FROM sqlite_master WHERE name = 'mail_rule_runs_v171'),
		(SELECT COUNT(*) FROM sqlite_master WHERE name = 'idx_mail_rule_runs_user' AND tbl_name = 'mail_rule_runs')`).Scan(&version, &left, &indexes); err != nil || version != 172 || left != 0 || indexes != 1 {
		t.Fatalf("upgraded schema = %d, old tables %d, indexes %d (%v)", version, left, indexes, err)
	}
	if after := entries(); after != before {
		t.Fatalf("the activity changed:\n%s\n%s", before, after)
	}
	migrationFixtureSQL(t, db, `INSERT INTO mail_rule_runs (user_id, account_id, source, status) VALUES ('alice', 'alice-mail', 'schedule', 'applied')`)
	var id int
	if err := db.Read().QueryRow(`SELECT id FROM mail_rule_runs WHERE source = 'schedule'`).Scan(&id); err != nil || id != 10 {
		t.Fatalf("the entry of a check = %d, %v", id, err)
	}
	migrationFixtureSQL(t, db, `INSERT INTO mail_rule_age_checks (account_id, checked_at) VALUES ('alice-mail', '2026-11-04 08:00:00')`)

	// A database from before rules existed only gets its version.
	raw, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, query := range []string{
		`CREATE TABLE schema_version (version INTEGER PRIMARY KEY, applied_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
		`INSERT INTO schema_version (version) VALUES (171)`,
	} {
		if _, err := raw.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV171ToV172(raw); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'mail_rule%'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("tables created without rules: %d (%v)", tables, err)
	}
}

func agedRule(value string, more ...models.MailRuleCondition) []models.MailRuleCondition {
	return append([]models.MailRuleCondition{{Field: models.MailRuleFieldAge, Operator: models.MailRuleOpOlderThan, Value: value}}, more...)
}

func inFolderRole(role string) models.MailRuleCondition {
	return models.MailRuleCondition{Field: models.MailRuleFieldFolder, Operator: models.MailRuleOpIs, Folder: &models.MailRuleFolderTarget{Role: role}}
}

// saveAgedRule saves a rule whose conditions must all hold.
func saveAgedRule(t *testing.T, db *DB, rule models.MailRule) models.MailRule {
	t.Helper()
	rule.MatchAll = true
	return saveTestRule(t, db, rule)
}

// checkNow is when the checks in these tests happen.
var checkNow = time.Date(2027, 6, 15, 9, 0, 0, 0, time.UTC)

// datedMail puts a message from a number of days before checkNow in a folder.
func datedMail(t *testing.T, db *DB, folderID, name string, days int, change ...func(*SyncMessage)) int64 {
	t.Helper()
	date := checkNow.AddDate(0, 0, -days)
	msg := SyncMessage{MessageID: "<" + name + "@harbor-bakery.example>", Subject: name, FromEmail: "news@harbor-bakery.example", DateSent: date}
	for _, apply := range change {
		apply(&msg)
	}
	return backfill(t, db, folderID, msg)
}

func replyTo(name string) func(*SyncMessage) {
	return func(msg *SyncMessage) {
		msg.InReplyTo = "<" + name + "@harbor-bakery.example>"
		msg.References = msg.InReplyTo
	}
}

// checkAges runs a whole daily check, a few messages at a time.
func checkAges(t *testing.T, db *DB, now time.Time, skip map[int64]bool) (*MailRuleAgeCheck, []FolderRef) {
	t.Helper()
	check := &MailRuleAgeCheck{Now: now}
	var changed []FolderRef
	for range 1000 {
		refs, err := db.CheckMailRuleAges(t.Context(), "acc", check, skip, 2)
		if err != nil {
			t.Fatal(err)
		}
		changed = append(changed, refs...)
		if check.Done {
			return check, changed
		}
	}
	t.Fatal("the check never ends")
	return nil, nil
}

func TestDailyCheckMovesOldMail(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("years:1", inFolderRole("inbox")), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	old := datedMail(t, db, "inbox", "old", 400)
	older := datedMail(t, db, "inbox", "older", 900)
	young := datedMail(t, db, "inbox", "young", 300)
	elsewhere := datedMail(t, db, "receipts", "elsewhere", 400)
	// The conversation is as old as its newest message, which may be in
	// another folder.
	asked := datedMail(t, db, "inbox", "asked", 500)
	answered := datedMail(t, db, "receipts", "answered", 20, replyTo("asked"))
	onItsWay := datedMail(t, db, "inbox", "on-its-way", 600)

	check, changed := checkAges(t, db, checkNow, map[int64]bool{onItsWay: true})
	if check.Changed != 2 || check.Failed != 0 {
		t.Fatalf("check = %+v", check)
	}
	for id, want := range map[int64]string{old: "archive", older: "archive", young: "inbox", elsewhere: "receipts", asked: "inbox", answered: "receipts", onItsWay: "inbox"} {
		if got := visibleFolders(t, db, id); got != want {
			t.Errorf("message %d in %q, want %q", id, got, want)
		}
	}
	if !slices.Contains(changed, FolderRef{AccountID: "acc", FolderID: "inbox"}) || !slices.Contains(changed, FolderRef{AccountID: "acc", FolderID: "archive"}) {
		t.Fatalf("changed folders = %+v", changed)
	}
	runs := ruleRuns(t, db)
	if len(runs) != 2 || runs[0].Trigger != models.MailRuleTriggerSchedule || runs[0].Status != models.MailRuleRunApplied || runs[0].MessageID == 0 {
		t.Fatalf("activity = %+v", runs)
	}

	// The next check has nothing to do, and says nothing.
	if check, _ := checkAges(t, db, checkNow, map[int64]bool{onItsWay: true}); check.Changed != 0 || len(ruleRuns(t, db)) != 2 {
		t.Fatalf("second check = %+v, activity %d", check, len(ruleRuns(t, db)))
	}
	// Mail gets old with time.
	if check, _ := checkAges(t, db, checkNow.AddDate(0, 3, 0), nil); check.Changed != 2 || visibleFolders(t, db, young) != "archive" || visibleFolders(t, db, onItsWay) != "archive" || visibleFolders(t, db, asked) != "inbox" {
		t.Fatalf("check three months later = %+v", check)
	}
}

// Without a folder, the check looks everywhere but in Spam, Trash and Drafts,
// and mail that is where the rule moves it stays there.
func TestDailyCheckLooksInEveryFolder(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("months:6"), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	where := map[string]string{"inbox": "archive", "receipts": "archive", "sent": "archive", "archive": "archive", "junk": "junk", "trash": "trash", "drafts": "drafts"}
	ids := map[string]int64{}
	for folder := range where {
		if _, ok := folderRoles(t, db)[folder]; ok {
			ids[folder] = datedMail(t, db, folder, "in-"+folder, 400)
		}
	}
	if len(ids) < 5 {
		t.Fatalf("the account has too few folders for this test: %v", ids)
	}
	checkAges(t, db, checkNow, nil)
	for folder, id := range ids {
		if got := visibleFolders(t, db, id); got != where[folder] {
			t.Errorf("mail in %s went to %q, want %q", folder, got, where[folder])
		}
	}
}

func folderRoles(t *testing.T, db *DB) map[string]string {
	t.Helper()
	rows, err := db.Read().Query(`SELECT id, role FROM folders WHERE account_id = 'acc'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	roles := map[string]string{}
	for rows.Next() {
		var id, role string
		if err := rows.Scan(&id, &role); err != nil {
			t.Fatal(err)
		}
		roles[id] = role
	}
	return roles
}

// A message can show in several folders, as Gmail shows labeled mail in
// Archive too. The check takes it out of the folder the rule names, or the
// Inbox, and leaves it once it is where the rule wants it.
func TestDailyCheckOfMailInSeveralFolders(t *testing.T) {
	db := newMailRulesTestDB(t, "gmail")
	rule := saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("years:1"), Actions: []models.MailRuleAction{{Kind: "move", Folder: &models.MailRuleFolderTarget{FolderID: "receipts"}}}})
	labeled := datedMail(t, db, "archive", "labeled", 400)
	datedMail(t, db, "receipts", "labeled", 400)
	received := datedMail(t, db, "archive", "received", 400)
	datedMail(t, db, "inbox", "received", 400)
	checkAges(t, db, checkNow, nil)
	if got := visibleFolders(t, db, labeled); got != "archive,receipts" {
		t.Fatalf("mail already there is in %q", got)
	}
	if got := visibleFolders(t, db, received); got != "archive,receipts" {
		t.Fatalf("mail from the Inbox is in %q", got)
	}
	if check, _ := checkAges(t, db, checkNow, nil); check.Changed != 0 {
		t.Fatalf("a second check changed %d messages again", check.Changed)
	}

	rule.Conditions, rule.Actions = agedRule("years:1", inFolderRole("archive")), []models.MailRuleAction{{Kind: "move", Folder: &models.MailRuleFolderTarget{FolderID: "receipts"}}}
	saveAgedRule(t, db, rule)
	if check, _ := checkAges(t, db, checkNow, nil); check.Changed != 0 {
		t.Fatalf("a rule on Archive moved %d labeled messages again", check.Changed)
	}
	rule.Conditions, rule.Actions = agedRule("years:1", models.MailRuleCondition{Field: "folder", Operator: "is", Folder: &models.MailRuleFolderTarget{FolderID: "receipts"}}), []models.MailRuleAction{{Kind: "archive"}}
	saveAgedRule(t, db, rule)
	checkAges(t, db, checkNow, nil)
	if visibleFolders(t, db, labeled) != "archive" || visibleFolders(t, db, received) != "archive" {
		t.Fatalf("archiving out of a folder left mail in %q and %q", visibleFolders(t, db, labeled), visibleFolders(t, db, received))
	}
}

// Only rules on age take part in the check, in their order, and one that
// stops keeps the others off what it matched.
func TestDailyCheckRules(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	saveAgedRule(t, db, models.MailRule{Name: "Everything new", Conditions: fromBakery(), StopProcessing: true, Actions: []models.MailRuleAction{{Kind: "star"}}})
	saveAgedRule(t, db, models.MailRule{Name: "Keep rye", Conditions: agedRule("months:1", models.MailRuleCondition{Field: "subject", Operator: "contains", Value: "rye"}), StopProcessing: true, Actions: []models.MailRuleAction{{Kind: "mark_read"}}})
	saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("months:1"), Actions: []models.MailRuleAction{{Kind: "trash"}}})
	off := saveAgedRule(t, db, models.MailRule{Name: "Off", Conditions: agedRule("days:1"), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	if err := db.SetMailRuleEnabledGuarded(t.Context(), "default", off.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	rye := datedMail(t, db, "inbox", "rye", 90)
	readRye := datedMail(t, db, "inbox", "read-rye", 90, func(msg *SyncMessage) { msg.IsRead = true })
	pies := datedMail(t, db, "inbox", "pies", 90)
	recent := datedMail(t, db, "inbox", "recent", 10)
	checkAges(t, db, checkNow, nil)
	for id, want := range map[int64]string{rye: "inbox", readRye: "inbox", pies: "trash", recent: "inbox"} {
		if got := visibleFolders(t, db, id); got != want {
			t.Errorf("message %d in %q, want %q", id, got, want)
		}
	}
	var starred int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE is_starred = 1`).Scan(&starred); err != nil || starred != 0 {
		t.Fatalf("a rule without an age starred %d messages, %v", starred, err)
	}
}

// Mail that arrives waits for the check even when it is old, such as a
// message moved back to the Inbox elsewhere.
func TestArrivalsWaitForTheDailyCheck(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("years:1"), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	date := checkNow.AddDate(-2, 0, 0)
	id := arrive(t, db, "inbox", SyncMessage{MessageID: "<back@harbor-bakery.example>", Subject: "Back again", FromEmail: "news@harbor-bakery.example", DateSent: date})
	if _, err := db.ApplyPendingMailRules(t.Context(), "acc"); err != nil {
		t.Fatal(err)
	}
	if got := visibleFolders(t, db, id); got != "inbox" {
		t.Fatalf("old mail that arrived is in %q", got)
	}
	checkAges(t, db, checkNow, nil)
	if got := visibleFolders(t, db, id); got != "archive" {
		t.Fatalf("after the check it is in %q", got)
	}
}

// A check that changes a lot of mail records the first of it message by
// message, and counts the rest.
func TestDailyCheckCountsWhatItDoesNotList(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	rule := saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("years:1"), Actions: []models.MailRuleAction{{Kind: "mark_read"}}})
	for i := range mailRuleAgeEntries + 7 {
		datedMail(t, db, "inbox", fmt.Sprintf("loaf-%d", i), 400+i)
	}
	if check, _ := checkAges(t, db, checkNow, nil); check.Changed != mailRuleAgeEntries+7 {
		t.Fatalf("check = %+v", check)
	}
	runs := ruleRuns(t, db)
	if len(runs) != mailRuleAgeEntries+1 {
		t.Fatalf("%d entries", len(runs))
	}
	if last := runs[0]; last.MessageID != 0 || last.RuleID != rule.ID || last.Trigger != models.MailRuleTriggerSchedule || last.Detail != `{"notes":[{"k":"more_checked","m":7}]}` {
		t.Fatalf("summary = %+v", last)
	}
}

func TestScanAndRunRuleOnAge(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	addSecondMailRulesAccount(t, db)
	ctx := t.Context()
	rule := saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("years:1"), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	if err := db.SetMailRuleEnabledGuarded(ctx, "default", rule.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	// The scan is about now, not a fixed day.
	age := int(checkNow.Sub(time.Now()).Hours()/24) + 400
	var want []int64
	for i := range 5 {
		want = append(want, datedMail(t, db, "inbox", fmt.Sprintf("old-%d", i), age+i))
	}
	want = append(want, datedMail(t, db, "receipts", "bill", age))
	datedMail(t, db, "archive", "archived", age)
	datedMail(t, db, "inbox", "young", age-100)
	scan := &MailRuleAgeScan{}
	var matches []int64
	total, scanned := 0, 0
	for steps := 0; ; steps++ {
		if steps > 50 {
			t.Fatal("the scan never ends")
		}
		step, err := db.ScanMailRuleAges(ctx, "default", rule.ID, nil, scan, 2)
		if err != nil {
			t.Fatal(err)
		}
		total, scanned, matches = total+step.Total, scanned+step.Scanned, append(matches, step.Matches...)
		if step.Done {
			break
		}
	}
	slices.Sort(matches)
	slices.Sort(want)
	if !slices.Equal(matches, want) || total != 7 || scanned != 7 {
		t.Fatalf("scan = %v of %d (%d looked at), want %v of 7", matches, total, scanned, want)
	}
	// It is counted while it is off, and changes mail once it is on.
	if result, err := db.RunMailRuleNow(ctx, "default", rule.ID, MailRuleRunScope{Aged: true}, matches, nil); !errors.Is(err, ErrMailRuleOff) || changedCount(result) != 0 {
		t.Fatalf("run while off = %+v, %v", result, err)
	}
	if err := db.SetMailRuleEnabledGuarded(ctx, "default", rule.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	result, err := db.RunMailRuleNow(ctx, "default", rule.ID, MailRuleRunScope{Aged: true}, matches, nil)
	if err != nil || changedCount(result) != 6 || result.Unchanged != 0 {
		t.Fatalf("run = %+v, %v", result, err)
	}
	for _, id := range want {
		if got := visibleFolders(t, db, id); got != "archive" {
			t.Fatalf("message %d in %q", id, got)
		}
	}
	// An account that doesn't sync is never checked.
	if _, err := db.Write().Exec(`UPDATE accounts SET email_sync_enabled = 0`); err != nil {
		t.Fatal(err)
	}
	if step, err := db.ScanMailRuleAges(ctx, "default", rule.ID, nil, &MailRuleAgeScan{}, 10); err != nil || !step.Done || step.Total != 0 {
		t.Fatalf("scan without accounts = %+v, %v", step, err)
	}
}

func TestDailyCheckIsDueOnceADay(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	ctx := t.Context()
	due := func(account string, now time.Time, want bool) {
		t.Helper()
		if got, err := db.BeginMailRuleAgeCheck(ctx, account, now); err != nil || got != want {
			t.Fatalf("%s at %s is due: %v (%v), want %v", account, now, got, err, want)
		}
	}
	saveAgedRule(t, db, models.MailRule{Name: "Bakery", Conditions: fromBakery(), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	due("acc", checkNow, false)
	var rows int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM mail_rule_age_checks`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("%d checks recorded without a rule on age, %v", rows, err)
	}
	rule := saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("years:1"), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	due("acc", checkNow, false)
	due("acc", checkNow.Add(23*time.Hour), false)
	due("acc", checkNow.Add(25*time.Hour), true)
	due("acc", checkNow.Add(26*time.Hour), false)
	due("acc", checkNow.Add(50*time.Hour), true)
	// A clock set back doesn't hold it up.
	due("acc", checkNow, true)
	due("acc", checkNow.Add(time.Hour), false)
	if err := db.SetMailRuleEnabledGuarded(ctx, "default", rule.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	due("acc", checkNow.Add(80*time.Hour), false)
	due("nobody", checkNow, false)
}

// Mail in a shared mailbox is other people's too: only a rule that names one
// of its folders touches it.
func TestDailyCheckLeavesSharedMailboxes(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	if _, err := db.Write().Exec(`UPDATE folders SET shared_mailbox = 'office@example.org' WHERE id = 'receipts'`); err != nil {
		t.Fatal(err)
	}
	rule := saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("years:1"), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	id := datedMail(t, db, "receipts", "shared", 400)
	checkAges(t, db, checkNow, nil)
	if got := visibleFolders(t, db, id); got != "receipts" {
		t.Fatalf("mail of a shared mailbox went to %q", got)
	}
	rule.Conditions = agedRule("years:1", models.MailRuleCondition{Field: "folder", Operator: "is", Folder: &models.MailRuleFolderTarget{FolderID: "receipts"}})
	saveAgedRule(t, db, rule)
	checkAges(t, db, checkNow, nil)
	if got := visibleFolders(t, db, id); got != "archive" {
		t.Fatalf("a rule on that folder left its mail in %q", got)
	}
}

// A rule on age changes mail that is here already, so it is turned on by
// itself, once its owner saw how much: importing it, turning on several rules
// at once and finding a folder it was missing all leave it off.
func TestRuleOnAgeIsTurnedOnByItself(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	ctx := t.Context()
	enabled := func(id string) bool {
		t.Helper()
		rule, err := db.GetMailRule(ctx, "default", id)
		if err != nil {
			t.Fatal(err)
		}
		return rule.Enabled
	}
	missing := &models.MailRuleFolderTarget{Path: "Attic", AccountID: "acc", AccountName: "robin@example.org", TurnOnWhenFound: true}
	imported, err := db.ImportMailRulesGuarded(ctx, "default", []models.MailRule{
		{Name: "Old mail", Enabled: true, MatchAll: true, Conditions: agedRule("years:1"), Actions: []models.MailRuleAction{{Kind: "archive"}}},
		{Name: "Bakery", Enabled: true, MatchAll: true, Conditions: fromBakery(), Actions: []models.MailRuleAction{{Kind: "star"}}},
		{Name: "To the attic", MatchAll: true, Conditions: agedRule("years:2"), Actions: []models.MailRuleAction{{Kind: "move", Folder: missing}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	old, bakery, attic := imported[0].ID, imported[1].ID, imported[2].ID
	if enabled(old) || !enabled(bakery) {
		t.Fatalf("imported: on age %v, other %v", enabled(old), enabled(bakery))
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{{ID: "attic", AccountID: "acc", RemoteID: "Attic", Name: "Attic", Role: "custom", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	if rule, err := db.GetMailRule(ctx, "default", attic); err != nil || rule.MissingFolders() || rule.Enabled {
		t.Fatalf("after its folder was found: %+v, %v", rule, err)
	}
	if changed, err := db.SetMailRulesEnabledGuarded(ctx, "default", []string{old, bakery}, true, nil); err != nil || changed != 1 || enabled(old) {
		t.Fatalf("turned on together: %d changed, on age %v, %v", changed, enabled(old), err)
	}
	if err := db.SetMailRuleEnabledGuarded(ctx, "default", old, true, nil); err != nil || !enabled(old) {
		t.Fatalf("turned on by itself: %v, %v", enabled(old), err)
	}
	// One that is on already stays on, and several can be turned off at once.
	if _, err := db.SetMailRulesEnabledGuarded(ctx, "default", []string{old, bakery}, true, nil); err != nil || !enabled(old) {
		t.Fatalf("turned on again: %v, %v", enabled(old), err)
	}
	if changed, err := db.SetMailRulesEnabledGuarded(ctx, "default", []string{old, bakery}, false, nil); err != nil || changed != 2 || enabled(old) {
		t.Fatalf("turned off together: %d changed, on age %v, %v", changed, enabled(old), err)
	}
}

// The check finds the same mail every day, so a message copied once isn't
// copied again, not even one without a Message-ID, which its copy has another
// one for.
func TestDailyCheckCopiesMailOnce(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	addSecondMailRulesAccount(t, db)
	saveAgedRule(t, db, models.MailRule{Name: "Keep a copy", Conditions: agedRule("years:1"), AccountsChosen: true, AccountIDs: []string{"acc"},
		Actions: []models.MailRuleAction{copyTo("keep2")}})
	loaf := datedMail(t, db, "inbox", "loaf", 400)
	unnamed := datedMail(t, db, "inbox", "crumbs", 401, func(msg *SyncMessage) { msg.MessageID = "<inbox-42@sync.gofer>" })
	other := datedMail(t, db, "inbox", "other crumbs", 402, func(msg *SyncMessage) { msg.MessageID = "<inbox-43@sync.gofer>" })
	copied := func() []int64 {
		t.Helper()
		checkAges(t, db, checkNow, nil)
		var messages, ids []int64
		for _, queued := range queuedTransfers(t, db) {
			messages, ids = append(messages, queued.MessageID), append(ids, queued.ID)
		}
		if err := db.DeleteMailRuleTransfers(t.Context(), "default", ids); err != nil {
			t.Fatal(err)
		}
		slices.Sort(messages)
		return messages
	}
	if got := copied(); !slices.Equal(got, []int64{loaf, unnamed, other}) {
		t.Fatalf("copied first: %v", got)
	}
	for i, msg := range []SyncMessage{
		{MessageID: "<loaf@harbor-bakery.example>", Subject: "loaf", DateSent: checkNow.AddDate(0, 0, -400)},
		{MessageID: "<keep2-7@sync.gofer>", Subject: "crumbs", DateSent: checkNow.AddDate(0, 0, -401)},
	} {
		msg.AccountID, msg.FolderID, msg.RemoteUID, msg.FromEmail = "acc2", "keep2", uint32(6+i), "news@harbor-bakery.example"
		if err := db.UpsertSyncMessages(t.Context(), []SyncMessage{msg}); err != nil {
			t.Fatal(err)
		}
	}
	if got := copied(); !slices.Equal(got, []int64{other}) {
		t.Fatalf("copied the next day: %v, want %d", got, other)
	}
}

// Mail the check can't change is recorded too, but no more of it than of the
// mail it changes.
func TestDailyCheckDoesNotFillTheActivityWithFailures(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	saveAgedRule(t, db, models.MailRule{Name: "Old mail", Conditions: agedRule("years:1"), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	for i := range mailRuleAgeEntries + 7 {
		datedMail(t, db, "inbox", fmt.Sprintf("loaf-%d", i), 400+i)
	}
	if _, err := db.Write().Exec(`CREATE TRIGGER refuse_moves BEFORE INSERT ON message_mutations BEGIN SELECT RAISE(ABORT, 'no moves'); END`); err != nil {
		t.Fatal(err)
	}
	if check, _ := checkAges(t, db, checkNow, nil); check.Changed != 0 || check.Failed != mailRuleAgeEntries+7 {
		t.Fatalf("check = %+v", check)
	}
	if runs := ruleRuns(t, db); len(runs) != mailRuleAgeEntries || runs[0].Status != models.MailRuleRunFailed {
		t.Fatalf("%d entries, the last %+v", len(runs), runs[0])
	}
}
