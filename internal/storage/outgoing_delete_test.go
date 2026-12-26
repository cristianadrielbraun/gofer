package storage

import (
	"context"
	"testing"
	"time"
)

// seedScheduledSendTest makes one account with Drafts, Trash and Archive
// folders and a message in Drafts whose send is waiting, scheduled an hour
// from now. The send's status is set to sendStatus when it is not pending.
func seedScheduledSendTest(t *testing.T, provider, sendStatus string) (*DB, int64, time.Time) {
	t.Helper()
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, provider); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "drafts", AccountID: "acc", RemoteID: "Drafts", ProviderRemoteID: "DRAFTS", Name: "Drafts", Role: "drafts", Selectable: true},
		{ID: "trash", AccountID: "acc", RemoteID: "Trash", ProviderRemoteID: "TRASH", Name: "Trash", Role: "trash", Selectable: true},
		{ID: "archive", AccountID: "acc", RemoteID: "Archive", ProviderRemoteID: "ARCHIVE", Name: "Archive", Role: "archive", Selectable: true},
		{ID: "projects", AccountID: "acc", RemoteID: "Projects", ProviderRemoteID: "PROJECTS", Name: "Projects", Role: "custom", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	msgID, err := db.SaveDraftMessage(ctx, DraftMessageInput{
		AccountID: "acc", FolderID: "drafts", InternetMessageID: "<draft@example.com>",
		Subject: "Lunch on Friday?", FromEmail: "user@example.com", ToRecipients: []Recipient{{Email: "friend@example.com"}},
	})
	if err != nil {
		t.Fatalf("SaveDraftMessage() error = %v", err)
	}
	due := time.Now().UTC().Add(time.Hour).Round(time.Second)
	if _, err := db.QueueOutgoingSend(ctx, outgoingTestInput("acc", msgID, due, true)); err != nil {
		t.Fatalf("QueueOutgoingSend() error = %v", err)
	}
	if sendStatus != "" && sendStatus != OutgoingSendPending {
		if _, err := db.Write().ExecContext(ctx, `UPDATE outgoing_sends SET status = ? WHERE message_id = ?`, sendStatus, msgID); err != nil {
			t.Fatalf("set send status: %v", err)
		}
	}
	return db, msgID, due
}

func outgoingStatus(t *testing.T, db *DB, msgID int64) string {
	t.Helper()
	send, err := db.GetOutgoingSendByMessageID(context.Background(), msgID)
	if err != nil {
		t.Fatalf("GetOutgoingSendByMessageID() error = %v", err)
	}
	return send.Status
}

// Deleting a scheduled message into Trash, and then for good, must call the
// send off: at its time nothing may be claimed for delivery.
func TestDeletingScheduledMessageCancelsItsSend(t *testing.T) {
	for _, provider := range []string{"imap", MessageMutationProviderGmail, MessageMutationProviderOutlook, MessageMutationProviderJMAP, MessageMutationProviderLocal} {
		t.Run(provider, func(t *testing.T) {
			db, msgID, due := seedScheduledSendTest(t, provider, OutgoingSendPending)
			ctx := context.Background()
			if err := db.MoveMessageAndQueueForUser(ctx, msgID, "drafts", "trash", "default"); err != nil {
				t.Fatalf("move to Trash error = %v", err)
			}
			if status := outgoingStatus(t, db, msgID); status != OutgoingSendCanceled {
				t.Fatalf("send status after moving to Trash = %q, want canceled", status)
			}
			if err := db.PermanentlyDeleteMessageAndQueueForUser(ctx, msgID, "trash", "default"); err != nil {
				t.Fatalf("permanent delete error = %v", err)
			}
			claimed, err := db.ClaimDueOutgoingSends(ctx, due.Add(time.Second), 10)
			if err != nil {
				t.Fatalf("ClaimDueOutgoingSends() error = %v", err)
			}
			if len(claimed) != 0 {
				t.Fatalf("claimed %d sends after the message was deleted for good, want none", len(claimed))
			}
		})
	}
}

// A send that failed or is waiting for another try is called off too, as
// discarding the draft does. One that was cut off may already have gone out,
// so it isn't counted as one that won't.
func TestDeletingMessageCancelsFailedAndAmbiguousSends(t *testing.T) {
	for status, want := range map[string]DeletedSendOutcome{
		OutgoingSendFailed:    {Canceled: 1},
		OutgoingSendAmbiguous: {Uncertain: 1},
	} {
		t.Run(status, func(t *testing.T) {
			db, msgID, _ := seedScheduledSendTest(t, "imap", status)
			outcome, err := db.MoveMessagesAndQueueForUserOutcome(context.Background(), []int64{msgID}, "drafts", "trash", "default")
			if err != nil {
				t.Fatalf("move to Trash error = %v", err)
			}
			if outcome != want {
				t.Fatalf("outcome = %#v, want %#v", outcome, want)
			}
			if got := outgoingStatus(t, db, msgID); got != OutgoingSendCanceled {
				t.Fatalf("send status = %q, want canceled", got)
			}
		})
	}
}

