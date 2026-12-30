package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"html"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
	"golang.org/x/oauth2"
)

func TestOutlookGraphMutationUsesProviderMessageIDAndCachesMovedID(t *testing.T) {
	ctx := context.Background()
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
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "graph-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "acc_archive", AccountID: "acc", RemoteID: "Archive", ProviderRemoteID: "graph-archive", Name: "Archive", Role: "archive", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          "acc_inbox",
		ProviderMessageID: "graph-message-1",
		InternetMessageID: "<graph-mutation@example.com>",
		Subject:           "Graph mutation",
		FromEmail:         "sender@example.com",
		DateSent:          time.Now(),
		DateReceived:      time.Now(),
		IsRead:            true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	msgID := ids["graph-message-1"]
	if msgID == 0 {
		t.Fatal("provider message was not inserted")
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "stale-token", "refresh-token", "Bearer", &expires, ""); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	var sawReadPatch bool
	var sawMove bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			if err := r.ParseForm(); err != nil {
				t.Fatalf("ParseForm() error = %v", err)
			}
			if got := r.FormValue("refresh_token"); got != "refresh-token" {
				t.Fatalf("refresh_token = %q, want refresh-token", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/me/messages/graph-message-1":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q, want immutable ID preference", r.Header.Get("Prefer"))
			}
			var payload map[string]bool
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode read patch: %v", err)
			}
			if payload["isRead"] {
				t.Fatalf("read patch payload = %#v, want isRead false", payload)
			}
			sawReadPatch = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/$batch":
			// Read and starred changes go in Graph batches.
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			var batch struct {
				Requests []struct {
					ID      string            `json:"id"`
					Method  string            `json:"method"`
					URL     string            `json:"url"`
					Headers map[string]string `json:"headers"`
					Body    map[string]bool   `json:"body"`
				} `json:"requests"`
			}
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Fatalf("decode $batch: %v", err)
			}
			if len(batch.Requests) != 1 {
				t.Fatalf("$batch requests = %#v, want one", batch.Requests)
			}
			update := batch.Requests[0]
			if update.Method != http.MethodPatch || update.URL != "/me/messages/graph-message-1" || !strings.Contains(update.Headers["Prefer"], `IdType="ImmutableId"`) || update.Body["isRead"] {
				t.Fatalf("$batch update = %#v, want an immutable-id PATCH setting isRead false", update)
			}
			sawReadPatch = true
			_ = json.NewEncoder(w).Encode(map[string]any{"responses": []map[string]any{{"id": update.ID, "status": 200}}})
		case r.Method == http.MethodPost && r.URL.Path == "/me/messages/graph-message-1/move":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			var payload map[string]string
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Fatalf("decode move payload: %v", err)
			}
			if payload["destinationId"] != "graph-archive" {
				t.Fatalf("move payload = %#v, want graph archive destination", payload)
			}
			sawMove = true
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "graph-message-2"})
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	manager = mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })

	h := &Handler{db: db, mailboxAuth: manager}
	if err := db.SetMessageReadAndQueue(ctx, msgID, false); err != nil {
		t.Fatalf("SetMessageReadAndQueue() error = %v", err)
	}
	h.runDueMessageMutations(ctx)
	if err := db.MoveMessageAndQueue(ctx, msgID, "acc_inbox", "acc_archive"); err != nil {
		t.Fatalf("MoveMessageAndQueue() error = %v", err)
	}
	h.runDueMessageMutations(ctx)

	if !sawReadPatch {
		t.Fatal("Graph read PATCH was not observed")
	}
	if !sawMove {
		t.Fatal("Graph move request was not observed")
	}
	var providerID string
	if err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(MAX(remote_message_id), '') FROM message_folder_state WHERE message_id = ?`, msgID).Scan(&providerID); err != nil {
		t.Fatalf("query provider id: %v", err)
	}
	if providerID != "graph-message-2" {
		t.Fatalf("remote_message_id = %q, want moved graph id", providerID)
	}
}

func TestOutlookGraphPermanentDeleteUsesProviderAPI(t *testing.T) {
	ctx := t.Context()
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
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{
		ID: "acc_trash", AccountID: "acc", RemoteID: "Trash", ProviderRemoteID: "graph-trash", Name: "Trash", Role: "trash", Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	// Both copies of mail sent to oneself are in Trash.
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID: "acc", FolderID: "acc_trash", ProviderMessageID: "graph-delete-1",
		InternetMessageID: "<graph-delete@example.com>", Subject: "Delete", FromEmail: "user@example.com",
		DateSent: time.Now(), DateReceived: time.Now(), IsRead: true,
	}, {
		AccountID: "acc", FolderID: "acc_trash", ProviderMessageID: "graph-delete-2",
		InternetMessageID: "<graph-delete@example.com>", Subject: "Delete", FromEmail: "user@example.com",
		DateSent: time.Now(), DateReceived: time.Now(), IsRead: true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	messageID := ids["graph-delete-1"]
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "graph-token", "refresh-token", "Bearer", &expires,
		"https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite"); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}
	deleted := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Both copies' deletes travel in one Graph $batch.
		if r.Method != http.MethodPost || r.URL.Path != "/$batch" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		var batch struct {
			Requests []struct {
				ID      string            `json:"id"`
				Method  string            `json:"method"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"requests"`
		}
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Fatalf("decode $batch: %v", err)
		}
		var responses []map[string]any
		for _, request := range batch.Requests {
			if request.Method != http.MethodDelete || (request.URL != "/me/messages/graph-delete-1" && request.URL != "/me/messages/graph-delete-2") {
				t.Fatalf("unexpected batched request %s %s", request.Method, request.URL)
			}
			if !strings.Contains(request.Headers["Prefer"], `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q", request.Headers["Prefer"])
			}
			deleted[request.URL] = true
			// The copy without the folder state is already gone.
			status := http.StatusNoContent
			if request.URL == "/me/messages/graph-delete-2" {
				status = http.StatusNotFound
			}
			responses = append(responses, map[string]any{"id": request.ID, "status": status})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"responses": responses})
	}))
	defer server.Close()
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })
	h := &Handler{db: db, mailboxAuth: manager}
	if err := db.PermanentlyDeleteMessageAndQueue(ctx, messageID, "acc_trash"); err != nil {
		t.Fatalf("PermanentlyDeleteMessageAndQueue() error = %v", err)
	}

	h.runDueMessageMutations(ctx)

	if !deleted["/me/messages/graph-delete-1"] || !deleted["/me/messages/graph-delete-2"] {
		t.Fatalf("Graph DELETEs = %v, want both copies", deleted)
	}
	var copies int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_copies WHERE message_id = ?`, messageID).Scan(&copies); err != nil || copies != 0 {
		t.Fatalf("folder copies after delete = %d, %v", copies, err)
	}
	var status string
	if err := db.Read().QueryRow(`SELECT status FROM message_mutations WHERE message_id = ? AND kind = 'delete'`, messageID).Scan(&status); err != nil || status != storage.MessageMutationApplied {
		t.Fatalf("Graph delete status=%q, %v", status, err)
	}
}

func TestOutlookGraphBodyFetchUsesProviderMessageID(t *testing.T) {
	ctx := context.Background()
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
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "graph-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          "acc_inbox",
		ProviderMessageID: "graph-message-1",
		InternetMessageID: "<graph-body@example.com>",
		Subject:           "Graph body",
		FromEmail:         "sender@example.com",
		DateSent:          time.Now(),
		DateReceived:      time.Now(),
		IsRead:            true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	msgID := ids["graph-message-1"]
	if msgID == 0 {
		t.Fatal("provider message was not inserted")
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "stale-token", "refresh-token", "Bearer", &expires, ""); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	const rawMIME = "From: Sender <sender@example.com>\r\nSubject: Graph body\r\n\r\nGraph body text\r\n"
	var sawFetch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodGet && r.URL.Path == "/me/messages/graph-message-1/$value":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q, want immutable ID preference", r.Header.Get("Prefer"))
			}
			sawFetch = true
			w.Header().Set("Content-Type", "message/rfc822")
			_, _ = w.Write([]byte(rawMIME))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	manager = mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })

	h := &Handler{db: db, mailboxAuth: manager}
	info, err := db.GetMessageFetchInfoInternal(ctx, msgID)
	if err != nil || info == nil {
		t.Fatalf("GetMessageFetchInfoInternal() = %#v, %v", info, err)
	}
	body, err := h.fetchBodyRemote(ctx, msgID, info)
	if err != nil {
		t.Fatalf("fetchBodyRemote() error = %v", err)
	}
	if !sawFetch {
		t.Fatal("Graph body fetch was not observed")
	}
	if string(body) != rawMIME {
		t.Fatalf("body = %q, want %q", string(body), rawMIME)
	}
}

type outlookAttachmentReader struct {
	h           *Handler
	mux         *http.ServeMux
	read        bool
	mimeFiles   string
	files       string
	image       bool // The body shows an image that comes with it.
	downloads   []string
	listErr     bool
	beforeReply func(string) error
	// mailbox is the shared mailbox message m is in, or empty for the
	// account's own.
	mailbox string
}

func newOutlookAttachmentReader(t *testing.T) *outlookAttachmentReader {
	t.Helper()
	ctx := t.Context()
	h, db := newAccountOwnershipTestHandler(t)
	const account = "victim-account"
	if _, err := db.Write().Exec(`UPDATE accounts SET provider = 'outlook', provider_account_id = 'subject', auth_method = 'oauth2' WHERE id = ?`, account); err != nil {
		t.Fatal(err)
	}
	h.mailboxAuth = mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	expires := time.Now().Add(time.Hour)
	const scopes = testGraphMailScopes + " https://graph.microsoft.com/MailboxSettings.ReadWrite"
	if err := h.mailboxAuth.UpsertOAuthAccount(ctx, account, providers.OAuthMicrosoft, "subject", "graph-token", "", "Bearer", &expires, scopes); err != nil {
		t.Fatal(err)
	}
	h.syncer = mail.NewSyncOrchestrator(db, h.accountStore, h.blobStore, h.mailboxAuth)
	f := &outlookAttachmentReader{h: h, mux: http.NewServeMux(), mimeFiles: "a", files: "a"}
	h.RegisterRoutes(f.mux)
	t.Cleanup(netguard.UseAPITransportForTests(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		path := r.URL.Path
		if f.mailbox != "" {
			var shared bool
			if path, shared = strings.CutPrefix(path, "/v1.0/users/"+f.mailbox); !shared {
				t.Errorf("request outside the shared mailbox: %s %s", r.Method, r.URL)
			}
			path = "/v1.0/me" + path
		}
		switch path {
		case "/v1.0/$batch":
			var batch struct {
				Requests []struct {
					Method, URL string
					Body        map[string]bool
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				return nil, err
			}
			for _, req := range batch.Requests {
				if req.Method == "PATCH" && req.URL == "/me/messages/m" && req.Body["isRead"] {
					f.read = true
				}
			}
			fmt.Fprint(w, `{"responses":[{"id":"0","status":200}]}`)
		case "/v1.0/me/mailFolders", "/v1.0/me/outlook/masterCategories":
			fmt.Fprint(w, `{"value":[]}`)
		case "/v1.0/me/mailFolders/inbox":
			fmt.Fprint(w, `{"id":"inbox","displayName":"Inbox","totalItemCount":1}`)
		case "/v1.0/me/mailFolders/inbox/messages/delta", "/v1.0/delta/current":
			next := "current"
			if path == "/v1.0/delta/current" {
				next = "next"
			}
			fmt.Fprintf(w, `{"value":[{"id":"m","isRead":%t,"hasAttachments":%t,"internetMessageId":"<m@example.com>",
				"subject":"Reports","receivedDateTime":"2026-01-02T03:04:05Z","from":{"emailAddress":{"address":"alex@example.com"}},
				"toRecipients":[{"emailAddress":{"address":"owner@example.com"}}]}],"@odata.deltaLink":"https://graph.microsoft.com/v1.0/delta/%s"}`, f.read, f.files != "", next)
		case "/v1.0/me/messages/m/$value":
			fmt.Fprint(w, "Message-ID: <m@example.com>\r\nFrom: alex@example.com\r\nTo: owner@example.com\r\nSubject: Reports\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=report\r\n\r\n--report\r\n")
			if f.image {
				fmt.Fprint(w, "Content-Type: multipart/related; boundary=body\r\n\r\n--body\r\nContent-Type: text/html\r\n\r\n<p>See attached.</p><img src=\"cid:logo@example.com\">\r\n",
					"--body\r\nContent-Type: image/png; name=logo.png\r\nContent-Disposition: inline; filename=logo.png\r\nContent-ID: <logo@example.com>\r\n\r\nPNG\r\n--body--\r\n")
			} else {
				fmt.Fprint(w, "Content-Type: text/plain\r\n\r\nSee attached.\r\n")
			}
			for _, file := range f.mimeFiles {
				fmt.Fprintf(w, "--report\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=report.pdf\r\n\r\nPDF %c\r\n", file)
			}
			fmt.Fprint(w, "--report--\r\n")
		case "/v1.0/me/messages/m/attachments":
			if f.listErr {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				break
			}
			var files []map[string]any
			for _, file := range f.files {
				files = append(files, map[string]any{"@odata.type": "#microsoft.graph.fileAttachment", "id": string(file), "name": "report.pdf", "contentType": "application/pdf", "size": 5})
			}
			if f.image {
				files = append(files, map[string]any{"@odata.type": "#microsoft.graph.fileAttachment", "id": "logo", "name": "logo.png", "contentType": "image/png", "size": 3, "isInline": true, "contentId": "logo@example.com"})
			}
			if err := json.NewEncoder(w).Encode(map[string]any{"value": files}); err != nil {
				return nil, err
			}
		case "/v1.0/me/messages/m/attachments/a/$value", "/v1.0/me/messages/m/attachments/b/$value":
			file := strings.TrimSuffix(strings.TrimPrefix(path, "/v1.0/me/messages/m/attachments/"), "/$value")
			f.downloads = append(f.downloads, file)
			fmt.Fprint(w, "PDF "+file)
		case "/v1.0/me/messages/m/attachments/logo/$value":
			fmt.Fprint(w, "PNG")
		default:
			if !strings.HasPrefix(path, "/v1.0/me/mailFolders/") {
				t.Errorf("unexpected Graph request %s %s", r.Method, r.URL)
			}
			http.NotFound(w, r)
		}
		if f.beforeReply != nil {
			if err := f.beforeReply(path); err != nil {
				return nil, err
			}
		}
		return w.Result(), nil
	})))
	return f
}

func (f *outlookAttachmentReader) request(method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, ownerRequest(httptest.NewRequest(method, path, nil)))
	return w
}

func (f *outlookAttachmentReader) sync(t *testing.T, want string) {
	t.Helper()
	if !f.h.syncer.SyncAccount(t.Context(), "victim-account") {
		t.Fatal("Outlook sync did not start")
	}
	deadline := time.Now().Add(10 * time.Second)
	for f.h.syncer.IsAccountSyncRunning("victim-account") {
		if time.Now().After(deadline) {
			t.Fatal("Outlook sync timed out")
		}
		time.Sleep(time.Millisecond)
	}
	var cursor string
	if err := f.h.db.Read().QueryRow(`SELECT sync_cursor FROM folders WHERE account_id='victim-account' AND role='inbox'`).Scan(&cursor); err != nil || cursor != "https://graph.microsoft.com/v1.0/delta/"+want {
		t.Fatalf("sync cursor = %q, %v, want %s", cursor, err, want)
	}
}

func (f *outlookAttachmentReader) markRead(t *testing.T, id int64) {
	t.Helper()
	if w := f.request("POST", fmt.Sprintf("/api/messages/%d/read?state=read", id)); w.Code != http.StatusOK {
		t.Fatalf("mark read = %d %s", w.Code, w.Body)
	}
	f.h.runDueMessageMutations(t.Context())
	if !f.read {
		t.Fatal("missing Graph read update")
	}
}

func (f *outlookAttachmentReader) receive(t *testing.T) int64 {
	t.Helper()
	f.sync(t, "current")
	id, err := f.h.db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", "<m@example.com>")
	if err != nil || id == 0 {
		t.Fatalf("message from full sync = %d, %v", id, err)
	}
	path := fmt.Sprintf("/email/%d", id)
	if page := f.request("GET", path+"?single=1"); page.Code != 200 || strings.Contains(page.Body.String(), "/api/attachments/") {
		t.Fatalf("expected unopened mail without attachment rows, status %d", page.Code)
	}
	return id
}

func (f *outlookAttachmentReader) open(t *testing.T, id int64, want int) []string {
	t.Helper()
	path := fmt.Sprintf("/email/%d", id)
	if body := f.request("GET", path+"/body"); body.Code != 200 || !strings.Contains(body.Body.String(), "See attached.") {
		t.Fatalf("MIME body = %d %s", body.Code, body.Body)
	}
	list := f.request("GET", path+"/attachments")
	links := regexp.MustCompile(`/api/attachments/[0-9]+/download`).FindAllString(list.Body.String(), -1)
	if list.Code != 200 || len(links) != want {
		t.Fatalf("rendered attachment links = %v, status %d", links, list.Code)
	}
	return links
}

func TestOutlookMIMEAttachmentDownloadSurvivesReadSync(t *testing.T) {
	f := newOutlookAttachmentReader(t)
	id := f.receive(t)
	links := f.open(t, id, 1)
	download := func(stage string) {
		t.Helper()
		w := f.request("GET", links[0])
		if w.Code != 200 || w.Body.String() != "PDF a" {
			t.Fatalf("%s: %s = %d %q, want 200 with the original PDF", stage, links[0], w.Code, w.Body.String())
		}
	}
	download("opened")
	f.markRead(t, id)
	download("marked read")
	f.sync(t, "next")
	download("read delta")
	if len(f.downloads) > 1 {
		t.Errorf("cached file downloaded again: %v", f.downloads)
	}
}

// Outlook says a message has no attachments when its only files are images
// shown in the body. A sync must leave those images in place.
func TestOutlookBodyImagesSurviveReadSync(t *testing.T) {
	for _, files := range []string{"", "a"} {
		t.Run("files "+files, func(t *testing.T) {
			f := newOutlookAttachmentReader(t)
			f.image, f.mimeFiles, f.files = true, files, files
			id := f.receive(t)
			f.open(t, id, len(files))
			image := func(stage string) {
				t.Helper()
				body := f.request("GET", fmt.Sprintf("/email/%d/body", id))
				link := html.UnescapeString(regexp.MustCompile(`/api/message-file/inline/[^"]+`).FindString(body.Body.String()))
				if link == "" {
					t.Fatalf("%s: no image in the body %s", stage, body.Body)
				}
				if w := f.request("GET", link); w.Code != 200 || strings.TrimSpace(w.Body.String()) != "PNG" {
					t.Fatalf("%s: image = %d %q", stage, w.Code, w.Body)
				}
			}
			image("opened")
			f.markRead(t, id)
			// Somebody also takes the file off the message in Outlook.
			f.files = ""
			f.sync(t, "next")
			image("read delta")
			f.open(t, id, 0)
			var marked bool
			if err := f.h.db.Read().QueryRow(`SELECT has_attachments FROM messages WHERE id = ?`, id).Scan(&marked); err != nil || marked {
				t.Fatalf("marked as having attachments = %v, %v", marked, err)
			}
		})
	}
}

