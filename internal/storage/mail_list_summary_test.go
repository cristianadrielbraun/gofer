package storage

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

type listedEmail struct {
	ID, Folder, Account       string
	Read, Starred, Attachment bool
	ThreadCount               int
}

func listedEmails(emails []models.Email) []listedEmail {
	out := make([]listedEmail, 0, len(emails))
	for _, e := range emails {
		out = append(out, listedEmail{e.ID, e.FolderID, e.AccountID, e.IsRead, e.IsStarred, e.HasAttachment, e.ThreadCount})
	}
	return out
}

// Lists answered from their source table must match the general query that
// groups every message into list rows, for every filter and sort the source
// supports, both by conversation and message by message.
func TestSummaryListsMatchGeneralQuery(t *testing.T) {
	db := newSummaryListFixture(t)
	ctx := context.Background()

	var cases []models.EmailFilters
	for _, sort := range [][2]string{{"", ""}, {"date", "asc"}, {"sender", "asc"}, {"sender", "desc"}, {"subject", "asc"}} {
		for _, f := range []models.EmailFilters{
			{}, {Unread: true}, {Read: true}, {Starred: true}, {Attachments: true}, {NoAttach: true},
			{ThreadsOnly: true}, {NoThreads: true}, {Unread: true, Starred: true}, {AccountID: "second"},
			{Unread: true, Attachments: true, ThreadsOnly: true},
			// Searches keep conversations with a match in any message.
			{Query: "invoice"}, {Query: "inv"}, {Query: "subject 7"}, {Body: "budget"},
			{Query: "invoice", Body: "budget"}, {Query: "invoice", Unread: true, AccountID: "second"},
			{Query: "nothing-matches-this"}, {Query: "!!"}, {Query: "collision"},
			// Read messages opened in the Unread list stay in it, 401
			// sharing a conversation key with the first account.
			{Unread: true, KeepRead: keptReadFixtureIDs}, {Unread: true, Starred: true, KeepRead: keptReadFixtureIDs},
			{Query: "invoice", Unread: true, KeepRead: keptReadFixtureIDs},
		} {
			f.SortBy, f.SortOrder = sort[0], sort[1]
			cases = append(cases, f)
			f.ByMessage = true
			cases = append(cases, f)
		}
	}
	compared := 0
	for _, folder := range []string{"box-inbox", "box-archive", "inbox", "archive"} {
		for _, filters := range cases {
			name := fmt.Sprintf("%s %+v", folder, filters)
			if !summaryFiltersOnly(filters) {
				t.Fatalf("%s: not served from summaries", name)
			}
			var want []models.Email
			var err error
			var page *models.EmailPage
			var count int
			if isUnifiedFolderID(folder) {
				want, err = db.listEmailsFilteredForUser(ctx, "reader", folder, 0, 1000, filters)
				if err == nil {
					page, err = db.GetEmailsRangeFilteredForUser(ctx, "reader", folder, 0, 1000, filters)
				}
				if err == nil {
					count, err = db.GetFolderEmailCountFilteredForUser(ctx, "reader", folder, filters)
				}
			} else {
				want, err = db.listEmailsFiltered(ctx, folder, 0, 1000, filters)
				if err == nil {
					page, err = db.GetEmailsRangeFiltered(ctx, folder, 0, 1000, filters)
				}
				if err == nil {
					count, err = db.GetFolderEmailCountFiltered(ctx, folder, filters)
				}
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if len(want) > 0 {
				compared++
			}
			if !reflect.DeepEqual(listedEmails(page.Emails), listedEmails(want)) {
				t.Fatalf("%s: summary list differs\n got: %+v\nwant: %+v", name, listedEmails(page.Emails), listedEmails(want))
			}
			if count != len(want) || page.TotalCount != len(want) {
				t.Fatalf("%s: count %d, page total %d, want %d", name, count, page.TotalCount, len(want))
			}
		}
	}
	if compared < len(cases)*2 {
		t.Fatalf("only %d of %d comparisons had matching mail; the fixture is too sparse", compared, len(cases)*4)
	}
}

// keptReadFixtureIDs are messages of newSummaryListFixture kept in its
// Unread lists: every tenth one, and 401.
var keptReadFixtureIDs = []int64{1, 11, 21, 31, 41, 51, 61, 71, 81, 91, 101, 401}

// An Unread list keeps the rows of the messages read in it: the row of each
// kept message's conversation in that account, or the message itself in a
// list of single messages, and nothing else. Both the summary and the
// general query keep the same rows (TestSummaryListsMatchGeneralQuery).
func TestUnreadListKeepsReadMessages(t *testing.T) {
	db := newSummaryListFixture(t)
	ctx := context.Background()
	for _, byMessage := range []bool{false, true} {
		for _, folder := range []string{"box-inbox", "inbox"} {
			name := fmt.Sprintf("%s by message %t", folder, byMessage)
			list := func(keep []int64) map[string]models.Email {
				filters := models.EmailFilters{Unread: true, ByMessage: byMessage, KeepRead: keep}
				var page *models.EmailPage
				var err error
				if isUnifiedFolderID(folder) {
					page, err = db.GetEmailsRangeFilteredForUser(ctx, "reader", folder, 0, 1000, filters)
				} else {
					page, err = db.GetEmailsRangeFiltered(ctx, folder, 0, 1000, filters)
				}
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				rows := map[string]models.Email{}
				for _, e := range page.Emails {
					rows[e.ID] = e
				}
				if len(rows) != len(page.Emails) || page.TotalCount != len(page.Emails) {
					t.Fatalf("%s: %d rows, %d distinct, total %d", name, len(page.Emails), len(rows), page.TotalCount)
				}
				return rows
			}
			unread, kept := list(nil), list(keptReadFixtureIDs)
			for id := range unread {
				if _, ok := kept[id]; !ok {
					t.Fatalf("%s: keeping read mail lost unread row %s", name, id)
				}
			}
			added := 0
			for id, e := range kept {
				if _, ok := unread[id]; ok {
					continue
				}
				added++
				if !e.IsRead {
					t.Fatalf("%s: row %s was added but is unread", name, id)
				}
				// The added row lists one of the kept messages, or a newer
				// message of a kept message's conversation in its account.
				var keptHere int
				query := `SELECT COUNT(*) FROM messages k, messages r WHERE r.id = ? AND k.id IN (1, 11, 21, 31, 41, 51, 61, 71, 81, 91, 101, 401)
					AND (k.id = r.id OR (? = 0 AND k.account_id = r.account_id AND k.thread_id = r.thread_id))`
				if err := db.Read().QueryRow(query, id, byMessage).Scan(&keptHere); err != nil {
					t.Fatal(err)
				}
				if keptHere == 0 {
					t.Fatalf("%s: row %s is not a kept message's", name, id)
				}
			}
			if added == 0 {
				t.Fatalf("%s: no read row was kept; the fixture has none", name)
			}
		}
	}
}

func TestSummaryListsLeaveOtherFiltersToGeneralQuery(t *testing.T) {
	for _, filters := range []models.EmailFilters{
		{Query: "invoice", From: "ana"}, {From: "ana"}, {Subject: "x"}, {Tag: "work"}, {After: "2024-01-01"},
		{Participant: "ana@example.test"}, {MinSizeBytes: 10}, {Unread: true, From: "ana"}, {SortBy: "size"},
	} {
		if summaryFiltersOnly(filters) {
			t.Errorf("%+v served from summaries", filters)
		}
	}
	db := newFolderThreadTestDB(t)
	for _, folder := range []string{"starred", "scheduled", "starred-acct"} {
		_, ok, err := db.summaryListScope(context.Background(), "reader", folder, models.EmailFilters{Unread: true})
		if err != nil || ok {
			t.Errorf("%s served from summaries: %v", folder, err)
		}
	}
}

// newSummaryListFixture fills two accounts with 400 messages in conversations
// of varying size, spread over folders with mixed flags.
func newSummaryListFixture(t *testing.T) *DB {
	t.Helper()
	db := newFolderThreadTestDB(t)
	if _, err := db.Write().Exec(`
		INSERT INTO accounts(id, user_id, email_address) VALUES ('second', 'reader', 'second@example.test');
		INSERT INTO folders(id, account_id, remote_id, name, role) VALUES ('second-inbox', 'second', 'INBOX', 'Inbox', 'box-inbox');`); err != nil {
		t.Fatal(err)
	}
	random := rand.New(rand.NewSource(11))
	senders := []string{"Ana", "", "bruno", "Carla", "ana"}
	for id := 1; id <= 400; id++ {
		account, folder := "acct", []string{"box-inbox", "box-inbox", "box-archive"}[random.Intn(3)]
		if random.Intn(4) == 0 {
			account, folder = "second", "second-inbox"
		}
		thread := ""
		if random.Intn(3) > 0 {
			thread = fmt.Sprintf("%s-thread-%d", account, random.Intn(60))
		}
		if _, err := db.Write().Exec(`INSERT INTO messages(id, account_id, thread_id, subject, from_name, from_email,
				date_received, has_attachments)
			VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, datetime('2024-01-01', '+' || ? || ' minutes'), ?)`,
			id, account, thread, fmt.Sprintf("Subject %d", random.Intn(30)),
			senders[random.Intn(len(senders))], fmt.Sprintf("s%d@example.test", random.Intn(9)), random.Intn(100000), random.Intn(4) == 0); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().Exec(`INSERT INTO message_folder_state(message_id, folder_id, is_read, is_starred, is_deleted)
			VALUES (?, ?, ?, ?, ?)`, id, folder, random.Intn(4) > 0, random.Intn(6) == 0, random.Intn(15) == 0); err != nil {
			t.Fatal(err)
		}
	}
	// The same conversation key in another account: a match there must not
	// bring the first account's conversation into a search.
	if _, err := db.Write().Exec(`INSERT INTO messages(id, account_id, thread_id, subject, from_name, from_email, date_received)
		SELECT 401, 'second', thread_id, 'Shared key', 'Dora', 'dora@example.test', datetime('2024-01-02')
		FROM messages WHERE account_id = 'acct' AND thread_id IS NOT NULL ORDER BY id LIMIT 1;
		INSERT INTO message_folder_state(message_id, folder_id, is_read) VALUES (401, 'second-inbox', 1);`); err != nil {
		t.Fatal(err)
	}
	// Index the mail for search: some bodies mention an invoice, others a
	// budget, a few both.
	if _, err := db.Write().Exec(`INSERT INTO message_search(rowid, account_id, thread_key, subject, sender, recipients, snippet, body, attachment_names)
		SELECT id, account_id, COALESCE(NULLIF(thread_id, ''), printf('msg:%d', id)), subject, from_name || ' ' || from_email, '', '',
		  CASE WHEN id = 401 THEN 'a collision of keys' WHEN id % 7 = 0 THEN 'the invoice is attached' WHEN id % 7 = 1 THEN 'about the budget'
		    WHEN id % 7 = 2 THEN 'invoice and budget' ELSE 'see you soon' END, ''
		FROM messages`); err != nil {
		t.Fatal(err)
	}
	return db
}

// Positions found through the source index must match where the
// message's row actually appears in the list.
// A reopened list starts at the open message's page, so its position must
// match where the list shows it under any filter and sort, whether the list
// is read from summaries or from the general query.
func TestSummaryPositionMatchesListOrder(t *testing.T) {
	db := newSummaryListFixture(t)
	ctx := context.Background()
	type positionCase struct {
		folder  string
		filters models.EmailFilters
	}
	var cases []positionCase
	for _, folder := range []string{"box-inbox", "box-archive", "inbox", "archive"} {
		for _, filters := range []models.EmailFilters{
			{},
			// Summaries, in date order and in others.
			{Unread: true}, {Unread: true, KeepRead: keptReadFixtureIDs}, {SortBy: "date", SortOrder: "asc"}, {SortBy: "sender", SortOrder: "asc"},
			{Starred: true, SortBy: "subject", SortOrder: "desc"},
			// The general query.
			{From: "ana"}, {SortBy: "size"}, {SortBy: "unread"}, {From: "ana", SortBy: "subject", SortOrder: "asc"},
			{Unread: true, SortBy: "size", KeepRead: keptReadFixtureIDs},
		} {
			cases = append(cases, positionCase{folder, filters})
			filters.ByMessage = true
			cases = append(cases, positionCase{folder, filters})
		}
	}
	for _, tt := range cases {
		folder := tt.folder
		var page *models.EmailPage
		var err error
		if isUnifiedFolderID(folder) {
			page, err = db.GetEmailsRangeFilteredForUser(ctx, "reader", folder, 0, 1000, tt.filters)
		} else {
			page, err = db.GetEmailsRangeFiltered(ctx, folder, 0, 1000, tt.filters)
		}
		if err != nil {
			t.Fatal(err)
		}
		rowOf := make(map[string]int)
		for i := len(page.Emails) - 1; i >= 0; i-- {
			key := page.Emails[i].ThreadID
			if key == "" || tt.filters.ByMessage {
				key = "msg:" + page.Emails[i].ID
			}
			rowOf[key] = i
		}
		found := 0
		for id := int64(1); id <= 400; id++ {
			key := fmt.Sprintf("msg:%d", id)
			if !tt.filters.ByMessage {
				if err := db.Read().QueryRow(`SELECT COALESCE(NULLIF(thread_id, ''), printf('msg:%d', id)) FROM messages WHERE id = ?`, id).Scan(&key); err != nil {
					t.Fatal(err)
				}
			}
			want, listed := rowOf[key]
			if listed {
				found++
			}
			emailID := fmt.Sprint(id)
			var got int
			if isUnifiedFolderID(folder) {
				got, err = db.findEmailPositionForUser(ctx, "reader", folder, emailID, tt.filters)
			} else {
				got, err = db.findEmailPosition(ctx, folder, emailID, tt.filters)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Fatalf("%s %+v message %d: position %d, list shows it at %d (listed %v)", folder, tt.filters, id, got, want, listed)
			}
		}
		if found < 10 {
			t.Fatalf("%s %+v: only %d messages listed; the fixture is too sparse", folder, tt.filters, found)
		}
	}
}

// A reply in another folder can still be in the same mailbox. Only a
// conversation spanning mailboxes needs a different label from its head.
func TestMailTableAccountAcrossMailboxes(t *testing.T) {
	db := newFolderThreadTestDB(t)
	if _, err := db.Write().Exec(`
		UPDATE folders SET shared_mailbox='desk@example.org' WHERE id='box-archive';
		INSERT INTO messages(id, account_id, thread_id, subject, date_received) VALUES
			(1, 'acct', 'mixed', 'First', '2026-03-01'), (2, 'acct', 'mixed', 'Next', '2026-03-02'),
			(3, 'acct', 'own', 'Lunch', '2026-03-03'), (4, 'acct', 'own', 'Re: Lunch', '2026-03-04');
		INSERT INTO message_folder_state(message_id, folder_id) VALUES
			(1, 'box-archive'), (2, 'box-inbox'), (3, 'box-inbox'), (4, 'box-trash');
	`); err != nil {
		t.Fatal(err)
	}
	for _, filters := range []models.EmailFilters{{}, {SortBy: "size"}, {ByMessage: true}} {
		page, err := db.GetEmailsRangeFilteredForUser(t.Context(), "reader", "inbox", 0, 10, filters)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Emails) != 2 {
			t.Fatalf("unified inbox has %d rows, want 2", len(page.Emails))
		}
		for _, email := range page.Emails {
			if want := email.ThreadID == "mixed" && !filters.ByMessage; email.MultipleMailboxes != want {
				t.Errorf("thread %q, by message %t: multiple mailboxes = %t, want %t", email.ThreadID, filters.ByMessage, email.MultipleMailboxes, want)
			}
		}
	}
}

