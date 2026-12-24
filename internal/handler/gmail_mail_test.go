package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

func newGmailAPITestHandler(t *testing.T, ctx context.Context) (*Handler, *storage.DB) {
	t.Helper()
	t.Setenv("GOFER_GMAIL_API_SYNC", "1")
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', ?, 'google-subject', 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthGoogle, "google-subject", "gmail-token", "refresh-token", "Bearer", &expires, "https://mail.google.com/"); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}
	return &Handler{
		db:          db,
		auth:        auth.NewManager(&auth.Config{}, db),
		mailboxAuth: manager,
		blobStore:   store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")),
		syncer:      mailpkg.NewSyncOrchestrator(db, nil, nil, nil),
	}, db
}

func seedGmailAPIMessage(t *testing.T, ctx context.Context, db *storage.DB, folders []storage.UpsertFolderInput) int64 {
	t.Helper()
	if err := db.UpsertFolders(ctx, folders); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          folders[0].ID,
		ProviderMessageID: "gmail-msg-1",
		InternetMessageID: "<gmail-handler@example.com>",
		Subject:           "Gmail handler",
		FromEmail:         "sender@example.com",
		DateSent:          time.Now(),
		DateReceived:      time.Now(),
		IsRead:            true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	msgID := ids["gmail-msg-1"]
	if msgID == 0 {
		t.Fatal("provider message was not inserted")
	}
	return msgID
}

func TestGmailAPIMutationUsesProviderMessageIDAndLabels(t *testing.T) {
	ctx := context.Background()
	h, db := newGmailAPITestHandler(t, ctx)
	msgID := seedGmailAPIMessage(t, ctx, db, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "acc_projects", AccountID: "acc", RemoteID: "Projects", ProviderRemoteID: "Label_Projects", Name: "Projects", Role: "custom", Selectable: true},
	})

	var sawUnread bool
	var sawMove bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		// Read and starred changes go in batches; moves one by one.
		batch := r.URL.Path == "/users/me/messages/batchModify"
		if r.Method != http.MethodPost || (!batch && r.URL.Path != "/users/me/messages/gmail-msg-1/modify") {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		var payload map[string][]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode modify payload: %v", err)
		}
		if batch && (len(payload["ids"]) != 1 || payload["ids"][0] != "gmail-msg-1") {
			t.Fatalf("batchModify ids = %v, want the provider message id", payload["ids"])
		}
		switch {
		case containsString(payload["addLabelIds"], "UNREAD"):
			sawUnread = true
		case containsString(payload["addLabelIds"], "Label_Projects"):
			if !containsString(payload["removeLabelIds"], "INBOX") {
				t.Fatalf("move payload = %#v, want INBOX removed", payload)
			}
			sawMove = true
		default:
			t.Fatalf("unexpected modify payload: %#v", payload)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })

	if err := db.SetMessageReadAndQueue(ctx, msgID, false); err != nil {
		t.Fatalf("SetMessageReadAndQueue() error = %v", err)
	}
	h.runDueMessageMutations(ctx)
	if err := db.MoveMessageAndQueue(ctx, msgID, "acc_inbox", "acc_projects"); err != nil {
		t.Fatalf("MoveMessageAndQueue() error = %v", err)
	}
	h.runDueMessageMutations(ctx)

	if !sawUnread {
		t.Fatal("Gmail unread mutation was not observed")
	}
	if !sawMove {
		t.Fatal("Gmail label move mutation was not observed")
	}
}

func TestGmailAPIBodyFetchUsesProviderMessageID(t *testing.T) {
	ctx := context.Background()
	h, db := newGmailAPITestHandler(t, ctx)
	msgID := seedGmailAPIMessage(t, ctx, db, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	})

	const rawMIME = "From: Sender <sender@example.com>\r\nSubject: Gmail body\r\n\r\nGmail body text\r\n"
	var sawFetch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		if r.Method != http.MethodGet || r.URL.Path != "/users/me/messages/gmail-msg-1" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		if got := r.URL.Query().Get("format"); got != "raw" {
			t.Fatalf("format = %q, want raw", got)
		}
		sawFetch = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"id":  "gmail-msg-1",
			"raw": base64.RawURLEncoding.EncodeToString([]byte(rawMIME)),
		})
	}))
	defer server.Close()
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })

	info, err := db.GetMessageFetchInfoInternal(ctx, msgID)
	if err != nil || info == nil {
		t.Fatalf("GetMessageFetchInfoInternal() = %#v, %v", info, err)
	}
	body, err := h.fetchBodyRemote(ctx, msgID, info)
	if err != nil {
		t.Fatalf("fetchBodyRemote() error = %v", err)
	}
	if !sawFetch {
		t.Fatal("Gmail raw body fetch was not observed")
	}
	if string(body) != rawMIME {
		t.Fatalf("body = %q, want %q", string(body), rawMIME)
	}
}

