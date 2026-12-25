package storage

import (
	"bytes"
	"context"
	"database/sql"
	"testing"
	"time"
)

func seedIMAPDraftSyncTest(t *testing.T) (*DB, int64, IMAPDraftState) {
	t.Helper()
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', 'imap', 'user@example.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{{ID: "drafts", AccountID: "acc", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	messageID, err := db.SaveDraftMessage(ctx, DraftMessageInput{
		AccountID: "acc", FolderID: "drafts", InternetMessageID: "<draft@example.com>",
		Subject: "Local draft", FromEmail: "user@example.com", Date: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("SaveDraftMessage() error = %v", err)
	}
	return db, messageID, IMAPDraftState{
		AccountID: "acc", DraftKey: "<draft@example.com>", LocalMessageID: messageID,
		FolderID: "drafts", FolderRemoteName: "Drafts",
	}
}

func queueDraftRevision(t *testing.T, db *DB, state IMAPDraftState, revision string, raw []byte) IMAPDraftOperation {
	t.Helper()
	op, err := db.QueueIMAPDraftUpsert(context.Background(), QueueIMAPDraftUpsertInput{
		State: state, RevisionToken: revision, MIMEData: raw, MessageDate: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("QueueIMAPDraftUpsert() error = %v", err)
	}
	return op
}

func TestIMAPDraftQueueCoalescesPendingAutosaves(t *testing.T) {
	db, _, state := seedIMAPDraftSyncTest(t)
	first := queueDraftRevision(t, db, state, "revision-1", []byte("first"))
	second := queueDraftRevision(t, db, state, "revision-2", []byte("second"))
	if second.ID != first.ID || second.RevisionToken != "revision-2" || !bytes.Equal(second.MIMEData, []byte("second")) {
		t.Fatalf("coalesced operation first=%#v second=%#v", first, second)
	}
	var count int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM imap_draft_operations`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("operation count = %d, %v", count, err)
	}
}

func TestIMAPDraftClaimsSkipDeletingAccounts(t *testing.T) {
	db, _, state := seedIMAPDraftSyncTest(t)
	queued := queueDraftRevision(t, db, state, "revision-1", []byte("draft"))
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE accounts SET is_deleting = 1 WHERE id = 'acc'`); err != nil {
		t.Fatalf("mark account deleting: %v", err)
	}
	claimed, err := db.ClaimDueIMAPDraftOperations(t.Context(), time.Now(), 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("ClaimDueIMAPDraftOperations() = %#v, %v; want no deleting-account work", claimed, err)
	}
	op, err := db.GetIMAPDraftOperation(t.Context(), queued.ID)
	if err != nil || op.Status != IMAPDraftStatusPending || op.AttemptCount != 0 {
		t.Fatalf("queued draft after skipped claim = %#v, %v", op, err)
	}
}

func TestIMAPDraftClaimsSkipDisabledUsers(t *testing.T) {
	db, _, state := seedIMAPDraftSyncTest(t)
	queued := queueDraftRevision(t, db, state, "revision-1", []byte("draft"))
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE users SET status = 'disabled', disabled_at = CURRENT_TIMESTAMP WHERE id = 'default'`); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	claimed, err := db.ClaimDueIMAPDraftOperations(t.Context(), time.Now(), 10)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("ClaimDueIMAPDraftOperations() = %#v, %v; want no disabled-user work", claimed, err)
	}
	op, err := db.GetIMAPDraftOperation(t.Context(), queued.ID)
	if err != nil || op.Status != IMAPDraftStatusPending || op.AttemptCount != 0 {
		t.Fatalf("queued draft after disabled claim = %#v, %v", op, err)
	}
}

func TestIMAPDraftQueueKeepsNewRevisionBehindActiveRevision(t *testing.T) {
	db, _, state := seedIMAPDraftSyncTest(t)
	first := queueDraftRevision(t, db, state, "revision-1", []byte("first"))
	claimed, err := db.ClaimDueIMAPDraftOperations(context.Background(), time.Now(), 1)
	if err != nil || len(claimed) != 1 || claimed[0].ID != first.ID {
		t.Fatalf("first claim = %#v, %v", claimed, err)
	}
	second := queueDraftRevision(t, db, state, "revision-2", []byte("second"))
	if second.ID == first.ID {
		t.Fatal("new autosave replaced an operation that was already syncing")
	}
	if blocked, err := db.ClaimDueIMAPDraftOperations(context.Background(), time.Now(), 1); err != nil || len(blocked) != 0 {
		t.Fatalf("new revision bypassed active revision: %#v, %v", blocked, err)
	}
	if _, err := db.CompleteIMAPDraftUpsert(context.Background(), first.ID, 10, 100); err != nil {
		t.Fatalf("CompleteIMAPDraftUpsert(first) error = %v", err)
	}
	next, err := db.ClaimDueIMAPDraftOperations(context.Background(), time.Now(), 1)
	if err != nil || len(next) != 1 || next[0].ID != second.ID || next[0].State.RemoteUID != 10 || next[0].State.UIDValidity != 100 {
		t.Fatalf("second claim = %#v, %v", next, err)
	}
}

func TestInterruptedIMAPDraftOperationKeepsRevisionForRecovery(t *testing.T) {
	db, _, state := seedIMAPDraftSyncTest(t)
	queued := queueDraftRevision(t, db, state, "revision-1", []byte("first"))
	if operations, err := db.ClaimDueIMAPDraftOperations(context.Background(), time.Now(), 1); err != nil || len(operations) != 1 {
		t.Fatalf("ClaimDueIMAPDraftOperations() = %#v, %v", operations, err)
	}
	if count, err := db.MarkInterruptedIMAPDraftOperationsAmbiguous(context.Background(), "interrupted"); err != nil || count != 1 {
		t.Fatalf("MarkInterruptedIMAPDraftOperationsAmbiguous() = %d, %v", count, err)
	}
	recovered, err := db.ClaimDueIMAPDraftOperations(context.Background(), time.Now(), 1)
	if err != nil || len(recovered) != 1 || recovered[0].ID != queued.ID || recovered[0].Status != IMAPDraftStatusAmbiguous || recovered[0].RevisionToken != "revision-1" {
		t.Fatalf("recovered operation = %#v, %v", recovered, err)
	}
}

func TestAmbiguousIMAPDraftRevisionBlocksNewerAutosave(t *testing.T) {
	db, _, state := seedIMAPDraftSyncTest(t)
	first := queueDraftRevision(t, db, state, "revision-1", []byte("first"))
	if operations, err := db.ClaimDueIMAPDraftOperations(context.Background(), time.Now(), 1); err != nil || len(operations) != 1 {
		t.Fatalf("ClaimDueIMAPDraftOperations() = %#v, %v", operations, err)
	}
	if _, err := db.MarkInterruptedIMAPDraftOperationsAmbiguous(context.Background(), "interrupted"); err != nil {
		t.Fatalf("MarkInterruptedIMAPDraftOperationsAmbiguous() error = %v", err)
	}
	second := queueDraftRevision(t, db, state, "revision-2", []byte("second"))
	if second.ID == first.ID {
		t.Fatal("new autosave replaced an ambiguous revision")
	}
	claimed, err := db.ClaimDueIMAPDraftOperations(context.Background(), time.Now(), 10)
	if err != nil || len(claimed) != 1 || claimed[0].ID != first.ID {
		t.Fatalf("claim with queued autosave = %#v, %v", claimed, err)
	}
}

func TestIMAPDraftDeleteReplacesPendingUpsertAndSurvivesLocalDeletion(t *testing.T) {
	db, _, state := seedIMAPDraftSyncTest(t)
	upsert := queueDraftRevision(t, db, state, "revision-1", []byte("first"))
	deleted, err := db.QueueIMAPDraftDelete(context.Background(), state)
	if err != nil {
		t.Fatalf("QueueIMAPDraftDelete() error = %v", err)
	}
	if deleted.ID != upsert.ID || deleted.Kind != IMAPDraftOperationDelete || len(deleted.MIMEData) != 0 {
		t.Fatalf("delete operation = %#v", deleted)
	}
	if _, err := db.DeleteDraftMessage(context.Background(), state.AccountID, state.DraftKey); err != nil {
		t.Fatalf("DeleteDraftMessage() error = %v", err)
	}
	operation, err := db.GetIMAPDraftOperation(context.Background(), deleted.ID)
	if err != nil || operation.State.LocalMessageID != 0 {
		t.Fatalf("operation after local deletion = %#v, %v", operation, err)
	}
	if operations, err := db.ClaimDueIMAPDraftOperations(context.Background(), time.Now(), 1); err != nil || len(operations) != 1 {
		t.Fatalf("claim delete = %#v, %v", operations, err)
	}
	if err := db.CompleteIMAPDraftDelete(context.Background(), deleted.ID); err != nil {
		t.Fatalf("CompleteIMAPDraftDelete() error = %v", err)
	}
	if state, err := db.GetIMAPDraftState(context.Background(), state.AccountID, state.DraftKey); err != nil || state != nil {
		t.Fatalf("state after remote deletion = %#v, %v", state, err)
	}
}

func TestIMAPDraftSyncPreservesLocalDraftWithPendingRevision(t *testing.T) {
	db, messageID, state := seedIMAPDraftSyncTest(t)
	queueDraftRevision(t, db, state, "revision-1", []byte("local"))
	if err := db.UpsertSyncMessages(context.Background(), []SyncMessage{{
		AccountID: "acc", FolderID: "drafts", RemoteUID: 7, MessageID: state.DraftKey,
		Subject: "Stale remote draft", FromEmail: "user@example.com", DateSent: time.Now(), IsRead: true, IsDraft: true,
	}}); err != nil {
		t.Fatalf("UpsertSyncMessages() error = %v", err)
	}
	var subject string
	var remoteUID sql.NullInt64
	var isDraft int
	if err := db.Read().QueryRow(`
		SELECT m.subject, mfs.remote_uid, mfs.is_draft
		FROM messages m JOIN message_folder_state mfs ON mfs.message_id = m.id
		WHERE m.id = ? AND mfs.folder_id = 'drafts'`, messageID).Scan(&subject, &remoteUID, &isDraft); err != nil {
		t.Fatalf("query preserved local draft: %v", err)
	}
	if subject != "Local draft" || !remoteUID.Valid || remoteUID.Int64 != 7 || isDraft != 1 {
		t.Fatalf("draft subject=%q remoteUID=%v isDraft=%d", subject, remoteUID, isDraft)
	}
}

// Saving a draft stores the new revision on the server and removes the old one
// before the new UID is recorded locally. A folder check in between sees the
// old UID gone; the draft must survive it, and go once nothing is saving it.
func TestExpungedDraftUIDKeepsDraftWhileItIsSaved(t *testing.T) {
	db, messageID, state := seedIMAPDraftSyncTest(t)
	ctx := t.Context()
	if err := db.SetMessageFolderRemoteUID(ctx, messageID, "drafts", 3); err != nil {
		t.Fatal(err)
	}
	state.RemoteUID, state.UIDValidity = 3, 1
	op := queueDraftRevision(t, db, state, "revision-2", []byte("second"))
	if claimed, err := db.ClaimDueIMAPDraftOperations(ctx, time.Now(), 10); err != nil || len(claimed) != 1 {
		t.Fatalf("claim draft operation = %d, %v", len(claimed), err)
	}

	if _, err := db.RemoveExpungedUIDs(ctx, "drafts", []uint32{3}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM messages WHERE id = ?`, messageID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("draft being saved removed by folder check: count %d, %v", count, err)
	}

	// Finishing the save records the new UID with it, leaving no moment in
	// which the old UID is local and no operation protects it.
	if _, err := db.CompleteIMAPDraftUpsert(ctx, op.ID, 4, 1); err != nil {
		t.Fatal(err)
	}
	var uid uint32
	if err := db.Read().QueryRow(`SELECT remote_uid FROM message_folder_state WHERE message_id = ?`, messageID).Scan(&uid); err != nil || uid != 4 {
		t.Fatalf("draft UID after save = %d, %v; want 4", uid, err)
	}
	if _, err := db.RemoveExpungedUIDs(ctx, "drafts", []uint32{4}); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM messages WHERE id = ?`, messageID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("draft removed from the server kept locally: count %d, %v", count, err)
	}
}

func TestIMAPDraftVersionSurvivesItsOwnSync(t *testing.T) {
	for _, change := range []string{"same copy", "new UID", "new UID without date", "new validity"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			db, id, state := seedIMAPDraftSyncTest(t)
			if _, err := db.Write().Exec("UPDATE folders SET uid_validity=99 WHERE id=?", state.FolderID); err != nil {
				t.Fatal(err)
			}
			before, err := db.DraftVersion(ctx, state.AccountID, state.DraftKey, id)
			if err != nil {
				t.Fatal(err)
			}
			op := queueDraftRevision(t, db, state, "revision", []byte("draft"))
			if claimed, err := db.ClaimDueIMAPDraftOperations(ctx, time.Now(), 1); err != nil || len(claimed) != 1 {
				t.Fatalf("claim draft: %v", err)
			}
			if _, err := db.CompleteIMAPDraftUpsert(ctx, op.ID, 42, 99); err != nil {
				t.Fatal(err)
			}
			m := SyncMessage{
				AccountID: state.AccountID, FolderID: state.FolderID, MessageID: state.DraftKey,
				IsDraft: true, RemoteUID: 42, Subject: "Local draft", FromEmail: "user@example.com",
				DateSent: before.SavedAt.Truncate(time.Second),
			}
			switch change {
			case "new UID", "new UID without date":
				m.RemoteUID++
				m.Subject = "Updated elsewhere"
				m.DateSentFallback = change == "new UID without date"
			case "new validity":
				if _, err := db.Write().Exec("UPDATE folders SET uid_validity=100 WHERE id=?", state.FolderID); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.UpsertSyncMessages(ctx, []SyncMessage{m}); err != nil {
				t.Fatal(err)
			}
			after, err := db.DraftVersion(ctx, state.AccountID, state.DraftKey, id)
			if err != nil || (before.Token == after.Token) != (change == "same copy") {
				t.Fatalf("unexpected draft version after sync: %v", err)
			}
			if change == "same copy" {
				return
			}
			send := OutgoingSend{AccountID: state.AccountID, DraftID: state.DraftKey, MessageID: id}
			if folder, err := db.DiscardDeliveredDraft(ctx, send, before.Token); err != nil || folder != "" {
				t.Fatalf("cleanup removed a different server copy: %q, %v", folder, err)
			}
			if current, err := db.DraftVersion(ctx, state.AccountID, state.DraftKey, id); err != nil || current.Token != after.Token {
				t.Fatalf("the new server copy was lost: %v", err)
			}
		})
	}
}

func TestProviderDraftVersionSurvivesItsOwnSync(t *testing.T) {
	for _, change := range []string{"same copy", "new copy", "saved here again"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			db, id, state := seedIMAPDraftSyncTest(t)
			if _, err := db.Write().Exec("UPDATE accounts SET provider='outlook' WHERE id='acc'"); err != nil {
				t.Fatal(err)
			}
			if err := db.SetMessageProviderMessageID(ctx, id, "copy-1"); err != nil {
				t.Fatal(err)
			}
			before, err := db.DraftVersion(ctx, state.AccountID, state.DraftKey, id)
			if err != nil || before.Token != ProviderDraftVersion(id, before.SavedAt, "copy-1") || !before.Provider {
				t.Fatalf("version of the saved draft = %+v, %v", before, err)
			}
			if queued := LocalDraftVersion(id, before.SavedAt); !before.Is(queued) || before.Is(LocalDraftVersion(id, before.SavedAt.Add(time.Microsecond))) {
				t.Fatalf("%+v must be the save %q and no other", before, queued)
			}
			m := ProviderSyncMessage{
				AccountID: state.AccountID, FolderID: state.FolderID, ProviderMessageID: "copy-1", InternetMessageID: state.DraftKey,
				Subject: "Local draft", FromEmail: "user@example.com", IsDraft: true, DateReceived: before.SavedAt.Truncate(time.Second),
			}
			if change == "new copy" {
				m.ProviderMessageID = "copy-2"
			}
			if _, err := db.UpsertProviderSyncMessages(ctx, []ProviderSyncMessage{m}); err != nil {
				t.Fatal(err)
			}
			if change == "saved here again" {
				if _, err := db.SaveDraftMessage(ctx, DraftMessageInput{
					AccountID: "acc", FolderID: "drafts", InternetMessageID: state.DraftKey, Subject: "Local draft", FromEmail: "user@example.com", Date: time.Now().UTC(),
				}); err != nil {
					t.Fatal(err)
				}
			}
			same := change == "same copy"
			if after, err := db.DraftVersion(ctx, state.AccountID, state.DraftKey, id); err != nil || after.Is(before.Token) != same {
				t.Fatalf("version after sync = %+v, %v", after, err)
			}
			// The sync can also come between checking a sent draft and
			// removing it.
			send := OutgoingSend{AccountID: state.AccountID, DraftID: state.DraftKey, MessageID: id}
			if folder, err := db.DiscardDeliveredDraft(ctx, send, before.Token); err != nil || (folder != "") != same {
				t.Fatalf("removed from folder %q, %v", folder, err)
			}
		})
	}
}
