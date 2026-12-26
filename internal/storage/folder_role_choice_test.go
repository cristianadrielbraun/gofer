package storage

import (
	"maps"
	"path/filepath"
	"slices"
	"testing"
)

// Folders from before have no role chosen, and only roles that can be chosen,
// each on a different listed folder of the owner's IMAP account, are kept.
func TestFolderRoleChoices(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "migration.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Write().Exec(`INSERT INTO users(id,username,username_normalized) VALUES('owner','owner','owner'),('other','other','other');
 INSERT INTO accounts(id,user_id,provider,email_address) VALUES
  ('acc_a','owner','imap','ana@example.test'),('acc_b','owner','imap','ben@example.test'),
  ('acc_g','owner','gmail','gil@example.test'),('acc_o','other','imap','olga@example.test');
 INSERT INTO folders(id,account_id,remote_id,name,role,selectable) VALUES
  ('f_inbox','acc_a','INBOX','Inbox','inbox',1),
  ('f_bin','acc_a','Corbeille','Corbeille','custom',1),
  ('f_old','acc_a','Old deleted','Old deleted','custom',1),
  ('f_parent','acc_a','Projects','Projects','custom',0),
  ('f_b','acc_b','Corbeille','Corbeille','custom',1),
  ('f_g','acc_g','[Gmail]/Trash','Trash','trash',1);
 ALTER TABLE folders DROP COLUMN role_choice; DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(129);`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrateV129ToV130(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	choices := func() map[string]string {
		t.Helper()
		got, err := db.FolderRoleChoices(ctx, "acc_a")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := choices(); len(got) != 0 {
		t.Fatalf("after migration = %v", got)
	}
	roles := func() map[string]string {
		t.Helper()
		rows, err := db.Read().QueryContext(ctx, `SELECT id, role FROM folders WHERE account_id = 'acc_a'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]string{}
		for rows.Next() {
			var id, role string
			if err := rows.Scan(&id, &role); err != nil {
				t.Fatal(err)
			}
			got[id] = role
		}
		return got
	}

	if err := db.SetFolderRoleChoices(ctx, "owner", "acc_a", map[string]string{"trash": "f_bin", "archive": "f_old"}); err != nil {
		t.Fatal(err)
	}
	if got := choices(); !maps.Equal(got, map[string]string{"Corbeille": "trash", "Old deleted": "archive"}) {
		t.Fatalf("after choosing = %v", got)
	}

	for name, refused := range map[string]struct {
		user, account string
		choices       map[string]string
	}{
		"the inbox":           {"owner", "acc_a", map[string]string{"inbox": "f_old"}},
		"the inbox folder":    {"owner", "acc_a", map[string]string{"trash": "f_inbox"}},
		"an unknown role":     {"owner", "acc_a", map[string]string{"starred": "f_old"}},
		"one folder twice":    {"owner", "acc_a", map[string]string{"trash": "f_old", "archive": "f_old"}},
		"another's folder":    {"owner", "acc_a", map[string]string{"trash": "f_b"}},
		"no such folder":      {"owner", "acc_a", map[string]string{"trash": "f_gone"}},
		"a folder of folders": {"owner", "acc_a", map[string]string{"trash": "f_parent"}},
		"another's account":   {"owner", "acc_o", map[string]string{}},
		"not IMAP":            {"owner", "acc_g", map[string]string{"trash": "f_g"}},
	} {
		if err := db.SetFolderRoleChoices(ctx, refused.user, refused.account, refused.choices); err != ErrFolderRoleChoice {
			t.Fatalf("%s: SetFolderRoleChoices = %v", name, err)
		}
	}
	if got := choices(); !maps.Equal(got, map[string]string{"Corbeille": "trash", "Old deleted": "archive"}) {
		t.Fatalf("after refused choices = %v", got)
	}

	if err := db.SetFolderRoleChoices(ctx, "owner", "acc_a", map[string]string{"trash": "f_old"}); err != nil {
		t.Fatal(err)
	}
	if got := choices(); !maps.Equal(got, map[string]string{"Old deleted": "trash"}) {
		t.Fatalf("after choosing again = %v", got)
	}
	// The chosen folder takes the role at once, from the folder that had it;
	// one left out keeps it until the folders are synced.
	if got := roles(); !maps.Equal(got, map[string]string{"f_inbox": "inbox", "f_bin": "custom", "f_old": "trash", "f_parent": "custom"}) {
		t.Fatalf("roles after choosing again = %v", got)
	}
	if missing, err := db.MissingFolderRoles(ctx, "acc_a", "imap"); err != nil || !slices.Equal(missing, []string{"sent", "drafts", "junk", "archive"}) {
		t.Fatalf("MissingFolderRoles = %v, %v", missing, err)
	}
	// Without an inbox the folders haven't been listed yet, and only IMAP
	// accounts have roles to choose.
	for account, provider := range map[string]string{"acc_b": "imap", "acc_g": "gmail"} {
		if missing, err := db.MissingFolderRoles(ctx, account, provider); err != nil || missing != nil {
			t.Fatalf("MissingFolderRoles(%s) = %v, %v", account, missing, err)
		}
	}
	if err := db.SetFolderRoleChoices(ctx, "owner", "acc_a", nil); err != nil {
		t.Fatal(err)
	}
	if got := choices(); len(got) != 0 {
		t.Fatalf("after clearing = %v", got)
	}
}