func TestGmailAPIAttachmentFetchMaterializesProviderAttachment(t *testing.T) {
	ctx := context.Background()
	h, db := newGmailAPITestHandler(t, ctx)
	msgID := seedGmailAPIMessage(t, ctx, db, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	})
	if err := db.ReplaceAttachmentsInternal(ctx, msgID, []storage.AttachmentRow{{
		Filename:         "gmail.txt",
		ContentType:      "text/plain",
		SizeBytes:        21,
		ProviderRemoteID: "gmail-attachment-1",
	}}); err != nil {
		t.Fatalf("ReplaceAttachmentsInternal() error = %v", err)
	}
	var attID int64
	if err := db.Read().QueryRowContext(ctx, `SELECT id FROM attachments WHERE message_id = ?`, msgID).Scan(&attID); err != nil {
		t.Fatalf("query attachment id: %v", err)
	}

	const attachmentBody = "gmail attachment data"
	var sawFetch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		if r.Method != http.MethodGet || r.URL.Path != "/users/me/messages/gmail-msg-1/attachments/gmail-attachment-1" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		sawFetch = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": base64.RawURLEncoding.EncodeToString([]byte(attachmentBody)),
			"size": len(attachmentBody),
		})
	}))
	defer server.Close()
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })

	info, err := db.GetAttachmentFetchInfo(ctx, attID)
	if err != nil || info == nil {
		t.Fatalf("GetAttachmentFetchInfo() = %#v, %v", info, err)
	}
	path, err := h.ensureAttachmentStorage(ctx, info)
	if err != nil {
		t.Fatalf("ensureAttachmentStorage() error = %v", err)
	}
	if !sawFetch {
		t.Fatal("Gmail attachment fetch was not observed")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", path, err)
	}
	if string(data) != attachmentBody {
		t.Fatalf("attachment body = %q, want %q", string(data), attachmentBody)
	}
}

func TestSaveGmailAPIDraftCreatesMIMEDraftAndCachesProviderMessageID(t *testing.T) {
	ctx := context.Background()
	h, db := newGmailAPITestHandler(t, ctx)
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "acc_drafts", AccountID: "acc", RemoteID: "[Gmail]/Drafts", ProviderRemoteID: "DRAFT", Name: "Drafts", Role: "drafts", Selectable: true}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	msgID, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{
		AccountID:         "acc",
		FolderID:          "acc_drafts",
		InternetMessageID: "<gmail-draft@example.com>",
		Subject:           "Gmail draft",
		FromEmail:         "user@example.com",
		Date:              time.Now(),
	})
	if err != nil {
		t.Fatalf("SaveDraftMessage() error = %v", err)
	}

	var sawDraftCreate bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/users/me/drafts" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		var payload struct {
			Message struct {
				Raw string `json:"raw"`
			} `json:"message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode draft payload: %v", err)
		}
		raw, err := base64.RawURLEncoding.DecodeString(payload.Message.Raw)
		if err != nil {
			t.Fatalf("draft MIME is not raw base64url: %v", err)
		}
		assertMIMEHeaders(t, raw, "Gmail draft", "<gmail-draft@example.com>", "hidden@example.com")
		sawDraftCreate = true
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "gmail-draft-1",
			"message": map[string]string{
				"id": "gmail-draft-message-1",
			},
		})
	}))
	defer server.Close()
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })

	to, _ := message.ParseAddressList("recipient@example.com")
	bcc, _ := message.ParseAddressList("hidden@example.com")
	returnedID, err := h.saveGmailAPIDraft(ctx, "acc", msgID, &message.OutgoingMessage{
		FromEmail: "user@example.com",
		To:        to,
		Bcc:       bcc,
		Subject:   "Gmail draft",
		TextBody:  "Draft body",
		MessageID: "<gmail-draft@example.com>",
		Date:      time.Now(),
	})
	if err != nil {
		t.Fatalf("saveGmailAPIDraft() error = %v", err)
	}
	if !sawDraftCreate {
		t.Fatal("Gmail draft create was not observed")
	}
	var providerID string
	if err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(MAX(remote_message_id), '') FROM message_folder_state WHERE message_id = ?`, msgID).Scan(&providerID); err != nil {
		t.Fatalf("query provider id: %v", err)
	}
	if providerID != "gmail-draft-message-1" || returnedID != providerID {
		t.Fatalf("remote_message_id = %q, returned %q, want gmail-draft-message-1", providerID, returnedID)
	}
}

