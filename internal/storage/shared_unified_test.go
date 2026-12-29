package storage

import (
	"context"
	"fmt"
	mailmessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func TestUnifiedFoldersHoldSharedMailboxMail(t *testing.T) {
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', 'jmap', 'user@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "own_inbox", AccountID: "acc", RemoteID: "Inbox", ProviderRemoteID: "a", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "support_inbox", AccountID: "acc", RemoteID: "support@example.com/Inbox", ProviderRemoteID: "z:a", Name: "Inbox", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "inbox"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "acc", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	for i, folder := range []string{"own_inbox", "support_inbox"} {
		if _, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{{
			AccountID: "acc", FolderID: folder, ProviderMessageID: folder + "-1", InternetMessageID: "<" + folder + "@example.com>",
			Subject: folder, FromEmail: "sender@example.com", DateSent: at.Add(time.Duration(i) * time.Minute), DateReceived: at.Add(time.Duration(i) * time.Minute),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.RefreshAccountFolderThreadState(ctx, "acc"); err != nil {
		t.Fatal(err)
	}
	unified := func() int {
		t.Helper()
		page, err := db.GetEmailsRangeForUser(ctx, "default", "inbox", 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		return page.TotalCount
	}
	// Shared mail stays out of unified folders until the user asks for it.
	if got := unified(); got != 1 {
		t.Fatalf("unified inbox by default holds %d messages, want only the account's own", got)
	}
	if err := db.SetSetting(ctx, "default", "ui_settings", `{"shared_mailboxes_in_unified":"true"}`); err != nil {
		t.Fatal(err)
	}
	if got := unified(); got != 2 {
		t.Fatalf("unified inbox holds %d messages, want the shared mailbox's too", got)
	}
	// Its unread badge counts them too.
	if counts, err := db.GetAllFolderUnreadCounts(ctx, "default"); err != nil || counts["inbox"] != 2 {
		t.Fatalf("unified inbox unread = %d, %v; want 2", counts["inbox"], err)
	}
	// The account's own Inbox keeps only its own mail.
	if page, err := db.GetEmailsRangeForUser(ctx, "default", "own_inbox", 0, 10); err != nil || page.TotalCount != 1 {
		t.Fatalf("own inbox = %d, %v", page.TotalCount, err)
	}
	// Turned off, the shared mailbox leaves the unified folders.
	if err := db.SetSharedMailboxEnabled(ctx, "acc", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	if got := unified(); got != 1 {
		t.Fatalf("unified inbox with the shared mailbox off holds %d", got)
	}
	if err := db.SetSharedMailboxEnabled(ctx, "acc", "support@example.com", true); err != nil {
		t.Fatal(err)
	}
	// So does all shared mail when the user takes it out again.
	if err := db.SetSetting(ctx, "default", "ui_settings", `{"shared_mailboxes_in_unified":"false"}`); err != nil {
		t.Fatal(err)
	}
	if got := unified(); got != 1 {
		t.Fatalf("unified inbox with shared mail kept out holds %d", got)
	}
	if counts, err := db.GetAllFolderUnreadCounts(ctx, "default"); err != nil || counts["inbox"] != 1 {
		t.Fatalf("unified inbox unread with shared mail kept out = %d, %v; want 1", counts["inbox"], err)
	}
}

func TestSharedMailboxNames(t *testing.T) {
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', 'jmap', 'user@example.com')`); err != nil {
		t.Fatal(err)
	}
	sharedIdentitiesOn(t, db)
	if err := db.SetSharedMailboxServerNames(ctx, "acc", map[string]string{"support@example.com": "Customer Support"}); err != nil {
		t.Fatal(err)
	}
	changes, _, err := db.ApplySharedMailboxDiscovery(ctx, "acc", []string{"support@example.com", "sales@example.com"}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// A mailbox named ahead of its discovery is still announced as added.
	if len(changes.Added) != 2 {
		t.Fatalf("added = %v", changes.Added)
	}
	identities, err := db.ListAccountIdentitiesInternal(ctx, "acc")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, identity := range identities {
		names[identity.Email] = identity.Name
	}
	// The server's name by default, and one made from the address without.
	if names["support@example.com"] != "Customer Support" || names["sales@example.com"] != "Example Sales" {
		t.Fatalf("identity names = %v", names)
	}
	if err := db.SetSharedMailboxName(ctx, "acc", "support@example.com", "Help desk"); err != nil {
		t.Fatal(err)
	}
	mailboxes, err := db.ListSharedMailboxes(ctx, "acc")
	if err != nil {
		t.Fatal(err)
	}
	shown := map[string]string{}
	for _, m := range mailboxes {
		shown[m.Email] = m.Name
	}
	if shown["support@example.com"] != "Help desk" || shown["sales@example.com"] != "Sales" {
		t.Fatalf("mailbox names = %v", shown)
	}
	if err := db.SetSharedMailboxName(ctx, "acc", "nobody@example.com", "x"); err != ErrSharedMailboxNotFound {
		t.Fatalf("naming an unknown mailbox = %v", err)
	}
}

// A shared mailbox the user turned off is out of sight everywhere, not only
// in the sidebar: search, the folders mail rules offer, the folders the
// folder roles dialog lists, and the Drafts a draft from its address is
// saved in. Turned on again, it is back in all of them.
func TestTurnedOffSharedMailboxStaysOutOfSight(t *testing.T) {
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', 'imap', 'user@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "own_inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "own_drafts", AccountID: "acc", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
		{ID: "support_inbox", AccountID: "acc", RemoteID: "Other Users/support/INBOX", Name: "Inbox", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "inbox"},
		{ID: "support_drafts", AccountID: "acc", RemoteID: "Other Users/support/Drafts", Name: "Drafts", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "drafts"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "acc", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	for _, folder := range []string{"own_inbox", "support_inbox"} {
		if _, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{{
			AccountID: "acc", FolderID: folder, ProviderMessageID: folder + "-1", InternetMessageID: "<" + folder + "@example.com>",
			Subject: "Lunch on Friday?", FromEmail: "alex@example.com", DateSent: at, DateReceived: at,
		}}); err != nil {
			t.Fatal(err)
		}
	}

	seen := func() (search int, rules, roles map[string]bool, drafts string) {
		t.Helper()
		for _, scope := range []models.MailSearchScope{{Kind: models.MailSearchAll}, {Kind: models.MailSearchAccount, AccountID: "acc"}} {
			page, err := db.GetMailSearchPageForUser(ctx, "default", scope, 0, 50, models.EmailFilters{ByMessage: true})
			if err != nil {
				t.Fatal(err)
			}
			search += page.TotalCount
		}
		choices, err := db.ListMailRuleFolderChoices(ctx, "default")
		if err != nil {
			t.Fatal(err)
		}
		rules = map[string]bool{}
		for _, folder := range choices["acc"] {
			rules[folder.ID] = true
		}
		folders, err := db.ListFolderRoleFolders(ctx, "acc")
		if err != nil {
			t.Fatal(err)
		}
		roles = map[string]bool{}
		for _, folder := range folders {
			roles[folder.ID] = true
		}
		if drafts, _, err = db.DraftsFolderFor(ctx, "acc", "support@example.com"); err != nil {
			t.Fatal(err)
		}
		return search, rules, roles, drafts
	}

	if search, rules, roles, drafts := seen(); search != 4 || !rules["support_inbox"] || !roles["support_inbox"] || drafts != "support_drafts" {
		t.Fatalf("with the shared mailbox on: search %d, rules %v, roles %v, drafts %q", search, rules, roles, drafts)
	}
	if err := db.SetSharedMailboxEnabled(ctx, "acc", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	if search, rules, roles, drafts := seen(); search != 2 || rules["support_inbox"] || roles["support_inbox"] || !rules["own_inbox"] || !roles["own_inbox"] || drafts != "own_drafts" {
		t.Fatalf("with the shared mailbox off: search %d, rules %v, roles %v, drafts %q; want only the account's own", search, rules, roles, drafts)
	}
	if err := db.SetSharedMailboxEnabled(ctx, "acc", "support@example.com", true); err != nil {
		t.Fatal(err)
	}
	if search, _, _, drafts := seen(); search != 4 || drafts != "support_drafts" {
		t.Fatalf("turned on again: search %d, drafts %q", search, drafts)
	}
}

// A conversation leaves out the messages that are only in a shared mailbox
// the user turned off, wherever it is counted, shown or acted on as a whole.
// They are back once the mailbox is on again.
func TestConversationLeavesOutTurnedOffMailbox(t *testing.T) {
	db := newFolderThreadTestDB(t)
	ctx := t.Context()
	for _, statement := range []string{
		`UPDATE folders SET shared_mailbox = 'desk@example.org' WHERE id = 'box-archive'`,
		`INSERT INTO shared_mailboxes(account_id, email) VALUES ('acct', 'desk@example.org')`,
		// Message 3 is in both mailboxes, and 5 has a conversation with the
		// shared mailbox only.
		`INSERT INTO messages(id, account_id, thread_id, subject, date_received) VALUES
			(1, 'acct', 'lunch', 'Lunch', '2026-03-01'), (2, 'acct', 'lunch', 'Re: Lunch', '2026-03-02'), (3, 'acct', 'lunch', 'Re: Lunch', '2026-03-03'),
			(4, 'acct', 'keys', 'Keys', '2026-03-04'), (5, 'acct', 'keys', 'Re: Keys', '2026-03-05')`,
		`INSERT INTO message_folder_state(message_id, folder_id, is_read) VALUES
			(1, 'box-inbox', 1), (2, 'box-archive', 0), (3, 'box-archive', 1), (3, 'box-inbox', 1), (4, 'box-archive', 1), (5, 'box-inbox', 1)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	check := func(lunch, keys int, thread, whole string) {
		t.Helper()
		for name, filters := range map[string]models.EmailFilters{"summary": {}, "filtered": {SortBy: "size"}} {
			for _, folder := range []string{"box-inbox", "inbox"} {
				page, err := db.GetEmailsRangeFilteredForUser(ctx, "reader", folder, 0, 10, filters)
				if err != nil {
					t.Fatal(err)
				}
				counts := map[string]int{}
				for _, email := range page.Emails {
					// A message on its own has no count.
					counts[email.ThreadID] = max(email.ThreadCount, 1)
				}
				if counts["lunch"] != lunch || counts["keys"] != keys {
					t.Errorf("%s list of %s counts %v, want %d and %d", name, folder, counts, lunch, keys)
				}
				filters := filters
				filters.ThreadsOnly = true
				if page, err = db.GetEmailsRangeFilteredForUser(ctx, "reader", folder, 0, 10, filters); err != nil {
					t.Fatal(err)
				}
				want := 1
				if keys > 1 {
					want = 2
				}
				if len(page.Emails) != want || page.TotalCount != want {
					t.Errorf("%s list of %s has %d of %d conversations, want %d", name, folder, len(page.Emails), page.TotalCount, want)
				}
			}
		}
		email, err := db.GetEmailByIDForUser(ctx, "1", "reader")
		if err != nil || email.ThreadCount != lunch || email.IsRead != (lunch == 2) {
			t.Errorf("message 1 has %d in its conversation, read %t, %v; want %d", email.ThreadCount, email.IsRead, err, lunch)
		}
		items, err := db.GetThreadMessagesForUser(ctx, "acct", "lunch", "reader")
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, item := range items {
			ids = append(ids, item.ID)
		}
		if got := strings.Join(ids, " "); got != thread {
			t.Errorf("the conversation shows %q, want %q", got, thread)
		}
		infos, err := db.GetThreadMutationInfosForUser(ctx, "acct", "lunch", "reader")
		if err != nil {
			t.Fatal(err)
		}
		ids = nil
		for _, info := range infos {
			ids = append(ids, fmt.Sprint(info.MessageID, "/", info.FolderID))
		}
		slices.Sort(ids)
		if got := strings.Join(ids, " "); got != whole {
			t.Errorf("an action on the whole conversation takes %q, want %q", got, whole)
		}
	}
	on := func() { check(3, 2, "1 2 3", "1/box-inbox 2/box-archive 3/box-archive 3/box-inbox") }
	on()
	if err := db.SetSharedMailboxEnabled(ctx, "acct", "desk@example.org", false); err != nil {
		t.Fatal(err)
	}
	check(2, 1, "1 3", "1/box-inbox 3/box-inbox")
	// Opened from a link, the message left out stands alone.
	if email, err := db.GetEmailByIDForUser(ctx, "2", "reader"); err != nil || email.ThreadCount != 1 || email.IsRead {
		t.Errorf("message 2 = %d in its conversation, read %t, %v", email.ThreadCount, email.IsRead, err)
	}
	if err := db.SetSharedMailboxEnabled(ctx, "acct", "desk@example.org", true); err != nil {
		t.Fatal(err)
	}
	on()
}

// Leaving Spam and Trash out of a search leaves out a shared mailbox's too,
// whose roles are its folders' roles in that mailbox.
func TestSearchWithoutSpamAndTrashLeavesOutASharedMailboxs(t *testing.T) {
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', 'imap', 'user@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "own_inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "own_trash", AccountID: "acc", RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true},
		{ID: "support_inbox", AccountID: "acc", RemoteID: "Other Users/support/INBOX", Name: "Inbox", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "inbox"},
		{ID: "support_trash", AccountID: "acc", RemoteID: "Other Users/support/Trash", Name: "Trash", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "trash"},
		{ID: "support_junk", AccountID: "acc", RemoteID: "Other Users/support/Junk", Name: "Junk", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "junk"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "acc", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	for _, folder := range []string{"own_inbox", "own_trash", "support_inbox", "support_trash", "support_junk"} {
		if _, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{{
			AccountID: "acc", FolderID: folder, ProviderMessageID: folder + "-1", InternetMessageID: "<" + folder + "@example.com>",
			Subject: "Lunch on Friday?", FromEmail: "alex@example.com", DateSent: at, DateReceived: at,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, scope := range []models.MailSearchScope{{Kind: models.MailSearchAll, ExcludeSpamTrash: true}, {Kind: models.MailSearchAccount, AccountID: "acc", ExcludeSpamTrash: true}} {
		page, err := db.GetMailSearchPageForUser(ctx, "default", scope, 0, 50, models.EmailFilters{ByMessage: true})
		if err != nil {
			t.Fatal(err)
		}
		if page.TotalCount != 2 {
			t.Errorf("%s search without Spam and Trash found %d messages, want the two Inboxes'", scope.Kind, page.TotalCount)
		}
	}
}

// A sent message's local copy can be completed in a shared mailbox's Sent as
// in the account's own, so its body is kept there too.
func TestSentBodyIsKeptInASharedMailboxsSent(t *testing.T) {
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', 'imap', 'user@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "support_sent", AccountID: "acc", RemoteID: "Other Users/support/Sent", Name: "Sent", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "sent"},
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{AccountID: "acc", FolderID: "support_sent", MessageID: "<ticket-reply@example.com>", Subject: "Your ticket", FromEmail: "support@example.com", DateSent: at, IsRead: true}}); err != nil {
		t.Fatal(err)
	}
	id, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<ticket-reply@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.PublishSentBody(ctx, id, "acc", "<ticket-reply@example.com>", &mailmessage.ParsedMessage{RawPath: "raw/ticket-reply.eml"}, "text/ticket-reply.txt", ""); err != nil {
		t.Fatalf("keep the body in the shared Sent: %v", err)
	}
	var raw string
	if err := db.Read().QueryRowContext(ctx, `SELECT raw_path FROM messages WHERE id=?`, id).Scan(&raw); err != nil || raw != "raw/ticket-reply.eml" {
		t.Fatalf("raw path %q, %v", raw, err)
	}
}
