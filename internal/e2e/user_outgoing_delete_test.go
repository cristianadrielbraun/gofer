package e2e

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// With separate users too, deleting a scheduled message calls its send off
// and the answer says so.
func TestUserDeletingScheduledMessageCancelsItsSend(t *testing.T) {
	f, _, smtp := newUserComposeFixture(t)
	at := time.Now().UTC().Add(time.Hour).Truncate(5 * time.Minute)
	for _, how := range []string{"selection", "one message"} {
		t.Run(how, func(t *testing.T) {
			draftID := "<" + strconv.Itoa(len(how)) + "@example.com>"
			f.compose(t, "alice", "/compose/schedule", url.Values{"draft_id": {draftID}, "to": {"recipient@example.com"}, "subject": {"Lunch on Friday?"}, "body": {"Are you free?"}, "schedule_timezone": {"UTC"}, "schedule_date": {at.Format("2006-01-02")}, "schedule_hour": {at.Format("15")}, "schedule_minute": {at.Format("04")}})
			var messageID int64
			var folderID string
			send := func() (status, role string) {
				t.Helper()
				if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
					var err error
					if messageID, err = db.GetMessageLocalIDByInternetIDInternal(t.Context(), f.accounts["alice"].ID, draftID); err != nil {
						return err
					}
					if err := db.Read().QueryRow(`SELECT status FROM outgoing_sends WHERE message_id = ?`, messageID).Scan(&status); err != nil {
						return err
					}
					return db.Read().QueryRow(`SELECT f.role, f.id FROM message_folder_state s JOIN folders f ON f.id = s.folder_id WHERE s.message_id = ? AND s.is_deleted = 0`, messageID).Scan(&role, &folderID)
				}); err != nil {
					t.Fatal(err)
				}
				return status, role
			}
			if status, role := send(); status != storage.OutgoingSendPending || role != "drafts" {
				t.Fatalf("scheduled message is %s in %s", status, role)
			}

			id := strconv.FormatInt(messageID, 10)
			method, path, body := http.MethodDelete, "/api/messages/"+id+"?folder_id="+url.QueryEscape(folderID), ""
			if how == "selection" {
				method, path, body = http.MethodPost, "/api/messages/delete", `{"targets":[{"id":"`+id+`"}],"folder_id":"`+folderID+`"}`
			}
			rec := f.request("alice", method, path, body)
			var answer map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusOK || answer["sends_canceled"] != float64(1) {
				t.Fatalf("delete = %d %s (%v), want sends_canceled 1", rec.Code, rec.Body.String(), err)
			}
			if status, role := send(); status != storage.OutgoingSendCanceled || role != "trash" {
				t.Fatalf("deleted message is %s in %s, want canceled in trash", status, role)
			}
		})
	}
	if sent := smtp.count("alice"); sent != 0 {
		t.Fatalf("sent %d messages, want none", sent)
	}
}

// So does deleting one written in a shared Outlook mailbox, which goes into
// that mailbox's own Trash.
func TestUserDeletingScheduledMessageInSharedMailbox(t *testing.T) {
	f, api, ids := newOutlookSharedDraftFixture(t)
	account := f.accounts["alice"].ID
	const sales = "sales@example.com"
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		return db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{ID: "sales-trash", AccountID: account, RemoteID: sales + "/Deleted Items", ProviderRemoteID: sales + ":TRASH", Name: "Deleted Items", Role: "custom", SharedMailbox: sales, SharedRole: "trash", Selectable: true}})
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Hour).UTC().Truncate(5 * time.Minute)
	f.compose(t, "alice", "/compose/schedule", url.Values{"account_id": {account}, "identity_id": {ids[sales]}, "draft_id": {"<offer@example.com>"}, "body": {"Lunch"}, "subject": {"Plans"}, "to": {"alex@example.com"}, "schedule_at": {at.Format(time.RFC3339)}})
	waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
	var messageID int64
	send := func() (status, folder string) {
		t.Helper()
		if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
			return db.Read().QueryRow(`SELECT o.message_id, o.status, s.folder_id FROM outgoing_sends o JOIN message_folder_state s ON s.message_id = o.message_id AND s.is_deleted = 0`).Scan(&messageID, &status, &folder)
		}); err != nil {
			t.Fatal(err)
		}
		return status, folder
	}
	if status, folder := send(); status != storage.OutgoingSendPending || folder != sales {
		t.Fatalf("scheduled message is %s in %s", status, folder)
	}
	rec := f.request("alice", http.MethodPost, "/api/messages/delete", `{"targets":[{"id":"`+strconv.FormatInt(messageID, 10)+`"}],"folder_id":"`+sales+`"}`)
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != http.StatusOK || answer["sends_canceled"] != float64(1) {
		t.Fatalf("delete = %d %s (%v), want sends_canceled 1", rec.Code, rec.Body.String(), err)
	}
	if status, folder := send(); status != storage.OutgoingSendCanceled || folder != "sales-trash" {
		t.Fatalf("deleted message is %s in %s, want canceled in the mailbox's Trash", status, folder)
	}
	if api.acceptedCount("alice") != 0 {
		t.Fatal("deleted message was sent")
	}
}
