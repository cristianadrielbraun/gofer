package storage

import (
	"testing"
	"time"

	mailmessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
)

func messageRecipientKinds(t *testing.T, db *DB, id int64) map[string]string {
	t.Helper()
	rows, err := db.Read().Query(`SELECT kind,email FROM message_recipients WHERE message_id=? ORDER BY kind`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var kind, email string
		if err := rows.Scan(&kind, &email); err != nil {
			t.Fatal(err)
		}
		got[kind] += email
	}
	return got
}

func TestIMAPHeaderSyncKeepsBcc(t *testing.T) {
	db, id := seedMessageMutationTest(t, "imap", []UpsertFolderInput{{ID: "drafts", AccountID: "acc", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true}})
	if err := db.UpsertSyncMessages(t.Context(), []SyncMessage{{
		AccountID: "acc", FolderID: "drafts", RemoteUID: 1, MessageID: "<mutation@example.com>", Subject: "Mutation", FromEmail: "user@example.com",
		DateSent: time.Now(), IsDraft: true,
		ToRecipients:  []Recipient{{Email: "ana@example.com"}},
		BCCRecipients: []Recipient{{Email: "bruno@example.com"}},
	}}); err != nil {
		t.Fatal(err)
	}
	if got := messageRecipientKinds(t, db, id); got["to"] != "ana@example.com" || got["bcc"] != "bruno@example.com" {
		t.Fatalf("recipients = %v", got)
	}
}

func TestBodyDownloadKeepsBcc(t *testing.T) {
	db, id := seedMessageMutationTest(t, "gmail", []UpsertFolderInput{{ID: "drafts", AccountID: "acc", RemoteID: "DRAFT", Name: "Drafts", Role: "drafts", Selectable: true}})
	if _, err := db.Write().Exec(`UPDATE accounts SET auth_method='oauth2',provider_account_id='subject' WHERE id='acc'; UPDATE message_folder_state SET remote_message_id='m1' WHERE message_id=?; INSERT INTO message_recipients(message_id,kind,name,email) VALUES(?,'bcc','','bruno@example.com')`, id, id); err != nil {
		t.Fatal(err)
	}
	cache := MessageBodyCache{ProviderMessageID: "m1", ProviderAccountID: "subject", ProviderType: "gmail", Parsed: &mailmessage.ParsedMessage{Subject: "Mutation", FromEmail: "user@example.com", To: []mailmessage.Recipient{{Email: "ana@example.com"}}}}
	// A copy without Bcc leaves the saved Bcc alone.
	if err := db.SaveMessageBodyCache(t.Context(), id, "acc", cache); err != nil {
		t.Fatal(err)
	}
	if got := messageRecipientKinds(t, db, id); got["to"] != "ana@example.com" || got["bcc"] != "bruno@example.com" {
		t.Fatalf("recipients without Bcc in the copy = %v", got)
	}
	// A copy with Bcc replaces it.
	cache.Parsed.BCC = []mailmessage.Recipient{{Email: "cara@example.com"}}
	if err := db.SaveMessageBodyCache(t.Context(), id, "acc", cache); err != nil {
		t.Fatal(err)
	}
	if got := messageRecipientKinds(t, db, id); got["to"] != "ana@example.com" || got["bcc"] != "cara@example.com" {
		t.Fatalf("recipients with Bcc in the copy = %v", got)
	}
}

// A conversation's messages carry their Bcc as well as To and Cc, so the
// reader can show who a sent message was blind-copied to.
func TestThreadMessagesKeepBcc(t *testing.T) {
	db, _ := seedMessageMutationTest(t, "imap", []UpsertFolderInput{{ID: "sent", AccountID: "acc", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true}})
	if err := db.UpsertSyncMessages(t.Context(), []SyncMessage{{
		AccountID: "acc", FolderID: "sent", RemoteUID: 2, MessageID: "<lunch@example.com>", Subject: "Lunch on Friday?", FromEmail: "user@example.com",
		DateSent:      time.Now(),
		ToRecipients:  []Recipient{{Name: "Sam Lee", Email: "sam@example.com"}},
		CCRecipients:  []Recipient{{Email: "team@example.com"}},
		BCCRecipients: []Recipient{{Name: "Casey Moore", Email: "casey@example.com"}},
	}}); err != nil {
		t.Fatal(err)
	}
	id, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "acc", "<lunch@example.com>")
	if err != nil || id == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal() = %d, %v", id, err)
	}
	var threadID string
	if err := db.Read().QueryRow(`SELECT thread_id FROM messages WHERE id = ?`, id).Scan(&threadID); err != nil {
		t.Fatal(err)
	}
	thread, err := db.GetThreadMessages(t.Context(), "acc", threadID)
	if err != nil || len(thread) != 1 {
		t.Fatalf("GetThreadMessages() = %d messages, %v", len(thread), err)
	}
	item := thread[0]
	if len(item.To) != 1 || item.To[0].Email != "sam@example.com" || len(item.CC) != 1 || item.CC[0].Email != "team@example.com" {
		t.Fatalf("To %v, Cc %v", item.To, item.CC)
	}
	if len(item.BCC) != 1 || item.BCC[0].Email != "casey@example.com" || item.BCC[0].Name != "Casey Moore" {
		t.Fatalf("Bcc %v, want Casey Moore <casey@example.com>", item.BCC)
	}
}