// Roles are chosen per set of folders: the account's own, among its own
// folders only, and each shared mailbox's, among that mailbox's folders,
// where they set the folder's role inside the mailbox. Saving one set leaves
// the choices of a set it doesn't name, as a mailbox turned off, alone.
func TestFolderRoleChoicesInSharedMailboxes(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "shared-roles.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	if _, err := db.Write().Exec(`INSERT INTO users(id,username,username_normalized) VALUES('owner','owner','owner')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,email_address) VALUES('acc','owner','imap','ana@example.test')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "own_inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "own_sent", AccountID: "acc", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "own_bin", AccountID: "acc", RemoteID: "Corbeille", Name: "Corbeille", Role: "custom", Selectable: true},
		{ID: "sup_root", AccountID: "acc", RemoteID: "Shared/support", Name: "support", Role: "custom", Selectable: false, SharedMailbox: "support@example.test", SharedRole: "root"},
		{ID: "sup_inbox", AccountID: "acc", RemoteID: "Shared/support/INBOX", Name: "Inbox", Role: "custom", Selectable: true, SharedMailbox: "support@example.test", SharedRole: "inbox"},
		{ID: "sup_sent", AccountID: "acc", RemoteID: "Shared/support/Sent", Name: "Sent", Role: "custom", Selectable: true, SharedMailbox: "support@example.test", SharedRole: "sent"},
		{ID: "sup_gesendet", AccountID: "acc", RemoteID: "Shared/support/Gesendet", Name: "Gesendet", Role: "custom", Selectable: true, SharedMailbox: "support@example.test", SharedRole: "custom"},
		{ID: "sup_papierkorb", AccountID: "acc", RemoteID: "Shared/support/Papierkorb", Name: "Papierkorb", Role: "custom", Selectable: true, SharedMailbox: "support@example.test", SharedRole: "custom"},
		{ID: "sales_bin", AccountID: "acc", RemoteID: "Shared/sales/Bin", Name: "Bin", Role: "custom", Selectable: true, SharedMailbox: "sales@example.test", SharedRole: "custom"},
	}); err != nil {
		t.Fatal(err)
	}
	roles := func() map[string]string {
		t.Helper()
		folders, err := db.ListFolderRoleFolders(ctx, "acc")
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, f := range folders {
			got[f.ID] = f.Role + "/" + f.SharedRole + "/" + f.RoleChoice
		}
		return got
	}

	for name, refused := range map[string]map[string]map[string]string{
		"a shared folder as the account's own":  {"": {"trash": "sup_papierkorb"}},
		"the account's folder in a mailbox":     {"support@example.test": {"trash": "own_bin"}},
		"another mailbox's folder":              {"support@example.test": {"trash": "sales_bin"}},
		"a shared mailbox's inbox":              {"support@example.test": {"trash": "sup_inbox"}},
		"the folder that only holds a mailbox":  {"support@example.test": {"trash": "sup_root"}},
		"one folder for two roles in a mailbox": {"support@example.test": {"trash": "sup_gesendet", "sent": "sup_gesendet"}},
	} {
		if err := db.SetFolderRoleChoicesIn(ctx, "owner", "acc", refused); err != ErrFolderRoleChoice {
			t.Fatalf("%s: SetFolderRoleChoicesIn = %v", name, err)
		}
	}

	if err := db.SetFolderRoleChoicesIn(ctx, "owner", "acc", map[string]map[string]string{
		"":                     {"trash": "own_bin"},
		"support@example.test": {"sent": "sup_gesendet", "trash": "sup_papierkorb"},
		"sales@example.test":   {"trash": "sales_bin"},
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"own_sent": "sent//", "own_bin": "trash//trash",
		"sup_sent": "custom/custom/", "sup_gesendet": "custom/sent/sent", "sup_papierkorb": "custom/trash/trash",
		"sup_inbox": "custom/inbox/", "sales_bin": "custom/trash/trash",
	}
	got := roles()
	for id, w := range want {
		if got[id] != w {
			t.Errorf("after saving, %s = %q, want %q", id, got[id], w)
		}
	}
	if choices, err := db.FolderRoleChoices(ctx, "acc"); err != nil || choices["Shared/support/Gesendet"] != "sent" || choices["Corbeille"] != "trash" {
		t.Fatalf("choices for sync = %v, %v", choices, err)
	}

	// Saving the account's own and support's, with sales turned off and so
	// not in the dialog, leaves sales's choice.
	if err := db.SetFolderRoleChoicesIn(ctx, "owner", "acc", map[string]map[string]string{"": {}, "support@example.test": {"sent": "sup_gesendet"}}); err != nil {
		t.Fatal(err)
	}
	got = roles()
	if got["sales_bin"] != "custom/trash/trash" || got["sup_papierkorb"] != "custom/trash/" || got["own_bin"] != "trash//" {
		t.Fatalf("after saving without sales: sales %q, support's Papierkorb %q, own bin %q", got["sales_bin"], got["sup_papierkorb"], got["own_bin"])
	}
}

