package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	gomail "github.com/emersion/go-message/mail"

	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

func queuedComposeMIME(t *testing.T, h *Handler, db *storage.DB, form url.Values) []byte {
	t.Helper()
	rec := httptest.NewRecorder()
	h.handleCompose(rec, composeIdentityRequest(t, "/compose", form))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
	var response map[string]string
	_ = json.NewDecoder(rec.Body).Decode(&response)
	queued, err := db.GetOutgoingSend(t.Context(), response["send_id"])
	if err != nil {
		t.Fatalf("GetOutgoingSend() error = %v", err)
	}
	return queued.MIMEData
}

func mimeContentType(t *testing.T, raw []byte) string {
	t.Helper()
	reader, err := gomail.CreateReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("read MIME: %v", err)
	}
	defer reader.Close()
	contentType, _, _ := reader.Header.ContentType()
	return contentType
}

func TestHandleComposeSendsPlainTextAlone(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	base := url.Values{"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Lunch"}, "body": {"See you at noon"}}

	plain := url.Values{}
	for key, value := range base {
		plain[key] = value
	}
	plain.Set("compose_format", "plain")
	// A stale HTML field is ignored: plain text mode sends the text alone.
	plain.Set("html_body", "<p><b>See you at noon</b></p>")
	raw := queuedComposeMIME(t, h, db, plain)
	if contentType := mimeContentType(t, raw); contentType != "text/plain" {
		t.Fatalf("plain text Content-Type = %q, MIME %q", contentType, raw)
	}
	if bytes.Contains(bytes.ToLower(raw), []byte("text/html")) {
		t.Fatalf("plain text message has an HTML part: %q", raw)
	}

	rich := url.Values{}
	for key, value := range base {
		rich[key] = value
	}
	rich.Set("compose_format", "html")
	rich.Set("html_body", "<p><b>See you at noon</b></p>")
	if contentType := mimeContentType(t, queuedComposeMIME(t, h, db, rich)); contentType != "multipart/alternative" {
		t.Fatalf("HTML Content-Type = %q", contentType)
	}
}

