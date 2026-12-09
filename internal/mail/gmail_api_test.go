package mail

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

func gmailAPITestFolderID(providerID string) string {
	return storage.FolderIDForIdentity("acc", providers.ProviderGmail, providerID)
}

func TestGmailLabelRenameKeepsLocalFolderID(t *testing.T) {
	oldName := "Projects"
	newName := "Renamed projects"
	providerID := "Label_projects"
	oldID := storage.FolderIDForIdentity("acc", providers.ProviderGmail, providerID)
	newID := storage.FolderIDForIdentity("acc", providers.ProviderGmail, providerID)
	if oldName == newName {
		t.Fatal("test labels unexpectedly have the same display name")
	}
	if oldID == "" || oldID != newID {
		t.Fatalf("Gmail label ID changed across rename: old=%q new=%q", oldID, newID)
	}
}

func TestSyncGmailAPIFoldersFailureLeavesExistingFolderActive(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	folderID := gmailAPITestFolderID("INBOX")
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{
		ID: folderID, AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true,
	}}); err != nil {
		t.Fatalf("seed folder: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/users/me/labels" {
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
		http.Error(w, "labels unavailable", http.StatusBadGateway)
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	orchestrator := NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{})
	if _, _, err := orchestrator.syncGmailAPIFolders(ctx, "acc", "gmail-token"); err == nil {
		t.Fatal("syncGmailAPIFolders() error = nil, want failed discovery")
	}
	var state string
	var selectable int
	if err := db.Read().QueryRowContext(ctx, `SELECT discovery_state, selectable FROM folders WHERE id = ?`, folderID).Scan(&state, &selectable); err != nil {
		t.Fatalf("query folder lifecycle: %v", err)
	}
	if state != "active" || selectable != 1 {
		t.Fatalf("folder lifecycle after failed discovery = state:%q selectable:%d, want active/1", state, selectable)
	}
}

func TestShouldUseGmailAPIMailIsAlwaysUsedForGmailAccounts(t *testing.T) {
	orchestrator := NewSyncOrchestrator(nil, nil, nil, labelSyncTestTokens{})
	cfg := &models.AccountConfig{Provider: providers.ProviderGmail}

	if !orchestrator.shouldUseGmailAPIMail(cfg) {
		t.Fatal("shouldUseGmailAPIMail() = false for Gmail account")
	}

	t.Setenv("GOFER_GMAIL_API_SYNC", "0")
	if !orchestrator.shouldUseGmailAPIMail(cfg) {
		t.Fatal("shouldUseGmailAPIMail() followed deprecated disable env")
	}
}

func TestSyncGmailAPIAccountImportsLabelsMessagesAndCursor(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: gmailAPITestFolderID("INBOX"), AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: gmailAPITestFolderID("SENT"), AccountID: "acc", RemoteID: "[Gmail]/Sent Mail", ProviderRemoteID: "SENT", Name: "Sent", Role: "sent", Selectable: true},
		{ID: gmailAPITestFolderID("Label_Projects"), AccountID: "acc", RemoteID: "Projects", ProviderRemoteID: "Label_Projects", Name: "Projects", Role: "custom", Selectable: true},
		{ID: gmailAPITestFolderID("IMPORTANT"), AccountID: "acc", RemoteID: "[Gmail]/Important", ProviderRemoteID: "IMPORTANT", Name: "[Gmail]/Important", Role: "custom", Selectable: true},
		{ID: gmailAPITestFolderID("CATEGORY_FORUMS"), AccountID: "acc", RemoteID: "CATEGORY_FORUMS", ProviderRemoteID: "CATEGORY_FORUMS", Name: "CATEGORY_FORUMS", Role: "custom", Selectable: true},
		{ID: gmailAPITestFolderID("YELLOW_STAR"), AccountID: "acc", RemoteID: "YELLOW_STAR", ProviderRemoteID: "YELLOW_STAR", Name: "YELLOW_STAR", Role: "custom", Selectable: true},
		{ID: gmailAPITestFolderID("Label_ImapTrash"), AccountID: "acc", RemoteID: "[Imap]/Trash", ProviderRemoteID: "Label_ImapTrash", Name: "[Imap]/Trash", Role: "custom", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders(seed) error = %v", err)
	}
	requests := map[string]int{}
	requestSeq := 0
	messageGetSeq := 0
	sentListSeq := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		requestSeq++
		key := r.Method + " " + r.URL.Path
		requests[key]++
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
				{"id": "INBOX", "name": "INBOX", "type": "system"},
				{"id": "SENT", "name": "SENT", "type": "system"},
				{"id": "IMPORTANT", "name": "IMPORTANT", "type": "system"},
				{"id": "CATEGORY_FORUMS", "name": "CATEGORY_FORUMS", "type": "system"},
				{"id": "YELLOW_STAR", "name": "YELLOW_STAR", "type": "system"},
				{"id": "Label_Projects", "name": "Projects", "type": "user"},
				{"id": "Label_ImapTrash", "name": "[Imap]/Trash", "type": "user"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "INBOX":
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"id": "gmail-msg-1", "threadId": "thread-1"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "SENT":
			sentListSeq = requestSeq
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "IMPORTANT":
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "Label_Projects":
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"id": "gmail-msg-1", "threadId": "thread-1"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && strings.Contains(r.URL.Query().Get("q"), "-in:inbox"):
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages/gmail-msg-1":
			messageGetSeq = requestSeq
			if got := r.URL.Query().Get("format"); got != "metadata" {
				t.Fatalf("message format = %q, want metadata during baseline sync", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "gmail-msg-1",
				"threadId":     "thread-1",
				"labelIds":     []string{"INBOX", "UNREAD", "STARRED", "Label_Projects"},
				"snippet":      "Project update",
				"historyId":    "101",
				"internalDate": "1760000000000",
				"payload": map[string]any{
					"mimeType": "multipart/alternative",
					"headers": []map[string]string{
						{"name": "Message-ID", "value": "<gmail-api@example.com>"},
						{"name": "Subject", "value": "Gmail API subject"},
						{"name": "From", "value": "Sender <sender@example.com>"},
						{"name": "To", "value": "Recipient <recipient@example.com>"},
						{"name": "Date", "value": "Fri, 26 Jun 2026 12:00:00 +0000"},
					},
					"parts": []map[string]any{{
						"mimeType": "text/plain",
						"body":     map[string]string{"data": "R21haWwgQVBJIGJvZHk"},
					}},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/profile":
			_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "105"})
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	if requests["GET /users/me/messages/gmail-msg-1"] != 1 {
		t.Fatalf("message get requests = %d, want one deduped provider fetch", requests["GET /users/me/messages/gmail-msg-1"])
	}
	if messageGetSeq == 0 || sentListSeq == 0 || messageGetSeq > sentListSeq {
		t.Fatalf("request order message=%d sent=%d, want first Inbox message imported before later targets", messageGetSeq, sentListSeq)
	}

	msgID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<gmail-api@example.com>")
	if err != nil || msgID == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal() = %d, %v", msgID, err)
	}
	email, err := db.GetEmailByIDInternal(ctx, strconv.FormatInt(msgID, 10))
	if err != nil {
		t.Fatalf("GetEmailByIDInternal() error = %v", err)
	}
	if email.Subject != "Gmail API subject" || email.From.Email != "sender@example.com" || email.IsRead || !email.IsStarred {
		t.Fatalf("email = %#v, want Gmail API subject/from/unread/starred", email)
	}
	if len(email.Labels) != 1 || email.Labels[0].Name != "Projects" || email.Labels[0].ProviderID != "Label_Projects" {
		t.Fatalf("labels = %#v, want Projects Gmail label", email.Labels)
	}
	if db.IsBodyFetchedInternal(ctx, msgID) {
		t.Fatal("Gmail API baseline sync fetched the body; want metadata-only import")
	}
	body, err := db.GetEmailBody(ctx, strconv.FormatInt(msgID, 10))
	if err != nil || body != nil {
		t.Fatalf("GetEmailBody() = %q, %v; want no stored body before lazy fetch", string(body), err)
	}
	var staleSent int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM message_folder_state WHERE message_id = ? AND folder_id = ? AND is_deleted = 0`, msgID, gmailAPITestFolderID("SENT")).Scan(&staleSent); err != nil {
		t.Fatalf("query stale sent state: %v", err)
	}
	if staleSent != 0 {
		t.Fatalf("stale sent states = %d, want Gmail label reconciliation to remove stale folder membership", staleSent)
	}

	folders, err := db.GetFoldersForAccount(ctx, "acc")
	if err != nil {
		t.Fatalf("GetFoldersForAccount() error = %v", err)
	}
	byProviderID := map[string]storage.FolderSyncInfo{}
	for _, folder := range folders {
		byProviderID[folder.ProviderRemoteID] = folder
	}
	if byProviderID["INBOX"].Role != "inbox" || byProviderID["ARCHIVE"].Role != "archive" {
		t.Fatalf("folders by provider = %#v, want Gmail mailbox views plus archive view", byProviderID)
	}
	for _, providerID := range []string{"IMPORTANT", "CATEGORY_FORUMS", "YELLOW_STAR", "Label_Projects", "Label_ImapTrash"} {
		if _, ok := byProviderID[providerID]; ok {
			t.Fatalf("%s rendered as selectable folder: %#v", providerID, byProviderID[providerID])
		}
	}
	var hiddenLabelFolders int
	if err := db.Read().QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM folders
		WHERE account_id = 'acc'
		  AND provider_remote_id IN ('IMPORTANT', 'CATEGORY_FORUMS', 'YELLOW_STAR', 'Label_Projects', 'Label_ImapTrash')
		  AND COALESCE(selectable, 1) = 1`).Scan(&hiddenLabelFolders); err != nil {
		t.Fatalf("query hidden Gmail labels: %v", err)
	}
	if hiddenLabelFolders != 0 {
		t.Fatalf("hidden Gmail label folders selectable = %d, want 0", hiddenLabelFolders)
	}
	state, err := db.GetLabelSyncState(ctx, "acc", storage.LabelProviderGmail, "messages")
	if err != nil {
		t.Fatalf("GetLabelSyncState() error = %v", err)
	}
	if state.Cursor != "105" || !state.LastFullSyncAt.Valid || state.LastSyncedMessages != 1 {
		t.Fatalf("sync state = %#v, want full cursor 105 with one synced message", state)
	}
}