// One of the Local folders can be made the Inbox and one the Spam folder.
// With no sync to follow, the role, icon and place change at once, and go
// back when the role goes to another folder or to none.
func TestLocalFolderRoleChoices(t *testing.T) {
	db := newLocalFoldersTestDB(t)
	ctx := t.Context()
	account, err := db.EnsureLocalFoldersAccount(ctx, "robin")
	if err != nil {
		t.Fatal(err)
	}
	sams, err := db.EnsureLocalFoldersAccount(ctx, "sam")
	if err != nil {
		t.Fatal(err)
	}
	archive, trash := LocalFolderID(account, "archive"), LocalFolderID(account, "trash")
	received, unwanted, trips := addLocalTestFolder(t, db, account, "", "Received"), addLocalTestFolder(t, db, account, "", "Unwanted"), addLocalTestFolder(t, db, account, "", "Trips")
	discarded := addLocalTestFolder(t, db, account, trash, "Discarded")
	inDiscarded := addLocalTestFolder(t, db, account, discarded, "Deeper")
	samsFolder := addLocalTestFolder(t, db, sams, "", "Received")

	// state is each folder's role, chosen role and icon, in the order the
	// sidebar lists them.
	state := func() []string {
		t.Helper()
		rows, err := db.Read().QueryContext(ctx, `SELECT name || ' ' || role || ' ' || role_choice || ' ' || icon FROM folders
			WHERE account_id = ? AND parent_id IS NULL ORDER BY sort_order, name`, account)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			got = append(got, line)
		}
		return got
	}
	before := state()
	choose := func(step string, choices map[string]string, want ...string) {
		t.Helper()
		if err := db.SetFolderRoleChoices(ctx, "robin", account, choices); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got := state(); !slices.Equal(got, want) {
			t.Fatalf("%s:\n got %q\nwant %q", step, got, want)
		}
	}

	refused := func(when string) {
		t.Helper()
		kept := state()
		for name, attempt := range map[string]struct {
			user, account string
			choices       map[string]string
		}{
			"Archive":           {"robin", account, map[string]string{"inbox": archive}},
			"Trash":             {"robin", account, map[string]string{"junk": trash}},
			"in Trash":          {"robin", account, map[string]string{"inbox": discarded}},
			"deep in Trash":     {"robin", account, map[string]string{"inbox": inDiscarded}},
			"another's folder":  {"robin", account, map[string]string{"inbox": samsFolder}},
			"no such folder":    {"robin", account, map[string]string{"inbox": "gone"}},
			"one folder twice":  {"robin", account, map[string]string{"inbox": trips, "junk": trips}},
			"a role to send":    {"robin", account, map[string]string{"sent": trips}},
			"a fixed role":      {"robin", account, map[string]string{"archive": trips}},
			"another's account": {"robin", sams, map[string]string{"inbox": samsFolder}},
		} {
			if err := db.SetFolderRoleChoices(ctx, attempt.user, attempt.account, attempt.choices); err != ErrFolderRoleChoice {
				t.Errorf("%s, %s: SetFolderRoleChoices = %v", when, name, err)
			}
		}
		if got := state(); !slices.Equal(got, kept) {
			t.Fatalf("%s, refused choices changed the folders:\n got %q\nwant %q", when, got, kept)
		}
	}
	refused("with no roles")

	choose("the first choice", map[string]string{"inbox": received, "junk": unwanted},
		"Received inbox inbox inbox", "Archive archive  archive", "Unwanted junk junk alert-circle", "Trash trash  trash", "Trips custom  folder")
	refused("with both roles")
	choose("the same again", map[string]string{"inbox": received, "junk": unwanted},
		"Received inbox inbox inbox", "Archive archive  archive", "Unwanted junk junk alert-circle", "Trash trash  trash", "Trips custom  folder")
	choose("swapped", map[string]string{"inbox": unwanted, "junk": received},
		"Unwanted inbox inbox inbox", "Archive archive  archive", "Received junk junk alert-circle", "Trash trash  trash", "Trips custom  folder")
	choose("another Inbox, no Spam", map[string]string{"inbox": trips},
		"Trips inbox inbox inbox", "Archive archive  archive", "Trash trash  trash", "Unwanted custom  folder", "Received custom  folder")
	choose("none", nil,
		"Archive archive  archive", "Trash trash  trash", "Unwanted custom  folder", "Received custom  folder", "Trips custom  folder")
	if got := len(state()); got != len(before) {
		t.Fatalf("%d folders, had %d", got, len(before))
	}
}

