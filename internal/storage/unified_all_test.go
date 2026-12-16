package storage

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// The unified All folder lists every folder of its accounts but Spam and
// Trash, each message once however many of its folders it is in, and
// leaves out accounts turned off for it and turned-off Local folders.
func TestUnifiedAllListsEveryFolderButSpamAndTrashOnce(t *testing.T) {
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc_a', 'default', 'jmap', 'alex@example.com'), ('acc_b', 'default', 'jmap', 'sam@example.com')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, email_address, provider, hidden) VALUES ('local', 'default', '', 'local', 1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "a_inbox", AccountID: "acc_a", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "a_sent", AccountID: "acc_a", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "a_work", AccountID: "acc_a", Name: "Work", Selectable: true},
		{ID: "a_spam", AccountID: "acc_a", Name: "Spam", Role: "junk", Selectable: true},
		{ID: "a_trash", AccountID: "acc_a", Name: "Trash", Role: "trash", Selectable: true},
		{ID: "b_inbox", AccountID: "acc_b", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "local_notes", AccountID: "local", Name: "Notes", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	message := func(account, folder string, uid uint32, id, subject string, read bool, at time.Duration) SyncMessage {
		return SyncMessage{AccountID: account, FolderID: folder, RemoteUID: uid, MessageID: id, Subject: subject,
			FromEmail: "jordan@example.com", DateSent: now.Add(at), IsRead: read}
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{
		message("acc_a", "a_inbox", 1, "<lunch@example.com>", "Lunch on Friday?", false, -time.Hour),
		message("acc_a", "a_work", 1, "<lunch@example.com>", "Lunch on Friday?", false, -time.Hour),
		message("acc_a", "a_sent", 1, "<reply@example.com>", "Re: Project notes", true, -2*time.Hour),
		message("acc_a", "a_spam", 1, "<offer@example.com>", "Cheap offer", false, -3*time.Hour),
		message("acc_a", "a_trash", 1, "<old@example.com>", "Old reminder", false, -4*time.Hour),
		message("acc_b", "b_inbox", 1, "<book@example.com>", "Book club", false, -5*time.Hour),
		message("local", "local_notes", 1, "<kept@example.com>", "Kept aside", false, -6*time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	subjects := func(filters models.EmailFilters) ([]string, int) {
		t.Helper()
		page, err := db.GetEmailsRangeFilteredForUser(ctx, "default", "all", 0, 50, filters)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, email := range page.Emails {
			got = append(got, email.Subject)
			if email.ThreadCount > 1 {
				t.Errorf("%q counts %d messages, want one", email.Subject, email.ThreadCount)
			}
		}
		sort.Strings(got)
		return got, page.TotalCount
	}
	check := func(name string, want []string, wantUnread int) {
		t.Helper()
		sort.Strings(want)
		for _, filters := range []models.EmailFilters{{}, {ByMessage: true}, {Attachments: false, SortBy: "subject"}} {
			got, total := subjects(filters)
			if total != len(want) || len(got) != len(want) {
				t.Fatalf("%s %+v: All lists %q (total %d), want %q", name, filters, got, total, want)
			}
			for i := range want {
				if got[i] != want[i] {
					t.Fatalf("%s %+v: All lists %q, want %q", name, filters, got, want)
				}
			}
		}
		counts, err := db.GetAllFolderUnreadCounts(ctx, "default")
		if err != nil {
			t.Fatal(err)
		}
		if counts["all"] != wantUnread {
			t.Fatalf("%s: All unread = %d, want %d", name, counts["all"], wantUnread)
		}
	}
	check("every account", []string{"Lunch on Friday?", "Re: Project notes", "Book club"}, 2)

	settings := db.GetUISettings(ctx, "default")
	settings[unifiedFolderAccountSettingKey("all", "acc_b")] = "false"
	if err := db.SetUISettings(ctx, "default", settings); err != nil {
		t.Fatal(err)
	}
	check("acc_b turned off", []string{"Lunch on Friday?", "Re: Project notes"}, 1)

	// The message's place in All is found among the listed rows.
	page, err := db.GetEmailsRangeFilteredForUser(ctx, "default", "all", 0, 50, models.EmailFilters{})
	if err != nil || len(page.Emails) != 2 {
		t.Fatalf("All page = %+v, %v", page, err)
	}
	around, err := db.GetEmailsAroundEmailForUser(ctx, "default", "all", page.Emails[1].ID, 50, models.EmailFilters{}, false)
	if err != nil || around.TotalCount != 2 || len(around.Emails) != 2 {
		t.Fatalf("All around its second message = %+v, %v", around, err)
	}

	// Marking All read leaves Spam, Trash and the accounts All leaves out.
	if _, err := db.MarkFolderReadForUser(ctx, "all", "default", nil); err != nil {
		t.Fatal(err)
	}
	for folder, want := range map[string]int{"a_inbox": 0, "a_work": 0, "a_spam": 1, "a_trash": 1, "b_inbox": 1, "local_notes": 1} {
		var unread int
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM message_folder_state WHERE folder_id = ? AND is_read = 0 AND is_deleted = 0`, folder).Scan(&unread); err != nil {
			t.Fatal(err)
		}
		if unread != want {
			t.Errorf("after marking All read, %s has %d unread, want %d", folder, unread, want)
		}
	}
}