func TestSyncGmailAPIAccountRefreshesTokenAfterUnauthorized(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: gmailAPITestFolderID("INBOX"), AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}

	messageGets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]string{{"id": "INBOX", "name": "INBOX", "type": "system"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "INBOX":
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"id": "gmail-msg-1", "threadId": "thread-1"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && strings.Contains(r.URL.Query().Get("q"), "-in:inbox"):
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages/gmail-msg-1":
			messageGets++
			if r.Header.Get("Authorization") == "Bearer stale-token" {
				http.Error(w, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`, http.StatusUnauthorized)
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer fresh-token" {
				t.Fatalf("Authorization = %q, want refreshed token", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "gmail-msg-1",
				"threadId":     "thread-1",
				"labelIds":     []string{"INBOX"},
				"historyId":    "101",
				"internalDate": "1760000000000",
				"payload": map[string]any{"headers": []map[string]string{
					{"name": "Message-ID", "value": "<gmail-refresh@example.com>"},
					{"name": "Subject", "value": "Token refresh"},
					{"name": "From", "value": "Sender <sender@example.com>"},
					{"name": "Date", "value": "Fri, 26 Jun 2026 12:00:00 +0000"},
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/profile":
			_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "105"})
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	refreshes := 0
	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), refreshingLabelSyncTestTokens{
		initial:   "stale-token",
		refreshed: "fresh-token",
		refreshes: &refreshes,
	})
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	if messageGets != 2 {
		t.Fatalf("message get requests = %d, want stale attempt plus refreshed retry", messageGets)
	}
	if refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", refreshes)
	}
	state, err := db.GetLabelSyncState(ctx, "acc", storage.LabelProviderGmail, "messages")
	if err != nil {
		t.Fatalf("GetLabelSyncState() error = %v", err)
	}
	if state.Cursor != "105" || !state.LastFullSyncAt.Valid || state.LastError != "" {
		t.Fatalf("sync state = %#v, want successful full sync with refreshed token", state)
	}
}

func TestSyncGmailAPIHistoricalImportRefreshesTokenForMessageList(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	messageListRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]string{{"id": "INBOX", "name": "INBOX", "type": "system"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/profile":
			_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "105"})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "INBOX":
			messageListRequests++
			if r.Header.Get("Authorization") == "Bearer stale-token" {
				http.Error(w, `{"error":{"code":401,"status":"UNAUTHENTICATED"}}`, http.StatusUnauthorized)
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer fresh-token" {
				t.Fatalf("Authorization = %q, want refreshed token", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"id": "gmail-msg-1", "threadId": "thread-1"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && strings.Contains(r.URL.Query().Get("q"), "-in:inbox"):
			if got := r.Header.Get("Authorization"); got != "Bearer fresh-token" {
				t.Fatalf("archive Authorization = %q, want refreshed token", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages/gmail-msg-1":
			if got := r.Header.Get("Authorization"); got != "Bearer fresh-token" {
				t.Fatalf("metadata Authorization = %q, want refreshed token", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "gmail-msg-1",
				"threadId":     "thread-1",
				"labelIds":     []string{"INBOX"},
				"historyId":    "101",
				"internalDate": "1760000000000",
				"payload": map[string]any{"headers": []map[string]string{
					{"name": "Message-ID", "value": "<gmail-list-refresh@example.com>"},
					{"name": "Subject", "value": "List refresh"},
					{"name": "From", "value": "Sender <sender@example.com>"},
					{"name": "Date", "value": "Fri, 26 Jun 2026 12:00:00 +0000"},
				}},
			})
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	refreshes := 0
	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), refreshingLabelSyncTestTokens{
		initial:   "stale-token",
		refreshed: "fresh-token",
		refreshes: &refreshes,
	})
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", false); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	if messageListRequests != 2 {
		t.Fatalf("message list requests = %d, want stale attempt plus refreshed retry", messageListRequests)
	}
	if refreshes != 1 {
		t.Fatalf("refreshes = %d, want 1", refreshes)
	}
}

// Messages from an import that stopped part way don't count as a finished
// import: the next sync goes through every label again, without fetching what
// is already stored.
func TestSyncGmailAPIAccountFinishesImportForExistingProviderMessages(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: gmailAPITestFolderID("INBOX"), AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	idsByProvider, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          gmailAPITestFolderID("INBOX"),
		ProviderMessageID: "gmail-msg-1",
		InternetMessageID: "<known@gmail.example>",
		Subject:           "Known Gmail message",
		FromEmail:         "sender@example.com",
		DateSent:          mustParseGmailAPITestTime(t),
		DateReceived:      mustParseGmailAPITestTime(t),
		IsRead:            true,
	}})
	if err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	if idsByProvider["gmail-msg-1"] == 0 {
		t.Fatalf("idsByProvider = %#v, want gmail-msg-1 local id", idsByProvider)
	}

	messageListRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]string{{"id": "INBOX", "name": "INBOX", "type": "system"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/profile":
			_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "105"})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "INBOX":
			messageListRequests++
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{{"id": "gmail-msg-1", "threadId": "thread-1"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && strings.Contains(r.URL.Query().Get("q"), "-in:inbox"):
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case strings.HasPrefix(r.URL.Path, "/users/me/messages/"):
			t.Fatalf("import fetched a stored message again: %s", r.URL.String())
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	orchestrator := NewSyncOrchestrator(db, nil, nil, labelSyncTestTokens{})
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	if messageListRequests != 1 {
		t.Fatalf("message list requests = %d, want the whole Inbox listed once", messageListRequests)
	}
	state, err := db.GetLabelSyncState(ctx, "acc", storage.LabelProviderGmail, "messages")
	if err != nil {
		t.Fatalf("GetLabelSyncState() error = %v", err)
	}
	if state.Cursor != "105" || !state.LastSuccessAt.Valid || !state.LastFullSyncAt.Valid {
		t.Fatalf("sync state = %#v, want seeded live cursor after a finished import", state)
	}
}

// An import that stopped part way left a live cursor behind. The next sync
// finishes the import before it uses the cursor.
func TestSyncGmailAPIAccountFinishesInterruptedImportBeforeHistory(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: gmailAPITestFolderID("INBOX"), AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	baseline := mustParseGmailAPITestTime(t)
	if _, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          gmailAPITestFolderID("INBOX"),
		ProviderMessageID: "gmail-known",
		InternetMessageID: "<known@gmail.example>",
		Subject:           "Known Gmail message",
		FromEmail:         "sender@example.com",
		DateSent:          baseline,
		DateReceived:      baseline,
		IsRead:            true,
	}}); err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	if err := db.MarkLabelSyncRun(ctx, storage.LabelSyncRunStats{
		AccountID:      "acc",
		ProviderType:   storage.LabelProviderGmail,
		Scope:          "messages",
		StartedAt:      baseline.Add(-time.Minute),
		FinishedAt:     baseline,
		Full:           false,
		Cursor:         "200",
		TotalMessages:  0,
		SyncedMessages: 0,
	}, nil); err != nil {
		t.Fatalf("MarkLabelSyncRun() error = %v", err)
	}

	messageGets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
				{"id": "INBOX", "name": "INBOX", "type": "system"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "INBOX":
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{
				{"id": "gmail-gap", "threadId": "thread-gap"},
				{"id": "gmail-known", "threadId": "thread-known"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && strings.Contains(r.URL.Query().Get("q"), "-in:inbox"):
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages/gmail-gap":
			messageGets++
			if got := r.URL.Query().Get("format"); got != "metadata" {
				t.Fatalf("message format = %q, want metadata for the import", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "gmail-gap",
				"threadId":     "thread-gap",
				"labelIds":     []string{"INBOX", "UNREAD"},
				"snippet":      "Reddit gap",
				"historyId":    "201",
				"internalDate": "1760000600000",
				"payload": map[string]any{
					"headers": []map[string]string{
						{"name": "Message-ID", "value": "<gap@gmail.example>"},
						{"name": "Subject", "value": "Reddit gap"},
						{"name": "From", "value": "Reddit <noreply@redditmail.com>"},
						{"name": "Date", "value": "Fri, 26 Jun 2026 12:10:00 +0000"},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages/gmail-known":
			t.Fatalf("import fetched a stored message again: %s", r.URL.String())
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	if messageGets != 1 {
		t.Fatalf("message metadata gets = %d, want only missing gap message", messageGets)
	}
	msgID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<gap@gmail.example>")
	if err != nil || msgID == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal() = %d, %v", msgID, err)
	}
	state, err := db.GetLabelSyncState(ctx, "acc", storage.LabelProviderGmail, "messages")
	if err != nil {
		t.Fatalf("GetLabelSyncState() error = %v", err)
	}
	if state.Cursor != "200" || !state.LastFullSyncAt.Valid {
		t.Fatalf("sync state = %#v, want the import finished and the cursor kept for the next sync", state)
	}
}

func TestRepairGmailAPIAccountRunsHistoricalImportForExistingProviderMessages(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address, auth_method) VALUES ('acc', 'default', ?, 'user@example.com', 'oauth2')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: gmailAPITestFolderID("INBOX"), AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	baseline := mustParseGmailAPITestTime(t)
	if _, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          gmailAPITestFolderID("INBOX"),
		ProviderMessageID: "gmail-known",
		InternetMessageID: "<known@gmail.example>",
		Subject:           "Known Gmail message",
		FromEmail:         "sender@example.com",
		DateSent:          baseline,
		DateReceived:      baseline,
		IsRead:            true,
	}}); err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	if err := db.MarkLabelSyncRun(ctx, storage.LabelSyncRunStats{
		AccountID:    "acc",
		ProviderType: storage.LabelProviderGmail,
		Scope:        "messages",
		StartedAt:    baseline.Add(-time.Minute),
		FinishedAt:   baseline,
		Full:         false,
		Cursor:       "200",
	}, nil); err != nil {
		t.Fatalf("MarkLabelSyncRun() error = %v", err)
	}

	messageGets := map[string]int{}
	var messageGetsMu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
				{"id": "INBOX", "name": "INBOX", "type": "system"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "INBOX":
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{
				{"id": "gmail-new", "threadId": "thread-new"},
				{"id": "gmail-known", "threadId": "thread-known"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && strings.Contains(r.URL.Query().Get("q"), "-in:inbox"):
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/users/me/messages/"):
			providerID := strings.TrimPrefix(r.URL.Path, "/users/me/messages/")
			messageGetsMu.Lock()
			messageGets[providerID]++
			messageGetsMu.Unlock()
			subject := "Repaired known"
			internetID := "<known@gmail.example>"
			historyID := "201"
			if providerID == "gmail-new" {
				subject = "Repaired new"
				internetID = "<new@gmail.example>"
				historyID = "202"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           providerID,
				"threadId":     "thread-" + providerID,
				"labelIds":     []string{"INBOX"},
				"snippet":      subject,
				"historyId":    historyID,
				"internalDate": "1760000600000",
				"payload": map[string]any{
					"headers": []map[string]string{
						{"name": "Message-ID", "value": internetID},
						{"name": "Subject", "value": subject},
						{"name": "From", "value": "Sender <sender@example.com>"},
						{"name": "Date", "value": "Fri, 26 Jun 2026 12:10:00 +0000"},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/profile":
			_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "250"})
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	accountStore, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAccountStore() error = %v", err)
	}
	orchestrator := NewSyncOrchestrator(db, accountStore, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})
	if err := orchestrator.repairGmailAPIAccount(ctx, "acc"); err != nil {
		t.Fatalf("repairGmailAPIAccount() error = %v", err)
	}
	messageGetsMu.Lock()
	defer messageGetsMu.Unlock()
	if messageGets["gmail-known"] != 1 || messageGets["gmail-new"] != 1 {
		t.Fatalf("message metadata gets = %#v, want known and new fetched during repair", messageGets)
	}
	msgID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<new@gmail.example>")
	if err != nil || msgID == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal(new) = %d, %v", msgID, err)
	}
	state, err := db.GetLabelSyncState(ctx, "acc", storage.LabelProviderGmail, "messages")
	if err != nil {
		t.Fatalf("GetLabelSyncState() error = %v", err)
	}
	if state.Cursor != "250" || !state.LastFullSyncAt.Valid || !state.LastSuccessAt.Valid {
		t.Fatalf("sync state = %#v, want full repair cursor 250", state)
	}
}

func TestSyncGmailAPIHistoricalImportFetchesMetadataInParallel(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	var activeMetadata int32
	var maxMetadata int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
				{"id": "INBOX", "name": "INBOX", "type": "system"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && r.URL.Query().Get("labelIds") == "INBOX":
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": []map[string]string{
				{"id": "gmail-parallel-1", "threadId": "thread-1"},
				{"id": "gmail-parallel-2", "threadId": "thread-2"},
				{"id": "gmail-parallel-3", "threadId": "thread-3"},
				{"id": "gmail-parallel-4", "threadId": "thread-4"},
				{"id": "gmail-parallel-5", "threadId": "thread-5"},
				{"id": "gmail-parallel-6", "threadId": "thread-6"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" && strings.Contains(r.URL.Query().Get("q"), "-in:inbox"):
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/users/me/messages/gmail-parallel-"):
			current := atomic.AddInt32(&activeMetadata, 1)
			for {
				previous := atomic.LoadInt32(&maxMetadata)
				if current <= previous || atomic.CompareAndSwapInt32(&maxMetadata, previous, current) {
					break
				}
			}
			time.Sleep(75 * time.Millisecond)
			atomic.AddInt32(&activeMetadata, -1)

			providerID := strings.TrimPrefix(r.URL.Path, "/users/me/messages/")
			sequence := strings.TrimPrefix(providerID, "gmail-parallel-")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           providerID,
				"threadId":     "thread-" + sequence,
				"labelIds":     []string{"INBOX"},
				"snippet":      "Parallel import " + sequence,
				"historyId":    "30" + sequence,
				"internalDate": "1760000600000",
				"payload": map[string]any{
					"headers": []map[string]string{
						{"name": "Message-ID", "value": "<parallel-" + sequence + "@gmail.example>"},
						{"name": "Subject", "value": "Parallel import " + sequence},
						{"name": "From", "value": "Sender <sender@example.com>"},
						{"name": "Date", "value": "Fri, 26 Jun 2026 12:10:00 +0000"},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/profile":
			_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "350"})
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	if max := atomic.LoadInt32(&maxMetadata); max < 2 {
		t.Fatalf("max concurrent metadata fetches = %d, want parallel fetches", max)
	}
}

func TestSyncGmailAPIAccountUsesHistoryAfterFinishedImport(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: gmailAPITestFolderID("INBOX"), AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	baseline := mustParseGmailAPITestTime(t)
	if _, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
		AccountID:         "acc",
		FolderID:          gmailAPITestFolderID("INBOX"),
		ProviderMessageID: "gmail-msg-1",
		InternetMessageID: "<known@gmail.example>",
		Subject:           "Known Gmail message",
		FromEmail:         "sender@example.com",
		DateSent:          baseline,
		DateReceived:      baseline,
		IsRead:            true,
	}}); err != nil {
		t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
	}
	if err := db.MarkLabelSyncRun(ctx, storage.LabelSyncRunStats{
		AccountID:      "acc",
		ProviderType:   storage.LabelProviderGmail,
		Scope:          "messages",
		StartedAt:      baseline.Add(-time.Minute),
		FinishedAt:     baseline,
		Full:           true,
		Cursor:         "105",
		TotalMessages:  1,
		SyncedMessages: 1,
	}, nil); err != nil {
		t.Fatalf("MarkLabelSyncRun() error = %v", err)
	}

	var sawHistory bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer gmail-token" {
			t.Fatalf("Authorization = %q", got)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
				{"id": "INBOX", "name": "INBOX", "type": "system"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/history":
			if got := r.URL.Query().Get("startHistoryId"); got != "105" {
				t.Fatalf("startHistoryId = %q, want baseline cursor 105", got)
			}
			sawHistory = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"historyId": "110",
				"history": []map[string]any{{
					"labelsAdded": []map[string]any{{
						"message":  map[string]string{"id": "gmail-msg-2"},
						"labelIds": []string{"INBOX"},
					}},
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages/gmail-msg-2":
			if got := r.URL.Query().Get("format"); got != "metadata" {
				t.Fatalf("message format = %q, want metadata for history delta sync", got)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "gmail-msg-2",
				"threadId":     "thread-2",
				"labelIds":     []string{"INBOX"},
				"snippet":      "Scheduled delta",
				"historyId":    "111",
				"internalDate": "1760000000000",
				"payload": map[string]any{
					"headers": []map[string]string{
						{"name": "Message-ID", "value": "<gmail-history@example.com>"},
						{"name": "Subject", "value": "Gmail history"},
						{"name": "From", "value": "Sender <sender@example.com>"},
						{"name": "Date", "value": "Fri, 26 Jun 2026 12:00:00 +0000"},
					},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages":
			t.Fatalf("unexpected Gmail message list request: %s", r.URL.String())
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	if !sawHistory {
		t.Fatal("Gmail history API was not used")
	}
	msgID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<gmail-history@example.com>")
	if err != nil || msgID == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal() = %d, %v", msgID, err)
	}
	state, err := db.GetLabelSyncState(ctx, "acc", storage.LabelProviderGmail, "messages")
	if err != nil {
		t.Fatalf("GetLabelSyncState() error = %v", err)
	}
	if state.Cursor != "111" || state.LastSyncedMessages != 1 {
		t.Fatalf("sync state = %#v, want history cursor 111 with one synced message", state)
	}
	if db.IsBodyFetchedInternal(ctx, msgID) {
		t.Fatal("Gmail history sync fetched the body; want metadata-only import before lazy open")
	}
}

func TestSyncGmailAPIHistoryAppliesExplicitMessageDeletion(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	msgID := seedGmailAPIHistoryTestState(t, db, "gmail-deleted")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
				{"id": "INBOX", "name": "INBOX", "type": "system"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/history":
			historyTypes := strings.Join(r.URL.Query()["historyTypes"], ",")
			if !strings.Contains(historyTypes, "messageDeleted") {
				t.Fatalf("historyTypes = %q, want messageDeleted", historyTypes)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"historyId": "110",
				"history": []map[string]any{{
					"messagesDeleted": []map[string]any{{
						"message": map[string]string{"id": "gmail-deleted"},
					}},
				}},
			})
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	var deleted, queued int
	if err := db.Read().QueryRowContext(ctx, `SELECT is_deleted FROM message_folder_state WHERE message_id = ?`, msgID).Scan(&deleted); err != nil {
		t.Fatalf("query deleted provider message: %v", err)
	}
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM gmail_message_fetch_queue WHERE account_id = 'acc'`).Scan(&queued); err != nil {
		t.Fatalf("query Gmail fetch queue: %v", err)
	}
	state, err := db.GetLabelSyncState(ctx, "acc", storage.LabelProviderGmail, "messages")
	if err != nil {
		t.Fatalf("GetLabelSyncState() error = %v", err)
	}
	if deleted != 1 || queued != 0 || state.Cursor != "110" || state.LastError != "" || state.LastSkippedMessages != 1 || state.LastFailedMessages != 0 {
		t.Fatalf("explicit deletion state deleted=%d queued=%d sync=%#v", deleted, queued, state)
	}
}

// Messages Gmail's history reports as added are announced as new mail, per
// folder, like IMAP's; label changes to known mail are not.
func TestSyncGmailAPIHistoryAnnouncesAddedMail(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	seedGmailAPIHistoryTestState(t, db, "gmail-known")
	message := func(id, subject, from, date string, labels ...string) map[string]any {
		return map[string]any{
			"id": id, "threadId": "thread-" + id, "labelIds": labels, "historyId": "110", "internalDate": date,
			"payload": map[string]any{"headers": []map[string]string{
				{"name": "Message-ID", "value": "<" + id + "@example.com>"},
				{"name": "Subject", "value": subject},
				{"name": "From", "value": from},
			}},
		}
	}
	messages := map[string]map[string]any{
		"gmail-known": message("gmail-known", "Gmail history message", "sender@example.com", "1760000000000", "INBOX", "STARRED"),
		"gmail-older": message("gmail-older", "Garden plans", "Neighbour <neighbour@example.test>", "1760000100000", "INBOX", "UNREAD"),
		"gmail-new":   message("gmail-new", "Invoice 42", "Billing <billing@example.test>", "1760000200000", "INBOX", "UNREAD"),
		"gmail-mine":  message("gmail-mine", "Re: Lunch", "Me <user@example.com>", "1760000300000", "SENT"),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
				{"id": "INBOX", "name": "INBOX", "type": "system"},
				{"id": "SENT", "name": "SENT", "type": "system"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/history":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"historyId": "110",
				"history": []map[string]any{{
					"labelsAdded": []map[string]any{{"message": map[string]string{"id": "gmail-known"}, "labelIds": []string{"STARRED"}}},
					"messagesAdded": []map[string]any{
						{"message": map[string]string{"id": "gmail-older"}},
						{"message": map[string]string{"id": "gmail-new"}},
						{"message": map[string]string{"id": "gmail-mine"}},
					},
				}},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/users/me/messages/"):
			msg, ok := messages[strings.TrimPrefix(r.URL.Path, "/users/me/messages/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(msg)
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})
	events := orchestrator.Events().Subscribe()
	defer orchestrator.Events().Unsubscribe(events)
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	got := map[string]Event{}
	for len(events) > 0 {
		if event := <-events; event.Type == EventNewMail {
			got[event.FolderID] = event
		}
	}
	if len(got) != 2 {
		t.Fatalf("new mail events = %+v, want Inbox and Sent", got)
	}
	inbox := got[gmailAPITestFolderID("INBOX")]
	if inbox.FolderRole != "inbox" || inbox.Payload["count"] != 2 || inbox.Payload["unread_count"] != 2 ||
		inbox.Payload["subject"] != "Invoice 42" || inbox.Payload["from_name"] != "Billing" || inbox.Payload["from_email"] != "billing@example.test" {
		t.Fatalf("inbox new mail = %+v", inbox)
	}
	if sent := got[gmailAPITestFolderID("SENT")]; sent.FolderRole != "sent" || sent.Payload["count"] != 1 || sent.Payload["unread_count"] != 0 {
		t.Fatalf("sent new mail = %+v", sent)
	}
}

// Mail rules run on the mail history adds, before it is announced, and a
// message they mark read is announced as read.
func TestSyncGmailAPIHistoryRunsMailRules(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	seedGmailAPIHistoryTestState(t, db, "gmail-known")
	if _, err := db.SaveMailRuleGuarded(ctx, "default", models.MailRule{Name: "Bills", Enabled: true,
		Conditions: []models.MailRuleCondition{{Field: models.MailRuleFieldListID, Operator: models.MailRuleOpContains, Value: "billing.example.test"}},
		Actions:    []models.MailRuleAction{{Kind: models.MailRuleActionMarkRead}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	message := func(id, subject, listID string) map[string]any {
		headers := []map[string]string{
			{"name": "Message-ID", "value": "<" + id + "@example.com>"},
			{"name": "Subject", "value": subject},
			{"name": "From", "value": "Billing <billing@example.test>"},
		}
		if listID != "" {
			headers = append(headers, map[string]string{"name": "List-Id", "value": listID})
		}
		return map[string]any{
			"id": id, "threadId": "thread-" + id, "labelIds": []string{"INBOX", "UNREAD"}, "historyId": "110", "internalDate": "1760000200000",
			"payload": map[string]any{"headers": headers},
		}
	}
	messages := map[string]map[string]any{
		"gmail-known": message("gmail-known", "Gmail history message", "Billing <billing.example.test>"),
		"gmail-bill":  message("gmail-bill", "Invoice 42", "Billing\r\n <billing.example.test>"),
		"gmail-other": message("gmail-other", "Garden plans", ""),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{{"id": "INBOX", "name": "INBOX", "type": "system"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/history":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"historyId": "110",
				"history": []map[string]any{{
					"labelsAdded": []map[string]any{{"message": map[string]string{"id": "gmail-known"}, "labelIds": []string{"UNREAD"}}},
					"messagesAdded": []map[string]any{
						{"message": map[string]string{"id": "gmail-bill"}},
						{"message": map[string]string{"id": "gmail-other"}},
					},
				}},
			})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/users/me/messages/"):
			msg, ok := messages[strings.TrimPrefix(r.URL.Path, "/users/me/messages/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(msg)
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()
	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })

	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})
	woken := 0
	orchestrator.SetMutationWake(func() { woken++ })
	events := orchestrator.Events().Subscribe()
	defer orchestrator.Events().Unsubscribe(events)
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("syncGmailAPIAccount() error = %v", err)
	}
	var inbox Event
	for len(events) > 0 {
		if event := <-events; event.Type == EventNewMail {
			inbox = event
		}
	}
	if inbox.Payload["count"] != 2 || inbox.Payload["unread_count"] != 1 {
		t.Fatalf("inbox new mail = %+v, want 2 with 1 unread", inbox)
	}
	if woken != 1 {
		t.Fatalf("mutation worker woken %d times, want 1", woken)
	}
	runs, err := db.ListMailRuleRuns(ctx, "default", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Subject != "Invoice 42" || runs[0].Status != models.MailRuleRunApplied {
		t.Fatalf("rule runs = %+v, want the invoice alone: the known message isn't new", runs)
	}
	var listID string
	var read bool
	if err := db.Read().QueryRowContext(ctx, `SELECT m.list_id, s.is_read FROM messages m JOIN message_folder_state s ON s.message_id = m.id WHERE m.internet_message_id = '<gmail-bill@example.com>'`).Scan(&listID, &read); err != nil {
		t.Fatal(err)
	}
	if listID != "Billing <billing.example.test>" || !read {
		t.Fatalf("invoice list_id = %q, read = %v", listID, read)
	}
	var queued int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM message_mutations WHERE account_id = 'acc'`).Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("queued message changes = %d, %v; want the read change", queued, err)
	}
}

func TestSyncGmailAPIHistoryQueuesAndRecoversTransientMessage404(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	seedGmailAPIHistoryTestState(t, db, "")
	disableGmailAPIRetryWait(t)

	phase := 0
	messageGets := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
				{"id": "INBOX", "name": "INBOX", "type": "system"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/history":
			if r.URL.Query().Get("startHistoryId") == "105" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"historyId": "110",
					"history": []map[string]any{{
						"messagesAdded": []map[string]any{{"message": map[string]string{"id": "gmail-late"}}},
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "110"})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages/gmail-late":
			messageGets++
			if phase == 0 {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           "gmail-late",
				"threadId":     "thread-late",
				"labelIds":     []string{"INBOX"},
				"historyId":    "110",
				"internalDate": "1760000000000",
				"payload": map[string]any{"headers": []map[string]string{
					{"name": "Message-ID", "value": "<gmail-late@example.com>"},
					{"name": "Subject", "value": "Eventually available"},
					{"name": "From", "value": "Sender <sender@example.com>"},
					{"name": "Date", "value": "Fri, 26 Jun 2026 12:00:00 +0000"},
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/profile":
			_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "110"})
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })
	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})

	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("first syncGmailAPIAccount() error = %v", err)
	}
	var queued, attempts int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(attempts), 0) FROM gmail_message_fetch_queue WHERE account_id = 'acc'`).Scan(&queued, &attempts); err != nil {
		t.Fatalf("query queued Gmail message: %v", err)
	}
	state, err := db.GetLabelSyncState(ctx, "acc", storage.LabelProviderGmail, "messages")
	if err != nil {
		t.Fatalf("GetLabelSyncState() error = %v", err)
	}
	if messageGets != gmailAPIMessageMetadataMaxAttempts || queued != 1 || attempts != 1 || state.Cursor != "110" || state.LastError != "" || state.LastMissingProviderMessages != 1 || state.LastFailedMessages != 0 {
		t.Fatalf("queued 404 state gets=%d queued=%d attempts=%d sync=%#v", messageGets, queued, attempts, state)
	}
	forceGmailMessageFetchDue(t, db, "gmail-late")
	changed, profileHistoryID, err := orchestrator.checkGmailAPIProfile(ctx, "acc")
	if err != nil || !changed || profileHistoryID != "110" {
		t.Fatalf("checkGmailAPIProfile() = changed:%v history:%q err:%v, want due queue trigger", changed, profileHistoryID, err)
	}

	phase = 1
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("second syncGmailAPIAccount() error = %v", err)
	}
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM gmail_message_fetch_queue WHERE account_id = 'acc'`).Scan(&queued); err != nil {
		t.Fatalf("query recovered Gmail queue: %v", err)
	}
	msgID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<gmail-late@example.com>")
	if err != nil || msgID == 0 || queued != 0 || messageGets != gmailAPIMessageMetadataMaxAttempts+1 {
		t.Fatalf("recovered Gmail message id=%d queued=%d gets=%d err=%v", msgID, queued, messageGets, err)
	}
}

func TestSyncGmailAPIHistoryRequiresRepeated404BeforeSoftDelete(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	msgID := seedGmailAPIHistoryTestState(t, db, "gmail-stale")
	disableGmailAPIRetryWait(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
			_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
				{"id": "INBOX", "name": "INBOX", "type": "system"},
			}})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/history":
			if r.URL.Query().Get("startHistoryId") == "105" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"historyId": "110",
					"history": []map[string]any{{
						"labelsRemoved": []map[string]any{{"message": map[string]string{"id": "gmail-stale"}, "labelIds": []string{"INBOX"}}},
					}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"historyId": "110"})
		case r.Method == http.MethodGet && r.URL.Path == "/users/me/messages/gmail-stale":
			http.NotFound(w, r)
		default:
			t.Fatalf("unexpected Gmail request %s %s", r.Method, r.URL.String())
		}
	}))
	defer server.Close()

	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })
	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})

	assertDeleted := func(want int) {
		t.Helper()
		var deleted int
		if err := db.Read().QueryRowContext(ctx, `SELECT is_deleted FROM message_folder_state WHERE message_id = ?`, msgID).Scan(&deleted); err != nil {
			t.Fatalf("query provider message deletion: %v", err)
		}
		if deleted != want {
			t.Fatalf("provider message deleted=%d, want %d", deleted, want)
		}
	}
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("initial syncGmailAPIAccount() error = %v", err)
	}
	assertDeleted(0)
	forceGmailMessageFetchDue(t, db, "gmail-stale")
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("second syncGmailAPIAccount() error = %v", err)
	}
	assertDeleted(0)
	forceGmailMessageFetchDue(t, db, "gmail-stale")
	if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
		t.Fatalf("third syncGmailAPIAccount() error = %v", err)
	}
	assertDeleted(1)
	var queued int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM gmail_message_fetch_queue WHERE account_id = 'acc'`).Scan(&queued); err != nil {
		t.Fatalf("query confirmed Gmail queue: %v", err)
	}
	if queued != 0 {
		t.Fatalf("confirmed Gmail fetch queue count=%d, want 0", queued)
	}
}

func seedGmailAPIHistoryTestState(t *testing.T, db *storage.DB, providerMessageID string) int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'default', ?, 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert Gmail account: %v", err)
	}
	folderID := gmailAPITestFolderID("INBOX")
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{
		ID: folderID, AccountID: "acc", RemoteID: "INBOX", ProviderRemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	var msgID int64
	if providerMessageID != "" {
		ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{
			AccountID: "acc", FolderID: folderID, ProviderMessageID: providerMessageID,
			InternetMessageID: "<" + providerMessageID + "@example.com>", Subject: "Gmail history message",
			FromEmail: "sender@example.com", DateSent: mustParseGmailAPITestTime(t), DateReceived: mustParseGmailAPITestTime(t), IsRead: true,
		}})
		if err != nil {
			t.Fatalf("UpsertProviderSyncMessages() error = %v", err)
		}
		msgID = ids[providerMessageID]
	}
	if err := db.MarkLabelSyncRun(ctx, storage.LabelSyncRunStats{
		AccountID: "acc", ProviderType: storage.LabelProviderGmail, Scope: "messages", Cursor: "105", Full: true,
	}, nil); err != nil {
		t.Fatalf("MarkLabelSyncRun() error = %v", err)
	}
	return msgID
}

