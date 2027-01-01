package handler

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	imapclient "github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestSentCopyWorkerClaimsOnlyTheCopyItIsSaving(t *testing.T) {
	h, db, queued, _ := seedPendingSentCopy(t)
	ids := []string{queued.ID}
	to, _ := message.ParseAddressList("recipient@example.com")
	for i := 2; i <= 3; i++ {
		msg := &message.OutgoingMessage{
			FromEmail: "owner@example.com", To: to, Subject: "Lunch on Friday", TextBody: "See you there",
			MessageID: fmt.Sprintf("<sent-copy-%d@example.com>", i), Date: time.Now().UTC(),
		}
		next, err := h.queueOutgoingMessage(t.Context(), "victim-account", 0, "", msg, time.Now().Add(-time.Second), false)
		if err != nil {
			t.Fatal(err)
		}
		if sends, err := db.ClaimDueOutgoingSends(t.Context(), time.Now(), 1); err != nil || len(sends) != 1 {
			t.Fatalf("claim send = %#v, %v", sends, err)
		}
		h.saveSentMessageSnapshot(t.Context(), "victim-account", msg, next.MIMEData)
		if err := db.CompleteOutgoingSend(t.Context(), next.ID, msg.MessageID, true); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, next.ID)
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	h.sentCopyIMAPFactory = func(context.Context, *models.AccountConfig, string) (sentCopyIMAPClient, error) {
		// Simulate the process stopping while the first copy is in progress.
		count, err := db.MarkInterruptedSentCopiesAmbiguous(t.Context(), "interrupted")
		if err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("interrupted copies = %d, want only the copy in progress", count)
		}
		stop()
		return nil, errors.New("connection closed")
	}
	h.runDueSentCopies(ctx)

	pending := 0
	for _, id := range ids {
		send, err := db.GetOutgoingSend(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if send.SentCopyStatus == storage.SentCopyPending {
			pending++
		}
	}
	if pending != 2 {
		t.Fatalf("pending copies = %d, want the 2 copies that were not started", pending)
	}

	// Let the interrupted copy become due again as it would after a restart.
	if _, err := db.Write().ExecContext(t.Context(), "UPDATE outgoing_sends SET sent_copy_next_attempt_at = ? WHERE status = ?", time.Now().UTC().Add(-time.Minute), storage.OutgoingSendSent); err != nil {
		t.Fatal(err)
	}
	fake := &fakeSentCopyIMAPClient{appendResult: imapclient.AppendResult{UID: 77, UIDValidity: 123}}
	h.sentCopyIMAPFactory = func(context.Context, *models.AccountConfig, string) (sentCopyIMAPClient, error) {
		return fake, nil
	}
	h.runDueSentCopies(t.Context())
	for _, id := range ids {
		send, err := db.GetOutgoingSend(t.Context(), id)
		if err != nil || send.SentCopyStatus != storage.SentCopyComplete {
			t.Fatalf("copy %s after restart = %s, %v; want complete", id, send.SentCopyStatus, err)
		}
	}
	if fake.appendCalls != 3 {
		t.Fatalf("appended %d copies, want 3", fake.appendCalls)
	}
}

func TestDraftSyncWorkerClaimsOnlyTheDraftItIsSyncing(t *testing.T) {
	h, db, first, _ := seedIMAPDraftWorkerOperation(t, 0, 100)
	ids := []string{first.ID}
	to, _ := message.ParseAddressList("recipient@example.com")
	for i := 2; i <= 3; i++ {
		key := fmt.Sprintf("<draft-sync-%d@example.com>", i)
		localID, err := db.SaveDraftMessage(t.Context(), storage.DraftMessageInput{
			AccountID: "victim-account", FolderID: "victim-drafts", InternetMessageID: key,
			Subject: "Lunch on Friday", FromEmail: "owner@example.com", Date: time.Now().UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		msg := &message.OutgoingMessage{
			FromEmail: "owner@example.com", To: to, Subject: "Lunch on Friday", TextBody: "See you there",
			MessageID: key, Date: time.Now().UTC(),
		}
		revision := fmt.Sprintf("revision-worker-%d", i)
		raw, err := message.BuildMIMEMessageForIMAPDraft(msg, revision)
		if err != nil {
			t.Fatal(err)
		}
		op, err := db.QueueIMAPDraftUpsert(t.Context(), storage.QueueIMAPDraftUpsertInput{
			State: storage.IMAPDraftState{
				AccountID: "victim-account", DraftKey: key, LocalMessageID: localID,
				FolderID: "victim-drafts", FolderRemoteName: "Drafts",
			},
			RevisionToken: revision, MIMEData: raw, MessageDate: msg.Date,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, op.ID)
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	h.sentCopyIMAPFactory = func(context.Context, *models.AccountConfig, string) (sentCopyIMAPClient, error) {
		count, err := db.MarkInterruptedIMAPDraftOperationsAmbiguous(t.Context(), "interrupted")
		if err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("interrupted drafts = %d, want only the draft in progress", count)
		}
		stop()
		return nil, errors.New("connection closed")
	}
	h.runDueIMAPDraftOperations(ctx)

	pending := 0
	for _, id := range ids {
		op, err := db.GetIMAPDraftOperation(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if op.Status == storage.IMAPDraftStatusPending {
			pending++
		}
	}
	if pending != 2 {
		t.Fatalf("pending drafts = %d, want the 2 drafts that were not started", pending)
	}

	if _, err := db.Write().ExecContext(t.Context(), "UPDATE imap_draft_operations SET next_attempt_at = ?", time.Now().UTC().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	fake := &fakeSentCopyIMAPClient{appendResult: imapclient.AppendResult{UID: 77, UIDValidity: 100}}
	h.sentCopyIMAPFactory = func(context.Context, *models.AccountConfig, string) (sentCopyIMAPClient, error) {
		return fake, nil
	}
	h.runDueIMAPDraftOperations(t.Context())
	if fake.appendCalls != 3 {
		t.Fatalf("appended %d drafts after restart, want 3", fake.appendCalls)
	}
}