func TestSendGmailAPIMessageUsesRawMIMEAndCachesSentID(t *testing.T) {
	ctx := context.Background()
	h, db := newGmailAPITestHandler(t, ctx)
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "acc_sent", AccountID: "acc", RemoteID: "[Gmail]/Sent Mail", ProviderRemoteID: "SENT", Name: "Sent", Role: "sent", Selectable: true}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}

	var sawSend bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/users/me/messages/send" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode send payload: %v", err)
		}
		raw, err := base64.RawURLEncoding.DecodeString(payload["raw"])
		if err != nil {
			t.Fatalf("send MIME is not raw base64url: %v", err)
		}
		assertMIMEHeaders(t, raw, "Gmail send", "<gmail-sent@example.com>", "hidden@example.com")
		sawSend = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "gmail-sent-1"})
	}))
	defer server.Close()
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })

	to, _ := message.ParseAddressList("recipient@example.com")
	bcc, _ := message.ParseAddressList("hidden@example.com")
	handled, status, errText := h.sendGmailAPIMessage(ctx, &models.AccountConfig{AccountID: "acc", Provider: providers.ProviderGmail}, &message.OutgoingMessage{
		FromEmail: "user@example.com",
		To:        to,
		Bcc:       bcc,
		Subject:   "Gmail send",
		TextBody:  "Send body",
		MessageID: "<gmail-sent@example.com>",
		Date:      time.Now(),
	}, "")
	if !handled || status != "sent" || errText != "" {
		t.Fatalf("sendGmailAPIMessage() = handled %v status %q err %q", handled, status, errText)
	}
	if !sawSend {
		t.Fatal("Gmail messages.send was not observed")
	}
	msgID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<gmail-sent@example.com>")
	if err != nil || msgID == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal() = %d, %v", msgID, err)
	}
	var providerID string
	if err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(MAX(remote_message_id), '') FROM message_folder_state WHERE message_id = ?`, msgID).Scan(&providerID); err != nil {
		t.Fatalf("query provider id: %v", err)
	}
	if providerID != "gmail-sent-1" {
		t.Fatalf("remote_message_id = %q, want gmail-sent-1", providerID)
	}
}

func containsString(values []string, needle string) bool {
	for _, value := range values {
		if value == needle {
			return true
		}
	}
	return false
}

// Gmail turns down a whole batchModify when one id is bad; the changes then
// go one by one, so the good ones still land.
func TestGmailRefusedBatchFallsBackToSingleChanges(t *testing.T) {
	ctx := context.Background()
	h, db := newGmailAPITestHandler(t, ctx)
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	var messages []storage.ProviderSyncMessage
	for i, subject := range []string{"Orchard visit", "Cycling route"} {
		messages = append(messages, storage.ProviderSyncMessage{
			AccountID: "acc", FolderID: "acc_inbox", ProviderMessageID: fmt.Sprintf("gmail-batch-%d", i),
			InternetMessageID: fmt.Sprintf("<gmail-batch-%d@example.com>", i), Subject: subject,
			FromEmail: "omar@example.com", DateSent: time.Now(), DateReceived: time.Now(),
		})
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, messages)
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	var batches int
	singles := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/me/messages/batchModify":
			batches++
			http.Error(w, `{"error":{"code":400,"message":"Invalid id value"}}`, http.StatusBadRequest)
		case "/users/me/messages/gmail-batch-0/modify", "/users/me/messages/gmail-batch-1/modify":
			singles[r.URL.Path] = true
			w.WriteHeader(http.StatusOK)
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })

	if err := db.SetMessagesReadAndQueue(ctx, []int64{ids["gmail-batch-0"], ids["gmail-batch-1"]}, true); err != nil {
		t.Fatalf("SetMessagesReadAndQueue() error = %v", err)
	}
	h.runDueMessageMutations(ctx)

	if batches != 1 || len(singles) != 2 {
		t.Fatalf("batchModify calls = %d, single modifies = %v; want one refused batch, then both alone", batches, singles)
	}
	var pending int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_mutations WHERE status != 'applied'`).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("changes not applied = %d, %v", pending, err)
	}
}