func TestOutlookMIMEAttachmentsWithIdenticalNamesAndSizes(t *testing.T) {
	f := newOutlookAttachmentReader(t)
	f.mimeFiles, f.files = "ab", "ba"
	id := f.receive(t)
	links := f.open(t, id, 2)
	byProvider := map[string]string{}
	for _, link := range links {
		var localID int64
		if _, err := fmt.Sscanf(link, "/api/attachments/%d/download", &localID); err != nil {
			t.Fatal(err)
		}
		info, err := f.h.db.GetAttachmentFetchInfoForUser(t.Context(), localID, "owner")
		if err != nil || info == nil || info.MessageID != id || info.ProviderAttachmentID == "" {
			t.Fatalf("unidentified attachment at first opening: %+v, %v", info, err)
		}
		byProvider[info.ProviderAttachmentID] = link
	}
	if byProvider["a"] == "" || byProvider["b"] == "" {
		t.Fatalf("links = %v, want distinct Graph identities", byProvider)
	}
	check := func(file string) {
		t.Helper()
		if w := f.request("GET", byProvider[file]); w.Code != 200 || w.Body.String() != "PDF "+file {
			t.Fatalf("file %s = %d %q", file, w.Code, w.Body.String())
		}
	}
	check("a")
	f.markRead(t, id)
	f.files = "ab"
	f.sync(t, "next")
	check("a")
	check("b")
	if got := strings.Join(f.downloads, ","); got != "a,b" {
		t.Errorf("downloads = %q, want each requested file once", got)
	}
}

