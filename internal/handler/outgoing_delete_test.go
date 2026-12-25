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

// Deleting a message that is still waiting to be sent calls the send off,
// and the answer says so, so the app (and MCP, which passes it through) can
// tell the person the message won't go out.
func TestDeleteWaitingSendReportsCanceled(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	h.syncer = mailpkg.NewSyncOrchestrator(db, nil, nil, nil)
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "victim-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
		{ID: "victim-trash", AccountID: "victim-account", RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{
		{AccountID: "victim-account", FolderID: "victim-drafts", RemoteUID: 9, MessageID: "<scheduled@example.com>", Subject: "Later", FromEmail: "owner@example.com", DateSent: time.Now()},
	}); err != nil {
		t.Fatalf("UpsertSyncMessages() error = %v", err)
	}
	messageID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<scheduled@example.com>")
	if err != nil || messageID == 0 {
		t.Fatalf("message id = %d, %v", messageID, err)
	}
	due := time.Now().Add(time.Hour)
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO outgoing_sends(id, account_id, message_id, transport, envelope_from,
			envelope_recipients, mime_data, message_json, send_after, next_attempt_at, is_scheduled, status)
		VALUES ('send-1', 'victim-account', ?, 'smtp', 'owner@example.com',
			'["friend@example.com"]', 'x', '{}', ?, ?, 1, ?)`,
		messageID, due, due, storage.OutgoingSendPending); err != nil {
		t.Fatalf("insert outgoing send: %v", err)
	}

	body := `{"targets":[{"id":"` + strconv.FormatInt(messageID, 10) + `"}],"folder_id":"victim-drafts"}`
	req := httptest.NewRequest(http.MethodPost, "/api/messages/delete", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner", Username: "owner"}))
	recorder := httptest.NewRecorder()
	h.handleDeleteMessages(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	var got map[string]int
	if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode answer: %v", err)
	}
	if got["updated"] != 1 || got["sends_canceled"] != 1 || got["sends_sending"] != 0 {
		t.Fatalf("delete answered %v, want updated 1 and one send canceled", got)
	}
	var status string
	if err := db.Read().QueryRowContext(ctx, `SELECT status FROM outgoing_sends WHERE message_id = ?`, messageID).Scan(&status); err != nil {
		t.Fatalf("read send status: %v", err)
	}
	if status != storage.OutgoingSendCanceled {
		t.Fatalf("send status = %q, want canceled", status)
	}
}
