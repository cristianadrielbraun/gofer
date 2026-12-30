package handler

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	mailservice "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
	"golang.org/x/oauth2"
)

func TestOutlookSharedActionsFromUnifiedInbox(t *testing.T) {
	testOutlookSharedActions(t, false)
}

func TestOutlookSharedDiscardAfterRetainedDraftSync(t *testing.T) {
	testOutlookSharedActions(t, true)
}

func testOutlookSharedActions(t *testing.T, retainOriginal bool) {
	ctx := t.Context()
	panel, db := newAccountOwnershipTestHandler(t)
	const account = "victim-account"
	const box = "sales@example.com"
	const root = "/users/" + box
	if _, err := db.Write().Exec(`UPDATE accounts SET provider='outlook',provider_account_id='subject',auth_method='oauth2' WHERE id='victim-account'`); err != nil {
		t.Fatal(err)
	}
	// Panel changes must not launch a background sync. Keep the handler
	// observed by the asynchronous storage hooks unchanged throughout.
	panel.mailboxAuth = mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
	syncer := mailservice.NewSyncOrchestrator(db, panel.accountStore, panel.blobStore, panel.mailboxAuth)
	h := New(db, panel.accountStore, syncer, panel.blobStore, nil, "", panel.mailboxAuth)
	expires := time.Now().Add(time.Hour)
	scopes := mailauth.MicrosoftGrantScopes("https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite Mail.ReadWrite.Shared Mail.Send.Shared", true)
	if err := h.mailboxAuth.UpsertOAuthAccount(ctx, account, providers.OAuthMicrosoft, "subject", "fixture", "", "Bearer", &expires, scopes); err != nil {
		t.Fatal(err)
	}
	hits := map[string]int{}
	deny := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		hits[key]++
		switch key {
		case "GET " + root + "/mailFolders/inbox":
			fmt.Fprint(w, `{"id":"f"}`)
		case "GET /users/busy@example.com/mailFolders/inbox":
			http.Error(w, "busy", 429)
		case "GET /users/slow@example.com/mailFolders/inbox":
			http.Error(w, "timeout", 504)
		case "GET /users/missing@example.com/mailFolders/inbox":
			http.NotFound(w, r)
		case "GET " + root + "/messages/m/$value":
			fmt.Fprint(w, "Subject: Test\r\n\r\nHello")
		case "GET " + root + "/messages/m/attachments/a/$value":
			fmt.Fprint(w, "file contents")
		case "PATCH " + root + "/messages/m", "PATCH " + root + "/mailFolders/custom":
			w.WriteHeader(200)
		case "POST " + root + "/messages/m/move":
			var payload map[string]string
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload["destinationId"] != "archive" {
				t.Errorf("move: %v %v", payload, err)
			}
			fmt.Fprint(w, `{"id":"m"}`)
		case "GET " + root + "/messages/draft", "GET /me/messages/old":
			fmt.Fprintf(w, `{"@odata.etag":"W/\"CQAAABYA\"","id":%q,"isDraft":true}`, filepath.Base(r.URL.Path))
		case "DELETE " + root + "/messages/draft":
			w.WriteHeader(204)
		case "DELETE /me/messages/old":
			if hits["POST "+root+"/messages"] == 0 {
				t.Error("deleted old draft before saving")
			}
			if retainOriginal {
				http.Error(w, "busy", 503)
				return
			}
			w.WriteHeader(204)
		case "POST " + root + "/messages", "POST " + root + "/sendMail":
			raw, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, r.Body))
			if err != nil {
				t.Error(err)
				return
			}
			m, err := mail.ReadMessage(bytes.NewReader(raw))
			if err != nil || !strings.Contains(m.Header.Get("From"), box) || m.Header.Get("In-Reply-To") != "<customer@example.com>" || m.Header.Get("Sender") != "" {
				t.Errorf("unexpected shared MIME: %s", raw)
			}
			if (!deny || strings.HasSuffix(r.URL.Path, "/messages")) && !bytes.Contains(raw, []byte("quote.txt")) {
				t.Error("shared draft or sent message lost its attachment")
			}
			if strings.HasSuffix(r.URL.Path, "/messages") {
				fmt.Fprintf(w, `{"@odata.etag":"W/\"CQAAABYA\"","id":"draft","internetMessageId":%q,"isDraft":true}`, m.Header.Get("Message-ID"))
				return
			}
			if deny {
				http.Error(w, `{"error":{"code":"ErrorSendAsDenied","message":"Send As denied"}}`, 403)
				return
			}
			w.WriteHeader(http.StatusAccepted)
		case "GET " + root + "/messages":
			fmt.Fprint(w, `{"value":[{"id":"sent","parentFolderId":"sent"}]}`)
		default:
			t.Errorf("unexpected request %s", key)
			http.Error(w, "wrong mailbox", 400)
		}
	}))
	defer server.Close()
	prior := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = prior }()
	add := func(address string) {
		r := ownerRequest(httptest.NewRequest(http.MethodPost, "/api/accounts/"+account+"/shared-mailboxes/add", strings.NewReader(url.Values{"email": {address}}.Encode())))
		r.SetPathValue("id", account)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		panel.handleAddOutlookSharedMailbox(w, r)
		if address == "busy@example.com" && !strings.Contains(w.Body.String(), "later") {
			t.Error("throttle not explained")
		}
		if address == "slow@example.com" && !strings.Contains(w.Body.String(), "timed out") {
			t.Error("timeout not explained")
		}
		if address == "missing@example.com" && !strings.Contains(w.Body.String(), address) {
			t.Error("lost typed address")
		}
		if w.Code != 200 {
			t.Fatalf("add returned %d", w.Code)
		}
	}
	for _, address := range []string{"owner@example.com", "../me", "missing@example.com", "busy@example.com", "slow@example.com"} {
		add(address)
	}
	if boxes, err := db.ListSharedMailboxes(ctx, account); err != nil || len(boxes) != 0 {
		t.Fatalf("invalid mailboxes %v %v", boxes, err)
	}
	if err := db.SetSetting(ctx, "owner", "ui_settings", `{"shared_mailboxes_auto_identities":"true"}`); err != nil {
		t.Fatal(err)
	}
	add("Sales@example.com")
	add(box)
	ids, err := db.ListAccountIdentitiesInternal(ctx, account)
	if err != nil || len(ids) != 1 || ids[0].Email != box {
		t.Fatalf("identities=%v, %v", ids, err)
	}
	for _, role := range []string{"inbox", "archive", "drafts", "sent", "custom"} {
		if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: role + "-sales", AccountID: account, RemoteID: box + "/" + role, ProviderRemoteID: providers.GraphID(box, role), Name: role, Role: "custom", SharedMailbox: box, SharedRole: role, Selectable: true}}); err != nil {
			t.Fatal(err)
		}
	}
	const help = "help@example.com"
	if err := db.AddOutlookMailbox(ctx, account, "subject", help); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "personal", AccountID: account, RemoteID: "Inbox", ProviderRemoteID: "inbox", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "inbox-help", AccountID: account, RemoteID: help + "/Inbox", ProviderRemoteID: providers.GraphID(help, "inbox"), Name: "Inbox", Role: "custom", SharedMailbox: help, SharedRole: "inbox", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	var messages []storage.ProviderSyncMessage
	for _, copy := range []struct{ box, folder, subject string }{{"", "personal", "Personal copy"}, {box, "inbox-sales", "Quote"}, {help, "inbox-help", "Question"}} {
		messages = append(messages, storage.ProviderSyncMessage{AccountID: account, FolderID: copy.folder, ProviderMessageID: providers.GraphID(copy.box, "m"), InternetMessageID: "<customer@example.com>", Subject: copy.subject, FromEmail: "customer@example.com", ToRecipients: []storage.Recipient{{Email: "owner@example.com"}}})
	}
	local, err := db.UpsertProviderSyncMessages(ctx, messages)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.RefreshAccountFolderThreadState(ctx, account); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting(ctx, "owner", "ui_settings", `{"shared_mailboxes_in_unified":"true"}`); err != nil {
		t.Fatal(err)
	}
	page, err := db.GetEmailsRangeForUser(ctx, "owner", "inbox", 0, 10)
	if err != nil || len(page.Emails) != 3 {
		t.Fatalf("unified messages=%v %v", page, err)
	}
	var email models.Email
	id := local[providers.GraphID(box, "m")]
	accounts, err := db.GetAccounts(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range page.Emails {
		var html strings.Builder
		if err := views.MailListItem(accounts, row, 0, nil, "", "").Render(ctx, &html); err != nil {
			t.Fatal(err)
		}
		expected := map[string]string{"inbox-sales": box, "inbox-help": help, "personal": ""}[row.FolderID]
		if expected != "" && !strings.Contains(html.String(), `data-mail-card-shared-mailbox="`+expected+`"`) {
			t.Errorf("missing %s mailbox label", expected)
		}
		if expected == "" && strings.Contains(html.String(), `data-mail-card-shared-mailbox="`+box+`"`) {
			t.Error("shared label on personal copy")
		}
		if row.ID == strconv.FormatInt(id, 10) {
			email = row
		}
	}
	if email.FolderID != "inbox-sales" {
		t.Fatal("missing shared message")
	}
	// All three endpoints must reject the change before any provider I/O.
	for _, tc := range []struct {
		id, body string
		handle   http.HandlerFunc
	}{
		{email.ID, "folder_id=personal", h.handleMoveMessage},
		{"", `{"folder_id":"personal","targets":[{"id":"` + email.ID + `"}]}`, h.handleMoveMessages},
		{"custom-sales", "parent=personal", h.handleMoveFolderTo},
	} {
		req := ownerRequest(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)))
		req = req.WithContext(i18n.WithLocale(req.Context(), "de"))
		req.SetPathValue("id", tc.id)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		tc.handle(rec, req)
		if rec.Code != 400 || strings.TrimSpace(rec.Body.String()) != i18n.T(req.Context(), "mail.move.outlook_mailbox") {
			t.Errorf("cross-mailbox move %s: %d %s", tc.id, rec.Code, rec.Body.String())
		}
	}
	var bar strings.Builder
	if err := views.MailViewReplyBar(&email).Render(ctx, &bar); err != nil || !strings.Contains(bar.String(), `data-email-id="`+email.ID+`"`) {
		t.Errorf("reply bar missing local message ID: %v", err)
	}
	ambiguous := httptest.NewRecorder()
	h.handleComposeSource(ambiguous, ownerRequest(httptest.NewRequest(http.MethodGet, "/?account_id="+account+"&message_id="+url.QueryEscape("<customer@example.com>"), nil)))
	if ambiguous.Code == 200 {
		t.Error("replied using an ambiguous Internet Message-ID")
	}
	if _, err := db.Write().Exec(`UPDATE messages SET body_text_path='fixture' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	reply := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.handleComposeSource(w, ownerRequest(httptest.NewRequest(http.MethodGet, "/?email_id="+email.ID, nil)))
		return w
	}
	rec := reply()
	var source map[string]any
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &source) != nil || source["identity_id"] != ids[0].ID || source["message_id"] != "<customer@example.com>" || source["shared_from"] != box {
		t.Fatalf("reply identity: %d %s", rec.Code, rec.Body.String())
	}
	info, err := db.GetMessageMutationInfoForFolderForUser(ctx, id, "inbox", "owner")
	if err != nil || info == nil || info.FolderID != email.FolderID {
		t.Fatalf("source: %+v %v", info, err)
	}
	if _, err := h.fetchOutlookGraphMessageMIMEByID(ctx, "fixture", info.RemoteMessageID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.fetchOutlookGraphAttachmentContent(ctx, "fixture", info.RemoteMessageID, "a"); err != nil {
		t.Fatal(err)
	}
	if err := h.applyOutlookMessageMutation(ctx, storage.MessageMutation{MessageID: id, Kind: storage.MessageMutationRead, TargetValue: true}, *info); err != nil {
		t.Fatal(err)
	}
	// Exercise the actual composer and queued transport. The personal copy
	// has the same Message-ID but a different subject.
	form := url.Values{"account_id": {account}, "identity_id": {ids[0].ID}, "subject": {"Re: Quote"}, "to": {"customer@example.com"}, "body": {"Thanks"}, "in_reply_to": {source["message_id"].(string)}}
	form.Set("shared_from", source["shared_from"].(string))
	// A reply from a stale From menu must never become a personal reply.
	form.Del("identity_id")
	stale := ownerRequest(httptest.NewRequest(http.MethodPost, "/compose", strings.NewReader(form.Encode())))
	stale.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rejected := httptest.NewRecorder()
	h.handleCompose(rejected, stale)
	if rejected.Code < 400 {
		t.Fatalf("shared reply without its identity was accepted: %d", rejected.Code)
	}
	form.Set("identity_id", ids[0].ID)
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "personal-drafts", AccountID: account, RemoteID: "Drafts", ProviderRemoteID: "drafts", Name: "Drafts", Role: "drafts", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	const personalDraft = "<personal-draft@example.com>"
	original, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: account, FolderID: "personal-drafts", InternetMessageID: personalDraft, FromEmail: "owner@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if parent, _ := h.validComposeThreadHeaders(ctx, account, "owner@example.com", "Re: Quote", "<customer@example.com>", ""); parent == "" {
		t.Error("lost shared reply parent")
	}
	form.Set("draft_id", personalDraft)
	switched := ownerRequest(httptest.NewRequest(http.MethodPost, "/compose", strings.NewReader(form.Encode())))
	switched.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	conflict := httptest.NewRecorder()
	h.handleCompose(conflict, switched)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("personal draft accepted for shared sender: %d", conflict.Code)
	}
	if err := db.SetMessageProviderMessageID(ctx, original, "old"); err != nil {
		t.Fatal(err)
	}
	quote := filepath.Join(t.TempDir(), "quote.txt")
	if err := os.WriteFile(quote, []byte("Lunch"), 0600); err != nil {
		t.Fatal(err)
	}
	res, err := db.Write().Exec("INSERT INTO attachments(message_id,filename,content_type,size_bytes,storage_path) VALUES(?,'quote.txt','text/plain',5,?)", original, quote)
	if err != nil {
		t.Fatal(err)
	}
	attachment, _ := res.LastInsertId()
	form.Set("existing_attachment_id", fmt.Sprint(attachment))
	form.Set("from_changed", "true")
	if _, err := db.Write().Exec(`CREATE TRIGGER reject_switched_draft BEFORE UPDATE OF graph_mailbox ON messages BEGIN SELECT RAISE(ABORT,'fixture');END`); err != nil {
		t.Fatal(err)
	}
	failed := ownerRequest(httptest.NewRequest(http.MethodPost, "/compose/draft", strings.NewReader(form.Encode())))
	failed.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	failedResponse := httptest.NewRecorder()
	h.handleComposeDraft(failedResponse, failed)
	if failedResponse.Code < 400 || hits["DELETE /me/messages/old"] != 0 || hits["DELETE "+root+"/messages/draft"] != 1 {
		t.Fatalf("cleaned wrong draft after failed publication: %d %v", failedResponse.Code, hits)
	}
	if _, err := db.Write().Exec("DROP TRIGGER reject_switched_draft"); err != nil {
		t.Fatal(err)
	}
	if retainOriginal {
		// Outlook is busy when the original is to be removed, so it stays
		// for now and sync brings it back.
		post := func(path string, handler http.HandlerFunc) int {
			r := ownerRequest(httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode())))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			handler(w, r)
			return w.Code
		}
		form.Set("schedule_at", time.Now().UTC().Add(time.Hour).Truncate(5*time.Minute).Format(time.RFC3339))
		if code := post("/compose/schedule", h.handleComposeSchedule); code != 200 {
			t.Fatalf("schedule returned %d", code)
		}
		var retained int64
		for range 2 {
			copies, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
				AccountID: account, FolderID: "personal-drafts", ProviderMessageID: "old", IsDraft: true,
				InternetMessageID: personalDraft, Subject: "Original", FromEmail: "owner@example.com",
			}})
			if err != nil || copies["old"] == 0 || copies["old"] == original || (retained != 0 && retained != copies["old"]) {
				t.Fatalf("retained copy: %v %v", copies, err)
			}
			retained = copies["old"]
		}
		form.Del("from_changed")
		form.Del("schedule_at")
		form.Set("body", "Updated")
		if code := post("/compose/draft", h.handleComposeDraft); code != 200 {
			t.Errorf("resave after sync returned %d", code)
		}
		count := func() int {
			var pending int
			if err := db.Read().QueryRow(`SELECT COUNT(*) FROM outgoing_sends WHERE message_id=? AND is_scheduled=1 AND status='pending'`, original).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			return pending
		}
		if count() != 1 {
			t.Fatal("lost the scheduled send before discard")
		}
		tries := hits["DELETE /me/messages/old"]
		if tries == 0 {
			t.Fatal("never tried to remove the original")
		}
		code := post("/compose/draft/discard", h.handleDiscardComposeDraft)
		if pending := count(); code != 200 || pending != 0 {
			t.Errorf("discard returned %d with %d pending", code, pending)
		}
		var subject string
		if err := db.Read().QueryRow(`SELECT subject FROM messages WHERE id=? AND graph_mailbox=''`, retained).Scan(&subject); err != nil || subject != "Original" || hits["DELETE /me/messages/old"] != tries {
			t.Fatal("discard touched the retained original")
		}
		return
	}
	req := ownerRequest(httptest.NewRequest(http.MethodPost, "/compose", strings.NewReader(form.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	queued := httptest.NewRecorder()
	h.handleCompose(queued, req)
	if queued.Code != http.StatusAccepted {
		t.Fatalf("compose: %d %s", queued.Code, queued.Body.String())
	}
	if moved, err := db.GetDraftProviderInfoInternal(ctx, account, personalDraft); err != nil || moved == nil || moved.MessageID != original || moved.FolderID != "drafts-sales" || hits["DELETE /me/messages/old"] != 1 {
		t.Errorf("draft was not replaced: %+v %v", moved, err)
	}
	if att, err := db.GetAttachmentFetchInfoForUser(ctx, attachment, "owner"); err != nil || att == nil {
		t.Errorf("attachment unavailable after moving: %v", err)
	}
	// A second update outside the save transaction could overwrite another
	// form's delivery snapshot. Only the atomic update is allowed.
	if _, err := db.Write().Exec(`CREATE TRIGGER reject_second_snapshot BEFORE UPDATE OF draft_id ON outgoing_sends BEGIN SELECT RAISE(ABORT,'stale refresh'); END`); err != nil {
		t.Fatal(err)
	}
	// An open form keeps the same attachment handles across later autosaves.
	for range 2 {
		resave := ownerRequest(httptest.NewRequest(http.MethodPost, "/compose/draft", strings.NewReader(form.Encode())))
		resave.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		saved := httptest.NewRecorder()
		h.handleComposeDraft(saved, resave)
		if saved.Code != 200 {
			t.Errorf("resave after switch: %d %s", saved.Code, saved.Body.String())
		}
	}
	if _, err := db.Write().Exec("DROP TRIGGER reject_second_snapshot"); err != nil {
		t.Fatal(err)
	}
	h.runDueOutgoingSends(ctx)
	var status, from, transport, problem string
	if err := db.Read().QueryRow(`SELECT status,envelope_from,transport,last_error FROM outgoing_sends WHERE account_id=?`, account).Scan(&status, &from, &transport, &problem); err != nil || problem == "" || status != "failed" || from != box || transport != "outlook" || hits["POST "+root+"/sendMail"] != 1 {
		t.Fatalf("queue: %q %q %q %v", status, from, transport, err)
	}
	to, _ := message.ParseAddressList("customer@example.com")
	msg := &message.OutgoingMessage{FromEmail: box, To: to, Subject: "Re: Quote", InReplyTo: "<customer@example.com>", TextBody: "Thanks", MessageID: "<answer@example.com>"}
	// A mismatched envelope must fail before either endpoint is called.
	bad, err := h.queueOutgoingMessage(ctx, account, 0, "", msg, time.Now(), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE outgoing_sends SET envelope_from='owner@example.com' WHERE id=?`, bad.ID); err != nil {
		t.Fatal(err)
	}
	h.runDueOutgoingSends(ctx)
	if hits["POST "+root+"/sendMail"] != 1 {
		t.Fatal("sent a queued message with conflicting identities")
	}
	path := filepath.Join(t.TempDir(), "quote.txt")
	if err := os.WriteFile(path, []byte("Quote"), 0600); err != nil {
		t.Fatal(err)
	}
	msg.Attachments = []message.OutgoingAttachment{{Filename: "quote.txt", ContentType: "text/plain", Path: path, Size: 5}}
	draftID, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: account, FolderID: "drafts-sales", InternetMessageID: msg.MessageID, FromEmail: box})
	if err != nil {
		t.Fatal(err)
	}
	if copyID, err := h.saveOutlookGraphDraft(ctx, account, draftID, msg); err != nil || copyID != providers.GraphID(box, "draft") {
		t.Fatalf("shared draft copy = %q, %v", copyID, err)
	}
	cfg := &models.AccountConfig{AccountID: account, Provider: "outlook"}
	if _, err := db.Write().Exec(`UPDATE messages SET body_text_path='fixture' WHERE id=?`, draftID); err != nil {
		t.Fatal(err)
	}
	draftReq := ownerRequest(httptest.NewRequest(http.MethodGet, "/", nil))
	draftReq.SetPathValue("id", strconv.FormatInt(draftID, 10))
	restored := httptest.NewRecorder()
	h.handleGetDraft(restored, draftReq)
	if restored.Code != 200 || !strings.Contains(restored.Body.String(), ids[0].ID) {
		t.Errorf("wrong restored sender %d %s", restored.Code, restored.Body.String())
	}
	deny = false
	msg.MessageID = "<sent@example.com>"
	if _, status, reason := h.sendOutlookGraphMessage(ctx, cfg, msg, ""); status != "sent" {
		t.Fatalf("send: %s %s", status, reason)
	}
	if err := db.Read().QueryRow(`SELECT remote_message_id FROM message_folder_state WHERE folder_id='sent-sales'`).Scan(&msg.MessageID); err != nil || msg.MessageID != providers.GraphID(box, "sent") {
		t.Fatalf("sent copy %q %v", msg.MessageID, err)
	}
	archive := httptest.NewRecorder()
	payload := `{"folder_id":"inbox","targets":[{"id":"` + email.ID + `","thread":true}]}`
	h.handleArchiveMessages(archive, ownerRequest(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(payload))))
	if archive.Code != http.StatusOK || !strings.Contains(archive.Body.String(), `"updated":1`) {
		t.Fatalf("archive from Unified Inbox: %d %s", archive.Code, archive.Body.String())
	}
	h.runDueMessageMutations(ctx)
	var movedID string
	if err := db.Read().QueryRow(`SELECT remote_message_id FROM message_folder_state WHERE message_id=? AND folder_id='archive-sales' AND is_deleted=0`, id).Scan(&movedID); err != nil || movedID != info.RemoteMessageID || hits["POST "+root+"/messages/m/move"] != 1 {
		t.Fatalf("move %q %v %v", movedID, err, hits)
	}
	remaining, err := db.GetEmailsRangeForUser(ctx, "owner", "inbox", 0, 10)
	if err != nil || len(remaining.Emails) != 2 || remaining.TotalCount != 2 {
		t.Fatalf("archiving one mailbox changed another copy: %+v %v", remaining, err)
	}
	for _, row := range remaining.Emails {
		if row.FolderID == "inbox-sales" || row.IsRead {
			t.Errorf("unexpected remaining message %s from %s", row.Subject, row.FolderID)
		}
	}
	folder, err := db.ManagedFolderForUser(ctx, "owner", "custom-sales")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec("UPDATE folders SET name='Quotes' WHERE id='personal'"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.renameFolder(ctx, "owner", folder, "outlook", "Quotes"); err != nil || hits["PATCH "+root+"/mailFolders/custom"] != 1 {
		t.Fatalf("shared folder operation: %v %v", err, hits)
	}
	if err := db.DeleteAccountIdentityGuarded(ctx, "owner", account, ids[0].ID, nil); err != nil {
		t.Fatal(err)
	}
	if rec := reply(); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"shared_from":"sales@example.com"`) {
		t.Errorf("deleted identity blocked reply or lost guard: %d", rec.Code)
	}
	if err := h.mailboxAuth.UpsertOAuthAccount(ctx, account, providers.OAuthMicrosoft, "subject", "personal", "", "Bearer", &expires, testGraphMailScopes+" https://graph.microsoft.com/MailboxSettings.ReadWrite"); err != nil {
		t.Fatal(err)
	}
	if err := h.applyOutlookMessageMutation(ctx, storage.MessageMutation{MessageID: id, Kind: storage.MessageMutationRead, TargetValue: true}, *info); err == nil || hits["PATCH "+root+"/messages/m"] != 1 {
		t.Error("mutation used a personal grant after shared access was withdrawn")
	}
	if _, err := h.renameFolder(ctx, "owner", folder, "outlook", "Offers"); err == nil || hits["PATCH "+root+"/mailFolders/custom"] != 1 {
		t.Error("folder mutation used a personal grant after shared access was withdrawn")
	}
	remove := ownerRequest(httptest.NewRequest(http.MethodPost, "/api/accounts/"+account+"/shared-mailboxes/remove", strings.NewReader(url.Values{"email": {help}}.Encode())))
	remove.SetPathValue("id", account)
	remove.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	removed := httptest.NewRecorder()
	panel.handleRemoveOutlookSharedMailbox(removed, remove)
	if removed.Code != 200 || strings.Contains(removed.Body.String(), help) {
		t.Error("removed mailbox still listed")
	}
	if _, err := db.OutlookSenderMailbox(ctx, account, help); err == nil {
		t.Error("removed address fell back to personal")
	}
	if err := db.SetSharedMailboxEnabled(ctx, account, box, false); err != nil {
		t.Fatal(err)
	}
	if _, status, _ := h.sendOutlookGraphMessage(ctx, cfg, msg, ""); status != "failed" || hits["POST "+root+"/sendMail"] != 2 {
		t.Fatal("disabled mailbox tried to send")
	}
	if rec := reply(); rec.Code == 200 {
		t.Fatal("disabled mailbox returned a reply sender")
	}
}

// Changing From moves a draft to another mailbox, which saves it as a new
// version. The compose window gets that version, sending removes the draft
// whatever was changed last, and a window with an older version can't move
// the draft and lose what another one saved.
func TestOutlookSharedFromChangeAndDraftVersions(t *testing.T) {
	const account, box, draft = "victim-account", "sales@example.com", "<lunch@example.com>"
	type fixture struct {
		h    *Handler
		db   *storage.DB
		form url.Values
		post func(t *testing.T, handler http.HandlerFunc, want int) map[string]any
		held func() []string
	}
	setup := func(t *testing.T) *fixture {
		ctx := t.Context()
		panel, db := newAccountOwnershipTestHandler(t)
		if _, err := db.Write().Exec(`UPDATE accounts SET provider='outlook',provider_account_id='subject',auth_method='oauth2' WHERE id='victim-account'`); err != nil {
			t.Fatal(err)
		}
		auth := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
		expires := time.Now().Add(time.Hour)
		scopes := mailauth.MicrosoftGrantScopes("https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite Mail.ReadWrite.Shared Mail.Send.Shared", true)
		if err := auth.UpsertOAuthAccount(ctx, account, providers.OAuthMicrosoft, "subject", "fixture", "", "Bearer", &expires, scopes); err != nil {
			t.Fatal(err)
		}
		if err := db.SetSetting(ctx, "owner", "ui_settings", `{"shared_mailboxes_auto_identities":"true"}`); err != nil {
			t.Fatal(err)
		}
		if err := db.AddOutlookMailbox(ctx, account, "subject", box); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
			{ID: "drafts", AccountID: account, RemoteID: "Drafts", ProviderRemoteID: "drafts", Name: "Drafts", Role: "drafts", Selectable: true},
			{ID: "drafts-sales", AccountID: account, RemoteID: box + "/Drafts", ProviderRemoteID: providers.GraphID(box, "drafts"), Name: "Drafts", Role: "custom", SharedMailbox: box, SharedRole: "drafts", Selectable: true},
		}); err != nil {
			t.Fatal(err)
		}
		identities, err := db.ListAccountIdentitiesInternal(ctx, account)
		if err != nil || len(identities) != 1 {
			t.Fatalf("identities = %v, %v", identities, err)
		}
		h := New(db, panel.accountStore, mailservice.NewSyncOrchestrator(db, panel.accountStore, panel.blobStore, auth), panel.blobStore, nil, "", auth)

		var mu sync.Mutex
		drafts, created := map[string]string{}, 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			mailbox, id, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/messages")
			mailbox, id = strings.TrimPrefix(mailbox, "users/"), strings.TrimPrefix(id, "/")
			switch key := mailbox + " " + id; {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/sendMail"):
				w.WriteHeader(http.StatusAccepted)
				return
			case r.Method == http.MethodGet && id == "":
				_, _ = io.WriteString(w, `{"value":[]}`)
				return
			case r.Method == http.MethodPost && id == "":
				m, err := mail.ReadMessage(base64.NewDecoder(base64.StdEncoding, r.Body))
				if err != nil {
					t.Error(err)
					http.Error(w, "bad MIME", http.StatusBadRequest)
					return
				}
				created++
				id = fmt.Sprintf("draft-%d", created)
				drafts[mailbox+" "+id] = m.Header.Get("Subject")
				w.WriteHeader(http.StatusCreated)
			case drafts[key] == "":
				http.NotFound(w, r)
				return
			case r.Method == http.MethodDelete:
				delete(drafts, key)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"changeKey": id, "id": id, "isDraft": true, "lastModifiedDateTime": time.Now().UTC().Format(time.RFC3339)})
		}))
		t.Cleanup(server.Close)
		previous := outlookGraphBaseURL
		outlookGraphBaseURL = server.URL
		t.Cleanup(func() { outlookGraphBaseURL = previous })
		f := &fixture{h: h, db: db, form: url.Values{"account_id": {account}, "draft_id": {draft}, "to": {"alex@example.com"}, "subject": {"Lunch"}, "body": {"Noon?"}}}
		f.held = func() []string {
			mu.Lock()
			defer mu.Unlock()
			list := []string{}
			for key, subject := range drafts {
				mailbox, _, _ := strings.Cut(key, " ")
				list = append(list, mailbox+": "+subject)
			}
			return list
		}
		f.post = func(t *testing.T, handler http.HandlerFunc, want int) map[string]any {
			t.Helper()
			r := ownerRequest(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(f.form.Encode())))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			handler(w, r)
			var answer map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != want {
				t.Fatalf("answered %d, want %d: %s", w.Code, want, w.Body)
			}
			return answer
		}
		first, _ := f.post(t, h.handleComposeDraft, http.StatusOK)["draft_version"].(string)
		f.form.Set("draft_version", first)
		f.form.Set("identity_id", identities[0].ID)
		f.form.Set("from_changed", "true")
		return f
	}
	want := func(t *testing.T, f *fixture, drafts ...string) {
		t.Helper()
		if list := f.held(); !slices.Equal(list, drafts) {
			t.Fatalf("Outlook has %q, want %q", list, drafts)
		}
	}
	send := func(t *testing.T, f *fixture) {
		t.Helper()
		f.form.Set("subject", "Lunch on Friday")
		f.post(t, f.h.handleCompose, http.StatusAccepted)
		f.h.runDueOutgoingSends(t.Context())
		want(t, f)
		if left, err := f.db.GetDraftProviderInfoInternal(t.Context(), account, draft); err != nil || left != nil {
			t.Fatalf("the sent draft is still in Gofer: %+v, %v", left, err)
		}
	}
	// Outlook gives its own time, in whole seconds, to a draft it is sent.
	readBack := func(t *testing.T, f *fixture, subject string) {
		t.Helper()
		info, err := f.db.GetDraftProviderInfoInternal(t.Context(), account, draft)
		if err != nil || info == nil {
			t.Fatalf("draft = %+v, %v", info, err)
		}
		before, err := f.db.DraftVersion(t.Context(), account, draft, info.MessageID)
		if err != nil || info.ProviderMessageID == "" {
			t.Fatalf("draft before sync = %+v, %v", info, err)
		}
		from, _ := providers.GraphObject(info.ProviderMessageID)
		if from == "" {
			from = "owner@example.com"
		}
		if _, err := f.db.UpsertProviderSyncMessages(t.Context(), []storage.ProviderSyncMessage{{
			AccountID: account, FolderID: info.FolderID, ProviderMessageID: info.ProviderMessageID, InternetMessageID: draft, IsDraft: true,
			Subject: subject, FromEmail: from, DateReceived: before.SavedAt.UTC().Truncate(time.Second),
		}}); err != nil {
			t.Fatal(err)
		}
		version, err := f.db.DraftVersion(t.Context(), account, draft, info.MessageID)
		if err != nil || version.Token == before.Token {
			t.Fatalf("the sync left the version at %q, %v, so this test checks nothing", version.Token, err)
		}
	}

	t.Run("save, then send", func(t *testing.T) {
		f := setup(t)
		moved, _ := f.post(t, f.h.handleComposeDraft, http.StatusOK)["draft_version"].(string)
		info, err := f.db.GetDraftProviderInfoInternal(t.Context(), account, draft)
		if err != nil || info == nil || info.FolderID != "drafts-sales" {
			t.Fatalf("draft = %+v, %v", info, err)
		}
		if version, err := f.db.DraftVersion(t.Context(), account, draft, info.MessageID); err != nil || moved == "" || version.Token != moved {
			t.Fatalf("the window got version %q of a draft at %q, %v", moved, version.Token, err)
		}
		want(t, f, box+": Lunch")
		f.form.Set("draft_version", moved)
		f.form.Del("from_changed")
		send(t, f)
	})
	t.Run("send right away", func(t *testing.T) {
		send(t, setup(t))
	})
	t.Run("read back by a sync first", func(t *testing.T) {
		f := setup(t)
		readBack(t, f, "Lunch")
		f.post(t, f.h.handleComposeDraft, http.StatusOK)
		want(t, f, box+": Lunch")
		f = setup(t)
		readBack(t, f, "Lunch")
		send(t, f)
	})
	t.Run("scheduled, moved and read back", func(t *testing.T) {
		f := setup(t)
		identity := f.form.Get("identity_id")
		f.form.Del("identity_id")
		f.form.Del("from_changed")
		f.form.Set("schedule_at", time.Now().UTC().Add(time.Hour).Truncate(5*time.Minute).Format(time.RFC3339))
		sendID := f.post(t, f.h.handleComposeSchedule, http.StatusOK)["send_id"].(string)
		f.form.Del("schedule_at")
		info, err := f.db.GetDraftProviderInfoInternal(t.Context(), account, draft)
		if err != nil || info == nil {
			t.Fatalf("scheduled draft = %+v, %v", info, err)
		}
		version, err := f.db.DraftVersion(t.Context(), account, draft, info.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		f.form.Set("draft_version", version.Token)
		f.form.Set("identity_id", identity)
		f.form.Set("from_changed", "true")
		f.post(t, f.h.handleComposeDraft, http.StatusOK)
		want(t, f, box+": Lunch")
		readBack(t, f, "Lunch")
		queued, err := f.db.GetOutgoingSend(t.Context(), sendID)
		if err != nil || queued.EnvelopeFrom != box || !f.h.deliveredSnapshotMatchesDraft(t.Context(), queued) {
			t.Fatalf("scheduled send no longer matches the shared draft: %v", err)
		}
	})
	t.Run("saved again in another window", func(t *testing.T) {
		f := setup(t)
		other := url.Values{"account_id": {account}, "draft_id": {draft}, "to": {"alex@example.com"}, "subject": {"Dinner"}, "body": {"At eight?"}, "draft_version": {f.form.Get("draft_version")}}
		older := f.form
		f.form = other
		newer, _ := f.post(t, f.h.handleComposeDraft, http.StatusOK)["draft_version"].(string)
		f.form = older
		f.form.Set("schedule_at", time.Now().UTC().Add(time.Hour).Truncate(5*time.Minute).Format(time.RFC3339))
		for _, synced := range []bool{false, true} {
			if synced {
				readBack(t, f, "Dinner")
			}
			for _, handler := range []http.HandlerFunc{f.h.handleComposeDraft, f.h.handleComposeSchedule, f.h.handleCompose} {
				f.post(t, handler, http.StatusConflict)
				want(t, f, "me: Dinner")
			}
		}
		var queued int
		if err := f.db.Read().QueryRow(`SELECT COUNT(*) FROM outgoing_sends`).Scan(&queued); err != nil || queued != 0 {
			t.Fatalf("%d messages queued, %v", queued, err)
		}
		f.form.Set("draft_version", newer)
		f.post(t, f.h.handleComposeDraft, http.StatusOK)
		want(t, f, box+": Lunch")
	})
}

// A shared Outlook mailbox is checked on its own schedule and can't be
// watched with IDLE, so it stays out of the sync folder zones and out of
// the IDLE selection even when a stored choice names it.
func TestBuildSyncSettingsLeavesOutSharedOutlookFolders(t *testing.T) {
	h, _, ctx := newOutlookPushHandler(t)
	const box = "team@example.com"
	remote := providers.GraphID(box, "in")
	folder := storage.FolderIDForIdentity("out", "outlook", remote)
	if err := h.db.AddOutlookMailbox(ctx, "out", "", box); err != nil {
		t.Fatal(err)
	}
	if err := h.db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: folder, AccountID: "out", ProviderRemoteID: remote, RemoteID: box + "/Inbox", Role: "custom", Name: "Inbox", SharedMailbox: box, SharedRole: "inbox", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	if err := h.db.UpdateProviderFolderSyncState(ctx, folder, "synthetic-delta", 0, 0, true); err != nil {
		t.Fatal(err)
	}
	if err := h.db.SetIdleFoldersAll(ctx, "default", map[string][]string{"out": {folder}}); err != nil {
		t.Fatal(err)
	}
	if h.db.GetIdleFolderIDsForAccount(ctx, "default", "out")[folder] {
		t.Error("a shared Outlook Inbox counts as an IDLE folder")
	}
	accounts := []models.Account{{ID: "out", Provider: "outlook", EmailSyncEnabled: true}}
	for _, f := range h.buildSyncSettings(ctx, accounts).Accounts[0].Folders {
		if f.ID == folder {
			t.Errorf("shared Outlook Inbox in the sync folder zones: %+v", f)
		}
	}
}

// Mail sent from a shared mailbox to itself and to the account's own address
// is on Outlook three times, and Gofer shows the Sent copy before Outlook
// names it. Deleting, moving or marking that copy as spam, alone or with its
// conversation, reaches only the message in the shared mailbox's Sent Items.
func TestOutlookSharedChangesToAnUnnamedSentCopyLeaveTheOthers(t *testing.T) {
	const account, box, root = "victim-account", "sales@example.com", "/users/sales@example.com"
	const internetID = "<offer@example.com>"
	for _, tc := range []struct {
		action, body, folder string // folder is where the Sent copy ends up
		handle               func(*Handler) http.HandlerFunc
	}{
		{"delete", `"folder_id":"sales-sent","for_good":true`, "", func(h *Handler) http.HandlerFunc { return h.handleDeleteMessages }},
		{"move", `"folder_id":"sales-archive","source_folder_id":"sales-sent"`, "shared-archive", func(h *Handler) http.HandlerFunc { return h.handleMoveMessages }},
		{"spam", `"folder_id":"sales-sent"`, "junkemail", func(h *Handler) http.HandlerFunc { return h.handleMarkMessagesSpam }},
	} {
		for _, thread := range []bool{false, true} {
			for _, toItself := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/conversation=%t/to itself=%t", tc.action, thread, toItself), func(t *testing.T) {
					ctx := t.Context()
					panel, db := newAccountOwnershipTestHandler(t)
					if _, err := db.Write().Exec(`UPDATE accounts SET provider='outlook',provider_account_id='subject',auth_method='oauth2' WHERE id='victim-account'`); err != nil {
						t.Fatal(err)
					}
					credentials := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
					h := New(db, panel.accountStore, mailservice.NewSyncOrchestrator(db, panel.accountStore, panel.blobStore, credentials), panel.blobStore, nil, "", credentials)
					expires := time.Now().Add(time.Hour)
					scopes := mailauth.MicrosoftGrantScopes(testGraphMailScopes+" https://graph.microsoft.com/MailboxSettings.ReadWrite Mail.ReadWrite.Shared Mail.Send.Shared", true)
					if err := credentials.UpsertOAuthAccount(ctx, account, providers.OAuthMicrosoft, "subject", "fixture", "", "Bearer", &expires, scopes); err != nil {
						t.Fatal(err)
					}
					if err := db.AddOutlookMailbox(ctx, account, "subject", box); err != nil {
						t.Fatal(err)
					}
					folders := []storage.UpsertFolderInput{{ID: "personal", AccountID: account, RemoteID: "Inbox", ProviderRemoteID: "own-inbox", Name: "Inbox", Role: "inbox", Selectable: true}}
					for _, role := range []string{"inbox", "sent", "archive", "junk"} {
						folders = append(folders, storage.UpsertFolderInput{ID: "sales-" + role, AccountID: account, RemoteID: box + "/" + role, ProviderRemoteID: providers.GraphID(box, "shared-"+role), Name: role, Role: "custom", SharedMailbox: box, SharedRole: role, Selectable: true})
					}
					if err := db.UpsertFolders(ctx, folders); err != nil {
						t.Fatal(err)
					}
					// Outlook as it is: each message is in one folder of one mailbox.
					mailboxes := map[string]map[string]string{"/me": {"own": "own-inbox"}, root: {"sent": "shared-sent"}}
					copies := []storage.ProviderSyncMessage{
						{AccountID: account, FolderID: "personal", ProviderMessageID: "own", InternetMessageID: internetID, Subject: "Offer", FromEmail: box},
						{AccountID: account, FolderID: "sales-sent", ProviderMessageID: providers.GraphID(box, "sent"), InternetMessageID: internetID, Subject: "Offer", FromEmail: box},
					}
					if toItself {
						mailboxes[root]["received"] = "shared-inbox"
						copies = append(copies, storage.ProviderSyncMessage{AccountID: account, FolderID: "sales-inbox", ProviderMessageID: providers.GraphID(box, "received"), InternetMessageID: internetID, Subject: "Offer", FromEmail: box})
					}
					ids, err := db.UpsertProviderSyncMessages(ctx, copies)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := db.Write().Exec(`UPDATE message_folder_state SET remote_message_id=NULL WHERE folder_id='sales-sent'`); err != nil {
						t.Fatal(err)
					}
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						mailbox, rest, _ := strings.Cut(r.URL.Path, "/messages")
						held := mailboxes[mailbox]
						id, action, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
						switch {
						case held == nil:
							t.Errorf("unexpected request %s %s", r.Method, r.URL)
						case r.Method == http.MethodGet && id == "":
							found := []map[string]string{}
							for id, folder := range held {
								found = append(found, map[string]string{"id": id, "internetMessageId": internetID, "parentFolderId": folder})
							}
							_ = json.NewEncoder(w).Encode(map[string]any{"value": found})
						case r.Method == http.MethodPost && action == "move":
							var payload map[string]string
							_ = json.NewDecoder(r.Body).Decode(&payload)
							held[id] = payload["destinationId"]
							_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
						case r.Method == http.MethodDelete:
							delete(held, id)
							w.WriteHeader(http.StatusNoContent)
						default:
							t.Errorf("unexpected request %s %s", r.Method, r.URL)
						}
					}))
					defer server.Close()
					prior := outlookGraphBaseURL
					outlookGraphBaseURL = server.URL
					defer func() { outlookGraphBaseURL = prior }()

					body := fmt.Sprintf(`{%s,"targets":[{"id":"%d","thread":%t}]}`, tc.body, ids[providers.GraphID(box, "sent")], thread)
					rec := httptest.NewRecorder()
					tc.handle(h)(rec, ownerRequest(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))))
					if rec.Code != http.StatusOK {
						t.Fatalf("%s: %d %s", tc.action, rec.Code, rec.Body.String())
					}
					h.runDueMessageMutations(ctx)

					if mailboxes[root]["sent"] != tc.folder {
						t.Errorf("the Sent copy is in %q on Outlook, want %q", mailboxes[root]["sent"], tc.folder)
					}
					if mailboxes["/me"]["own"] != "own-inbox" {
						t.Errorf("the account's own copy is in %q on Outlook, want it left in its Inbox", mailboxes["/me"]["own"])
					}
					if toItself && mailboxes[root]["received"] != "shared-inbox" {
						t.Errorf("the received copy is in %q on Outlook, want it left in the shared Inbox", mailboxes[root]["received"])
					}
				})
			}
		}
	}
}