func disableGmailAPIRetryWait(t *testing.T) {
	t.Helper()
	previous := gmailAPIMessageMetadataWaitBeforeRetry
	gmailAPIMessageMetadataWaitBeforeRetry = func(ctx context.Context, _ int) error {
		return ctx.Err()
	}
	t.Cleanup(func() { gmailAPIMessageMetadataWaitBeforeRetry = previous })
}

func forceGmailMessageFetchDue(t *testing.T, db *storage.DB, providerMessageID string) {
	t.Helper()
	if _, err := db.Write().Exec(`UPDATE gmail_message_fetch_queue SET next_attempt_at = '2000-01-01 00:00:00' WHERE account_id = 'acc' AND provider_message_id = ?`, providerMessageID); err != nil {
		t.Fatalf("force Gmail message fetch due: %v", err)
	}
}

func mustParseGmailAPITestTime(t *testing.T) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, "2026-06-26T12:00:00Z")
	if err != nil {
		t.Fatalf("parse test time: %v", err)
	}
	return parsed
}

// fakeGmailDrafts is a Gmail mailbox holding drafts, with the change history
// Gmail keeps. An edit is a new message that replaces the last one, and
// discarding a draft in Gmail moves it to Trash: it keeps DRAFT and gets
// TRASH.
type fakeGmailDrafts struct {
	mu       sync.Mutex
	records  []map[string]any
	messages map[string][]string // Gmail message id → its labels
}

