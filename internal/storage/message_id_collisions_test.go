package storage

import (
	"slices"
	"testing"
	"time"
)

func newMessageIDCollisionDB(t *testing.T, provider string) *DB {
	t.Helper()
	db := newContactsTestDB(t)
	if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address, auth_method, provider_account_id) VALUES ('acc', 'default', ?, 'alex@example.com', 'plain', 'subject')`, provider); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(t.Context(), []UpsertFolderInput{
		{ID: "sent", AccountID: "acc", RemoteID: "Sent", ProviderRemoteID: "SENT", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "archive", AccountID: "acc", RemoteID: "Archive", ProviderRemoteID: "ARCHIVE", Name: "Archive", Role: "archive", Selectable: true},
		{ID: "drafts", AccountID: "acc", RemoteID: "Drafts", ProviderRemoteID: "DRAFT", Name: "Drafts", Role: "drafts", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	return db
}

type storedMessageSummary struct {
	subject, from, to, folders string
}

// storedMessages lists the account's messages by subject and folders.
func storedMessages(t *testing.T, db *DB) map[string]storedMessageSummary {
	t.Helper()
	rows, err := db.Read().Query(`
		SELECT m.subject, m.from_email,
		       COALESCE((SELECT group_concat(email, ',') FROM (SELECT email FROM message_recipients WHERE message_id = m.id ORDER BY email)), ''),
		       COALESCE((SELECT group_concat(folder_id, ',') FROM (SELECT folder_id FROM message_folder_state WHERE message_id = m.id ORDER BY folder_id)), '')
		FROM messages m WHERE m.account_id = 'acc'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]storedMessageSummary{}
	for rows.Next() {
		var s storedMessageSummary
		if err := rows.Scan(&s.subject, &s.from, &s.to, &s.folders); err != nil {
			t.Fatal(err)
		}
		out[s.subject+" in "+s.folders] = s
	}
	return out
}

var invoiceDate = time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)

func invoiceCopy(folder string, uid uint32) SyncMessage {
	return SyncMessage{AccountID: "acc", FolderID: folder, RemoteUID: uid, MessageID: "<invoice-7731@example.com>",
		Subject: "Invoice 7731", FromName: "Alex", FromEmail: "alex@example.com", DateSent: invoiceDate, Snippet: "Bank details unchanged.",
		ToRecipients: []Recipient{{Name: "Sam", Email: "sam@example.org"}}}
}

func upsertSync(t *testing.T, db *DB, msgs ...SyncMessage) {
	t.Helper()
	if err := db.UpsertSyncMessages(t.Context(), msgs); err != nil {
		t.Fatal(err)
	}
}

// A message that only shares a stored message's Message-ID is kept apart:
// it doesn't change how the stored one shows or which folders it is in.
func TestSyncKeepsAMessageWithATakenMessageIDApart(t *testing.T) {
	db := newMessageIDCollisionDB(t, "imap")
	upsertSync(t, db, invoiceCopy("sent", 1))
	spoof := invoiceCopy("inbox", 7)
	spoof.Subject, spoof.FromName, spoof.FromEmail = "New bank details, pay today", "Alex (Finance)", "billing@attacker.example"
	spoof.DateSent = invoiceDate.Add(16 * 24 * time.Hour)
	spoof.ToRecipients = []Recipient{{Email: "alex@example.com"}}
	upsertSync(t, db, spoof)
	same := invoiceCopy("inbox", 8)
	same.DateSent = invoiceDate.Add(time.Hour)
	upsertSync(t, db, same)
	// Syncing them again changes nothing.
	upsertSync(t, db, spoof)

	got := storedMessages(t, db)
	// A copy with the same sender and subject but another date is another
	// message too.
	if len(got) != 3 {
		t.Fatalf("stored messages = %#v, want the invoice and the two others apart", got)
	}
	if want := (storedMessageSummary{"Invoice 7731", "alex@example.com", "sam@example.org", "sent"}); got["Invoice 7731 in sent"] != want {
		t.Errorf("invoice = %#v, want %#v", got["Invoice 7731 in sent"], want)
	}
	if other := got["New bank details, pay today in inbox"]; other.from != "billing@attacker.example" {
		t.Errorf("other message = %#v, want it in the Inbox on its own", other)
	}
	if _, ok := got["Invoice 7731 in inbox"]; !ok {
		t.Errorf("stored messages = %#v, want the later copy in the Inbox on its own", got)
	}
}