func TestOutlookMIMEAttachmentListFailureKeepsLocalFileUnbound(t *testing.T) {
	f := newOutlookAttachmentReader(t)
	f.listErr = true
	id := f.receive(t)
	link := f.open(t, id, 1)[0]
	if w := f.request("GET", link); w.Code != 200 || w.Body.String() != "PDF a" {
		t.Fatalf("local download = %d %q", w.Code, w.Body.String())
	}
	f.markRead(t, id)
	f.files, f.listErr = "b", false
	f.sync(t, "next")
	if w := f.request("GET", link); w.Code != 404 || len(f.downloads) != 0 {
		t.Fatalf("unbound link after replacement = %d, Graph downloads %v", w.Code, f.downloads)
	}
}

func TestOutlookMIMEAttachmentListSkipsAmbiguousIDs(t *testing.T) {
	f := newOutlookAttachmentReader(t)
	f.files = "aa "
	id := f.receive(t)
	f.open(t, id, 0)
	var flagged bool
	if err := f.h.db.Read().QueryRow("SELECT has_attachments FROM messages WHERE id = ?", id).Scan(&flagged); err != nil || flagged {
		t.Fatalf("attachment flag with no addressable files = %t, %v", flagged, err)
	}
}

func TestOutlookMIMEAttachmentOpeningKeepsExistingCache(t *testing.T) {
	f := newOutlookAttachmentReader(t)
	f.files = "b"
	id := f.receive(t)
	// Older downloads use the same path that the parser would pick for
	// the first MIME part. Its bytes and its provider ID must stay together.
	path, err := f.h.blobStore.StoreAttachment(t.Context(), "victim-account", id, 1, "report.pdf", strings.NewReader("PDF b"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.h.db.ReplaceAttachmentsInternal(t.Context(), id, []storage.AttachmentRow{{
		ProviderRemoteID: "b", Filename: "report.pdf", ContentType: "application/pdf", StoragePath: path,
	}}); err != nil {
		t.Fatal(err)
	}
	link := f.open(t, id, 1)[0]
	if w := f.request("GET", link); w.Code != 200 || w.Body.String() != "PDF b" || len(f.downloads) != 0 {
		t.Fatalf("cached file = %d %q, Graph downloads %v", w.Code, w.Body.String(), f.downloads)
	}
}

func TestOutlookMIMEAttachmentDeltaDiscardsUnmatchedLinks(t *testing.T) {
	for _, tt := range []struct {
		name, files string
		wantLinks   int
	}{
		{"removed", "", 0},
		{"replaced", "b", 1},
		{"missing ID", " ", 0},
		{"duplicate ID", "aa", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newOutlookAttachmentReader(t)
			id := f.receive(t)
			link := f.open(t, id, 1)[0]
			if w := f.request("GET", link); w.Code != 200 || w.Body.String() != "PDF a" {
				t.Fatalf("initial download = %d %q", w.Code, w.Body.String())
			}
			f.markRead(t, id)
			f.files = tt.files
			f.sync(t, "next")
			if w := f.request("GET", link); w.Code != 404 || len(f.downloads) != 1 {
				t.Fatalf("stale link = %d, Graph downloads %v", w.Code, f.downloads)
			}
			if tt.files == "" {
				// Parsing a saved MIME original must not undo the removal.
				if err := f.h.db.ClearEmailBody(t.Context(), id); err != nil {
					t.Fatal(err)
				}
			}
			links := f.open(t, id, tt.wantLinks)
			if len(links) != 0 {
				if w := f.request("GET", links[0]); w.Code != 200 || w.Body.String() != "PDF b" {
					t.Fatalf("replacement = %d %q", w.Code, w.Body.String())
				}
			}
		})
	}
}

func TestOutlookMIMEAttachmentRemovalDuringBodyFetch(t *testing.T) {
	f := newOutlookAttachmentReader(t)
	id := f.receive(t)
	f.beforeReply = func(path string) error {
		if path == "/v1.0/me/messages/m/$value" {
			return f.h.db.ReplaceAttachmentsInternal(t.Context(), id, nil)
		}
		return nil
	}
	f.open(t, id, 0)
}

func TestOutlookMIMEAttachmentRemovalDuringListing(t *testing.T) {
	f := newOutlookAttachmentReader(t)
	id := f.receive(t)
	f.beforeReply = func(path string) error {
		if path == "/v1.0/me/messages/m/attachments" {
			return f.h.db.ReplaceAttachmentsInternal(t.Context(), id, nil)
		}
		return nil
	}
	f.open(t, id, 0)
}

func TestOutlookMIMEAttachmentRemovalDuringDownload(t *testing.T) {
	f := newOutlookAttachmentReader(t)
	id := f.receive(t)
	link := f.open(t, id, 1)[0]
	f.beforeReply = func(path string) error {
		if path == "/v1.0/me/messages/m/attachments/a/$value" {
			return f.h.db.ReplaceAttachmentsInternal(t.Context(), id, nil)
		}
		return nil
	}
	if w := f.request("GET", link); w.Code != 404 {
		t.Fatalf("download completed after removal: %d %q", w.Code, w.Body.String())
	}
}

func TestOutlookMIMEAttachmentMailboxChangeDuringDownload(t *testing.T) {
	f := newOutlookAttachmentReader(t)
	id := f.receive(t)
	link := f.open(t, id, 1)[0]
	f.beforeReply = func(path string) error {
		if path == "/v1.0/me/messages/m/attachments/a/$value" {
			_, err := f.h.db.Write().Exec("UPDATE accounts SET provider_account_id = 'other' WHERE id = 'victim-account'")
			return err
		}
		return nil
	}
	if w := f.request("GET", link); w.Code != 404 {
		t.Fatalf("download completed after mailbox change: %d %q", w.Code, w.Body.String())
	}
	rows, err := f.h.db.GetAttachmentsInternal(t.Context(), id)
	if err != nil || len(rows) != 1 || rows[0].StoragePath != "" {
		t.Fatalf("late download published in another mailbox: %+v, %v", rows, err)
	}
}

// Attachments of mail in a shared mailbox are listed and downloaded in that
// mailbox, and only while the account may read shared mail.
func TestOutlookSharedMIMEAttachments(t *testing.T) {
	const account, box = "victim-account", "sales@example.com"
	setup := func(t *testing.T) (*outlookAttachmentReader, int64) {
		f := newOutlookAttachmentReader(t)
		f.mailbox = box
		expires := time.Now().Add(time.Hour)
		scopes := mailauth.MicrosoftGrantScopes(testGraphMailScopes+" https://graph.microsoft.com/MailboxSettings.ReadWrite Mail.ReadWrite.Shared Mail.Send.Shared", true)
		if err := f.h.mailboxAuth.UpsertOAuthAccount(t.Context(), account, providers.OAuthMicrosoft, "subject", "graph-token", "", "Bearer", &expires, scopes); err != nil {
			t.Fatal(err)
		}
		if err := f.h.db.AddOutlookMailbox(t.Context(), account, "subject", box); err != nil {
			t.Fatal(err)
		}
		if err := f.h.db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{ID: "inbox-sales", AccountID: account, RemoteID: box + "/Inbox", ProviderRemoteID: providers.GraphID(box, "inbox"), Name: "Inbox", Role: "custom", SharedMailbox: box, SharedRole: "inbox", Selectable: true}}); err != nil {
			t.Fatal(err)
		}
		ids, err := f.h.db.UpsertProviderSyncMessages(t.Context(), []storage.ProviderSyncMessage{{AccountID: account, FolderID: "inbox-sales", ProviderMessageID: providers.GraphID(box, "m"), InternetMessageID: "<m@example.com>", Subject: "Reports", FromEmail: "alex@example.com", HasAttachments: true}})
		if err != nil {
			t.Fatal(err)
		}
		return f, ids[providers.GraphID(box, "m")]
	}
	withdraw := func(f *outlookAttachmentReader) error {
		expires := time.Now().Add(time.Hour)
		return f.h.mailboxAuth.UpsertOAuthAccount(t.Context(), account, providers.OAuthMicrosoft, "subject", "graph-token", "", "Bearer", &expires, testGraphMailScopes+" https://graph.microsoft.com/MailboxSettings.ReadWrite")
	}

	t.Run("link survives a sync", func(t *testing.T) {
		f, id := setup(t)
		link := f.open(t, id, 1)[0]
		if err := f.h.db.ReplaceAttachmentsInternal(t.Context(), id, []storage.AttachmentRow{{Filename: "report.pdf", ContentType: "application/pdf", SizeBytes: 5, ProviderRemoteID: "a"}}); err != nil {
			t.Fatal(err)
		}
		if w := f.request("GET", link); w.Code != 200 || w.Body.String() != "PDF a" {
			t.Fatalf("download = %d %q", w.Code, w.Body)
		}
	})
	t.Run("listing without the permission", func(t *testing.T) {
		f, id := setup(t)
		f.beforeReply = func(path string) error {
			switch path {
			case "/v1.0/me/messages/m/$value":
				return withdraw(f)
			case "/v1.0/me/messages/m/attachments":
				t.Error("listed shared attachments with a sign-in for personal mail only")
			}
			return nil
		}
		f.open(t, id, 1)
	})
	t.Run("download without the permission", func(t *testing.T) {
		f, id := setup(t)
		link := f.open(t, id, 1)[0]
		if err := withdraw(f); err != nil {
			t.Fatal(err)
		}
		if w := f.request("GET", link); w.Code != 404 || len(f.downloads) != 0 {
			t.Fatalf("download = %d after %v", w.Code, f.downloads)
		}
	})
}