// Someone who writes to themselves with a Bcc gets the message in their Inbox
// too, and that copy, like one the server files in Sent itself, doesn't say
// who the Bcc was. Syncing it keeps the Bcc saved when the message was sent.
func TestIMAPSyncOfACopyWithoutBccKeepsTheSavedBcc(t *testing.T) {
	db, id := seedMessageMutationTest(t, "imap", []UpsertFolderInput{
		{ID: "sent", AccountID: "acc", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	})
	sync := func(folder string, uid uint32, to, bcc string) {
		t.Helper()
		msg := SyncMessage{
			AccountID: "acc", FolderID: folder, RemoteUID: uid, MessageID: "<mutation@example.com>", Subject: "Mutation", FromEmail: "sender@example.com",
			DateSent: time.Now(), ToRecipients: []Recipient{{Email: to}},
		}
		if bcc != "" {
			msg.BCCRecipients = []Recipient{{Email: bcc}}
		}
		if err := db.UpsertSyncMessages(t.Context(), []SyncMessage{msg}); err != nil {
			t.Fatal(err)
		}
	}
	sync("sent", 0, "ana@example.com", "bruno@example.com")
	sync("inbox", 7, "ana.new@example.com", "")
	if got := messageRecipientKinds(t, db, id); got["to"] != "ana.new@example.com" || got["bcc"] != "bruno@example.com" {
		t.Fatalf("recipients after a copy without Bcc = %v", got)
	}
	sync("sent", 9, "ana@example.com", "cara@example.com")
	if got := messageRecipientKinds(t, db, id); got["to"] != "ana@example.com" || got["bcc"] != "cara@example.com" {
		t.Fatalf("recipients after a copy with Bcc = %v", got)
	}
}

// Microsoft files its own copy of mail sent over SMTP, which has no Bcc.
func TestProviderSyncOfACopyWithoutBccKeepsTheSavedBcc(t *testing.T) {
	db, id := seedMessageMutationTest(t, "outlook", []UpsertFolderInput{{ID: "sent", AccountID: "acc", RemoteID: "sentitems", Name: "Sent", Role: "sent", Selectable: true}})
	sync := func(bcc []Recipient) {
		t.Helper()
		if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{{
			AccountID: "acc", FolderID: "sent", ProviderMessageID: "m1", InternetMessageID: "<mutation@example.com>", Subject: "Mutation", FromEmail: "sender@example.com",
			DateSent: time.Now(), DateReceived: time.Now(), ToRecipients: []Recipient{{Email: "ana@example.com"}}, BCCRecipients: bcc,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	sync([]Recipient{{Email: "bruno@example.com"}})
	sync(nil)
	if got := messageRecipientKinds(t, db, id); got["to"] != "ana@example.com" || got["bcc"] != "bruno@example.com" {
		t.Fatalf("recipients = %v", got)
	}
}

// Taking the Bcc out of a draft in another mail program takes it out here,
// also when the program has already sent the draft by the time Gofer syncs.
func TestSyncOfADraftWithoutBccRemovesIt(t *testing.T) {
	for _, sent := range []bool{false, true} {
		db, id := seedMessageMutationTest(t, "imap", []UpsertFolderInput{
			{ID: "drafts", AccountID: "acc", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
			{ID: "sent", AccountID: "acc", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true},
		})
		msg := SyncMessage{
			AccountID: "acc", FolderID: "drafts", RemoteUID: 1, MessageID: "<mutation@example.com>", Subject: "Mutation", FromEmail: "sender@example.com",
			DateSent: time.Now(), IsDraft: true,
			ToRecipients: []Recipient{{Email: "ana@example.com"}}, BCCRecipients: []Recipient{{Email: "bruno@example.com"}},
		}
		if err := db.UpsertSyncMessages(t.Context(), []SyncMessage{msg}); err != nil {
			t.Fatal(err)
		}
		msg.BCCRecipients = nil
		if sent {
			msg.FolderID, msg.IsDraft = "sent", false
		}
		if err := db.UpsertSyncMessages(t.Context(), []SyncMessage{msg}); err != nil {
			t.Fatal(err)
		}
		if got := messageRecipientKinds(t, db, id); got["to"] != "ana@example.com" || got["bcc"] != "" {
			t.Fatalf("sent %v: recipients = %v", sent, got)
		}
	}
}
