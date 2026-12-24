package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserAccountErrorAsksToReconnectRevokedAuthorization(t *testing.T) {
	revoked := fmt.Errorf("refresh mailbox authorization: %w", errors.New("oauth token endpoint returned 400 (invalid_grant)"))
	rec := httptest.NewRecorder()
	userAccountError(rec, httptest.NewRequest(http.MethodPost, "/api/messages/1/prefetch-body", nil), revoked)
	if rec.Code != http.StatusConflict || rec.Header().Get(accountReconnectHeader) != "true" || !strings.Contains(rec.Body.String(), "Reconnect account") {
		t.Fatalf("revoked = %d %q header=%q, want 409 reconnect", rec.Code, rec.Body.String(), rec.Header().Get(accountReconnectHeader))
	}

	rec = httptest.NewRecorder()
	userAccountError(rec, httptest.NewRequest(http.MethodPost, "/api/messages/1/prefetch-body", nil), errors.New("dial tcp: operation was canceled"))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(accountReconnectHeader) != "" {
		t.Fatalf("temporary = %d header=%q, want plain 503", rec.Code, rec.Header().Get(accountReconnectHeader))
	}
}

func TestEmailBodyErrorPostsFailureToReadingPane(t *testing.T) {
	h := &Handler{}
	for _, tc := range []struct {
		name   string
		err    error
		status int
		kind   string
		detail bool
	}{
		{"reconnect", errors.New("refresh mailbox authorization: oauth token endpoint returned 400 (invalid_grant)"), http.StatusConflict, "reconnect", true},
		{"missing", sql.ErrNoRows, http.StatusNotFound, "missing", false},
		{"unreadable", errMessageBodyUnreadable, http.StatusServiceUnavailable, "unavailable", false},
		{"unavailable", errors.New("connect to imap.example.test:993: i/o timeout"), http.StatusServiceUnavailable, "unavailable", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.writeEmailBodyError(rec, context.Background(), "owner", "42", "", tc.err)
			if rec.Code != tc.status || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("status = %d type=%q, want %d html", rec.Code, rec.Header().Get("Content-Type"), tc.status)
			}
			body := rec.Body.String()
			_, script, ok := strings.Cut(body, "var failure=")
			payload, _, hasReaderAttempt := strings.Cut(script, ";failure.requestId=new URLSearchParams(window.location.search).get('body_request');parent.postMessage(failure,'*')")
			if !ok || !hasReaderAttempt {
				t.Fatalf("body = %q, want postMessage with the reader attempt", body)
			}
			var failure emailBodyFailure
			if err := json.Unmarshal([]byte(payload), &failure); err != nil {
				t.Fatal(err)
			}
			if tc.name == "unreadable" && (!strings.Contains(failure.Message, "downloaded") || strings.Contains(failure.Message, "couldn't be downloaded")) {
				t.Fatalf("message = %q, want the downloaded-but-unreadable text", failure.Message)
			}
			if failure.Type != "emailBodyError" || failure.EmailID != "42" || failure.Kind != tc.kind || failure.Message == "" || (failure.Detail != "") != tc.detail {
				t.Fatalf("failure = %#v", failure)
			}
		})
	}
}

func TestEmailBodyErrorEscapesScriptContent(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Handler{}).writeEmailBodyError(rec, context.Background(), "owner", "42", "", errors.New("</script><script>alert(1)</script>"))
	if strings.Count(rec.Body.String(), "</script>") != 1 {
		t.Fatalf("body = %q, want error text escaped inside the script", rec.Body.String())
	}
}

// A message that was downloaded but holds nothing to show says so. It used to
// claim the download had failed.
func TestEmailBodyOfDownloadedMessageWithoutContentIsNotCalledAFailedDownload(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	raw := "From: Rosa Vidal <rosa@example.com>\r\nSubject: Lunch on Friday?\r\nMIME-Version: 1.0\r\nContent-Type: text/plain\r\n\r\n"
	rawPath := filepath.Join(t.TempDir(), "raw.eml")
	if err := os.WriteFile(rawPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('owner-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO messages (id, account_id, internet_message_id, thread_id, subject, from_email, raw_path) VALUES (8, 'victim-account', '<lunch@example.com>', 'lunch', 'Lunch on Friday?', 'rosa@example.com', ?)`, rawPath); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (8, 'owner-inbox', 8)`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/email/8/body", nil)
	req.SetPathValue("id", "8")
	rec := httptest.NewRecorder()
	h.handleEmailBody(rec, ownerRequest(req))
	body := rec.Body.String()
	if !strings.Contains(body, "downloaded, but Gofer couldn't read its content") {
		t.Fatalf("body = %d %s, want the downloaded-but-unreadable text", rec.Code, body)
	}
	if strings.Contains(body, "couldn't be downloaded") || strings.Contains(body, "not saved yet") {
		t.Fatalf("body = %s, still describes a failed download", body)
	}
}

// With nothing saved and nowhere to download from, the pane must not claim the
// message was downloaded.
func TestEmailBodyOfNeverDownloadedMessageIsNotCalledDownloaded(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO messages (id, account_id, internet_message_id, thread_id, subject, from_email) VALUES (9, 'victim-account', '<none@example.com>', 'none', 'Nothing saved', 'rosa@example.com')`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/email/9/body", nil)
	req.SetPathValue("id", "9")
	rec := httptest.NewRecorder()
	h.handleEmailBody(rec, ownerRequest(req))
	body := rec.Body.String()
	if !strings.Contains(body, "emailBodyError") || strings.Contains(body, "was downloaded") {
		t.Fatalf("body = %d %s, want a failure that does not claim a download", rec.Code, body)
	}
}