// A send already under way cannot be called back: the delete still goes
// through, the send is left alone, and the outcome says so.
func TestDeletingMessageAlreadySendingReportsIt(t *testing.T) {
	db, msgID, _ := seedScheduledSendTest(t, "imap", OutgoingSendSending)
	outcome, err := db.PermanentlyDeleteMessagesAndQueueForUserOutcome(context.Background(), []int64{msgID}, "drafts", "default")
	if err != nil {
		t.Fatalf("permanent delete error = %v", err)
	}
	if outcome != (DeletedSendOutcome{Sending: 1}) {
		t.Fatalf("outcome = %#v, want one sending", outcome)
	}
	if got := outgoingStatus(t, db, msgID); got != OutgoingSendSending {
		t.Fatalf("send status = %q, want sending untouched", got)
	}
}

// Archiving and moving to another folder keep the send.
func TestArchivingOrMovingScheduledMessageKeepsItsSend(t *testing.T) {
	for _, destination := range []string{"archive", "projects"} {
		t.Run(destination, func(t *testing.T) {
			db, msgID, due := seedScheduledSendTest(t, "imap", OutgoingSendPending)
			outcome, err := db.MoveMessagesAndQueueForUserOutcome(context.Background(), []int64{msgID}, "drafts", destination, "default")
			if err != nil {
				t.Fatalf("move to %s error = %v", destination, err)
			}
			if outcome != (DeletedSendOutcome{}) {
				t.Fatalf("outcome = %#v, want no send touched", outcome)
			}
			if got := outgoingStatus(t, db, msgID); got != OutgoingSendPending {
				t.Fatalf("send status = %q, want pending", got)
			}
			claimed, err := db.ClaimDueOutgoingSends(context.Background(), due.Add(time.Second), 10)
			if err != nil || len(claimed) != 1 {
				t.Fatalf("claimed = %d, %v, want the send still due", len(claimed), err)
			}
		})
	}
}

// Emptying Trash deletes for good, so it calls the send off as well.
func TestEmptyingTrashCancelsWaitingSend(t *testing.T) {
	db, msgID, due := seedScheduledSendTest(t, "imap", OutgoingSendPending)
	ctx := context.Background()
	if err := db.MoveMessageAndQueueForUser(ctx, msgID, "drafts", "trash", "default"); err != nil {
		t.Fatalf("move to Trash error = %v", err)
	}
	// The move already canceled it; queue a fresh waiting send on the trashed
	// message to prove emptying Trash cancels one that is still waiting.
	if _, err := db.Write().ExecContext(ctx, `UPDATE outgoing_sends SET status = ?, mime_data = 'x', envelope_recipients = '["friend@example.com"]', message_json = '{}' WHERE message_id = ?`, OutgoingSendPending, msgID); err != nil {
		t.Fatalf("revive send: %v", err)
	}
	result, err := db.EmptyFolderForUser(ctx, "trash", "default", nil)
	if err != nil {
		t.Fatalf("EmptyFolderForUser() error = %v", err)
	}
	if result.Sends != (DeletedSendOutcome{Canceled: 1}) {
		t.Fatalf("empty result = %#v, want one send canceled", result)
	}
	claimed, err := db.ClaimDueOutgoingSends(ctx, due.Add(time.Second), 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("claimed = %d, %v, want none after emptying Trash", len(claimed), err)
	}
}

// Deleting a folder deletes the messages in it and in the folders under it,
// so it calls off their sends: when it goes into Trash, and when it is
// deleted for good. A folder moved anywhere else keeps them, and so does a
// message another folder also holds.
func TestDeletingFolderCancelsWaitingSends(t *testing.T) {
	for _, test := range []struct {
		name      string
		elsewhere bool
		change    func(ctx context.Context, db *DB) (DeletedSendOutcome, error)
		want      DeletedSendOutcome
	}{
		{"into Trash", false, func(ctx context.Context, db *DB) (DeletedSendOutcome, error) {
			return db.MoveFolder(ctx, "acc", "projects", "trash", "Projects", "Trash/Projects", "Projects", '/')
		}, DeletedSendOutcome{Canceled: 1}},
		{"for good", false, func(ctx context.Context, db *DB) (DeletedSendOutcome, error) {
			return db.RemoveDeletedFolders(ctx, "acc", FolderDiscoveryIMAP, []string{"summer", "projects"})
		}, DeletedSendOutcome{Canceled: 1}},
		{"into another folder", false, func(ctx context.Context, db *DB) (DeletedSendOutcome, error) {
			return db.MoveFolder(ctx, "acc", "projects", "archive", "Projects", "Archive/Projects", "Projects", '/')
		}, DeletedSendOutcome{}},
		{"into Trash, also in Archive", true, func(ctx context.Context, db *DB) (DeletedSendOutcome, error) {
			return db.MoveFolder(ctx, "acc", "projects", "trash", "Projects", "Trash/Projects", "Projects", '/')
		}, DeletedSendOutcome{}},
		{"for good, also in Archive", true, func(ctx context.Context, db *DB) (DeletedSendOutcome, error) {
			return db.RemoveDeletedFolders(ctx, "acc", FolderDiscoveryIMAP, []string{"summer", "projects"})
		}, DeletedSendOutcome{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, msgID, due := seedScheduledSendTest(t, "imap", OutgoingSendPending)
			ctx := context.Background()
			if err := db.UpsertFolders(ctx, []UpsertFolderInput{
				{ID: "summer", AccountID: "acc", ParentID: "projects", RemoteID: "Projects/Summer", Name: "Summer", Role: "custom", Selectable: true},
			}); err != nil {
				t.Fatalf("UpsertFolders() error = %v", err)
			}
			if err := db.MoveMessageAndQueueForUser(ctx, msgID, "drafts", "summer", "default"); err != nil {
				t.Fatalf("move to a folder error = %v", err)
			}
			if test.elsewhere {
				if _, err := db.Write().ExecContext(ctx, `INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (?, 'archive', 7)`, msgID); err != nil {
					t.Fatalf("add to Archive: %v", err)
				}
			}
			outcome, err := test.change(ctx, db)
			if err != nil {
				t.Fatalf("folder change error = %v", err)
			}
			if outcome != test.want {
				t.Fatalf("outcome = %#v, want %#v", outcome, test.want)
			}
			claimed, err := db.ClaimDueOutgoingSends(ctx, due.Add(time.Second), 10)
			if want := 1 - test.want.Canceled; err != nil || len(claimed) != want {
				t.Fatalf("claimed = %d, %v, want %d", len(claimed), err, want)
			}
		})
	}
}