// The open message keeps both links while Graph reports the read change.
// Graph lists two files with the same name in reverse order. Only one is cached.
func TestOutlookAttachmentDownloadsSurviveReadSync(t *testing.T) {
	ctx := t.Context()
	f := newOutlookAttachmentReader(t)
	f.files = "ba"
	db := f.h.db
	const account = "victim-account"
	folder := storage.FolderIDForIdentity(account, "outlook", "inbox")
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{
		ID: folder, AccountID: account, RemoteID: "Inbox", ProviderRemoteID: "inbox", Name: "Inbox", Role: "inbox", Selectable: true,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateProviderFolderSyncState(ctx, folder, "https://graph.microsoft.com/v1.0/delta/current", 1, 1, true); err != nil {
		t.Fatal(err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID: account, FolderID: folder, ProviderMessageID: "m", InternetMessageID: "<m@example.com>",
		Subject: "Reports", FromEmail: "alex@example.com", ToRecipients: []storage.Recipient{{Email: "owner@example.com"}},
		DateReceived: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), HasAttachments: true, SizeBytes: 1024,
	}})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["m"]
	if _, err := db.Write().Exec(`INSERT INTO attachments (id, message_id, filename, content_type, content_id, storage_path, provider_remote_id)
		VALUES (17, ?, 'report.pdf', 'application/pdf', '', '', 'a'), (18, ?, 'report.pdf', 'application/pdf', '', '', 'b')`, id, id); err != nil {
		t.Fatal(err)
	}

	const cached = "/api/attachments/17/download"
	const uncached = "/api/attachments/18/download"
	list := f.request("GET", fmt.Sprintf("/email/%d/attachments", id))
	for _, path := range []string{cached, uncached} {
		if !strings.Contains(list.Body.String(), `href="`+path+`"`) {
			t.Fatalf("attachment list %d lacks %s", list.Code, path)
		}
	}
	checkDownload := func(path, want string) {
		t.Helper()
		w := f.request("GET", path)
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Errorf("%s = %d %q, want 200 %q", path, w.Code, w.Body.String(), want)
		}
	}
	checkDownload(cached, "PDF a")

	f.markRead(t, id)
	f.sync(t, "next")
	denied := httptest.NewRecorder()
	f.mux.ServeHTTP(denied, attackerRequest(httptest.NewRequest("GET", cached, nil)))
	if denied.Code != http.StatusNotFound {
		t.Errorf("another user's download = %d, want 404", denied.Code)
	}
	checkDownload(cached, "PDF a")
	if got := strings.Join(f.downloads, ","); got != "a" {
		t.Errorf("Graph downloads before the second file was opened = %q, want only a", got)
	}
	checkDownload(uncached, "PDF b")

	if err := db.ReplaceAttachmentsInternal(ctx, id, []storage.AttachmentRow{{
		Filename: "report.pdf", ContentType: "application/pdf", ProviderRemoteID: "replacement",
	}}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{cached, uncached} {
		if w := f.request("GET", path); w.Code != http.StatusNotFound {
			t.Errorf("%s after replacement = %d, want 404", path, w.Code)
		}
	}
	if got := strings.Join(f.downloads, ","); got != "a,b" {
		t.Errorf("Graph downloads = %q, want each file fetched once", got)
	}
}

