package storage

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDraftPublicationRollbackPreservesDraftAndWaitingDelivery(t *testing.T) {
	db, id, state := seedIMAPDraftSyncTest(t)
	oldPath := filepath.Join(t.TempDir(), "old.txt")
	newPath := filepath.Join(t.TempDir(), "new.txt")
	if err := os.WriteFile(oldPath, []byte("old body"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newPath, []byte("new body"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateMessageBodyInternal(t.Context(), id, oldPath, "", "", "old snippet", 0); err != nil {
		t.Fatal(err)
	}
	oldOp := queueDraftRevision(t, db, state, "old-revision", []byte("old remote body"))
	input := outgoingTestInput(state.AccountID, id, time.Now().Add(time.Hour), true)
	input.DraftID = state.DraftKey
	send, err := db.QueueOutgoingSend(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	input.ID = send.ID
	input.MIMEData = []byte("new delivery body")
	input.MessageJSON = []byte(`{"message_id":"stable-delivery","text_body":"new body"}`)
	draft := DraftMessageInput{AccountID: state.AccountID, FolderID: state.FolderID, InternetMessageID: state.DraftKey, Subject: "new subject", FromEmail: "user@example.com", ToRecipients: []Recipient{{Email: "new@example.com"}}}
	stage := func(localID int64) (DraftPublication, error) {
		if localID != id {
			t.Fatal("draft ID changed")
		}
		return DraftPublication{TextPath: newPath, Attachments: []AttachmentRow{{Filename: "new.txt", StoragePath: newPath}}, Sync: QueueIMAPDraftUpsertInput{State: state, RevisionToken: "new-revision", MIMEData: []byte("new remote body")}, Pending: &input}, nil
	}
	if _, err := db.Write().Exec(`CREATE TRIGGER reject_waiting_send BEFORE UPDATE ON outgoing_sends BEGIN SELECT RAISE(ABORT,'injected publication failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishDraft(t.Context(), draft, stage); err == nil {
		t.Fatal("injected publication succeeded")
	}
	email, err := db.GetEmailByIDInternal(t.Context(), "1")
	if err != nil {
		t.Fatal(err)
	}
	if email.Subject != "Local draft" || email.TextBody != "old body" || len(email.Attachments) != 0 {
		t.Fatalf("failed publication changed draft: %+v", email)
	}
	op, err := db.GetIMAPDraftOperation(t.Context(), oldOp.ID)
	if err != nil || op.RevisionToken != "old-revision" {
		t.Fatalf("remote intent changed: %+v %v", op, err)
	}
	still, err := db.GetOutgoingSend(t.Context(), send.ID)
	if err != nil || !bytes.Equal(still.MIMEData, send.MIMEData) {
		t.Fatal("waiting delivery changed after rollback", err)
	}
	if _, err := db.Write().Exec(`DROP TRIGGER reject_waiting_send`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PublishDraft(t.Context(), draft, stage); err != nil {
		t.Fatal(err)
	}
	email, err = db.GetEmailByIDInternal(t.Context(), "1")
	if err != nil || email.Subject != "new subject" || email.TextBody != "new body" || len(email.Attachments) != 1 {
		t.Fatal("complete publication failed", err)
	}
	still, err = db.GetOutgoingSend(t.Context(), send.ID)
	if err != nil || !bytes.Equal(still.MIMEData, input.MIMEData) {
		t.Fatal("waiting delivery was not updated", err)
	}
}

func TestDiscardDraftRollbackKeepsWaitingSendAndRemoteRevision(t *testing.T) {
	db, id, state := seedIMAPDraftSyncTest(t)
	op := queueDraftRevision(t, db, state, "revision", []byte("draft"))
	send, err := db.QueueOutgoingSend(t.Context(), outgoingTestInput(state.AccountID, id, time.Now().Add(time.Hour), true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`CREATE TRIGGER reject_draft_delete BEFORE DELETE ON messages BEGIN SELECT RAISE(ABORT,'injected discard failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DiscardIMAPDraft(t.Context(), state.AccountID, state.DraftKey); err == nil {
		t.Fatal("injected discard succeeded")
	}
	still, err := db.GetOutgoingSend(t.Context(), send.ID)
	if err != nil || still.Status != OutgoingSendPending {
		t.Fatal("failed discard canceled delivery", err)
	}
	old, err := db.GetIMAPDraftOperation(t.Context(), op.ID)
	if err != nil || old.Kind != IMAPDraftOperationUpsert {
		t.Fatal("failed discard changed remote intent", err)
	}
	if _, err := db.Write().Exec(`DROP TRIGGER reject_draft_delete`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DiscardIMAPDraft(t.Context(), state.AccountID, state.DraftKey); err != nil {
		t.Fatal(err)
	}
	still, err = db.GetOutgoingSend(t.Context(), send.ID)
	if err != nil || still.Status != OutgoingSendCanceled || len(still.MIMEData) != 0 {
		t.Fatal("discard retained waiting payload", err)
	}
	old, err = db.GetIMAPDraftOperation(t.Context(), op.ID)
	if err != nil || old.Kind != IMAPDraftOperationDelete {
		t.Fatal("discard lost remote delete", err)
	}
}

func TestAccountMailQueueClaimsRecoveryAndDeadlines(t *testing.T) {
	db, _, state := seedIMAPDraftSyncTest(t)
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,email_address) VALUES('other','default','imap','other@example.com')`); err != nil {
		t.Fatal(err)
	}
	for _, account := range []string{state.AccountID, "other"} {
		for i := 0; i < 2; i++ {
			if _, err := db.QueueOutgoingSend(t.Context(), outgoingTestInput(account, 0, time.Now().Add(-time.Minute), false)); err != nil {
				t.Fatal(err)
			}
		}
	}
	queueDraftRevision(t, db, state, "revision", []byte("draft"))
	for _, account := range []string{state.AccountID, "other"} {
		claimed, err := db.ClaimDueOutgoingSendsForAccount(t.Context(), account, time.Now(), 10)
		if err != nil || len(claimed) != 2 {
			t.Fatalf("account claim %s: %d %v", account, len(claimed), err)
		}
		if err := db.CompleteOutgoingSend(t.Context(), claimed[0].ID, "<sent@example.com>", true); err != nil {
			t.Fatal(err)
		}
		copies, err := db.ClaimDueSentCopiesForAccount(t.Context(), account, time.Now().Add(time.Second), 10)
		if err != nil || len(copies) != 1 || copies[0].AccountID != account {
			t.Fatal("Sent claim crossed accounts", err)
		}
	}
	if drafts, err := db.ClaimDueIMAPDraftOperationsForAccount(t.Context(), state.AccountID, time.Now().Add(time.Second), 10); err != nil || len(drafts) != 1 {
		t.Fatal("draft claim", err)
	}
	if err := db.RecoverAccountMailQueue(t.Context(), state.AccountID); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		q    string
		want int
	}{
		{`SELECT COUNT(*) FROM outgoing_sends WHERE account_id='other' AND status='sending'`, 1},
		{`SELECT COUNT(*) FROM outgoing_sends WHERE account_id='other' AND sent_copy_status='copying'`, 1},
		{`SELECT COUNT(*) FROM outgoing_sends WHERE account_id='acc' AND status='ambiguous'`, 1},
		{`SELECT COUNT(*) FROM outgoing_sends WHERE account_id='acc' AND sent_copy_status='ambiguous'`, 1},
		{`SELECT COUNT(*) FROM imap_draft_operations WHERE account_id='acc' AND status='ambiguous'`, 1},
	} {
		var count int
		if err := db.Read().QueryRow(check.q).Scan(&count); err != nil || count != check.want {
			t.Fatalf("recovery count=%d want=%d %v", count, check.want, err)
		}
	}
	if _, err := db.Write().Exec(`DELETE FROM imap_draft_operations WHERE account_id='acc'; UPDATE outgoing_sends SET sent_copy_status='complete' WHERE account_id='acc' AND status='sent'`); err != nil {
		t.Fatal(err)
	}
	if next, err := db.NextAccountMailQueueAttempt(t.Context(), state.AccountID); err != nil || !next.IsZero() {
		t.Fatalf("ambiguous SMTP must not auto-retry: %s %v", next, err)
	}
	at := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	queued, err := db.QueueOutgoingSend(t.Context(), outgoingTestInput(state.AccountID, 0, at, true))
	if err != nil {
		t.Fatal(err)
	}
	if next, err := db.NextAccountMailQueueAttempt(t.Context(), state.AccountID); err != nil || !next.Equal(at) {
		t.Fatalf("schedule deadline %s want %s %v", next, at, err)
	}
	backoff := at.Add(time.Hour)
	if _, err := db.Write().Exec(`UPDATE outgoing_sends SET next_attempt_at=? WHERE id=?`, backoff, queued.ID); err != nil {
		t.Fatal(err)
	}
	if next, err := db.NextAccountMailQueueAttempt(t.Context(), state.AccountID); err != nil || !next.Equal(backoff) {
		t.Fatalf("backoff deadline %s want %s %v", next, backoff, err)
	}
	if _, err := db.ClaimDueOutgoingSendsForAccount(t.Context(), "", time.Now(), 1); err == nil {
		t.Fatal("empty account claim accepted")
	}
}

func TestDraftPublicationRejectsNonDraftIdentityAndForeignFolder(t *testing.T) {
	db, id, state := seedIMAPDraftSyncTest(t)
	if _, err := db.Write().Exec(`UPDATE message_folder_state SET is_draft=0 WHERE message_id=?`, id); err != nil {
		t.Fatal(err)
	}
	stage := func(int64) (DraftPublication, error) {
		t.Fatal("invalid identity reached staging")
		return DraftPublication{}, nil
	}
	draft := DraftMessageInput{AccountID: state.AccountID, FolderID: state.FolderID, InternetMessageID: state.DraftKey}
	if _, err := db.PublishDraft(t.Context(), draft, stage); err == nil {
		t.Fatal("non-draft overwritten")
	}
	draft.InternetMessageID = "<new@example.com>"
	draft.FolderID = "missing"
	if _, err := db.PublishDraft(t.Context(), draft, stage); err == nil {
		t.Fatal("foreign folder accepted")
	}
}

func TestDraftDeletionKeepsUIDAndValidityTogether(t *testing.T) {
	db, id, state := seedIMAPDraftSyncTest(t)
	state.RemoteUID = 10
	state.UIDValidity = 100
	queueDraftRevision(t, db, state, "revision", []byte("draft"))
	if _, err := db.Write().Exec(`UPDATE folders SET uid_validity=200 WHERE id='drafts'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE message_folder_state SET remote_uid=10 WHERE message_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DiscardIMAPDraft(t.Context(), state.AccountID, state.DraftKey); err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimDueIMAPDraftOperationsForAccount(t.Context(), state.AccountID, time.Now().Add(time.Second), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatal("delete claim", err)
	}
	if claimed[0].State.RemoteUID != 10 || claimed[0].State.UIDValidity != 100 {
		t.Fatalf("tracked UID relabeled with replacement mailbox validity: %+v", claimed[0].State)
	}
}

// After the server renumbers Drafts, saving or discarding a draft works on
// the copy under the UID the sync found, not under its old one.
func TestDraftChangesUseTheNewUIDAfterReset(t *testing.T) {
	stage := func(int64) (DraftPublication, error) {
		return DraftPublication{Sync: QueueIMAPDraftUpsertInput{
			State:         IMAPDraftState{AccountID: "acc", DraftKey: "<draft@example.com>", FolderID: "drafts", FolderRemoteName: "Drafts"},
			RevisionToken: "revision-2", MIMEData: []byte("draft"),
		}}, nil
	}
	for _, action := range []string{"save", "discard"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			db, _, state := seedIMAPDraftSyncTest(t)
			if _, err := db.Write().Exec(`UPDATE folders SET uid_validity = 100 WHERE id = 'drafts'`); err != nil {
				t.Fatal(err)
			}
			upload := queueDraftRevision(t, db, state, "revision-1", []byte("draft"))
			if _, err := db.ClaimDueIMAPDraftOperationsForAccount(ctx, state.AccountID, time.Now().Add(time.Second), 1); err != nil {
				t.Fatal(err)
			}
			if _, err := db.CompleteIMAPDraftUpsert(ctx, upload.ID, 10, 100); err != nil {
				t.Fatal(err)
			}

			if err := db.ResetFolderUIDState(ctx, "drafts", 90); err != nil {
				t.Fatal(err)
			}
			if err := db.UpsertSyncMessages(ctx, []SyncMessage{{
				AccountID: state.AccountID, FolderID: "drafts", RemoteUID: 3, MessageID: strings.Trim(state.DraftKey, "<>"),
				Subject: "Lunch on Friday?", FromEmail: "user@example.com", DateSent: time.Now(), IsDraft: true,
			}}); err != nil {
				t.Fatal(err)
			}

			var err error
			if action == "save" {
				_, err = db.PublishDraft(ctx, DraftMessageInput{AccountID: state.AccountID, FolderID: "drafts", InternetMessageID: state.DraftKey, FromEmail: "user@example.com"}, stage)
			} else {
				_, err = db.DiscardIMAPDraft(ctx, state.AccountID, state.DraftKey)
			}
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := db.ClaimDueIMAPDraftOperationsForAccount(ctx, state.AccountID, time.Now().Add(time.Second), 1)
			if err != nil || len(claimed) != 1 {
				t.Fatalf("claimed %d operations, %v, want one", len(claimed), err)
			}
			if got := claimed[0].State; got.RemoteUID != 3 || got.UIDValidity != 90 {
				t.Fatalf("the operation works on UID %d of UIDVALIDITY %d, want 3 of 90", got.RemoteUID, got.UIDValidity)
			}
		})
	}
}

// An upload that finished under the new numbering before the folder was
// reset keeps its UID.
func TestResetFolderUIDStateKeepsNewerDraftUID(t *testing.T) {
	db, _, state := seedIMAPDraftSyncTest(t)
	state.RemoteUID, state.UIDValidity = 4, 200
	queueDraftRevision(t, db, state, "revision", []byte("draft"))
	if err := db.ResetFolderUIDState(t.Context(), "drafts", 200); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetIMAPDraftState(t.Context(), state.AccountID, state.DraftKey)
	if err != nil || got == nil || got.RemoteUID != 4 || got.UIDValidity != 200 {
		t.Fatalf("tracked copy = %+v, %v, want UID 4 of 200", got, err)
	}
}

// An editor can save between the worker's content check and its delete.
// Neither the new row contents nor the remote upsert may be discarded.
func TestDiscardDeliveredDraftChecksVersionInTransaction(t *testing.T) {
	ctx := t.Context()
	t.Run("IMAP", func(t *testing.T) {
		db, id, state := seedIMAPDraftSyncTest(t)
		first, err := db.DraftVersion(ctx, state.AccountID, state.DraftKey, id)
		if err != nil || !first.First || first.Token == "" {
			t.Fatalf("first save = %+v, %v", first, err)
		}
		if _, err := db.SaveDraftMessage(ctx, DraftMessageInput{AccountID: state.AccountID, FolderID: state.FolderID, InternetMessageID: state.DraftKey, Subject: "Local draft", FromEmail: "user@example.com"}); err != nil {
			t.Fatal(err)
		}
		op := queueDraftRevision(t, db, state, "new", []byte("new draft"))
		send := OutgoingSend{AccountID: state.AccountID, DraftID: state.DraftKey, MessageID: id}
		if folder, err := db.DiscardDeliveredDraft(ctx, send, first.Token); err != nil || folder != "" {
			t.Fatalf("discarded another save: %q, %v", folder, err)
		}
		still, err := db.GetIMAPDraftOperation(ctx, op.ID)
		if err != nil || still.Kind != "upsert" || still.RevisionToken != "new" {
			t.Fatalf("new upsert lost: %+v, %v", still, err)
		}
		current, err := db.DraftVersion(ctx, state.AccountID, state.DraftKey, id)
		if err != nil || current.First || current.Token == first.Token {
			t.Fatalf("second save = %+v, %v", current, err)
		}
		if folder, err := db.DiscardDeliveredDraft(ctx, send, current.Token); err != nil || folder != state.FolderID {
			t.Fatalf("matching draft not removed: %q, %v", folder, err)
		}
	})
	t.Run("provider", func(t *testing.T) {
		db := seedUserProviderDraft(t)
		id, err := publishUserProviderDraft(t, db, "old")
		if err != nil {
			t.Fatal(err)
		}
		send := OutgoingSend{AccountID: "acc", DraftID: "<draft@mail.test>", MessageID: id}
		if _, err := publishUserProviderDraft(t, db, "new"); err != nil {
			t.Fatal(err)
		}
		if folder, err := db.DiscardDeliveredDraft(ctx, send, "old"); err != nil || folder != "" {
			t.Fatalf("discarded a newer provider revision: %q, %v", folder, err)
		}
		if current, err := db.UserProviderDraftLocalRevision(ctx, send.AccountID, send.DraftID); err != nil || current != "new" {
			t.Fatalf("new provider revision lost: %q, %v", current, err)
		}
		if folder, err := db.DiscardDeliveredDraft(ctx, send, "new"); err != nil || folder != "drafts" {
			t.Fatalf("matching provider draft not removed: %q, %v", folder, err)
		}
	})
}