// A shared mailbox keeps its folders' roles apart from the account's own, so
// deleting in one is told by its own Trash. Its archive keeps the send.
func TestDeletingInSharedMailboxCancelsWaitingSend(t *testing.T) {
	const box = "sales@example.com"
	for _, test := range []struct {
		name   string
		remove func(ctx context.Context, db *DB, id int64) (DeletedSendOutcome, error)
		want   DeletedSendOutcome
	}{
		{"message into Trash", func(ctx context.Context, db *DB, id int64) (DeletedSendOutcome, error) {
			return db.MoveMessagesAndQueueForUserOutcome(ctx, []int64{id}, "shared-plans", "shared-trash", "default")
		}, DeletedSendOutcome{Canceled: 1}},
		{"message into Archive", func(ctx context.Context, db *DB, id int64) (DeletedSendOutcome, error) {
			return db.MoveMessagesAndQueueForUserOutcome(ctx, []int64{id}, "shared-plans", "shared-archive", "default")
		}, DeletedSendOutcome{}},
		{"folder into Trash", func(ctx context.Context, db *DB, _ int64) (DeletedSendOutcome, error) {
			return db.MoveFolder(ctx, "acc", "shared-plans", "shared-trash", box+"/Plans", box+"/Deleted Items/Plans", "Plans", '/')
		}, DeletedSendOutcome{Canceled: 1}},
		{"folder for good", func(ctx context.Context, db *DB, _ int64) (DeletedSendOutcome, error) {
			return db.RemoveDeletedFolders(ctx, "acc", FolderDiscoveryOutlook, []string{"shared-plans"})
		}, DeletedSendOutcome{Canceled: 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, id, due := seedScheduledSendTest(t, "outlook", OutgoingSendPending)
			ctx := context.Background()
			if err := db.UpsertFolders(ctx, []UpsertFolderInput{
				{ID: "shared-plans", AccountID: "acc", RemoteID: box + "/Plans", ProviderRemoteID: box + ":PLANS", Name: "Plans", Role: "custom", SharedMailbox: box, SharedRole: "custom", Selectable: true},
				{ID: "shared-archive", AccountID: "acc", RemoteID: box + "/Archive", ProviderRemoteID: box + ":ARCHIVE", Name: "Archive", Role: "custom", SharedMailbox: box, SharedRole: "archive", Selectable: true},
				{ID: "shared-trash", AccountID: "acc", RemoteID: box + "/Deleted Items", ProviderRemoteID: box + ":TRASH", Name: "Deleted Items", Role: "custom", SharedMailbox: box, SharedRole: "trash", Selectable: true},
			}); err != nil {
				t.Fatalf("UpsertFolders() error = %v", err)
			}
			if _, err := db.Write().Exec(`UPDATE messages SET graph_mailbox = ? WHERE id = ?`, box, id); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Write().Exec(`UPDATE message_folder_state SET folder_id = 'shared-plans' WHERE message_id = ?`, id); err != nil {
				t.Fatal(err)
			}
			outcome, err := test.remove(ctx, db, id)
			if err != nil || outcome != test.want {
				t.Fatalf("outcome = %#v, %v, want %#v", outcome, err, test.want)
			}
			claimed, err := db.ClaimDueOutgoingSends(ctx, due.Add(time.Second), 10)
			if want := 1 - test.want.Canceled; err != nil || len(claimed) != want {
				t.Fatalf("claimed = %d, %v, want %d", len(claimed), err, want)
			}
		})
	}
}