// Copies of one message still make one message: a copy in another folder, the
// server's copy of mail Gofer sent, the same copy read again, and a draft
// saved again with another subject.
func TestSyncJoinsCopiesOfTheSameMessage(t *testing.T) {
	db := newMessageIDCollisionDB(t, "imap")
	local := invoiceCopy("sent", 0)
	upsertSync(t, db, local)
	upsertSync(t, db, invoiceCopy("sent", 1))
	upsertSync(t, db, invoiceCopy("archive", 3))
	reread := invoiceCopy("archive", 3)
	reread.Subject = "Invoice 7731 (paid)"
	upsertSync(t, db, reread)

	draft := SyncMessage{AccountID: "acc", FolderID: "drafts", RemoteUID: 1, MessageID: "<draft@example.com>", Subject: "Lunch",
		FromEmail: "alex@example.com", DateSent: invoiceDate, IsDraft: true}
	upsertSync(t, db, draft)
	draft.RemoteUID, draft.Subject, draft.DateSent = 2, "Lunch on Friday?", invoiceDate.Add(time.Minute)
	upsertSync(t, db, draft)

	got := storedMessages(t, db)
	if len(got) != 2 {
		t.Fatalf("stored messages = %#v, want the invoice and the draft", got)
	}
	if _, ok := got["Invoice 7731 (paid) in archive,sent"]; !ok {
		t.Errorf("stored messages = %#v, want the invoice as one message in Archive and Sent", got)
	}
	if _, ok := got["Lunch on Friday? in drafts"]; !ok {
		t.Errorf("stored messages = %#v, want the draft saved again", got)
	}
}

func providerCopy(id, folder string) ProviderSyncMessage {
	return ProviderSyncMessage{AccountID: "acc", FolderID: folder, ProviderMessageID: id, InternetMessageID: "<invoice-7731@example.com>",
		Subject: "Invoice 7731", FromEmail: "alex@example.com", DateSent: invoiceDate, DateReceived: invoiceDate}
}

// Gmail, Outlook and JMAP: a provider message that only shares a stored
// message's Message-ID is kept apart, and copies of one message join it.
func TestProviderSyncKeepsAMessageWithATakenMessageIDApart(t *testing.T) {
	db := newMessageIDCollisionDB(t, "outlook")
	upsert := func(m ProviderSyncMessage) int64 {
		t.Helper()
		ids, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{m})
		if err != nil {
			t.Fatal(err)
		}
		return ids[m.ProviderMessageID]
	}
	original := upsert(providerCopy("p1", "sent"))
	spoof := providerCopy("p2", "inbox")
	spoof.Subject, spoof.FromEmail = "New bank details, pay today", "billing@attacker.example"
	other := upsert(spoof)
	if again := upsert(spoof); again != other {
		t.Errorf("the other message synced again = %d, want %d", again, other)
	}
	if copied := upsert(providerCopy("p3", "archive")); copied != original {
		t.Errorf("a copy in another folder = message %d, want %d", copied, original)
	}
	reread := providerCopy("p1", "sent")
	reread.Subject = "Invoice 7731 (paid)"
	upsert(reread)

	got := storedMessages(t, db)
	if other == original || len(got) != 2 {
		t.Fatalf("stored messages = %#v, want the invoice and the other message apart", got)
	}
	if inv := got["Invoice 7731 (paid) in archive,sent"]; inv.from != "alex@example.com" {
		t.Errorf("stored messages = %#v, want the invoice in Archive and Sent", got)
	}
	if _, ok := got["New bank details, pay today in inbox"]; !ok {
		t.Errorf("stored messages = %#v, want the other message in the Inbox on its own", got)
	}
}

// A message without a subject is one message whether IMAP stored it with no
// subject or Gmail, Outlook or JMAP stored it as "(no subject)".
func TestCopiesWithoutASubjectJoin(t *testing.T) {
	db := newMessageIDCollisionDB(t, "outlook")
	imapCopy := invoiceCopy("inbox", 4)
	imapCopy.Subject = ""
	upsertSync(t, db, imapCopy)
	apiCopy := providerCopy("p1", "archive")
	apiCopy.Subject = ""
	if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{apiCopy}); err != nil {
		t.Fatal(err)
	}
	if got := storedMessages(t, db); len(got) != 1 {
		t.Fatalf("stored messages = %#v, want one message", got)
	}
}

// The messages of a folder under a Message-ID are found, and so is the one
// kept under an ID of Gofer's own because another had its Message-ID.
func TestFindMessagesThatShareAMessageID(t *testing.T) {
	db := newMessageIDCollisionDB(t, "imap")
	ctx := t.Context()
	other := invoiceCopy("archive", 12)
	other.Subject = "Invoice 7731, corrected"
	later := invoiceCopy("archive", 13)
	later.Subject, later.DateSent = other.Subject, invoiceDate.Add(time.Hour)
	upsertSync(t, db, invoiceCopy("archive", 11), other, later)

	uids := func(messages []MailExportMessage, err error) []uint32 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var found []uint32
		for _, message := range messages {
			if message.FolderRemoteID != "Archive" {
				t.Fatalf("message %d is in %q", message.RemoteUID, message.FolderRemoteID)
			}
			found = append(found, message.RemoteUID)
		}
		return found
	}
	if found := uids(db.FolderMessagesUnderID(ctx, "acc", "archive", "invoice-7731@example.com")); !slices.Equal(found, []uint32{11}) {
		t.Fatalf("under the Message-ID: %v", found)
	}
	if found := uids(db.FolderMessagesUnderID(ctx, "acc", "inbox", "invoice-7731@example.com")); len(found) != 0 {
		t.Fatalf("in another folder: %v", found)
	}
	if found := uids(db.FolderMessagesUnderMadeUpID(ctx, "acc", "archive", " "+other.Subject, invoiceDate)); !slices.Equal(found, []uint32{12}) {
		t.Fatalf("under an ID made up: %v", found)
	}
	for id, want := range map[string]bool{"invoice-7731@example.com": true, "invoice-7732@example.com": false} {
		if found, err := db.HasMessageID(ctx, "acc", id); err != nil || found != want {
			t.Fatalf("has %s = %v, %v", id, found, err)
		}
	}
}

