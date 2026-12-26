package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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

// renumber gives a mailbox's messages new UIDs under a new UIDVALIDITY.
func (s *routedIMAPServer) renumber(owner, folder string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	box := s.mutationMailboxLocked(owner, folder)
	renumbered := &routedMutationMailbox{validity: box.validity + 1, flags: map[uint32]map[string]bool{}, origins: map[uint32]uint32{}, raw: map[uint32]string{}}
	for i, uid := range box.uids {
		renumbered.uids = append(renumbered.uids, uint32(501+i))
		renumbered.flags[uint32(501+i)], renumbered.raw[uint32(501+i)] = box.flags[uid], box.raw[uid]
	}
	*box = *renumbered
}

// A server that gives Drafts new UIDs, as after a restore, leaves a scheduled
// message where it was: in Scheduled, where its send can be canceled.
func TestUserScheduledMessageStaysWhenDraftsIsRenumbered(t *testing.T) {
	f, server, smtp := newUserComposeFixture(t)
	at := time.Now().UTC().Add(time.Hour).Truncate(5 * time.Minute)
	account := f.accounts["alice"].ID
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		_, err := db.Write().Exec(`UPDATE accounts SET email_sync_enabled = 1 WHERE id = ?`, account)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sync := func() {
		t.Helper()
		if err := f.imap.Sync(t.Context(), "alice", account); err != nil {
			t.Fatal(err)
		}
	}
	schedule := func(draftID string) (messageID int64, sendID string) {
		t.Helper()
		f.compose(t, "alice", "/compose/schedule", url.Values{"draft_id": {draftID}, "to": {"recipient@example.com"}, "subject": {"Lunch on Friday?"}, "body": {"Are you free?"}, "schedule_timezone": {"UTC"}, "schedule_date": {at.Format("2006-01-02")}, "schedule_hour": {at.Format("15")}, "schedule_minute": {at.Format("04")}})
		if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
			var err error
			if messageID, err = db.GetMessageLocalIDByInternetIDInternal(t.Context(), account, draftID); err != nil {
				return err
			}
			send, err := db.GetOutgoingSendByMessageID(t.Context(), messageID)
			sendID = send.ID
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return messageID, sendID
	}
	canceledID, canceledSend := schedule("<canceled@example.com>")
	sentID, sentSend := schedule("<sent@example.com>")
	sync()
	if copies := len(server.rawCopies("alice", "Drafts")); copies != 2 {
		t.Fatalf("server holds %d drafts, want 2", copies)
	}

	server.renumber("alice", "Drafts")
	sync()

	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		for _, id := range []int64{canceledID, sentID} {
			send, err := db.GetOutgoingSendByMessageID(t.Context(), id)
			if err != nil {
				return fmt.Errorf("the send of message %d: %w", id, err)
			}
			var uid sql.NullInt64
			if err := db.Read().QueryRow(`SELECT remote_uid FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, id).Scan(&uid); err != nil {
				return err
			}
			if send.Status != storage.OutgoingSendPending || uid.Int64 < 501 {
				return fmt.Errorf("message %d has a %s send and UID %v, want a pending one and a new UID", id, send.Status, uid)
			}
		}
		page, err := db.GetEmailsRangeForUser(t.Context(), "alice", "scheduled", 0, 10)
		if err != nil {
			return err
		}
		if len(page.Emails) != 2 {
			return fmt.Errorf("Scheduled lists %d messages, want 2", len(page.Emails))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if rec := f.request("alice", http.MethodPost, "/api/outgoing-sends/"+canceledSend+"/cancel", ""); rec.Code != http.StatusOK {
		t.Fatalf("cancel: %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.request("alice", http.MethodPost, "/api/outgoing-sends/"+sentSend+"/retry-now", ""); rec.Code != http.StatusOK {
		t.Fatalf("send now: %d %s", rec.Code, rec.Body.String())
	}
	waitUserIMAP(t, func() bool {
		return f.sendStatus(t, "alice", sentSend).SentCopyStatus == storage.SentCopyComplete
	})
	if status := f.sendStatus(t, "alice", canceledSend).Status; status != storage.OutgoingSendCanceled || smtp.count("alice") != 1 {
		t.Fatalf("canceled send is %s after %d deliveries, want canceled after 1", status, smtp.count("alice"))
	}
}

// Once the server has given Drafts new UIDs, saving a draft again still
// replaces its copy on the server, and discarding it deletes the copy.
func TestUserDraftCopiesAreRemovedAfterDraftsIsRenumbered(t *testing.T) {
	f, server, _ := newUserComposeFixture(t)
	account := f.accounts["alice"].ID
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		_, err := db.Write().Exec(`UPDATE accounts SET email_sync_enabled = 1 WHERE id = ?`, account)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sync := func() {
		t.Helper()
		if err := f.imap.Sync(t.Context(), "alice", account); err != nil {
			t.Fatal(err)
		}
	}
	save := func(draftID, body string) {
		t.Helper()
		f.compose(t, "alice", "/compose/draft", url.Values{"draft_id": {draftID}, "to": {"recipient@example.com"}, "subject": {"Lunch on Friday?"}, "body": {body}})
	}
	save("<discarded@example.com>", "Never mind")
	save("<edited@example.com>", "Are you free?")
	sync()
	server.renumber("alice", "Drafts")
	sync()

	f.compose(t, "alice", "/compose/draft/discard", url.Values{"draft_id": {"<discarded@example.com>"}})
	for _, body := range []string{"Are you free at noon?", "Are you free at one?"} {
		save("<edited@example.com>", body)
		sync()
		copies := server.rawCopies("alice", "Drafts")
		if len(copies) != 1 || !strings.Contains(copies[0], body) {
			t.Fatalf("after saving %q the server holds %d drafts, want only that one:\n%s", body, len(copies), strings.Join(copies, "\n---\n"))
		}
	}
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		page, err := db.GetEmailsRangeForUser(t.Context(), "alice", "drafts", 0, 10)
		if err != nil {
			return err
		}
		if len(page.Emails) != 1 {
			return fmt.Errorf("Drafts lists %d messages, want the edited draft", len(page.Emails))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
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

// Archiving a draft from the reader before Outlook has synced it takes it to
// the archive of the shared mailbox it was written in.
func TestUserArchivingNewDraftInSharedMailbox(t *testing.T) {
	f, api, ids := newOutlookSharedDraftFixture(t)
	account := f.accounts["alice"].ID
	const sales = "sales@example.com"
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		return db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{ID: "sales-archive", AccountID: account, RemoteID: sales + "/Archive", ProviderRemoteID: sales + ":ARCHIVE", Name: "Archive", Role: "custom", SharedMailbox: sales, SharedRole: "archive", Selectable: true}})
	}); err != nil {
		t.Fatal(err)
	}
	f.compose(t, "alice", "/compose/draft", url.Values{"account_id": {account}, "identity_id": {ids[sales]}, "draft_id": {"<offer@example.com>"}, "body": {"Lunch"}, "subject": {"Plans"}, "to": {"alex@example.com"}})
	waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
	var messageID int64
	var threadID, folder string
	read := func() {
		t.Helper()
		if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
			return db.Read().QueryRow(`SELECT m.id, COALESCE(m.thread_id, ''), s.folder_id FROM messages m JOIN message_folder_state s ON s.message_id = m.id AND s.is_deleted = 0 WHERE m.internet_message_id = '<offer@example.com>'`).Scan(&messageID, &threadID, &folder)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if read(); threadID != "" || folder != sales {
		t.Fatalf("new draft is in conversation %q and folder %s, want none and %s", threadID, folder, sales)
	}
	rec := f.request("alice", http.MethodPost, "/api/messages/"+strconv.FormatInt(messageID, 10)+"/thread/archive?folder_id="+url.QueryEscape(sales), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("archive = %d %s", rec.Code, rec.Body.String())
	}
	if read(); folder != "sales-archive" {
		t.Fatalf("archived draft is in %s, want the mailbox's Archive", folder)
	}
	if api.acceptedCount("alice") != 0 {
		t.Fatal("archived draft was sent")
	}
}