// Gmail puts a reply in the original's conversation only when the request
// names its thread, so replies sent and saved through Gmail name it.
func TestGmailRepliesNameTheOriginalThread(t *testing.T) {
	ctx := context.Background()
	h, db := newGmailAPITestHandler(t, ctx)
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "acc_drafts", AccountID: "acc", RemoteID: "[Gmail]/Drafts", ProviderRemoteID: "DRAFT", Name: "Drafts", Role: "drafts", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	if _, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID: "acc", FolderID: "acc_inbox", ProviderMessageID: "gmail-lunch", ProviderThreadID: "thread-lunch",
		InternetMessageID: "<lunch@example.com>", Subject: "Lunch on Friday?", FromEmail: "alex@example.com",
		DateSent: time.Now(), DateReceived: time.Now(),
	}}); err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}

	var mu sync.Mutex
	var threads []string
	refuseThreads := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			// Saving the draft again first deletes its earlier copy.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var payload struct {
			ThreadID string `json:"threadId"`
			Message  struct {
				ThreadID string `json:"threadId"`
			} `json:"message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		thread := payload.ThreadID
		if r.URL.Path == "/users/me/drafts" {
			thread = payload.Message.ThreadID
		}
		mu.Lock()
		threads = append(threads, thread)
		refuse := refuseThreads && thread != ""
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if refuse {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Requested entity was not found."}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "gmail-new", "message": map[string]string{"id": "gmail-new"}})
	}))
	defer server.Close()
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })

	to, _ := message.ParseAddressList("alex@example.com")
	reply := &message.OutgoingMessage{
		FromEmail: "user@example.com", To: to, Subject: "Re: Lunch on Friday?", TextBody: "Count me in.",
		InReplyTo: "<lunch@example.com>", References: "<lunch@example.com>", MessageID: "<reply@example.com>", Date: time.Now(),
	}
	fresh := &message.OutgoingMessage{
		FromEmail: "user@example.com", To: to, Subject: "Plans", TextBody: "Free on Saturday?", MessageID: "<fresh@example.com>", Date: time.Now(),
	}
	cfg := &models.AccountConfig{AccountID: "acc", Provider: providers.ProviderGmail}
	send := func(msg *message.OutgoingMessage) {
		t.Helper()
		raw, err := message.BuildMIMEMessageForGraph(msg)
		if err != nil {
			t.Fatalf("build MIME: %v", err)
		}
		if _, _, err := h.sendGmailAPIRaw(ctx, cfg, raw); err != nil {
			t.Fatalf("sendGmailAPIRaw() error = %v", err)
		}
	}
	saveDraft := func(msg *message.OutgoingMessage) {
		t.Helper()
		draft := *msg
		draft.MessageID = "<draft-" + strings.Trim(msg.MessageID, "<>") + ">"
		localID, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "acc", FolderID: "acc_drafts", InternetMessageID: draft.MessageID, Subject: draft.Subject, FromEmail: draft.FromEmail, Date: draft.Date})
		if err != nil {
			t.Fatalf("SaveDraftMessage() error = %v", err)
		}
		if _, err := h.saveGmailAPIDraft(ctx, "acc", localID, &draft); err != nil {
			t.Fatalf("saveGmailAPIDraft() error = %v", err)
		}
	}
	sent := func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := threads
		threads = nil
		return got
	}

	send(reply)
	saveDraft(reply)
	send(fresh)
	saveDraft(fresh)
	if got, want := sent(), []string{"thread-lunch", "thread-lunch", "", ""}; !slices.Equal(got, want) {
		t.Fatalf("threads named = %q, want %q", got, want)
	}

	// The original's thread can be gone from Gmail. The reply still goes out,
	// asked again without the thread.
	mu.Lock()
	refuseThreads = true
	mu.Unlock()
	send(reply)
	saveDraft(reply)
	if got, want := sent(), []string{"thread-lunch", "", "thread-lunch", ""}; !slices.Equal(got, want) {
		t.Fatalf("threads named after Gmail refused the thread = %q, want %q", got, want)
	}
}

// A reply sent through an identity's own server is filed in Gmail's Sent
// afterwards. Gmail doesn't group a stored message by its headers, so the
// copy names the original's thread too.
func TestGmailSentCopiesOfRepliesNameTheOriginalThread(t *testing.T) {
	ctx := context.Background()
	h, db := newGmailAPITestHandler(t, ctx)
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "acc_sent", AccountID: "acc", RemoteID: "[Gmail]/Sent Mail", ProviderRemoteID: "SENT", Name: "Sent", Role: "sent", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	if _, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID: "acc", FolderID: "acc_inbox", ProviderMessageID: "gmail-lunch", ProviderThreadID: "thread-lunch",
		InternetMessageID: "<lunch@example.com>", Subject: "Lunch on Friday?", FromEmail: "alex@example.com",
		DateSent: time.Now(), DateReceived: time.Now(),
	}}); err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}

	var mu sync.Mutex
	var threads []string
	var filedRaw []byte
	refuseThreads := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			// No copy is filed yet.
			_, _ = w.Write([]byte(`{"messages":[]}`))
			return
		}
		var payload struct {
			ThreadID string `json:"threadId"`
			Raw      string `json:"raw"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		mu.Lock()
		threads = append(threads, payload.ThreadID)
		filedRaw, _ = base64.RawURLEncoding.DecodeString(strings.TrimRight(payload.Raw, "="))
		refuse := refuseThreads && payload.ThreadID != ""
		mu.Unlock()
		if refuse {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Requested entity was not found."}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"gmail-filed"}`))
	}))
	defer server.Close()
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })

	to, _ := message.ParseAddressList("alex@example.com")
	cfg := &models.AccountConfig{AccountID: "acc", Provider: providers.ProviderGmail}
	file := func(msg *message.OutgoingMessage) {
		t.Helper()
		raw, err := message.BuildMIMEMessage(msg)
		if err != nil {
			t.Fatalf("build MIME: %v", err)
		}
		snapshot, err := json.Marshal(outgoingMessageSnapshot{FromEmail: msg.FromEmail, BCC: snapshotOutgoingAddresses(msg.Bcc), Subject: msg.Subject, MessageID: msg.MessageID})
		if err != nil {
			t.Fatalf("encode snapshot: %v", err)
		}
		h.fileProviderSentCopy(ctx, storage.OutgoingSend{ID: "send-" + msg.MessageID, AccountID: "acc", MIMEData: raw, MessageJSON: snapshot}, cfg, "acc_sent")
	}
	filed := func() []string {
		mu.Lock()
		defer mu.Unlock()
		got := threads
		threads = nil
		return got
	}
	reply := &message.OutgoingMessage{
		FromEmail: "me@example.org", To: to, Subject: "Re: Lunch on Friday?", TextBody: "Count me in.",
		InReplyTo: "<lunch@example.com>", References: "<lunch@example.com>", MessageID: "<reply@example.org>", Date: time.Now(),
	}
	bcc, _ := message.ParseAddressList("hidden@example.com")
	fresh := &message.OutgoingMessage{
		FromEmail: "me@example.org", To: to, Bcc: bcc, Subject: "Plans", TextBody: "Free on Saturday?", MessageID: "<fresh@example.org>", Date: time.Now(),
	}

	file(reply)
	file(fresh)
	if got, want := filed(), []string{"thread-lunch", ""}; !slices.Equal(got, want) {
		t.Fatalf("threads named = %q, want %q", got, want)
	}
	// The identity's server gets the message without its Bcc; the copy has it.
	mu.Lock()
	if !strings.Contains(string(filedRaw), "Bcc: <hidden@example.com>\r\n") {
		t.Errorf("filed copy has no Bcc:\n%s", filedRaw)
	}
	mu.Unlock()

	// The original's thread can be gone from Gmail. The copy is still filed,
	// asked again without the thread.
	mu.Lock()
	refuseThreads = true
	mu.Unlock()
	file(reply)
	if got, want := filed(), []string{"thread-lunch", ""}; !slices.Equal(got, want) {
		t.Fatalf("threads named after Gmail refused the thread = %q, want %q", got, want)
	}
}
