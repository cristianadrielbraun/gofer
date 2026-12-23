package storage

import (
	"context"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/mailrules"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// addSecondMailRulesAccount adds another of the owner's accounts, with an
// Inbox and a custom folder.
func addSecondMailRulesAccount(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc2', 'default', 'imap', 'sky@example.org')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(t.Context(), []UpsertFolderInput{
		{ID: "inbox2", AccountID: "acc2", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "keep2", AccountID: "acc2", RemoteID: "Keep", Name: "Keep", Role: "custom", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
}

// Upgrading keeps a rule's one account as its chosen account, and deleting
// that account afterwards leaves the rule, now watching no account.
func TestMigrateV134ToV135KeepsRuleAccounts(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	if _, err := db.Write().Exec(`DROP TABLE mail_rule_transfers; DROP TABLE mail_rule_accounts; ALTER TABLE mail_rules DROP COLUMN accounts_chosen;
		DELETE FROM schema_version; INSERT INTO schema_version (version) VALUES (134);
		INSERT INTO mail_rules (id, user_id, account_id, name, conditions_json, actions_json)
		VALUES ('one', 'default', 'acc', 'One account', '[{"field":"from","operator":"contains","value":"bakery"}]', '[{"kind":"star"}]'),
		       ('every', 'default', NULL, 'Every account', '[{"field":"from","operator":"contains","value":"bakery"}]', '[{"kind":"star"}]')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateV134ToV135(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	one, err := db.GetMailRule(t.Context(), "default", "one")
	if err != nil || !one.AccountsChosen || !slices.Equal(one.AccountIDs, []string{"acc"}) {
		t.Fatalf("one-account rule = %+v, %v", one, err)
	}
	every, err := db.GetMailRule(t.Context(), "default", "every")
	if err != nil || every.AccountsChosen || len(every.AccountIDs) != 0 {
		t.Fatalf("every-account rule = %+v, %v", every, err)
	}
	if _, err := db.Write().Exec(`DELETE FROM accounts WHERE id = 'acc'`); err != nil {
		t.Fatal(err)
	}
	one, err = db.GetMailRule(t.Context(), "default", "one")
	if err != nil || !one.AccountsChosen || len(one.AccountIDs) != 0 {
		t.Fatalf("rule after its account went = %+v, %v", one, err)
	}
}

// A rule for chosen accounts runs only on theirs, and a folder condition
// must name a folder of one of them.
func TestMailRuleForChosenAccounts(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	addSecondMailRulesAccount(t, db)
	ctx := t.Context()
	rule := saveTestRule(t, db, models.MailRule{AccountsChosen: true, AccountIDs: []string{"acc2", "acc", "acc"}, Conditions: fromBakery(), Actions: []models.MailRuleAction{{Kind: "star"}}})
	if !slices.Equal(rule.AccountIDs, []string{"acc", "acc2"}) {
		t.Fatalf("accounts = %v", rule.AccountIDs)
	}
	rule.AccountIDs = []string{"acc"}
	if _, err := db.SaveMailRuleGuarded(ctx, "default", rule, nil); err != nil {
		t.Fatal(err)
	}
	if runner, err := db.newMailRuleRunner(ctx, "acc2", nil); err != nil || runner != nil {
		t.Fatalf("runner for an account the rule isn't for = %v, %v", runner, err)
	}
	if runner, err := db.newMailRuleRunner(ctx, "acc", nil); err != nil || runner == nil {
		t.Fatalf("runner for the rule's account = %v, %v", runner, err)
	}
	rule.Conditions = []models.MailRuleCondition{{Field: "folder", Operator: "is", Folder: &models.MailRuleFolderTarget{FolderID: "keep2"}}}
	if _, err := db.SaveMailRuleGuarded(ctx, "default", rule, nil); !errors.Is(err, ErrMailRuleFolder) {
		t.Fatalf("folder of an account the rule isn't for = %v", err)
	}
}

// A rule moving mail to another account's folder leaves the message where it
// is and queues the move, which a mail transfer then makes.
func TestMailRuleQueuesMoveToAnotherAccount(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	addSecondMailRulesAccount(t, db)
	ctx := t.Context()
	var announced []string
	MailRuleTransfersQueued = func(owner string) { announced = append(announced, owner) }
	t.Cleanup(func() { MailRuleTransfersQueued = nil })

	saved := saveTestRule(t, db, models.MailRule{Name: "Keep elsewhere", Conditions: fromBakery(),
		Actions: []models.MailRuleAction{{Kind: "move", Folder: &models.MailRuleFolderTarget{FolderID: "keep2"}, ForGood: true}}})
	if target := saved.Actions[0].Folder; target.AccountID != "acc2" || target.Path != "Keep" {
		t.Fatalf("saved target = %+v", target)
	}
	id := arrive(t, db, "inbox", SyncMessage{MessageID: "<rolls@example.org>", Subject: "Fresh rolls", FromEmail: "orders@harbor-bakery.example"})
	if _, err := db.ApplyPendingMailRules(ctx, "acc"); err != nil {
		t.Fatal(err)
	}
	if folders := visibleFolders(t, db, id); folders != "inbox" {
		t.Fatalf("message moved before its transfer: %q", folders)
	}
	queued, err := db.ListMailRuleTransfers(ctx, "default", 0, 10)
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued = %+v, %v", queued, err)
	}
	if q := queued[0]; q.MessageID != id || q.SourceAccountID != "acc" || q.SourceFolderID != "inbox" || q.TargetFolderID != "keep2" || !q.ForGood || q.Copy || q.Waits {
		t.Fatalf("queued move = %+v", q)
	}
	if !slices.Equal(announced, []string{"default"}) {
		t.Fatalf("announced = %v", announced)
	}
	runs := ruleRuns(t, db)
	if len(runs) != 1 || mailrules.DetailText(context.Background(), runs[0].Detail) != "moving to “Keep” in sky@example.org" {
		t.Fatalf("activity = %+v", runs)
	}
	if err := db.DeleteMailRuleTransfers(ctx, "default", []int64{queued[0].ID}); err != nil {
		t.Fatal(err)
	}
	if owners, err := db.MailRuleTransferOwners(ctx); err != nil || len(owners) != 0 {
		t.Fatalf("owners after = %v, %v", owners, err)
	}
}

// Running a rule by hand counts the messages it queued a move or a copy to
// another account of, though they are still in their folder.
func TestRunMailRuleCountsMailForAnotherAccount(t *testing.T) {
	for _, action := range []models.MailRuleAction{{Kind: "move", Folder: &models.MailRuleFolderTarget{FolderID: "keep2"}}, copyTo("keep2")} {
		t.Run(action.Kind, func(t *testing.T) {
			db := newMailRulesTestDB(t, "imap")
			addSecondMailRulesAccount(t, db)
			rolls := arrive(t, db, "inbox", SyncMessage{MessageID: "<rolls@example.org>", Subject: "Fresh rolls", FromEmail: "orders@harbor-bakery.example"})
			other := arrive(t, db, "inbox", SyncMessage{MessageID: "<choir@example.org>", Subject: "Choir on Tuesday", FromEmail: "alex@example.com"})
			rule := saveTestRule(t, db, models.MailRule{Name: "Keep elsewhere", Conditions: fromBakery(), Actions: []models.MailRuleAction{action}})
			for _, want := range []MailRuleRunResult{{Changed: map[string]int{"acc": 1}, Unchanged: 1}, {Changed: map[string]int{}, Unchanged: 2}} {
				got, err := db.RunMailRuleNow(t.Context(), "default", rule.ID, MailRuleRunScope{AccountID: "acc", Folder: models.MailRuleFolderTarget{Role: "inbox"}}, []int64{rolls, other}, nil)
				if err != nil || !maps.Equal(got.Changed, want.Changed) || got.Unchanged != want.Unchanged || got.Failed != 0 {
					t.Fatalf("run = %+v, %v, want %+v", got, err, want)
				}
			}
		})
	}
}

func copyTo(folderID string) models.MailRuleAction {
	return models.MailRuleAction{Kind: "copy", Folder: &models.MailRuleFolderTarget{FolderID: folderID}}
}

func queuedTransfers(t *testing.T, db *DB) []MailRuleTransfer {
	t.Helper()
	queued, err := db.ListMailRuleTransfers(t.Context(), "default", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return queued
}

func lastRunText(t *testing.T, db *DB) string {
	t.Helper()
	runs := ruleRuns(t, db)
	if len(runs) == 0 {
		t.Fatal("no activity")
	}
	return mailrules.DetailText(context.Background(), runs[0].Detail)
}

// A rule that copies mail to another account's folder leaves the message
// where it is and queues the copy. Mail of the folder's own account isn't
// copied, nor a message the folder has already.
func TestMailRuleQueuesCopyToAnotherAccount(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	addSecondMailRulesAccount(t, db)
	ctx := t.Context()
	rule := saveTestRule(t, db, models.MailRule{Name: "Keep a copy", Conditions: fromBakery(), Actions: []models.MailRuleAction{copyTo("keep2")}})
	sent := time.Date(2025, 3, 3, 10, 0, 0, 0, time.UTC)
	id := arrive(t, db, "inbox", SyncMessage{MessageID: "<rolls@example.org>", Subject: "Fresh rolls", FromEmail: "orders@harbor-bakery.example", DateSent: sent})
	if _, err := db.ApplyPendingMailRules(ctx, "acc"); err != nil {
		t.Fatal(err)
	}
	queued := queuedTransfers(t, db)
	if len(queued) != 1 || queued[0].MessageID != id || queued[0].TargetFolderID != "keep2" || !queued[0].Copy || queued[0].ForGood || queued[0].Waits {
		t.Fatalf("queued = %+v", queued)
	}
	if folders := visibleFolders(t, db, id); folders != "inbox" {
		t.Fatalf("copied message is in %q", folders)
	}
	if text := lastRunText(t, db); text != "copying to “Keep” in sky@example.org" {
		t.Fatalf("activity = %q", text)
	}
	if after, err := db.ListMailRuleTransfers(ctx, "default", queued[0].ID, 100); err != nil || len(after) != 0 {
		t.Fatalf("queued after the last = %+v, %v", after, err)
	}

	// Once the copy is there, running the rule on the Inbox finds nothing
	// to do.
	if err := db.DeleteMailRuleTransfers(ctx, "default", []int64{queued[0].ID}); err != nil {
		t.Fatal(err)
	}
	if matches, _, _, err := scanAll(t, db, rule.ID, inboxScope(), nil); err != nil || !slices.Equal(matches, []int64{id}) {
		t.Fatalf("before the copy is there: %v, %v", matches, err)
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{AccountID: "acc2", FolderID: "keep2", RemoteUID: 7, MessageID: "<rolls@example.org>", Subject: "Fresh rolls",
		FromEmail: "orders@harbor-bakery.example", DateSent: sent, Arrived: true}}); err != nil {
		t.Fatal(err)
	}
	if matches, _, _, err := scanAll(t, db, rule.ID, inboxScope(), nil); err != nil || len(matches) != 0 {
		t.Fatalf("with the copy there: %v, %v", matches, err)
	}
	// A different message that only has the same Message-ID is no copy.
	for _, change := range []struct{ column, other, own string }{
		{"subject", "Stale rolls", "Fresh rolls"},
		{"from_email", "orders@other-bakery.example", "orders@harbor-bakery.example"},
		{"date_sent", "2025-03-04 10:00:00", "2025-03-03 10:00:00"},
	} {
		for _, value := range []string{change.other, change.own} {
			if _, err := db.Write().Exec(`UPDATE messages SET `+change.column+` = ? WHERE account_id = 'acc2'`, value); err != nil {
				t.Fatal(err)
			}
			var want []int64
			if value == change.other {
				want = []int64{id}
			}
			if matches, _, _, err := scanAll(t, db, rule.ID, inboxScope(), nil); err != nil || !slices.Equal(matches, want) {
				t.Fatalf("with %s %q there: %v, %v; want %v", change.column, value, matches, err, want)
			}
		}
	}

	// The copy arriving in the folder's account isn't copied in turn.
	if _, err := db.ApplyPendingMailRules(ctx, "acc2"); err != nil {
		t.Fatal(err)
	}
	if text := lastRunText(t, db); text != "not copied: the folder is in the same account" || len(queuedTransfers(t, db)) != 0 {
		t.Fatalf("mail of the folder's account: %q, queued %+v", text, queuedTransfers(t, db))
	}

	// A rule for that account alone could never copy.
	rule.AccountsChosen, rule.AccountIDs = true, []string{"acc2"}
	if _, err := db.SaveMailRuleGuarded(ctx, "default", rule, nil); !errors.Is(err, mailrules.ErrCopyFolder) {
		t.Fatalf("copy within the rule's only account = %v", err)
	}
}

// A rule can copy a message and move it as well. A copy of a message moved
// within its account waits until the server has moved it, and a move to
// another account waits for the message's copies.
func TestMailRuleCopiesAndMoves(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	addSecondMailRulesAccount(t, db)
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{{ID: "trips2", AccountID: "acc2", RemoteID: "Trips", Name: "Trips", Role: "custom", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	rule := saveTestRule(t, db, models.MailRule{Conditions: fromBakery(), Actions: []models.MailRuleAction{{Kind: "archive"}, copyTo("keep2")}})
	id := arrive(t, db, "inbox", SyncMessage{MessageID: "<rolls@example.org>", Subject: "Fresh rolls", FromEmail: "orders@harbor-bakery.example"})
	if _, err := db.ApplyPendingMailRules(ctx, "acc"); err != nil {
		t.Fatal(err)
	}
	if folders := visibleFolders(t, db, id); folders != "archive" {
		t.Fatalf("message is in %q", folders)
	}
	if queued := queuedTransfers(t, db); len(queued) != 1 || !queued[0].Copy || !queued[0].Waits {
		t.Fatalf("copy of a message being moved = %+v", queued)
	}
	// It doesn't wait for good when the server never says where it is.
	if _, err := db.Write().Exec(`UPDATE mail_rule_transfers SET created_at = datetime('now', '-2 days')`); err != nil {
		t.Fatal(err)
	}
	if queued := queuedTransfers(t, db); queued[0].Waits {
		t.Fatalf("copy still waits after two days: %+v", queued)
	}
	if _, err := db.Write().Exec(`UPDATE mail_rule_transfers SET created_at = CURRENT_TIMESTAMP`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE message_folder_state SET remote_uid = 900 WHERE message_id = ? AND folder_id = 'archive'`, id); err != nil {
		t.Fatal(err)
	}
	if queued := queuedTransfers(t, db); queued[0].Waits {
		t.Fatalf("copy of a moved message still waits: %+v", queued)
	}
	if err := db.DeleteMailRuleTransfers(ctx, "default", []int64{queuedTransfers(t, db)[0].ID}); err != nil {
		t.Fatal(err)
	}

	rule.Actions = []models.MailRuleAction{{Kind: "move", ForGood: true, Folder: &models.MailRuleFolderTarget{FolderID: "trips2"}}, copyTo("keep2")}
	if _, err := db.SaveMailRuleGuarded(ctx, "default", rule, nil); err != nil {
		t.Fatal(err)
	}
	second := arrive(t, db, "inbox", SyncMessage{MessageID: "<buns@example.org>", Subject: "Fresh buns", FromEmail: "orders@harbor-bakery.example"})
	if _, err := db.ApplyPendingMailRules(ctx, "acc"); err != nil {
		t.Fatal(err)
	}
	queued := queuedTransfers(t, db)
	if len(queued) != 2 || queued[0].MessageID != second || !queued[0].Copy || queued[0].Waits || queued[1].Copy || !queued[1].ForGood || !queued[1].Waits {
		t.Fatalf("copy and move = %+v", queued)
	}
	if err := db.DeleteMailRuleTransfers(ctx, "default", []int64{queued[0].ID}); err != nil {
		t.Fatal(err)
	}
	if queued = queuedTransfers(t, db); len(queued) != 1 || queued[0].Waits {
		t.Fatalf("move once the copy left the queue = %+v", queued)
	}
}

// Two rules can name the same folder, one to copy mail there and one to
// move it: the message goes there once, and the move is what counts.
func TestMailRuleMoveTakesTheCopysPlace(t *testing.T) {
	for name, actions := range map[string][]models.MailRuleAction{
		"copy first": {copyTo("keep2"), {Kind: "move", Folder: &models.MailRuleFolderTarget{FolderID: "keep2"}}},
		"move first": {{Kind: "move", Folder: &models.MailRuleFolderTarget{FolderID: "keep2"}}, copyTo("keep2")},
	} {
		t.Run(name, func(t *testing.T) {
			db := newMailRulesTestDB(t, "imap")
			addSecondMailRulesAccount(t, db)
			for _, action := range actions {
				saveTestRule(t, db, models.MailRule{Name: action.Kind, Conditions: fromBakery(), Actions: []models.MailRuleAction{action}})
			}
			arrive(t, db, "inbox", SyncMessage{MessageID: "<rolls@example.org>", Subject: "Fresh rolls", FromEmail: "orders@harbor-bakery.example"})
			if _, err := db.ApplyPendingMailRules(t.Context(), "acc"); err != nil {
				t.Fatal(err)
			}
			if queued := queuedTransfers(t, db); len(queued) != 1 || queued[0].Copy || queued[0].ForGood || queued[0].Waits {
				t.Fatalf("queued = %+v", queued)
			}
		})
	}
}

// Two rules can copy the mail of two accounts to each other. A message
// without a Message-ID can't be told from its copy, so one in a folder that
// takes copies isn't copied on; elsewhere it is copied like any other.
func TestMailRuleDoesNotCopyCopiesWithoutMessageID(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	addSecondMailRulesAccount(t, db)
	ctx := t.Context()
	saveTestRule(t, db, models.MailRule{Name: "Here", AccountsChosen: true, AccountIDs: []string{"acc2"}, Conditions: fromBakery(), Actions: []models.MailRuleAction{copyTo("receipts")}})
	saveTestRule(t, db, models.MailRule{Name: "There", AccountsChosen: true, AccountIDs: []string{"acc"}, Conditions: fromBakery(), Actions: []models.MailRuleAction{copyTo("keep2")}})
	arrive(t, db, "receipts", SyncMessage{MessageID: "<receipts-41@sync.gofer>", Subject: "Fresh rolls", FromEmail: "orders@harbor-bakery.example"})
	if _, err := db.ApplyPendingMailRules(ctx, "acc"); err != nil {
		t.Fatal(err)
	}
	if text := lastRunText(t, db); text != "not copied: the message may itself be a copy" || len(queuedTransfers(t, db)) != 0 {
		t.Fatalf("a possible copy: %q, queued %+v", text, queuedTransfers(t, db))
	}
	arrive(t, db, "inbox", SyncMessage{MessageID: "<inbox-42@sync.gofer>", Subject: "Fresh buns", FromEmail: "orders@harbor-bakery.example"})
	if _, err := db.ApplyPendingMailRules(ctx, "acc"); err != nil {
		t.Fatal(err)
	}
	if queued := queuedTransfers(t, db); len(queued) != 1 || !queued[0].Copy {
		t.Fatalf("a message without a Message-ID in the Inbox: %+v", queued)
	}
}

// The rules list finds the folders a rule moves mail into as the rule finds
// them when it runs: a folder every account has in each account the rule
// is for, a folder by its saved name once its ID changed, and another
// account's folder. Rules turned off count; Local folders and rules that
// move no mail add nothing.
func TestMailRuleDestinations(t *testing.T) {
	db := newMailRulesTestDB(t, "imap")
	addSecondMailRulesAccount(t, db)
	ctx := t.Context()
	if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('local', 'default', 'local', '')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "archive2", AccountID: "acc2", RemoteID: "Archive", Name: "Archive", Role: "archive", Selectable: true},
		{ID: "local-trash", AccountID: "local", RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true},
		{ID: "local-trips", AccountID: "local", RemoteID: "Trips", Name: "Trips", Role: "custom", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	move := func(folderID string) models.MailRuleAction {
		return models.MailRuleAction{Kind: "move", Folder: &models.MailRuleFolderTarget{FolderID: folderID}}
	}
	archive := saveTestRule(t, db, models.MailRule{Name: "Old newsletters", Conditions: fromBakery(), Actions: []models.MailRuleAction{{Kind: "archive"}}})
	receipts := saveTestRule(t, db, models.MailRule{Name: "Receipts", AccountsChosen: true, AccountIDs: []string{"acc"}, Conditions: fromBakery(),
		Actions: []models.MailRuleAction{{Kind: "star"}, move("receipts")}})
	elsewhere := saveTestRule(t, db, models.MailRule{Name: "Keep elsewhere", AccountsChosen: true, AccountIDs: []string{"acc"}, Conditions: fromBakery(), Actions: []models.MailRuleAction{move("keep2")}})
	// A copy counts from the accounts other than its folder's.
	copies := saveTestRule(t, db, models.MailRule{Name: "Keep a copy", Conditions: fromBakery(), Actions: []models.MailRuleAction{{Kind: "star"}, copyTo("keep2")}})
	trips := saveTestRule(t, db, models.MailRule{Name: "Trips", Conditions: fromBakery(), Actions: []models.MailRuleAction{move("local-trips")}})
	spam := saveTestRule(t, db, models.MailRule{Name: "Spam on sky", AccountsChosen: true, AccountIDs: []string{"acc2"}, Conditions: fromBakery(), Actions: []models.MailRuleAction{{Kind: "spam"}}})
	star := saveTestRule(t, db, models.MailRule{Name: "Star", Conditions: fromBakery(), Actions: []models.MailRuleAction{{Kind: "star"}}})
	off := saveTestRule(t, db, models.MailRule{Name: "Lunch on Friday?", Conditions: fromBakery(), Actions: []models.MailRuleAction{{Kind: "trash"}}})
	if err := db.SetMailRuleEnabledGuarded(ctx, "default", off.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	// Renamed elsewhere and back, an IMAP folder comes back with a new ID.
	if _, err := db.Write().Exec(`DELETE FROM folders WHERE id = 'receipts'`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{{ID: "receipts-2", AccountID: "acc", RemoteID: "Receipts", Name: "Receipts", Role: "custom", Selectable: true}}); err != nil {
		t.Fatal(err)
	}

	rules, err := db.ListMailRules(ctx, "default")
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.MailRuleDestinations(ctx, "default", rules)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		name string
		id   string
		want []string
	}{
		{"Archive, in each account", archive.ID, []string{"archive", "archive2"}},
		{"a folder found by its name", receipts.ID, []string{"receipts-2"}},
		{"another account's folder", elsewhere.ID, []string{"keep2"}},
		{"a copy", copies.ID, []string{"keep2"}},
		{"a Local folder, from every account", trips.ID, []string{"local-trips"}},
		{"Spam where there is none", spam.ID, nil},
		{"no move", star.ID, nil},
		{"a rule turned off, not in Local folders", off.ID, []string{"trash"}},
	} {
		if !slices.Equal(got[check.id], check.want) {
			t.Errorf("%s: folders = %v, want %v", check.name, got[check.id], check.want)
		}
	}
	if none, err := db.MailRuleDestinations(ctx, "default", nil); err != nil || len(none) != 0 {
		t.Fatalf("no rules = %v, %v", none, err)
	}
}