func TestOutlookGraphAttachmentFetchMaterializesProviderAttachment(t *testing.T) {
	ctx := context.Background()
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
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "graph-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          "acc_inbox",
		ProviderMessageID: "graph-message-1",
		InternetMessageID: "<graph-attachment@example.com>",
		Subject:           "Graph attachment",
		FromEmail:         "sender@example.com",
		DateSent:          time.Now(),
		DateReceived:      time.Now(),
		IsRead:            true,
		HasAttachments:    true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	msgID := ids["graph-message-1"]
	if msgID == 0 {
		t.Fatal("provider message was not inserted")
	}
	if err := db.ReplaceAttachmentsInternal(ctx, msgID, []storage.AttachmentRow{{
		Filename:         "graph.txt",
		ContentType:      "text/plain",
		SizeBytes:        18,
		ProviderRemoteID: "graph-attachment-1",
	}}); err != nil {
		t.Fatalf("ReplaceAttachmentsInternal() error = %v", err)
	}
	var attID int64
	if err := db.Read().QueryRowContext(ctx, `SELECT id FROM attachments WHERE message_id = ?`, msgID).Scan(&attID); err != nil {
		t.Fatalf("query attachment id: %v", err)
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "stale-token", "refresh-token", "Bearer", &expires, ""); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	const attachmentBody = "graph attachment data"
	var sawFetch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodGet && r.URL.Path == "/me/messages/graph-message-1/attachments/graph-attachment-1/$value":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q, want immutable ID preference", r.Header.Get("Prefer"))
			}
			sawFetch = true
			_, _ = w.Write([]byte(attachmentBody))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	manager = mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })

	h := &Handler{db: db, mailboxAuth: manager, blobStore: store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))}
	info, err := db.GetAttachmentFetchInfo(ctx, attID)
	if err != nil || info == nil {
		t.Fatalf("GetAttachmentFetchInfo() = %#v, %v", info, err)
	}
	path, err := h.ensureAttachmentStorage(ctx, info)
	if err != nil {
		t.Fatalf("ensureAttachmentStorage() error = %v", err)
	}
	if !sawFetch {
		t.Fatal("Graph attachment fetch was not observed")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", path, err)
	}
	if string(data) != attachmentBody {
		t.Fatalf("attachment body = %q, want %q", string(data), attachmentBody)
	}
	var storedPath string
	if err := db.Read().QueryRowContext(ctx, `SELECT storage_path FROM attachments WHERE id = ?`, attID).Scan(&storedPath); err != nil {
		t.Fatalf("query stored path: %v", err)
	}
	if storedPath != path {
		t.Fatalf("stored path = %q, want %q", storedPath, path)
	}
}

