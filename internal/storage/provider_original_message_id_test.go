package storage

import (
	"context"
	"testing"
	"time"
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

func TestOutlookSentCopyWithoutOriginalIDStaysSeparate(t *testing.T) {
	db := newContactsTestDB(t)
	seedOutlookSentLocalRow(t, db)
	if _, err := db.UpsertProviderSyncMessages(t.Context(), []ProviderSyncMessage{sentCopy("acc", "acc_sent", "graph-sent", "<ms@PROD.OUTLOOK.COM>", "")}); err != nil {
		t.Fatal(err)
	}
	if got := countMessages(t, db, "acc"); got != 2 {
		t.Fatalf("messages = %d, want 2", got)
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
