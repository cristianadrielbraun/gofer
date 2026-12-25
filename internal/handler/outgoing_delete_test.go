package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// queueWaitingSendTest leaves messageID waiting to be sent at the time it
// returns.
func queueWaitingSendTest(t *testing.T, db *storage.DB, accountID string, messageID int64) time.Time {
	t.Helper()
	due := time.Now().UTC().Add(time.Hour)
	if _, err := db.QueueOutgoingSend(t.Context(), storage.QueueOutgoingSendInput{
		AccountID: accountID, MessageID: messageID, DraftID: "<later@example.test>", Transport: "smtp",
		EnvelopeFrom: "robin@example.test", EnvelopeRecipients: []string{"friend@example.com"},
		MIMEData: []byte("Subject: Later"), MessageJSON: []byte("{}"), SendAfter: due, IsScheduled: true,
	}); err != nil {
		t.Fatalf("QueueOutgoingSend() error = %v", err)
	}
	return due
}

// Moving a message to another account or to Local folders deletes it from the
// account that would have sent it, which calls the send off. The transfer
// says so to the page following it and in Export and import. A copy leaves
// the send alone.
func TestTransferReportsWaitingSendItCanceled(t *testing.T) {
	for _, test := range []struct {
		mode     string
		local    bool
		canceled int
	}{
		{mode: "move", canceled: 1},
		{mode: "move-delete", canceled: 1},
		{mode: "move-delete", local: true, canceled: 1},
		{mode: "copy"},
	} {
		name := test.mode
		if test.local {
			name += " to Local folders"
		}
		t.Run(name, func(t *testing.T) {
			f := newMailExportFixture(t)
			f.h.syncer = mailpkg.NewSyncOrchestrator(f.db, f.h.accountStore, f.h.blobStore, nil)
			_, target := f.addMailTransferTarget(t)
			f.holdBackgroundSync(t)
			if test.local {
				local, err := f.db.EnsureLocalFoldersAccount(t.Context(), "owner")
				if err != nil {
					t.Fatal(err)
				}
				target = storage.LocalFolderID(local, "archive")
			}
			due := queueWaitingSendTest(t, f.db, f.account.ID, f.ids["quoted"])

			body, err := json.Marshal(map[string]any{
				"targets": []map[string]string{{"id": strconv.FormatInt(f.ids["quoted"], 10)}}, "folder_id": target, "source_folder_id": f.folders["inbox"], "mode": test.mode,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := ownerRequest(httptest.NewRequest(http.MethodPost, "/api/messages/to-account", strings.NewReader(string(body))))
			req.Header.Set("Content-Type", "application/json")
			started := httptest.NewRecorder()
			f.h.handleMessagesToAccount(started, req)
			jobs, err := f.h.mailTransfers.jobs("owner")
			if err != nil || len(jobs) != 1 {
				t.Fatalf("start = %d %s: %d jobs, %v", started.Code, started.Body.String(), len(jobs), err)
			}
			if job := f.waitTransferFinished(t, jobs[0].ID); job.State != mailJobDone {
				t.Fatalf("state = %s (%s)", job.State, job.Error)
			}

			status := httptest.NewRecorder()
			f.h.handleMailTransferStatus(status, ownerRequest(httptest.NewRequest(http.MethodGet, "/api/mail/transfers/status?id="+jobs[0].ID, nil)))
			var statuses []map[string]any
			if err := json.Unmarshal(status.Body.Bytes(), &statuses); err != nil || len(statuses) != 1 || statuses[0]["sends_canceled"] != float64(test.canceled) {
				t.Fatalf("status = %s (%v), want sends_canceled %d", status.Body.String(), err, test.canceled)
			}
			list := httptest.NewRecorder()
			f.h.handleMailTransferJobs(list, ownerRequest(httptest.NewRequest(http.MethodGet, "/api/mail/transfers/jobs", nil)))
			if said := strings.Contains(list.Body.String(), "The message won&#39;t be sent"); said != (test.canceled > 0) {
				t.Fatalf("Export and import says the message won't be sent: %v\n%s", said, list.Body.String())
			}
			claimed, err := f.db.ClaimDueOutgoingSends(t.Context(), due.Add(time.Minute), 10)
			if err != nil || len(claimed) != 1-test.canceled {
				t.Fatalf("claimed %d sends, %v, want %d", len(claimed), err, 1-test.canceled)
			}
		})
	}
}

// Deleting a folder says what became of the sends waiting on the messages in
// it, whether it goes into Trash, is deleted for good, or goes with the other
// folders when Trash is emptied.
func TestDeletingFolderReportsCanceledSends(t *testing.T) {
	for _, how := range []string{"into Trash", "for good", "emptying Trash"} {
		t.Run(how, func(t *testing.T) {
			h, db := newAccountOwnershipTestHandler(t)
			ctx := auth.ContextWithUser(t.Context(), &auth.User{ID: "owner", Username: "owner"})
			account, err := db.EnsureLocalFoldersAccount(ctx, "owner")
			if err != nil {
				t.Fatal(err)
			}
			trips, err := h.createFolder(ctx, "owner", account, "", "Trips")
			if err != nil {
				t.Fatal(err)
			}
			trash := storage.LocalFolderID(account, "trash")
			if how == "emptying Trash" {
				folder, provider, err := h.managedFolder(ctx, "owner", trips.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := h.trashFolder(ctx, "owner", folder, provider); err != nil {
					t.Fatal(err)
				}
			}
			result, err := db.Write().Exec(`INSERT INTO messages (account_id, subject) VALUES (?, 'Ferry times')`, account)
			if err != nil {
				t.Fatal(err)
			}
			messageID, _ := result.LastInsertId()
			if _, err := db.Write().Exec(`INSERT INTO message_folder_state (message_id, folder_id) VALUES (?, ?)`, messageID, trips.ID); err != nil {
				t.Fatal(err)
			}
			due := queueWaitingSendTest(t, db, account, messageID)

			var rec *httptest.ResponseRecorder
			switch how {
			case "into Trash":
				rec = identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", map[string]string{"id": trips.ID}, nil, true)
			case "for good":
				rec = identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", map[string]string{"id": trips.ID}, url.Values{"permanent": {"1"}}, true)
			default:
				rec = identityRequest(t, h, h.handleDeleteTrashFolders, http.MethodPost, "/", map[string]string{"id": trash}, nil, true)
			}
			var answer map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusOK || answer["sends_canceled"] != float64(1) {
				t.Fatalf("answer = %d %s (%v), want sends_canceled 1", rec.Code, rec.Body.String(), err)
			}
			if claimed, err := db.ClaimDueOutgoingSends(ctx, due.Add(time.Minute), 10); err != nil || len(claimed) != 0 {
				t.Fatalf("claimed %d sends, %v, want none", len(claimed), err)
			}
		})
	}
}