func TestOutlookGraphInlineContentMaterializesProviderAttachment(t *testing.T) {
	ctx := context.Background()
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
		VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "acc_inbox", AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "graph-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          "acc_inbox",
		ProviderMessageID: "graph-message-1",
		InternetMessageID: "<graph-inline@example.com>",
		Subject:           "Graph inline",
		FromEmail:         "sender@example.com",
		DateSent:          time.Now(),
		DateReceived:      time.Now(),
		IsRead:            true,
		HasAttachments:    true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	msgID := ids["graph-message-1"]
	if msgID == 0 {
		t.Fatal("provider message was not inserted")
	}
	if err := db.ReplaceAttachmentsInternal(ctx, msgID, []storage.AttachmentRow{{
		Filename:         "logo.png",
		ContentType:      "image/png",
		SizeBytes:        7,
		ContentID:        "logo@example.com",
		Inline:           true,
		ProviderRemoteID: "graph-inline-1",
	}}); err != nil {
		t.Fatalf("ReplaceAttachmentsInternal() error = %v", err)
	}
	expires := time.Now().Add(time.Hour)
	manager := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "stale-token", "refresh-token", "Bearer", &expires, ""); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	const inlineBody = "pngdata"
	var sawFetch bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodGet && r.URL.Path == "/me/messages/graph-message-1/attachments/graph-inline-1/$value":
			if got := r.Header.Get("Authorization"); got != "Bearer graph-token" {
				t.Fatalf("Authorization = %q", got)
			}
			if !strings.Contains(r.Header.Get("Prefer"), `IdType="ImmutableId"`) {
				t.Fatalf("Prefer = %q, want immutable ID preference", r.Header.Get("Prefer"))
			}
			sawFetch = true
			_, _ = w.Write([]byte(inlineBody))
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	manager = mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })

	h := &Handler{db: db, mailboxAuth: manager, blobStore: store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))}
	req := httptest.NewRequest(http.MethodGet, "/api/inline-content/"+strconv.FormatInt(msgID, 10)+"/logo@example.com", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "default"}))
	req.SetPathValue("messageID", strconv.FormatInt(msgID, 10))
	req.SetPathValue("contentID", "logo@example.com")
	rr := httptest.NewRecorder()

	h.handleInlineContent(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("handleInlineContent status = %d, body %q", rr.Code, rr.Body.String())
	}
	if !sawFetch {
		t.Fatal("Graph inline attachment fetch was not observed")
	}
	if got := rr.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", got)
	}
	if rr.Body.String() != inlineBody {
		t.Fatalf("inline body = %q, want %q", rr.Body.String(), inlineBody)
	}
	var storedPath string
	if err := db.Read().QueryRowContext(ctx, `SELECT storage_path FROM attachments WHERE message_id = ? AND content_id = ?`, msgID, "logo@example.com").Scan(&storedPath); err != nil {
		t.Fatalf("query stored path: %v", err)
	}
	if storedPath == "" {
		t.Fatal("inline attachment storage path was not persisted")
	}
}