func TestMailTableAccountIgnoresDisabledCopyOfPersonalMessage(t *testing.T) {
	db := newFolderThreadTestDB(t)
	if _, err := db.Write().Exec(`
		UPDATE folders SET shared_mailbox='desk@example.org' WHERE id='box-archive';
		INSERT INTO shared_mailboxes(account_id, email, enabled) VALUES ('acct', 'desk@example.org', 0);
		INSERT INTO messages(id, account_id, thread_id, subject, date_received) VALUES
			(1, 'acct', 'copies', 'First', '2026-03-01'), (2, 'acct', 'copies', 'Next', '2026-03-02');
		INSERT INTO message_folder_state(message_id, folder_id) VALUES
			(1, 'box-archive'), (1, 'box-inbox'), (2, 'box-inbox');
	`); err != nil {
		t.Fatal(err)
	}
	page, err := db.GetEmailsRangeForUser(t.Context(), "reader", "inbox", 0, 10)
	if err != nil || len(page.Emails) != 1 || page.Emails[0].MultipleMailboxes {
		t.Errorf("expected a personal conversation, got %+v, %v", page, err)
	}
	items, err := db.GetThreadMessagesForUser(t.Context(), "acct", "copies", "reader")
	if err != nil || len(items) != 2 || items[0].FolderID != "box-inbox" || items[1].FolderID != "box-inbox" {
		t.Errorf("expected the two personal copies, got %+v, %v", items, err)
	}
}
