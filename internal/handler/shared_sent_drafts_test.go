package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// sharedMailboxWithoutSentOrDrafts gives the test account its own Sent and
// Drafts, and a shared mailbox, support@example.com, that has neither.
func sharedMailboxWithoutSentOrDrafts(t *testing.T) (*Handler, *storage.DB) {
	t.Helper()
	h, db := newAccountOwnershipTestHandler(t)
	h.blobStore = store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
		{ID: "victim-sent", AccountID: "victim-account", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "victim-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
		{ID: "support-inbox", AccountID: "victim-account", RemoteID: "Shared/support/INBOX", Name: "Inbox", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "inbox"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(t.Context(), "victim-account", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	return h, db
}

// A message sent as a shared mailbox without a Sent folder keeps no copy:
// none goes into the account's own Sent, where the mailbox's other members
// wouldn't see it, and the copy fails for good, saying why, until a folder
// is chosen and it is tried again.
func TestSentCopyOfASharedMailboxWithoutSentIsNotKeptInTheAccounts(t *testing.T) {
	h, db := sharedMailboxWithoutSentOrDrafts(t)
	to, _ := message.ParseAddressList("customer@example.net")
	msg := &message.OutgoingMessage{
		FromName: "Support", FromEmail: "support@example.com", To: to,
		Subject: "Your ticket", TextBody: "We fixed it.", MessageID: "<ticket-reply@example.com>", Date: time.Now().UTC(),
	}
	queued, err := h.queueOutgoingMessage(t.Context(), "victim-account", 0, "", msg, time.Now().Add(-time.Second), false)
	if err != nil {
		t.Fatal(err)
	}
	if sends, err := db.ClaimDueOutgoingSends(t.Context(), time.Now(), 1); err != nil || len(sends) != 1 {
		t.Fatalf("ClaimDueOutgoingSends() = %#v, %v", sends, err)
	}
	if err := db.CompleteOutgoingSend(t.Context(), queued.ID, msg.MessageID, true); err != nil {
		t.Fatal(err)
	}
	fake := &fakeSentCopyIMAPClient{}
	h.sentCopyIMAPFactory = func(context.Context, *models.AccountConfig, string) (sentCopyIMAPClient, error) { return fake, nil }

	h.runDueSentCopies(t.Context())

	if fake.appendCalls != 0 {
		t.Fatalf("appended the copy to %q", fake.mailbox)
	}
	send, err := db.GetOutgoingSend(t.Context(), queued.ID)
	if err != nil || send.SentCopyStatus != storage.SentCopyFailed || send.SentCopyLastError != models.NoSharedSentFolderError {
		t.Fatalf("sent copy = %q %q, %v", send.SentCopyStatus, send.SentCopyLastError, err)
	}
}

// The send result tells the page which Sent folder was missing: the
// account's, or a shared mailbox's, named where its folders' roles can be
// chosen.
func TestNoteMissingSent(t *testing.T) {
	for name, tt := range map[string]struct {
		folder string
		err    error
		want   map[string]any
	}{
		"kept":               {folder: "sent", want: map[string]any{}},
		"account without":    {want: map[string]any{"missing_folder": "sent"}},
		"shared on IMAP":     {err: &storage.SharedFolderMissingError{Mailbox: "support@example.com", Role: "sent", Choosable: true}, want: map[string]any{"missing_folder": "sent", "missing_folder_shared": true, "missing_folder_mailbox": "support@example.com"}},
		"shared on JMAP":     {err: &storage.SharedFolderMissingError{Mailbox: "support@example.com", Role: "sent"}, want: map[string]any{"missing_folder": "sent", "missing_folder_shared": true}},
		"lookup that failed": {err: context.DeadlineExceeded, want: map[string]any{}},
	} {
		payload := map[string]any{}
		noteMissingSent(payload, tt.folder, tt.err)
		if !reflect.DeepEqual(payload, tt.want) {
			t.Errorf("%s: payload = %v, want %v", name, payload, tt.want)
		}
	}
}

// A draft from a shared mailbox without a Drafts folder is refused, naming
// the mailbox so the page can offer to choose one there, instead of going
// into the account's own Drafts.
func TestDraftOfASharedMailboxWithoutDraftsIsRefused(t *testing.T) {
	h, db := sharedMailboxWithoutSentOrDrafts(t)
	form := url.Values{"account_id": {"victim-account"}, "from_email": {"support@example.com"}, "from_name": {"Support"}, "to": {"customer@example.net"}, "body": {"Draft reply"}}
	req := httptest.NewRequest(http.MethodPost, "/compose/draft", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner", Username: "owner"}))
	rec := httptest.NewRecorder()

	h.handleComposeDraft(rec, req)

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "This shared mailbox has no Drafts folder.") || rec.Header().Get(missingFolderHeader) != "victim-account drafts shared support@example.com" {
		t.Fatalf("status = %d body = %q header = %q", rec.Code, rec.Body.String(), rec.Header().Get(missingFolderHeader))
	}
	var drafts int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE folder_id = 'victim-drafts'`).Scan(&drafts); err != nil || drafts != 0 {
		t.Fatalf("drafts in the account's own Drafts = %d, %v", drafts, err)
	}
}

// Moving all of a shared mailbox's Junk to Trash, when the mailbox has no
// Trash, leaves it there and names the mailbox, so the page offers to choose
// its Trash.
func TestSharedJunkWithoutTrashNamesTheMailbox(t *testing.T) {
	h, db := sharedMailboxWithoutSentOrDrafts(t)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
		{ID: "support-junk", AccountID: "victim-account", RemoteID: "Shared/support/Junk", Name: "Junk", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "junk"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSyncMessages(t.Context(), []storage.SyncMessage{{
		AccountID: "victim-account", FolderID: "support-junk", RemoteUID: 1, MessageID: "<prize@example.net>",
		Subject: "You won a prize", FromEmail: "prize@example.net", DateSent: time.Now(),
	}}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/folders/support-junk/empty", nil)
	req.SetPathValue("id", "support-junk")
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner", Username: "owner"}))
	rec := httptest.NewRecorder()

	h.handleEmptyFolder(rec, req)

	if rec.Code != http.StatusOK || rec.Header().Get(missingFolderHeader) != "victim-account trash shared support@example.com" || !strings.Contains(rec.Body.String(), `"no_trash":true`) {
		t.Fatalf("status = %d header = %q body = %q", rec.Code, rec.Header().Get(missingFolderHeader), rec.Body.String())
	}
}

// A message already in a shared mailbox's Trash is deleted for good, as in
// the account's own Trash, instead of being moved into the folder it's in;
// the reading pane, told the folder is Trash, asks first.
func TestDeletingInASharedTrashIsForGood(t *testing.T) {
	h, db := sharedMailboxWithoutSentOrDrafts(t)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
		{ID: "support-trash", AccountID: "victim-account", RemoteID: "Shared/support/Trash", Name: "Trash", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "trash"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertSyncMessages(t.Context(), []storage.SyncMessage{{
		AccountID: "victim-account", FolderID: "support-trash", RemoteUID: 7, MessageID: "<old-ticket@example.com>",
		Subject: "Old ticket", FromEmail: "customer@example.net", DateSent: time.Now(),
	}}); err != nil {
		t.Fatal(err)
	}
	id, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", "<old-ticket@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE messages SET thread_id = 'old-ticket' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	messageID := strconv.FormatInt(id, 10)
	if email, err := db.GetEmailByIDForUser(t.Context(), messageID, "owner"); err != nil || email.FolderRole != "trash" {
		t.Fatalf("message folder role = %q, %v", email.FolderRole, err)
	}
	if items, err := db.GetThreadMessagesForUser(t.Context(), "victim-account", "old-ticket", "owner"); err != nil || len(items) != 1 || items[0].FolderRole != "trash" {
		t.Fatalf("thread items = %+v, %v", items, err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/messages/"+messageID+"/thread?folder_id=support-trash", nil)
	req.SetPathValue("id", messageID)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner", Username: "owner"}))
	rec := httptest.NewRecorder()

	h.handleDeleteThread(rec, req)

	var deletes, moves int
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE message_id = ? AND kind = 'delete'`, id).Scan(&deletes)
	_ = db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE message_id = ? AND kind = 'move'`, id).Scan(&moves)
	if rec.Code != http.StatusOK || deletes != 1 || moves != 0 {
		t.Fatalf("status %d %s; deletes %d moves %d", rec.Code, rec.Body.String(), deletes, moves)
	}
}

// A message sent over JMAP is kept locally in the Sent of the account it went
// out through, as the server keeps it: a shared mailbox's when it was sent
// through the shared mailbox's account, the account's own when the login sent
// it, from the shared mailbox's address, as the server allows.
func TestJMAPSentCopyGoesWhereTheServerKeptIt(t *testing.T) {
	for _, tt := range []struct {
		name             string
		identities       map[string][]string
		sharedSubmission bool
		through, want    string
	}{
		{"through the shared mailbox", map[string][]string{"a1": {"owner@example.com"}, "a2": {"support@example.com"}}, true, "a2", "support-sent"},
		{"as the shared mailbox through the login's", map[string][]string{"a1": {"owner@example.com", "support@example.com"}}, false, "a1", "victim-sent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h, db := sharedMailboxWithoutSentOrDrafts(t)
			server := newSendingJMAPServer(t, tt.identities, tt.sharedSubmission)
			endpoint, err := jmap.ParseEndpoint(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.AddPlaintextTransportException(t.Context(), "http", endpoint.Host, endpoint.Port, "fixture"); err != nil {
				t.Fatal(err)
			}
			if err := db.AddPrivateTargetException(t.Context(), "http", endpoint.Host, endpoint.Port, "fixture"); err != nil {
				t.Fatal(err)
			}
			setTestAccountType(t, h, "owner", "victim-account", "jmap")
			if err := h.accountStore.UpdateAccount(t.Context(), "victim-account", &models.CreateAccountRequest{
				Provider: "jmap", JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "owner@example.com", Password: "secret",
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
				{ID: "support-sent", AccountID: "victim-account", RemoteID: "support@example.com/Sent", ProviderRemoteID: "a2:sent", Name: "Sent", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "sent"},
			}); err != nil {
				t.Fatal(err)
			}
			to, _ := message.ParseAddressList("customer@example.net")
			msg := &message.OutgoingMessage{
				FromName: "Support", FromEmail: "support@example.com", To: to, Subject: "Your ticket", TextBody: "We fixed it.",
				MessageID: "<ticket-reply@example.com>", Date: time.Now().UTC(),
			}
			queued, err := h.queueOutgoingMessage(t.Context(), "victim-account", 0, "", msg, time.Now().Add(-time.Second), false)
			if err != nil || queued.Transport != storage.OutgoingTransportJMAP {
				t.Fatalf("queued %+v, %v", queued.Transport, err)
			}

			h.runDueOutgoingSends(t.Context())

			if send, err := db.GetOutgoingSend(t.Context(), queued.ID); err != nil || send.Status != storage.OutgoingSendSent {
				t.Fatalf("send = %q %q, %v", send.Status, send.LastError, err)
			}
			if len(server.sentThrough) != 1 || server.sentThrough[0] != tt.through {
				t.Fatalf("sent through %v, want %s", server.sentThrough, tt.through)
			}
			var folders []string
			rows, err := db.Read().Query(`SELECT mfs.folder_id FROM message_folder_state mfs JOIN messages m ON m.id = mfs.message_id WHERE m.internet_message_id = ? AND mfs.is_deleted = 0`, "<ticket-reply@example.com>")
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var folder string
				_ = rows.Scan(&folder)
				folders = append(folders, folder)
			}
			rows.Close()
			if len(folders) != 1 || folders[0] != tt.want {
				t.Fatalf("local copy in %v, want %s", folders, tt.want)
			}
		})
	}
}