func TestComposeDraftInPlainTextSavesNoHTML(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	h.blobStore = store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{
		ID: "victim-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	rec := httptest.NewRecorder()
	h.handleComposeDraft(rec, composeIdentityRequest(t, "/compose/draft", url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Plain draft"},
		"body": {"Notes for the trip"}, "html_body": {"<p>Notes for the trip</p>"}, "compose_format": {"plain"},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("draft status = %d body = %q", rec.Code, rec.Body.String())
	}
	var operationMIME []byte
	if err := db.Read().QueryRow(`SELECT mime_data FROM imap_draft_operations WHERE account_id = 'victim-account'`).Scan(&operationMIME); err != nil {
		t.Fatalf("queued draft: %v", err)
	}
	if contentType := mimeContentType(t, operationMIME); contentType != "text/plain" {
		t.Fatalf("draft Content-Type = %q", contentType)
	}

	// The draft comes back with text alone, which compose reopens as plain text.
	var localID int64
	if err := db.Read().QueryRow(`SELECT id FROM messages WHERE account_id = 'victim-account' AND subject = 'Plain draft'`).Scan(&localID); err != nil {
		t.Fatalf("draft row: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/drafts/"+strconv.FormatInt(localID, 10), nil)
	req.SetPathValue("id", strconv.FormatInt(localID, 10))
	rec = httptest.NewRecorder()
	h.handleGetDraft(rec, ownerRequest(req))
	var draft map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&draft); err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	if html, _ := draft["html_body"].(string); strings.TrimSpace(html) != "" {
		t.Fatalf("draft html_body = %q", html)
	}
	if body, _ := draft["body"].(string); !strings.Contains(body, "Notes for the trip") {
		t.Fatalf("draft body = %q", body)
	}
}

// mimeParts gives the text of each part of a message by its Content-Type.
func mimeParts(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	reader, err := gomail.CreateReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("read MIME: %v", err)
	}
	defer reader.Close()
	parts := map[string]string{}
	for {
		part, err := reader.NextPart()
		if err != nil {
			break
		}
		contentType, _, _ := part.Header.(interface {
			ContentType() (string, map[string]string, error)
		}).ContentType()
		data, _ := io.ReadAll(part.Body)
		parts[contentType] = string(data)
	}
	return parts
}

func TestHandleComposeSendsMarkdownWithItsHTML(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	markdown := "See you at **noon**\nby the [park](https://example.com/park)."
	raw := queuedComposeMIME(t, h, db, url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Lunch"},
		"body": {markdown}, "compose_format": {"markdown"},
		// The HTML field is the server's to make in Markdown mode.
		"html_body": {"<p>Something else</p>"},
	})
	if contentType := mimeContentType(t, raw); contentType != "multipart/alternative" {
		t.Fatalf("Markdown Content-Type = %q", contentType)
	}
	parts := mimeParts(t, raw)
	if got := strings.ReplaceAll(parts["text/plain"], "\r\n", "\n"); !strings.Contains(got, markdown) {
		t.Fatalf("text part = %q, want the Markdown as written", got)
	}
	html := parts["text/html"]
	for _, want := range []string{"<strong>noon</strong>", "<br", `<a href="https://example.com/park"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("HTML part = %q, want %q", html, want)
		}
	}
	if strings.Contains(html, "Something else") {
		t.Fatalf("HTML part = %q took the form's HTML", html)
	}
}

func TestComposeDraftInMarkdownSavesTheTextAlone(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	h.blobStore = store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{
		ID: "victim-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	rec := httptest.NewRecorder()
	h.handleComposeDraft(rec, composeIdentityRequest(t, "/compose/draft", url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Markdown draft"},
		"body": {"Pack **boots**"}, "html_body": {"<p>Pack <b>boots</b></p>"}, "compose_format": {"markdown"},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("draft status = %d body = %q", rec.Code, rec.Body.String())
	}
	var operationMIME []byte
	if err := db.Read().QueryRow(`SELECT mime_data FROM imap_draft_operations WHERE account_id = 'victim-account'`).Scan(&operationMIME); err != nil {
		t.Fatalf("queued draft: %v", err)
	}
	// The draft keeps the Markdown itself, so it reopens as written.
	if contentType := mimeContentType(t, operationMIME); contentType != "text/plain" {
		t.Fatalf("draft Content-Type = %q", contentType)
	}
	if !bytes.Contains(operationMIME, []byte("Pack **boots**")) {
		t.Fatalf("draft MIME = %q, want the Markdown", operationMIME)
	}
}

func TestHandleComposeMarkdownRendersWithoutKeepingAnything(t *testing.T) {
	h, _ := newAccountOwnershipTestHandler(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/compose/markdown", strings.NewReader(url.Values{"body": {"# Agenda\n\n- Lunch on Friday?"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.handleComposeMarkdown(rec, ownerRequest(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body.String())
	}
	var response map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.Contains(response["html"], "<h1>Agenda</h1>") || !strings.Contains(response["html"], "<li>Lunch on Friday?</li>") {
		t.Fatalf("html = %q", response["html"])
	}
}

func TestHandleComposeSendsMarkdownImagesWithTheMessage(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	h.blobStore = store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 32)...)
	id, _, err := h.blobStore.StoreComposeAttachment(t.Context(), "owner", "map.png", bytes.NewReader(png))
	if err != nil {
		t.Fatalf("StoreComposeAttachment() error = %v", err)
	}
	markdown := "The trail starts here:\n![map.png](cid:inline-map@gofer)"
	raw := queuedComposeMIME(t, h, db, url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Trail"},
		"body": {markdown}, "compose_format": {"markdown"},
		"inline_attachment_id": {id}, "inline_attachment_cid": {"inline-map@gofer"},
		"inline_attachment_filename": {"map.png"}, "inline_attachment_content_type": {"image/png"},
		"inline_attachment_size": {strconv.Itoa(len(png))},
	})
	if contentType := mimeContentType(t, raw); contentType != "multipart/related" {
		t.Fatalf("Content-Type = %q, want the image related to the message", contentType)
	}
	parts := mimeParts(t, raw)
	if !strings.Contains(strings.ReplaceAll(parts["text/plain"], "\r\n", "\n"), markdown) {
		t.Fatalf("text part = %q, want the Markdown with its image line", parts["text/plain"])
	}
	if !strings.Contains(parts["text/html"], `<img src="cid:inline-map@gofer" alt="map.png"`) {
		t.Fatalf("HTML part = %q, want the image by its Content-ID", parts["text/html"])
	}
	if parts["image/png"] == "" || !bytes.Contains(raw, []byte("Content-Id: <inline-map@gofer>")) {
		t.Fatalf("message has no image part for inline-map@gofer: %q", raw)
	}
}

func TestComposeDraftInMarkdownKeepsItsImages(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	h.blobStore = store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{
		ID: "victim-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 32)...)
	id, _, err := h.blobStore.StoreComposeAttachment(t.Context(), "owner", "map.png", bytes.NewReader(png))
	if err != nil {
		t.Fatalf("StoreComposeAttachment() error = %v", err)
	}
	rec := httptest.NewRecorder()
	h.handleComposeDraft(rec, composeIdentityRequest(t, "/compose/draft", url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Trail draft"},
		"body": {"Start here: ![map.png](cid:inline-map@gofer)"}, "compose_format": {"markdown"},
		"inline_attachment_id": {id}, "inline_attachment_cid": {"inline-map@gofer"},
		"inline_attachment_filename": {"map.png"}, "inline_attachment_content_type": {"image/png"},
		"inline_attachment_size": {strconv.Itoa(len(png))},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("draft status = %d body = %q", rec.Code, rec.Body.String())
	}
	var operationMIME []byte
	if err := db.Read().QueryRow(`SELECT mime_data FROM imap_draft_operations WHERE account_id = 'victim-account'`).Scan(&operationMIME); err != nil {
		t.Fatalf("queued draft: %v", err)
	}
	// The text and its image, with no HTML: compose reopens it in Markdown.
	parts := mimeParts(t, operationMIME)
	if parts["text/html"] != "" || parts["image/png"] == "" || !bytes.Contains(operationMIME, []byte("Content-Id: <inline-map@gofer>")) {
		t.Fatalf("draft MIME = %q, want the text and the image only", operationMIME)
	}
}