// Mail sent to oneself is on Outlook twice, and Gofer shows its Sent copy
// before Outlook names it. Deleting, moving or marking that copy as spam
// reaches the message in Sent Items, and the received one stays in the Inbox.
func TestOutlookChangesToAnUnnamedSentCopyLeaveTheInbox(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(h *Handler, messageID int64) error
		folder string // where the Sent copy ends up on Outlook
	}{
		{"delete", func(h *Handler, id int64) error {
			return h.db.PermanentlyDeleteMessageAndQueue(context.Background(), id, "acc_sent")
		}, ""},
		{"move", func(h *Handler, id int64) error {
			return h.db.MoveMessageAndQueue(context.Background(), id, "acc_sent", "acc_trash")
		}, "graph-trash"},
		{"spam", func(h *Handler, id int64) error {
			info, err := h.db.GetMessageMutationInfoForFolder(context.Background(), id, "acc_sent")
			if err != nil {
				return err
			}
			return h.reportOutlookMessageSpam(context.Background(), spamDispositionSpam, id, *info)
		}, "junkemail"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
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
				VALUES ('acc', 'default', ?, 'subject-id', 'user@example.com')`, providers.ProviderOutlook); err != nil {
				t.Fatalf("insert account: %v", err)
			}
			if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
				{ID: "acc_inbox", AccountID: "acc", RemoteID: "Inbox", ProviderRemoteID: "graph-inbox", Name: "Inbox", Role: "inbox", Selectable: true},
				{ID: "acc_sent", AccountID: "acc", RemoteID: "Sent Items", ProviderRemoteID: "graph-sent", Name: "Sent Items", Role: "sent", Selectable: true},
				{ID: "acc_trash", AccountID: "acc", RemoteID: "Deleted Items", ProviderRemoteID: "graph-trash", Name: "Deleted Items", Role: "trash", Selectable: true},
			}); err != nil {
				t.Fatalf("UpsertFolders() error = %v", err)
			}
			sentAt := time.Now()
			if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{{AccountID: "acc", FolderID: "acc_sent", MessageID: "<self@example.com>", Subject: "Packing list", FromEmail: "user@example.com", DateSent: sentAt, IsRead: true}}); err != nil {
				t.Fatalf("UpsertSyncMessages() error = %v", err)
			}
			if _, err := db.Write().ExecContext(ctx, `UPDATE message_folder_state SET remote_message_id = NULL`); err != nil {
				t.Fatal(err)
			}
			ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{AccountID: "acc", FolderID: "acc_inbox", ProviderMessageID: "graph-received", InternetMessageID: "<self@example.com>", Subject: "Packing list", FromEmail: "user@example.com", DateSent: sentAt}})
			if err != nil {
				t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
			}
			expires := time.Now().Add(time.Hour)
			manager := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
			if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "graph-token", "refresh-token", "Bearer", &expires,
				"https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite"); err != nil {
				t.Fatalf("UpsertOAuthAccount() error = %v", err)
			}

			// Outlook as it is: each message is in one folder.
			folderOf := map[string]string{"graph-received": "graph-inbox", "graph-sent-1": "graph-sent"}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				id, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/me/messages/"), "/")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/me/messages":
					top, _ := strconv.Atoi(r.URL.Query().Get("$top"))
					found := []map[string]string{}
					for _, id := range []string{"graph-received", "graph-sent-1"} {
						if folderOf[id] != "" && len(found) < top {
							found = append(found, map[string]string{"id": id, "internetMessageId": "<self@example.com>", "parentFolderId": folderOf[id]})
						}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"value": found})
				case r.Method == http.MethodPost && action == "move":
					var payload map[string]string
					_ = json.NewDecoder(r.Body).Decode(&payload)
					folderOf[id] = payload["destinationId"]
					_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
				case r.Method == http.MethodDelete:
					delete(folderOf, id)
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodPost && r.URL.Path == "/$batch":
					var batch struct {
						Requests []struct{ ID, Method, URL string }
					}
					_ = json.NewDecoder(r.Body).Decode(&batch)
					responses := []map[string]any{}
					for _, request := range batch.Requests {
						if request.Method == http.MethodDelete {
							delete(folderOf, strings.TrimPrefix(request.URL, "/me/messages/"))
						}
						responses = append(responses, map[string]any{"id": request.ID, "status": http.StatusNoContent})
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"responses": responses})
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
				}
			}))
			defer server.Close()
			previousGraphBase := outlookGraphBaseURL
			outlookGraphBaseURL = server.URL
			t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })

			h := &Handler{db: db, mailboxAuth: manager}
			if err := tc.change(h, ids["graph-received"]); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			h.runDueMessageMutations(ctx)

			if folderOf["graph-received"] != "graph-inbox" {
				t.Fatalf("the received copy is in %q on Outlook, want it left in the Inbox", folderOf["graph-received"])
			}
			if folderOf["graph-sent-1"] != tc.folder {
				t.Fatalf("the Sent copy is in %q on Outlook, want %q", folderOf["graph-sent-1"], tc.folder)
			}
			var received string
			if err := db.Read().QueryRow(`SELECT remote_message_id FROM message_folder_state WHERE folder_id = 'acc_inbox' AND is_deleted = 0`).Scan(&received); err != nil || received != "graph-received" {
				t.Fatalf("id of the Inbox copy = %q, %v; want graph-received", received, err)
			}
		})
	}
}