// Mail in the Local folder chosen as the Inbox shows and counts in the
// unified Inbox, unless Local folders are turned off or left out of it.
func TestLocalInboxIsInTheUnifiedInbox(t *testing.T) {
	db := newLocalFoldersTestDB(t)
	ctx := t.Context()
	account, err := db.EnsureLocalFoldersAccount(ctx, "robin")
	if err != nil {
		t.Fatal(err)
	}
	received := addLocalTestFolder(t, db, account, "", "Received")
	addLocalTestMessage(t, db, account, received, "Garden plans")
	check := func(when string, want int) {
		t.Helper()
		page, err := db.GetEmailsRangeForUser(ctx, "robin", "inbox", 0, 10)
		if err != nil || len(page.Emails) != want {
			t.Errorf("%s: unified Inbox = %+v, %v; want %d", when, page, err, want)
		}
		counts, err := db.GetAllFolderUnreadCounts(ctx, "robin")
		if err != nil || counts["inbox"] != want {
			t.Errorf("%s: unread in the unified Inbox = %d, %v; want %d", when, counts["inbox"], err, want)
		}
	}
	check("with no Inbox chosen", 0)
	if err := db.SetFolderRoleChoices(ctx, "robin", account, map[string]string{"inbox": received}); err != nil {
		t.Fatal(err)
	}
	check("chosen", 1)
	hideLocalFolders(t, db, account, true)
	check("turned off", 0)
	hideLocalFolders(t, db, account, false)
	if err := db.SetUISettings(ctx, "robin", map[string]string{unifiedFolderAccountSettingKey("inbox", account): "false"}); err != nil {
		t.Fatal(err)
	}
	check("left out of the unified Inbox", 0)
	if err := db.SetFolderRoleChoices(ctx, "robin", account, nil); err != nil {
		t.Fatal(err)
	}
	check("no longer chosen", 0)
}
