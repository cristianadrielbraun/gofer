package storage

import (
	"context"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
)

func seedOutlookSentLocalRow(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	for _, id := range []string{"acc", "other"} {
		if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, email_address, provider) VALUES (?, 'default', ?, 'outlook')`, id, id+"@example.com"); err != nil {
			t.Fatalf("insert account: %v", err)
		}
		if err := db.UpsertFolders(ctx, []UpsertFolderInput{
			{ID: id + "_sent", AccountID: id, RemoteID: "Sent Items", ProviderRemoteID: id + "-sent", Name: "Sent Items", Role: "sent", Selectable: true},
			{ID: id + "_inbox", AccountID: id, RemoteID: "Inbox", ProviderRemoteID: id + "-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
		}); err != nil {
			t.Fatalf("UpsertFolders() error = %v", err)
		}
	}
	if err := db.UpsertSyncMessages(ctx, []SyncMessage{{AccountID: "acc", FolderID: "acc_sent", MessageID: "<x@gofer>", Subject: "Hello", FromEmail: "acc@example.com", DateSent: time.Now()}}); err != nil {
		t.Fatalf("local Sent row: %v", err)
	}
}

func sentCopy(accountID, folder, providerID, internetID, original string) ProviderSyncMessage {
	return ProviderSyncMessage{
		AccountID: accountID, FolderID: folder, ProviderMessageID: providerID, InternetMessageID: internetID,
		OriginalInternetMessageID: original, Subject: "Hello", FromEmail: accountID + "@example.com", DateSent: time.Now(),
	}
}

func countMessages(t *testing.T, db *DB, accountID string) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRow(`SELECT count(*) FROM messages WHERE account_id = ?`, accountID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOutlookSMTPSentCopyReplacesTheLocalRow(t *testing.T) {
	db := newContactsTestDB(t)
	seedOutlookSentLocalRow(t, db)
	var localID int64
	var threadID string
	if err := db.Read().QueryRow(`SELECT id, COALESCE(thread_id,'') FROM messages WHERE internet_message_id = '<x@gofer>'`).Scan(&localID, &threadID); err != nil || threadID == "" {
		t.Fatalf("local row thread = %q, %v", threadID, err)
	}
	ids, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{sentCopy("acc", "acc_sent", "graph-sent", "<ms@PROD.OUTLOOK.COM>", "<x@gofer>")})
	if err != nil {
		t.Fatal(err)
	}
	if got := countMessages(t, db, "acc"); got != 1 {
		t.Fatalf("messages = %d, want 1", got)
	}
	if ids["graph-sent"] != localID {
		t.Fatalf("provider copy row = %d, want the local row %d", ids["graph-sent"], localID)
	}
	var gotThread string
	if err := db.Read().QueryRow(`SELECT COALESCE(thread_id,'') FROM messages WHERE id = ?`, localID).Scan(&gotThread); err != nil || gotThread != threadID {
		t.Fatalf("thread = %q, want %q (%v)", gotThread, threadID, err)
	}
	if got := visibleCopies(t, db, "<x@gofer>"); got["acc_sent"] != "graph-sent" || len(got) != 1 {
		t.Fatalf("copies = %v, want the provider id in Sent", got)
	}
	// The next sync finds the row by the provider id, not by the header.
	if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{sentCopy("acc", "acc_sent", "graph-sent", "<ms@PROD.OUTLOOK.COM>", "")}); err != nil {
		t.Fatal(err)
	}
	if got := countMessages(t, db, "acc"); got != 1 {
		t.Fatalf("messages after resync = %d, want 1", got)
	}
}

func TestOutlookSMTPSentCopyMatchesDespiteHeaderFormAndFolder(t *testing.T) {
	for name, original := range map[string]string{
		"no brackets":     "x@gofer",
		"spaces":          "  <x@gofer> \r\n",
		"folded":          "\t<x@gofer>",
		"another folder":  "<x@gofer>",
		"second copy too": "<x@gofer>",
	} {
		t.Run(name, func(t *testing.T) {
			db := newContactsTestDB(t)
			seedOutlookSentLocalRow(t, db)
			folder := "acc_sent"
			if name == "another folder" {
				folder = "acc_inbox"
			}
			if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{sentCopy("acc", folder, "graph-1", "<ms@PROD.OUTLOOK.COM>", original)}); err != nil {
				t.Fatal(err)
			}
			if name == "second copy too" {
				// Mail sent to oneself: the received copy names the same original.
				if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{sentCopy("acc", "acc_inbox", "graph-2", "<ms@PROD.OUTLOOK.COM>", original)}); err != nil {
					t.Fatal(err)
				}
			}
			if got := countMessages(t, db, "acc"); got != 1 {
				t.Fatalf("messages = %d, want 1", got)
			}
		})
	}
}

// Outlook can give the Sent copy a new Message-ID without saying which one it
// was sent with. Then the copy joins the message Gofer sent only when nothing
// else could be meant.
func TestOutlookSentCopyWithoutOriginalID(t *testing.T) {
	const box = "sales@example.com"
	at := time.Date(2026, 12, 30, 13, 0, 0, 0, time.UTC)
	alex, robin := []Recipient{{Name: "Alex", Email: "alex@example.com"}}, []Recipient{{Email: "robin@example.com"}}
	sent := func(id string) SyncMessage {
		return SyncMessage{AccountID: "acc", FolderID: "sales_sent", MessageID: id, Subject: "Lunch on Friday?", FromEmail: box,
			ToRecipients: alex, CCRecipients: robin, BCCRecipients: []Recipient{{Email: "sam@example.com"}}, DateSent: at}
	}
	copied := func() ProviderSyncMessage {
		return ProviderSyncMessage{AccountID: "acc", FolderID: "sales_sent", ProviderMessageID: providers.GraphID(box, "sent-1"), InternetMessageID: "<ms@PROD.OUTLOOK.COM>",
			Subject: "Lunch on Friday?", FromEmail: "Sales@example.com", ToRecipients: []Recipient{{Email: "Alex@example.com"}}, CCRecipients: robin, DateSent: at.Add(40 * time.Second)}
	}
	for _, tc := range []struct {
		name   string
		change func(local *SyncMessage, copy *ProviderSyncMessage)
		setup  func(t *testing.T, db *DB)
		joined bool
	}{
		{name: "shared mailbox", joined: true},
		{name: "the account's own mailbox", joined: true, change: func(l *SyncMessage, c *ProviderSyncMessage) {
			l.FolderID, c.FolderID, c.ProviderMessageID = "own_sent", "own_sent", "sent-1"
		}},
		{name: "no subject", joined: true, change: func(l *SyncMessage, c *ProviderSyncMessage) { l.Subject, c.Subject = "", "" }},
		{name: "went out hours after it was written", joined: true, change: func(l *SyncMessage, c *ProviderSyncMessage) { c.DateSent = at.Add(3 * time.Hour) },
			setup: func(t *testing.T, db *DB) {
				if _, err := db.Write().Exec(`UPDATE messages SET created_at = ?`, formatDBTime(at.Add(3*time.Hour))); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "another subject", change: func(_ *SyncMessage, c *ProviderSyncMessage) { c.Subject = "Lunch on Monday?" }},
		{name: "another sender", change: func(_ *SyncMessage, c *ProviderSyncMessage) { c.FromEmail = "support@example.com" }},
		{name: "another To", change: func(_ *SyncMessage, c *ProviderSyncMessage) { c.ToRecipients = robin }},
		{name: "one recipient more", change: func(_ *SyncMessage, c *ProviderSyncMessage) { c.CCRecipients = append(robin, alex...) }},
		{name: "another time", change: func(_ *SyncMessage, c *ProviderSyncMessage) { c.DateSent = at.Add(11 * time.Minute) }},
		{name: "another mailbox's folder", change: func(l *SyncMessage, _ *ProviderSyncMessage) { l.FolderID = "own_sent" }},
		{name: "not in Sent", change: func(l *SyncMessage, c *ProviderSyncMessage) {
			l.FolderID, c.FolderID, c.ProviderMessageID = "own_inbox", "own_inbox", "inbox-1"
		}},
		{name: "a draft", change: func(_ *SyncMessage, c *ProviderSyncMessage) { c.IsDraft = true }},
		{name: "a message Gofer didn't write", change: func(l *SyncMessage, _ *ProviderSyncMessage) { l.MessageID = "<other@example.com>" }},
		{name: "a copy that kept another Gofer Message-ID", change: func(_ *SyncMessage, c *ProviderSyncMessage) { c.InternetMessageID = "<other@gofer>" }},
		{name: "a copy that names another original", change: func(_ *SyncMessage, c *ProviderSyncMessage) { c.OriginalInternetMessageID = "<other@gofer>" }},
		{name: "two that fit", setup: func(t *testing.T, db *DB) {
			if err := db.UpsertSyncMessages(t.Context(), []SyncMessage{sent("<second@gofer>")}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "one Outlook named already", setup: func(t *testing.T, db *DB) {
			if _, err := db.Write().Exec(`UPDATE message_folder_state SET remote_message_id = ?`, providers.GraphID(box, "earlier")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := newContactsTestDB(t)
			if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, email_address, provider, provider_account_id) VALUES ('acc', 'default', 'acc@example.com', 'outlook', 'subject')`); err != nil {
				t.Fatal(err)
			}
			if err := db.AddOutlookMailbox(ctx, "acc", "subject", box); err != nil {
				t.Fatal(err)
			}
			if err := db.UpsertFolders(ctx, []UpsertFolderInput{
				{ID: "own_sent", AccountID: "acc", RemoteID: "Sent Items", ProviderRemoteID: "own-sent", Name: "Sent Items", Role: "sent", Selectable: true},
				{ID: "own_inbox", AccountID: "acc", RemoteID: "Inbox", ProviderRemoteID: "own-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
				{ID: "sales_sent", AccountID: "acc", RemoteID: box + "/Sent Items", ProviderRemoteID: providers.GraphID(box, "sent"), Name: "Sent Items", Role: "custom", SharedMailbox: box, SharedRole: "sent", Selectable: true},
			}); err != nil {
				t.Fatal(err)
			}
			local, copy := sent("<x@gofer>"), copied()
			if tc.change != nil {
				tc.change(&local, &copy)
			}
			if err := db.UpsertSyncMessages(ctx, []SyncMessage{local}); err != nil {
				t.Fatal(err)
			}
			if tc.setup != nil {
				tc.setup(t, db)
			}
			before := countMessages(t, db, "acc")
			want := before + 1
			if tc.joined {
				want = before
			}
			// The same copy comes again with every change made to it.
			for range 2 {
				if _, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{copy}); err != nil {
					t.Fatal(err)
				}
				if got := countMessages(t, db, "acc"); got != want {
					t.Fatalf("messages = %d, want %d", got, want)
				}
			}
			if !tc.joined {
				return
			}
			if got := visibleCopies(t, db, local.MessageID); len(got) != 1 || got[copy.FolderID] != copy.ProviderMessageID {
				t.Errorf("copies = %v, want Outlook's id on the message Gofer sent", got)
			}
			var bcc int
			if err := db.Read().QueryRow(`SELECT count(*) FROM message_recipients WHERE kind = 'bcc'`).Scan(&bcc); err != nil || bcc != 1 {
				t.Errorf("bcc recipients = %d, %v, want the one Gofer knows of", bcc, err)
			}
		})
	}
}

func TestOutlookSentCopyOriginalIDMatchesNothing(t *testing.T) {
	db := newContactsTestDB(t)
	seedOutlookSentLocalRow(t, db)
	if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{sentCopy("acc", "acc_sent", "graph-sent", "<ms@PROD.OUTLOOK.COM>", "<unknown@gofer>")}); err != nil {
		t.Fatal(err)
	}
	if got := countMessages(t, db, "acc"); got != 2 {
		t.Fatalf("messages = %d, want 2", got)
	}
}

func TestOutlookSentCopyOriginalIDNamingAnotherAccountsMessage(t *testing.T) {
	db := newContactsTestDB(t)
	seedOutlookSentLocalRow(t, db)
	if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{sentCopy("other", "other_sent", "graph-other", "<ms@PROD.OUTLOOK.COM>", "<x@gofer>")}); err != nil {
		t.Fatal(err)
	}
	if got := countMessages(t, db, "acc"); got != 1 {
		t.Fatalf("acc messages = %d, want 1", got)
	}
	if got := countMessages(t, db, "other"); got != 1 {
		t.Fatalf("other messages = %d, want 1", got)
	}
}
