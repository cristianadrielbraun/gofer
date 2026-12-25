package storage

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	mailmessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

var (
	testAttachedFile = mailmessage.AttachmentMeta{Filename: "plan.pdf", ContentType: "application/pdf", BlobPath: "plan"}
	testBodyImage    = mailmessage.AttachmentMeta{Filename: "sun.png", ContentType: "image/png", ContentID: "sun", Inline: true, BlobPath: "sun"}
)

// seedGmailMessages stores one message per id in a Gmail inbox, each its own
// conversation, the first one the newest.
func seedGmailMessages(t *testing.T, ids ...string) (*DB, map[string]int64) {
	t.Helper()
	db := newContactsTestDB(t)
	if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address, auth_method, provider_account_id) VALUES ('acc', 'default', 'gmail', 'user@example.com', 'oauth2', 'subject')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(t.Context(), []UpsertFolderInput{{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	local := map[string]int64{}
	for i, id := range ids {
		msg := gmailTestMessage(id)
		msg.DateReceived = msg.DateReceived.Add(-time.Duration(i) * time.Hour)
		msg.AttachmentsUnknown = true
		stored, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{msg})
		if err != nil {
			t.Fatal(err)
		}
		local[id] = stored[id]
	}
	return db, local
}

func gmailTestMessage(id string) ProviderSyncMessage {
	return ProviderSyncMessage{
		AccountID: "acc", FolderID: "acc_inbox", ProviderMessageID: id, InternetMessageID: "<" + id + "@mail.example>",
		Subject: "Note " + id, FromEmail: "sender@example.com", DateReceived: time.Date(2026, 6, 26, 12, 0, 0, 0, time.UTC),
	}
}

// openGmailMessage stores the body and files of a message, as opening it does.
func openGmailMessage(t *testing.T, db *DB, local int64, id string, files ...mailmessage.AttachmentMeta) {
	t.Helper()
	cache := MessageBodyCache{
		ProviderMessageID: id, ProviderAccountID: "subject", ProviderType: "gmail", TextPath: "body.txt",
		Parsed: &mailmessage.ParsedMessage{Subject: "Note " + id, FromEmail: "sender@example.com", RawPath: "raw.eml", Attachments: files},
	}
	if err := db.SaveMessageBodyCache(t.Context(), local, "acc", cache); err != nil {
		t.Fatal(err)
	}
}

func hasAttachmentFlag(t *testing.T, db *DB, id int64) bool {
	t.Helper()
	var flag bool
	if err := db.Read().QueryRow(`SELECT has_attachments FROM messages WHERE id = ?`, id).Scan(&flag); err != nil {
		t.Fatal(err)
	}
	return flag
}

func TestLabelChangeAfterOpeningKeepsTheAttachment(t *testing.T) {
	db, local := seedGmailMessages(t, "m1")
	openGmailMessage(t, db, local["m1"], "m1", testAttachedFile)

	change := gmailTestMessage("m1")
	change.AttachmentsUnknown = true
	change.Labels, change.LabelsKnown, change.LabelProvider = []LabelInput{{Name: "Work", ProviderID: "Label_1", ProviderType: LabelProviderGmail}}, true, LabelProviderGmail
	if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{change}); err != nil {
		t.Fatal(err)
	}

	email, err := db.GetEmailByIDInternal(t.Context(), strconv.FormatInt(local["m1"], 10))
	if err != nil {
		t.Fatal(err)
	}
	if !email.HasAttachment || len(email.Attachments) != 1 || !email.BodyCached || len(email.Labels) != 1 {
		t.Fatalf("after a label change = %+v, want the attachment kept", email)
	}
	thread, err := db.GetThreadMessagesForUser(t.Context(), "acc", email.ThreadID, "default")
	if err != nil {
		t.Fatal(err)
	}
	if len(thread) != 1 || !thread[0].HasAttachment || len(thread[0].Attachments) != 1 || !thread[0].BodyCached {
		t.Fatalf("conversation = %+v, want the attachment in it", thread)
	}

	// A conversation shows the files it has, whatever the flag says.
	if _, err := db.Write().Exec(`UPDATE messages SET has_attachments = 0`); err != nil {
		t.Fatal(err)
	}
	if thread, err = db.GetThreadMessagesForUser(t.Context(), "acc", email.ThreadID, "default"); err != nil || len(thread) != 1 || len(thread[0].Attachments) != 1 {
		t.Fatalf("conversation without the flag = %+v, %v", thread, err)
	}
}