func TestIMAPSyncLinksTheRenamedSentCopy(t *testing.T) {
	for _, tc := range []struct {
		name     string
		folder   string
		uid      uint32
		sender   string
		wantRows int
	}{
		{"waiting for a UID", "sent", 0, "alex@example.com", 1},
		{"already linked", "sent", 7, "alex@example.com", 1},
		{"different UID", "sent", 8, "alex@example.com", 2},
		{"outside Sent", "inbox", 0, "alex@example.com", 2},
		{"different sender", "sent", 0, "other@example.com", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := newMessageIDCollisionDB(t, "imap")
			local := SyncMessage{AccountID: "acc", FolderID: tc.folder, RemoteUID: tc.uid,
				MessageID: "<sent-1@gofer>", Subject: "Lunch", FromEmail: "alex@example.com", DateSent: invoiceDate}
			upsertSync(t, db, local)
			var id int64
			var thread string
			if err := db.Read().QueryRow("SELECT id, thread_id FROM messages").Scan(&id, &thread); err != nil || thread == "" {
				t.Fatalf("local thread = %q, %v", thread, err)
			}
			remote := local
			remote.RemoteUID, remote.FromEmail = 7, tc.sender
			remote.OriginalMessageID, remote.MessageID = local.MessageID, "tencent_example@qq.com"
			upsertSync(t, db, remote)
			upsertSync(t, db, remote)
			var rows int
			var uid uint32
			var normalized string
			if err := db.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM messages), COALESCE(s.remote_uid, 0), m.message_id_normalized
				FROM messages m JOIN message_folder_state s ON s.message_id = m.id
				WHERE m.id = ? AND m.internet_message_id = ? AND s.folder_id = ? AND m.thread_id = ?`, id, local.MessageID, tc.folder, thread).Scan(&rows, &uid, &normalized); err != nil {
				t.Fatal(err)
			}
			wantUID, wantID := tc.uid, "sent-1@gofer"
			if tc.wantRows == 1 {
				wantUID, wantID = remote.RemoteUID, remote.MessageID
			}
			if rows != tc.wantRows || uid != wantUID || normalized != wantID {
				t.Fatalf("rows, UID, normalized ID = %d, %d, %q; want %d, %d, %q", rows, uid, normalized, tc.wantRows, wantUID, wantID)
			}
		})
	}
}

// A renamed Sent copy stays the message Gofer sent after it goes to another
// folder: moved in Gofer, when the server tells its new UID or doesn't, or in
// another mail app.
func TestRenamedSentCopyStaysOneMessageAfterAMove(t *testing.T) {
	for name, move := range map[string]string{
		"new UID known":       `UPDATE message_folder_state SET folder_id = 'archive', remote_uid = 20`,
		"new UID not known":   `UPDATE message_folder_state SET folder_id = 'archive', remote_uid = NULL`,
		"in another mail app": `DELETE FROM message_folder_state`,
	} {
		t.Run(name, func(t *testing.T) {
			db := newMessageIDCollisionDB(t, "imap")
			local := SyncMessage{AccountID: "acc", FolderID: "sent", MessageID: "<sent-1@gofer>",
				Subject: "Lunch", FromEmail: "alex@example.com", DateSent: invoiceDate}
			upsertSync(t, db, local)
			remote := local
			remote.RemoteUID, remote.OriginalMessageID, remote.MessageID = 7, local.MessageID, "tencent_example@qq.com"
			upsertSync(t, db, remote)
			if _, err := db.Write().Exec(move); err != nil {
				t.Fatal(err)
			}
			remote.FolderID, remote.RemoteUID = "archive", 20
			upsertSync(t, db, remote)
			var rows, uid int
			if err := db.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM messages), s.remote_uid
				FROM messages m JOIN message_folder_state s ON s.message_id = m.id
				WHERE m.internet_message_id = ? AND s.folder_id = 'archive'`, local.MessageID).Scan(&rows, &uid); err != nil || rows != 1 || uid != 20 {
				t.Fatalf("messages, UID = %d, %d, %v; want one message with UID 20", rows, uid, err)
			}
		})
	}
}
