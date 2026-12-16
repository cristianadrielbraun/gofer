package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Archiving a conversation from the reader takes its emails in the folder
// it's read in, and the answer counts them and says which of the
// conversation's stayed, so the page can say so too.
func TestArchiveThreadSaysWhatWentAndWhatStayed(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	h.syncer = mailpkg.NewSyncOrchestrator(db, nil, nil, nil)
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "victim-inbox", AccountID: "victim-account", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "victim-sent", AccountID: "victim-account", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "victim-archive", AccountID: "victim-account", RemoteID: "Archive", Name: "Archive", Role: "archive", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{
		{AccountID: "victim-account", FolderID: "victim-inbox", RemoteUID: 1, MessageID: "<lunch-1@example.com>", Subject: "Lunch on Friday?", FromEmail: "pia@example.com", DateSent: time.Now()},
		{AccountID: "victim-account", FolderID: "victim-inbox", RemoteUID: 2, MessageID: "<lunch-2@example.com>", Subject: "Re: Lunch on Friday?", FromEmail: "pia@example.com", DateSent: time.Now()},
		{AccountID: "victim-account", FolderID: "victim-sent", RemoteUID: 1, MessageID: "<lunch-3@example.com>", Subject: "Re: Lunch on Friday?", FromEmail: "owner@example.com", DateSent: time.Now()},
	}); err != nil {
		t.Fatalf("UpsertSyncMessages() error = %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE messages SET thread_id = 'lunch' WHERE account_id = 'victim-account'`); err != nil {
		t.Fatal(err)
	}
	messageID, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<lunch-2@example.com>")
	id := strconv.FormatInt(messageID, 10)

	req := httptest.NewRequest(http.MethodPost, "/api/messages/"+id+"/thread/archive", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner", Username: "owner"}))
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	h.handleArchiveThread(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
	var got struct {
		Count   int    `json:"count"`
		Staying string `json:"staying"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("answer %q: %v", rec.Body.String(), err)
	}
	if got.Count != 2 || got.Staying != "The one in Sent stays where it is." {
		t.Fatalf("answer = %+v, want 2 archived and the one in Sent staying", got)
	}
}