func TestProviderSyncWritesAttachmentsOnlyWhenItKnows(t *testing.T) {
	for _, stored := range []bool{false, true} {
		db, local := seedGmailMessages(t, "m1")
		known := gmailTestMessage("m1")
		known.HasAttachments = stored
		if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{known}); err != nil {
			t.Fatal(err)
		}
		if got := hasAttachmentFlag(t, db, local["m1"]); got != stored {
			t.Fatalf("flag = %v after a sync that knows %v", got, stored)
		}
		for _, meaningless := range []bool{false, true} {
			unknown := gmailTestMessage("m1")
			unknown.HasAttachments, unknown.AttachmentsUnknown = meaningless, true
			if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{unknown}); err != nil {
				t.Fatal(err)
			}
			if got := hasAttachmentFlag(t, db, local["m1"]); got != stored {
				t.Fatalf("flag = %v after a sync that doesn't know, want %v kept", got, stored)
			}
		}
		known.HasAttachments = !stored
		if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{known}); err != nil {
			t.Fatal(err)
		}
		if got := hasAttachmentFlag(t, db, local["m1"]); got == stored {
			t.Fatalf("flag = %v, want a sync that knows to change it", got)
		}
	}
}

func TestBodyImageIsNoAttachmentForAnyWriter(t *testing.T) {
	image := []AttachmentRow{{Filename: "sun.png", ContentType: "image/png", ContentID: "sun", Inline: true}}
	file := AttachmentRow{Filename: "plan.pdf", ContentType: "application/pdf"}
	db, local := seedGmailMessages(t, "m1")
	id := local["m1"]
	check := func(writer string, want bool, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", writer, err)
		}
		if got := hasAttachmentFlag(t, db, id); got != want {
			t.Fatalf("%s: flag = %v, want %v", writer, got, want)
		}
	}
	openGmailMessage(t, db, id, "m1", testBodyImage, testAttachedFile)
	check("open with a file", true, nil)
	openGmailMessage(t, db, id, "m1", testBodyImage)
	check("open with a body image", false, nil)
	check("replace with a file", true, db.ReplaceAttachmentsInternal(t.Context(), id, append(slices.Clone(image), file)))
	check("replace with a body image", false, db.ReplaceAttachmentsInternal(t.Context(), id, image))
	check("insert a file", true, db.InsertAttachmentsInternal(t.Context(), id, []AttachmentRow{file}))
	if err := db.ReplaceAttachmentsInternal(t.Context(), id, nil); err != nil {
		t.Fatal(err)
	}
	check("insert a body image", false, db.InsertAttachmentsInternal(t.Context(), id, image))

	if _, err := db.Write().Exec(`UPDATE folders SET role = 'sent'; UPDATE messages SET has_attachments = 1`); err != nil {
		t.Fatal(err)
	}
	sent := &mailmessage.ParsedMessage{RawPath: "raw.eml", Attachments: []mailmessage.AttachmentMeta{testBodyImage}}
	check("send with a body image", false, db.PublishSentBody(t.Context(), id, "acc", "<m1@mail.example>", sent, "body.txt", ""))
}