func (g *fakeGmailDrafts) record(kind, providerID string, extra map[string]any) {
	change := map[string]any{"message": map[string]any{"id": providerID, "labelIds": g.messages[providerID]}}
	for key, value := range extra {
		change[key] = value
	}
	g.records = append(g.records, map[string]any{"id": strconv.Itoa(len(g.records) + 1), kind: []map[string]any{change}})
}

func (g *fakeGmailDrafts) add(providerID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.messages[providerID] = []string{"DRAFT"}
	g.record("messagesAdded", providerID, nil)
}

func (g *fakeGmailDrafts) remove(providerID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("messagesDeleted", providerID, nil)
	delete(g.messages, providerID)
}

func (g *fakeGmailDrafts) discard(providerID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.messages[providerID] = append(g.messages[providerID], "TRASH")
	g.record("labelsAdded", providerID, map[string]any{"labelIds": []string{"TRASH"}})
}

func (g *fakeGmailDrafts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/users/me/labels":
		_ = json.NewEncoder(w).Encode(map[string]any{"labels": []map[string]any{
			{"id": "INBOX", "name": "INBOX", "type": "system"},
			{"id": "DRAFT", "name": "DRAFT", "type": "system"},
			{"id": "TRASH", "name": "TRASH", "type": "system"},
		}})
	case r.Method == http.MethodGet && r.URL.Path == "/users/me/history":
		start, _ := strconv.Atoi(r.URL.Query().Get("startHistoryId"))
		var records []map[string]any
		if start < len(g.records) {
			records = g.records[start:]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"historyId": strconv.Itoa(len(g.records)), "history": records})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/users/me/messages/"):
		providerID := strings.TrimPrefix(r.URL.Path, "/users/me/messages/")
		labels, ok := g.messages[providerID]
		if !ok {
			http.Error(w, `{"error":{"code":404,"message":"Requested entity was not found."}}`, http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": providerID, "threadId": "thread-plans", "labelIds": labels, "snippet": "Lunch on Friday?",
			"historyId": strconv.Itoa(len(g.records)), "internalDate": "1760000000000",
			"payload": map[string]any{"headers": []map[string]string{
				{"name": "Message-ID", "value": "<plans@mail.gmail.test>"},
				{"name": "Subject", "value": "Plans"},
				{"name": "From", "value": "User <user@example.com>"},
				{"name": "To", "value": "alex@example.com"},
				{"name": "Date", "value": "Fri, 26 Jun 2026 12:00:00 +0000"},
			}},
		})
	default:
		http.Error(w, "unexpected request", http.StatusNotFound)
	}
}

