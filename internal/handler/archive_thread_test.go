package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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

// A draft written in Gofer belongs to no conversation until its account has
// synced it. The reader's actions on conversations work on it all the same,
// with the draft as the whole conversation.
func TestConversationActionsOnDraftWithoutConversation(t *testing.T) {
	for _, test := range []struct {
		name, method, path, body string
		handle                   func(*Handler) http.HandlerFunc
		wantFolder               string
	}{
		{"archive", http.MethodPost, "/thread/archive", "", func(h *Handler) http.HandlerFunc { return h.handleArchiveThread }, "victim-archive"},
		{"delete", http.MethodDelete, "/thread", "", func(h *Handler) http.HandlerFunc { return h.handleDeleteThread }, "victim-trash"},
		{"star", http.MethodPost, "/thread/star", "", func(h *Handler) http.HandlerFunc { return h.handleToggleThreadStar }, "victim-drafts"},
		{"read", http.MethodPost, "/thread/read", "", func(h *Handler) http.HandlerFunc { return h.handleToggleThreadRead }, "victim-drafts"},
		{"archive the selection", http.MethodPost, "", `{"targets":[{"id":"%s","thread":true}],"folder_id":"victim-drafts"}`, func(h *Handler) http.HandlerFunc { return h.handleArchiveMessages }, "victim-archive"},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, db := newAccountOwnershipTestHandler(t)
			h.syncer = mailpkg.NewSyncOrchestrator(db, nil, nil, nil)
			ctx := t.Context()
			if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
				{ID: "victim-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
				{ID: "victim-archive", AccountID: "victim-account", RemoteID: "Archive", Name: "Archive", Role: "archive", Selectable: true},
				{ID: "victim-trash", AccountID: "victim-account", RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true},
			}); err != nil {
				t.Fatalf("UpsertFolders() error = %v", err)
			}
			messageID, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{
				AccountID: "victim-account", FolderID: "victim-drafts", InternetMessageID: "<new-draft@example.com>",
				Subject: "Lunch on Friday?", FromEmail: "owner@example.com",
			})
			if err != nil {
				t.Fatalf("SaveDraftMessage() error = %v", err)
			}
			id := strconv.FormatInt(messageID, 10)

			request := func(userID string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(test.method, "/api/messages/"+id+test.path, strings.NewReader(strings.ReplaceAll(test.body, "%s", id)))
				req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: userID, Username: userID}))
				req.SetPathValue("id", id)
				rec := httptest.NewRecorder()
				test.handle(h)(rec, req)
				return rec
			}
			if rec := request("attacker"); rec.Code != http.StatusNotFound {
				t.Fatalf("another user's request = %d %q, want 404", rec.Code, rec.Body.String())
			}
			rec := request("owner")
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
			}
			if test.name == "archive" {
				var got struct {
					Count   int    `json:"count"`
					Staying string `json:"staying"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Count != 1 || got.Staying != "" {
					t.Fatalf("answer = %q (%v), want 1 archived and none staying", rec.Body.String(), err)
				}
			}
			var folder string
			if err := db.Read().QueryRowContext(ctx, `SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, messageID).Scan(&folder); err != nil {
				t.Fatal(err)
			}
			if folder != test.wantFolder {
				t.Fatalf("draft is in %s, want %s", folder, test.wantFolder)
			}
		})
	}
}