func TestAttachmentCheckLeavesOpenedAndGoneMailAlone(t *testing.T) {
	db, local := seedGmailMessages(t, "file", "opened", "deleted", "undated")
	if _, err := db.Write().Exec(`UPDATE messages SET date_received = NULL WHERE id = ?`, local["undated"]); err != nil {
		t.Fatal(err)
	}
	listed := []string{"undated", "deleted", "opened", "file", "never-stored"}
	ids := func(after string, limit int) []string {
		t.Helper()
		candidates, err := db.ListAttachmentCandidates(t.Context(), "acc", listed, after, limit)
		if err != nil {
			t.Fatal(err)
		}
		out := []string{}
		for _, c := range candidates {
			out = append(out, c.ProviderMessageID)
		}
		return out
	}
	first, err := db.ListAttachmentCandidates(t.Context(), "acc", listed, "", 2)
	if err != nil || len(first) != 2 || first[0].ProviderMessageID != "file" {
		t.Fatalf("first candidates = %+v, %v, want the newest", first, err)
	}
	if got := ids(first[1].Position, 10); !slices.Equal(got, []string{"deleted", "undated"}) {
		t.Fatalf("candidates after the position = %v", got)
	}
	if got, err := db.ListAttachmentCandidates(t.Context(), "other", listed, "", 10); err != nil || len(got) != 0 {
		t.Fatalf("another account's candidates = %v, %v", got, err)
	}

	// Between the list and the answer one message is opened and one deleted.
	openGmailMessage(t, db, local["opened"], "opened", testBodyImage)
	if _, err := db.Write().Exec(`DELETE FROM messages WHERE id = ?`, local["deleted"]); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAttachmentCheck(t.Context(), "acc", []string{"file", "opened", "deleted"}, first[1].Position); err != nil {
		t.Fatal(err)
	}
	if !hasAttachmentFlag(t, db, local["file"]) || hasAttachmentFlag(t, db, local["opened"]) {
		t.Fatal("want the message with a file flagged, and the opened one as it was stored")
	}
	state, err := db.GetLabelSyncState(t.Context(), "acc", AttachmentFlagProvider, "messages")
	if err != nil || state.Cursor != first[1].Position {
		t.Fatalf("saved position = %q, %v", state.Cursor, err)
	}
	if got := ids("", 10); !slices.Equal(got, []string{"undated"}) {
		t.Fatalf("candidates left = %v, want neither the flagged nor the opened one", got)
	}
}