// A draft discarded in Gmail is moved to Trash there and keeps its DRAFT
// label. It leaves Drafts in Gofer too, and shows in Trash, as in Gmail.
func TestSyncGmailAPIHistoryMovesDraftDiscardedInGmailToTrash(t *testing.T) {
	ctx := context.Background()
	db := newLabelSyncTestDB(t)
	seedGmailAPIHistoryTestState(t, db, "")
	drafts, trash := gmailAPITestFolderID("DRAFT"), gmailAPITestFolderID("TRASH")
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: drafts, AccountID: "acc", RemoteID: "[Gmail]/Drafts", ProviderRemoteID: "DRAFT", Name: "Drafts", Role: "drafts", Selectable: true},
		{ID: trash, AccountID: "acc", RemoteID: "[Gmail]/Trash", ProviderRemoteID: "TRASH", Name: "Trash", Role: "trash", Selectable: true},
	}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	if err := db.MarkLabelSyncRun(ctx, storage.LabelSyncRunStats{AccountID: "acc", ProviderType: storage.LabelProviderGmail, Scope: "messages", Cursor: "0", Full: true}, nil); err != nil {
		t.Fatalf("MarkLabelSyncRun() error = %v", err)
	}
	gmail := &fakeGmailDrafts{messages: map[string][]string{}}
	server := httptest.NewServer(gmail)
	defer server.Close()
	previousBaseURL := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBaseURL })
	disableGmailAPIRetryWait(t)
	orchestrator := NewSyncOrchestrator(db, nil, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), labelSyncTestTokens{})
	syncNow := func(step string) {
		t.Helper()
		if err := orchestrator.syncGmailAPIAccount(ctx, "acc", true); err != nil {
			t.Fatalf("%s: syncGmailAPIAccount() error = %v", step, err)
		}
	}
	shown := func(folderID string) []string {
		t.Helper()
		rows, err := db.Read().QueryContext(ctx, `SELECT COALESCE(s.remote_message_id, '') FROM message_folder_state s WHERE s.folder_id = ? AND s.is_deleted = 0 ORDER BY s.message_id`, folderID)
		if err != nil {
			t.Fatalf("list folder: %v", err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var id string
			_ = rows.Scan(&id)
			out = append(out, id)
		}
		return out
	}

	gmail.add("m1")
	syncNow("written in Gmail")
	gmail.remove("m1")
	gmail.add("m2")
	syncNow("edited in Gmail")
	if got := shown(drafts); !slices.Equal(got, []string{"m2"}) {
		t.Fatalf("Drafts after editing in Gmail = %q, want [m2]", got)
	}

	gmail.discard("m2")
	syncNow("discarded in Gmail")
	if got := shown(drafts); len(got) != 0 {
		t.Fatalf("Drafts after discarding in Gmail = %q, want none", got)
	}
	if got := shown(trash); !slices.Equal(got, []string{"m2"}) {
		t.Fatalf("Trash after discarding in Gmail = %q, want [m2]", got)
	}
}