func TestStoredAttachmentFlagsAreCorrectedInBatches(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e"}
	db, local := seedGmailMessages(t, names...)
	for i, name := range names[:4] {
		files := []mailmessage.AttachmentMeta{testBodyImage}
		if i%2 == 0 {
			files = append(files, testAttachedFile)
		}
		openGmailMessage(t, db, local[name], name, files...)
	}
	if _, err := db.Write().Exec(`UPDATE messages SET has_attachments = 1 - has_attachments WHERE id != ?`, local["e"]); err != nil {
		t.Fatal(err)
	}
	batches := 0
	for after := int64(0); ; batches++ {
		last, err := db.CorrectStoredAttachmentFlags(t.Context(), "acc", after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if last == 0 {
			break
		}
		after = last
	}
	if batches != 2 {
		t.Fatalf("batches = %d, want 2 for 4 messages with files", batches)
	}
	for i, name := range names {
		if got, want := hasAttachmentFlag(t, db, local[name]), i < 4 && i%2 == 0; got != want {
			t.Fatalf("flag of %s = %v, want %v", name, got, want)
		}
	}
}

func TestListAndFilterFollowACorrectedFlag(t *testing.T) {
	db, _ := seedGmailMessages(t, "file", "plain")
	list := func(filters models.EmailFilters) map[string]bool {
		t.Helper()
		page, err := db.GetEmailsRangeFilteredForUser(t.Context(), "default", "acc_inbox", 0, 10, filters)
		if err != nil {
			t.Fatal(err)
		}
		shown := map[string]bool{}
		for _, email := range page.Emails {
			shown[email.Subject] = email.HasAttachment
		}
		return shown
	}
	if got := list(models.EmailFilters{Attachments: true}); len(got) != 0 {
		t.Fatalf("with attachments = %v before the correction", got)
	}
	if err := db.SaveAttachmentCheck(t.Context(), "acc", []string{"file"}, "x"); err != nil {
		t.Fatal(err)
	}
	for _, byMessage := range []bool{false, true} {
		if got := list(models.EmailFilters{Attachments: true, ByMessage: byMessage}); len(got) != 1 || !got["Note file"] {
			t.Fatalf("with attachments = %v (by message %v)", got, byMessage)
		}
		if got := list(models.EmailFilters{ByMessage: byMessage}); len(got) != 2 || !got["Note file"] || got["Note plain"] {
			t.Fatalf("list = %v (by message %v)", got, byMessage)
		}
	}
}

// A conversation reads every message's files at once, and each message gets
// its own.
func TestConversationGivesEachMessageItsOwnFiles(t *testing.T) {
	db, local := seedGmailMessages(t, "m1", "m2", "m3")
	openGmailMessage(t, db, local["m1"], "m1", testAttachedFile)
	openGmailMessage(t, db, local["m2"], "m2", testBodyImage)
	if _, err := db.Write().Exec(`UPDATE messages SET thread_id = (SELECT thread_id FROM messages WHERE id = ?)`, local["m1"]); err != nil {
		t.Fatal(err)
	}
	email, err := db.GetEmailByIDInternal(t.Context(), strconv.FormatInt(local["m1"], 10))
	if err != nil {
		t.Fatal(err)
	}
	thread, err := db.GetThreadMessagesForUser(t.Context(), "acc", email.ThreadID, "default")
	if err != nil || len(thread) != 3 {
		t.Fatalf("conversation = %+v, %v, want 3 messages", thread, err)
	}
	files := map[string][]string{}
	for _, item := range thread {
		for _, a := range item.Attachments {
			files[item.ID] = append(files[item.ID], a.Filename)
		}
	}
	want := map[string][]string{
		strconv.FormatInt(local["m1"], 10): {"plan.pdf"},
		strconv.FormatInt(local["m2"], 10): {"sun.png"},
	}
	if len(files) != len(want) || !slices.Equal(files[strconv.FormatInt(local["m1"], 10)], want[strconv.FormatInt(local["m1"], 10)]) ||
		!slices.Equal(files[strconv.FormatInt(local["m2"], 10)], want[strconv.FormatInt(local["m2"], 10)]) {
		t.Fatalf("files by message = %v, want %v", files, want)
	}
}

// The correction reads on the read connections, so it doesn't wait for the
// writer, or hold it, when every flag is already right (#201).
func TestStoredAttachmentFlagCorrectionDoesNotNeedTheWriterToRead(t *testing.T) {
	db, local := seedGmailMessages(t, "m1", "m2")
	openGmailMessage(t, db, local["m1"], "m1", testAttachedFile)
	openGmailMessage(t, db, local["m2"], "m2", testBodyImage)

	// Another write is under way the whole time.
	tx, err := db.Write().BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE accounts SET display_name = 'Alex' WHERE id = 'acc'`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	last, err := db.CorrectStoredAttachmentFlags(ctx, "acc", 0, 10)
	if err != nil || last != local["m2"] {
		t.Fatalf("checking correct flags = %d, %v, want to reach message %d without the writer", last, err, local["m2"])
	}
}

// Storing a message's files again, as opening one without text did each time,
// adds none and removes the copies already listed.
func TestInsertAttachmentsListsAFileOnce(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, statement := range []string{
		`INSERT INTO users (id, username, username_normalized, name) VALUES ('alex', 'alex', 'alex', 'Alex')`,
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name) VALUES ('acc', 'alex', 'imap', 'alex@example.com', 'Alex')`,
		`INSERT INTO messages (id, account_id, internet_message_id, thread_id, subject, from_email) VALUES (1, 'acc', '<lunch@example.com>', 'lunch', 'Lunch on Friday?', 'rosa@example.com')`,
		`INSERT INTO attachments (id, message_id, filename, storage_path) VALUES (5, 1, 'menu.pdf', '/1-menu.pdf'), (6, 1, 'menu.pdf', '/1-menu.pdf'), (7, 1, 'menu.pdf', '/2-menu.pdf')`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	files := []AttachmentRow{{Filename: "menu.pdf", StoragePath: "/1-menu.pdf"}, {Filename: "menu.pdf", StoragePath: "/2-menu.pdf"}, {Filename: "map.pdf", StoragePath: "/3-map.pdf"}}
	for range 2 {
		if err := db.InsertAttachmentsInternal(t.Context(), 1, files); err != nil {
			t.Fatal(err)
		}
	}
	var listed string
	if err := db.Read().QueryRow(`SELECT group_concat(id || storage_path, ' ') FROM (SELECT id, storage_path FROM attachments WHERE message_id = 1 ORDER BY id)`).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	if listed != "5/1-menu.pdf 7/2-menu.pdf 8/3-map.pdf" {
		t.Fatalf("files = %q, want each once with its first ID", listed)
	}
}