// Gmail shows a message in Trash or Spam there alone, whatever labels it
// keeps, so Gofer does too.
func TestGmailAPIMessageInTrashOrSpamIsOnlyThere(t *testing.T) {
	targets := map[string]gmailAPIFolderSyncTarget{}
	for _, label := range []string{"INBOX", "SENT", "DRAFT", "TRASH", "SPAM", "ARCHIVE"} {
		targets[label] = gmailAPIFolderSyncTarget{Folder: storage.FolderSyncInfo{ID: "folder-" + label}, LabelID: label}
	}
	for _, tc := range []struct {
		labels []string
		want   []string
	}{
		{[]string{"DRAFT", "TRASH"}, []string{"folder-TRASH"}},
		{[]string{"SENT", "TRASH"}, []string{"folder-TRASH"}},
		{[]string{"INBOX", "SPAM", "UNREAD"}, []string{"folder-SPAM"}},
		{[]string{"INBOX", "SENT"}, []string{"folder-INBOX", "folder-SENT"}},
		{[]string{"DRAFT"}, []string{"folder-DRAFT"}},
		{[]string{"Label_plans"}, []string{"folder-ARCHIVE"}},
	} {
		msg := gmailAPIMessage{ID: "m1", LabelIDs: tc.labels}
		var got []string
		for _, upsert := range gmailAPIMessageToProviderSyncs("acc", msg, nil, targets) {
			got = append(got, upsert.FolderID)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("labels %q go to %q, want %q", tc.labels, got, tc.want)
		}
	}
}
