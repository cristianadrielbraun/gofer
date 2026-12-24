package handler

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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

// newDraftTestHandler is a handler whose account has a Drafts folder to
// save drafts in.
func newDraftTestHandler(t *testing.T) (*Handler, *storage.DB) {
	t.Helper()
	h, db := newAccountOwnershipTestHandler(t)
	h.blobStore = store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{
		ID: "victim-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	return h, db
}

// saveTestDraft saves a draft as compose does and gives its Message-ID.
func saveTestDraft(t *testing.T, h *Handler, form url.Values) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.handleComposeDraft(rec, composeIdentityRequest(t, "/compose/draft", form))
	if rec.Code != http.StatusOK {
		t.Fatalf("draft status = %d body = %q", rec.Code, rec.Body.String())
	}
	var response map[string]string
	_ = json.NewDecoder(rec.Body).Decode(&response)
	return response["draft_id"]
}

// openTestDraft opens the draft with a subject as compose does.
func openTestDraft(t *testing.T, h *Handler, db *storage.DB, subject string) map[string]any {
	t.Helper()
	var localID int64
	if err := db.Read().QueryRow(`SELECT id FROM messages WHERE account_id = 'victim-account' AND subject = ?`, subject).Scan(&localID); err != nil {
		t.Fatalf("draft row %q: %v", subject, err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/drafts/"+strconv.FormatInt(localID, 10), nil)
	req.SetPathValue("id", strconv.FormatInt(localID, 10))
	rec := httptest.NewRecorder()
	h.handleGetDraft(rec, ownerRequest(req))
	var draft map[string]any
	if err := json.NewDecoder(rec.Body).Decode(&draft); err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	return draft
}

func TestComposeDraftInMarkdownKeepsItsHTMLAndReopensInMarkdown(t *testing.T) {
	h, db := newDraftTestHandler(t)
	saveTestDraft(t, h, url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Markdown draft"},
		"body": {"Pack **boots**"}, "html_body": {"<p>Pack <b>boots</b></p>"}, "compose_format": {"markdown"},
	})
	var operationMIME []byte
	if err := db.Read().QueryRow(`SELECT mime_data FROM imap_draft_operations WHERE account_id = 'victim-account'`).Scan(&operationMIME); err != nil {
		t.Fatalf("queued draft: %v", err)
	}
	// The draft is the whole message, as it would be sent: the Markdown as
	// written, and the HTML the server makes of it, not the form's.
	parts := mimeParts(t, operationMIME)
	if !strings.Contains(parts["text/plain"], "Pack **boots**") {
		t.Fatalf("draft text = %q, want the Markdown", parts["text/plain"])
	}
	if !strings.Contains(parts["text/html"], "<strong>boots</strong>") || strings.Contains(parts["text/html"], "<b>boots</b>") {
		t.Fatalf("draft HTML = %q, want the Markdown's", parts["text/html"])
	}
	// It opens in Markdown again; a draft written in HTML opens in HTML.
	if format := openTestDraft(t, h, db, "Markdown draft")["compose_format"]; format != "markdown" {
		t.Fatalf("Markdown draft compose_format = %v", format)
	}
	saveTestDraft(t, h, url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"HTML draft"},
		"body": {"Pack boots"}, "html_body": {"<p>Pack <b>boots</b></p>"}, "compose_format": {"html"},
	})
	if format := openTestDraft(t, h, db, "HTML draft")["compose_format"]; format != "" {
		t.Fatalf("HTML draft compose_format = %v", format)
	}
}

// A Markdown message sent from its saved draft leaves the draft unchanged,
// so the draft is taken out of Drafts once it is sent.
func TestSentMarkdownDraftCountsAsUnchanged(t *testing.T) {
	h, db := newDraftTestHandler(t)
	form := url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Plans"},
		"body": {"**Lunch** on Friday"}, "compose_format": {"markdown"},
	}
	form.Set("draft_id", saveTestDraft(t, h, form))
	rec := httptest.NewRecorder()
	h.handleCompose(rec, composeIdentityRequest(t, "/compose", form))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send status = %d body = %q", rec.Code, rec.Body.String())
	}
	var response map[string]string
	_ = json.NewDecoder(rec.Body).Decode(&response)
	send, err := db.GetOutgoingSend(t.Context(), response["send_id"])
	if err != nil {
		t.Fatalf("GetOutgoingSend() error = %v", err)
	}
	if send.MessageID <= 0 {
		t.Fatalf("send has no draft: %#v", send)
	}
	if !h.deliveredSnapshotMatchesDraft(t.Context(), send) {
		t.Fatal("the sent Markdown message doesn't match its draft, which would stay in Drafts")
	}
}

// A plain-text draft read back from the server has CRLF line breaks, as MIME
// carries text, while the compose form sends the same text with LF. Sent
// unchanged, it still counts as unchanged and leaves Drafts.
func TestSentPlainTextDraftIgnoresLineBreakStyle(t *testing.T) {
	h, db := newDraftTestHandler(t)
	form := url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Plans"},
		"body": {"Lunch on Friday?\nI'll book a table.\nSee you there"}, "compose_format": {"plain"},
	}
	form.Set("draft_id", saveTestDraft(t, h, form))
	id, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", form.Get("draft_id"))
	if err != nil || id <= 0 {
		t.Fatalf("draft id = %d, %v", id, err)
	}
	var textPath string
	if err := db.Read().QueryRow(`SELECT COALESCE(body_text_path, '') FROM messages WHERE id = ?`, id).Scan(&textPath); err != nil || textPath == "" {
		t.Fatalf("draft text path = %q, %v", textPath, err)
	}
	storeDraftText := func(text string) {
		t.Helper()
		if err := os.WriteFile(textPath, []byte(text), 0o600); err != nil {
			t.Fatalf("store draft text: %v", err)
		}
	}
	storeDraftText("Lunch on Friday?\r\nI'll book a table.\r\nSee you there")

	rec := httptest.NewRecorder()
	h.handleCompose(rec, composeIdentityRequest(t, "/compose", form))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send status = %d body = %q", rec.Code, rec.Body.String())
	}
	var response map[string]string
	_ = json.NewDecoder(rec.Body).Decode(&response)
	send, err := db.GetOutgoingSend(t.Context(), response["send_id"])
	if err != nil {
		t.Fatalf("GetOutgoingSend() error = %v", err)
	}
	if !h.deliveredSnapshotMatchesDraft(t.Context(), send) {
		t.Fatal("the sent message doesn't match its draft by line breaks alone, so the draft would stay in Drafts")
	}

	// A change to the words still counts.
	storeDraftText("Lunch on Friday?\r\nI'll book a table.\r\nSee you at noon")
	if h.deliveredSnapshotMatchesDraft(t.Context(), send) {
		t.Fatal("a draft edited during delivery counts as unchanged")
	}
}

// A scheduled Markdown message is sent as Markdown is: its HTML made of
// its text, not the text alone.
func TestScheduledMarkdownIsSentWithItsHTML(t *testing.T) {
	h, db := newDraftTestHandler(t)
	tomorrow := time.Now().UTC().Add(24 * time.Hour).Truncate(5 * time.Minute)
	rec := httptest.NewRecorder()
	h.handleComposeSchedule(rec, composeIdentityRequest(t, "/compose/schedule", url.Values{
		"account_id": {"victim-account"}, "to": {"recipient@example.com"}, "subject": {"Later"},
		"body": {"**Lunch** on Friday"}, "compose_format": {"markdown"},
		"schedule_timezone": {"UTC"}, "schedule_date": {tomorrow.Format("2006-01-02")}, "schedule_hour": {strconv.Itoa(tomorrow.Hour())}, "schedule_minute": {strconv.Itoa(tomorrow.Minute())},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("schedule status = %d body = %q", rec.Code, rec.Body.String())
	}
	var localID int64
	if err := db.Read().QueryRow(`SELECT id FROM messages WHERE account_id = 'victim-account' AND subject = 'Later'`).Scan(&localID); err != nil {
		t.Fatalf("draft row: %v", err)
	}
	queued, err := db.OutgoingSendForMessageInternal(t.Context(), localID)
	if err != nil || queued == nil {
		t.Fatalf("queued = %v, %v", queued, err)
	}
	parts := mimeParts(t, queued.MIMEData)
	if !strings.Contains(parts["text/html"], "<strong>Lunch</strong>") {
		t.Fatalf("scheduled HTML = %q, want the Markdown's", parts["text/html"])
	}
	if !strings.Contains(strings.ReplaceAll(parts["text/plain"], "\r\n", "\n"), "**Lunch** on Friday") {
		t.Fatalf("scheduled text = %q, want the Markdown as written", parts["text/plain"])
	}
}

func TestComposeDraftFormat(t *testing.T) {
	html, err := composeMarkdownHTML("Pack **boots**")
	if err != nil {
		t.Fatalf("composeMarkdownHTML() error = %v", err)
	}
	for _, tc := range []struct {
		name, text, html, want string
	}{
		{"the HTML its text makes", "Pack **boots**", html, "markdown"},
		{"sent in <html><body>", "Pack **boots**", "<html><body>" + html + "</body></html>", "markdown"},
		{"other HTML", "Pack **boots**", "<p>Pack <b>boots</b></p>", ""},
		{"text alone", "Pack **boots**", "", ""},
		{"HTML alone", "", html, ""},
	} {
		if got := composeDraftFormat(tc.text, tc.html); got != tc.want {
			t.Errorf("%s: composeDraftFormat() = %q, want %q", tc.name, got, tc.want)
		}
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
	// The text, its HTML showing the image by its Content-ID, and the image.
	parts := mimeParts(t, operationMIME)
	if !strings.Contains(parts["text/html"], `<img src="cid:inline-map@gofer"`) || parts["image/png"] == "" || !bytes.Contains(operationMIME, []byte("Content-Id: <inline-map@gofer>")) {
		t.Fatalf("draft MIME = %q, want the text, its HTML and the image", operationMIME)
	}
}

// Send uses the form, which can be ahead of the last autosave.
func TestDeliveredDraftAfterLastSave(t *testing.T) {
	for _, change := range []string{"none", "body", "subject", "to", "cc", "first recipient", "attachment", "reopened"} {
		t.Run(change, func(t *testing.T) {
			h, db := newDraftTestHandler(t)
			form := url.Values{"account_id": {"victim-account"}, "to": {"alex@example.com"}, "subject": {"Friday"}, "body": {"Lunch?"}, "compose_format": {"plain"}}
			if change == "first recipient" {
				form.Del("to")
			}
			form.Set("draft_id", saveTestDraft(t, h, form))
			switch change {
			case "body":
				form.Set("body", "Lunch at noon?")
			case "subject":
				form.Set("subject", "Friday at noon")
			case "to":
				form.Set("to", "alex@example.com, sam@example.com")
			case "cc":
				form.Set("cc", "sam@example.com")
			case "first recipient":
				form.Set("to", "alex@example.com")
			case "attachment":
				id, _, err := h.blobStore.StoreComposeAttachment(t.Context(), "owner", "menu.txt", strings.NewReader("Soup"))
				if err != nil {
					t.Fatal(err)
				}
				form.Set("attachment_id", id)
				form.Set("attachment_filename", "menu.txt")
			case "reopened":
				form.Set("body", "Lunch at noon?")
				saveTestDraft(t, h, form)
				reopened := openTestDraft(t, h, db, "Friday")
				if version, _ := reopened["draft_version"].(string); version != "" {
					form.Set("draft_version", version)
				}
				form.Set("body", "Lunch at one?")
			}
			send, snapshot := queuedComposeSend(t, h, db, form)
			if send.MessageID <= 0 || snapshot.TextBody != form.Get("body") || (len(snapshot.Attachments) == 1) != (change == "attachment") {
				t.Fatal("the queued message did not keep the form")
			}
			h.cleanupDeliveredDraft(t.Context(), send)
			if info, err := db.GetDraftProviderInfoInternal(t.Context(), send.AccountID, send.DraftID); err != nil || info != nil {
				t.Fatalf("delivered draft still present: %+v, %v", info, err)
			}
			var kind string
			if err := db.Read().QueryRow("SELECT kind FROM imap_draft_operations WHERE account_id=? AND draft_key=?", send.AccountID, send.DraftID).Scan(&kind); err != nil || kind != "delete" {
				t.Fatalf("remote draft operation = %q, %v", kind, err)
			}
		})
	}
}

func TestDeliveryKeepsAnotherDraftSave(t *testing.T) {
	for _, when := range []string{"before send", "same before send", "without version", "during send", "same as sent", "changed file"} {
		t.Run(when, func(t *testing.T) {
			h, db := newDraftTestHandler(t)
			ctx := t.Context()
			form := url.Values{"account_id": {"victim-account"}, "to": {"alex@example.com"}, "subject": {"Friday"}, "body": {"Lunch?"}, "compose_format": {"plain"}}
			form.Set("draft_id", saveTestDraft(t, h, form))
			if when != "without version" {
				version, _ := openTestDraft(t, h, db, "Friday")["draft_version"].(string)
				form.Set("draft_version", version)
			}
			other := url.Values{"account_id": {"victim-account"}, "draft_id": {form.Get("draft_id")}, "to": {"alex@example.com"}, "subject": {"Friday"}, "body": {"Dinner?"}, "compose_format": {"plain"}}
			form.Set("body", "Lunch at noon?")
			if when == "same before send" || when == "same as sent" {
				other.Set("body", form.Get("body"))
			}
			if when == "before send" || when == "same before send" || when == "without version" {
				saveTestDraft(t, h, other)
			}
			send, _ := queuedComposeSend(t, h, db, form)
			claimed, err := db.ClaimDueOutgoingSends(ctx, time.Now().Add(time.Minute), 1)
			if err != nil || len(claimed) != 1 || claimed[0].ID != send.ID {
				t.Fatalf("claim send: %v", err)
			}
			switch when {
			case "during send", "same as sent":
				saveTestDraft(t, h, other)
			case "changed file":
				var path string
				if err := db.Read().QueryRow("SELECT body_text_path FROM messages WHERE id=?", send.MessageID).Scan(&path); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(other.Get("body")), 0600); err != nil {
					t.Fatal(err)
				}
			}
			h.cleanupDeliveredDraft(ctx, claimed[0])
			current, err := h.outgoingMessageFromDraft(ctx, send.MessageID)
			if err != nil || current.TextBody != other.Get("body") {
				t.Fatalf("the other edit was lost: %v", err)
			}
			var kind string
			if err := db.Read().QueryRow("SELECT kind FROM imap_draft_operations WHERE account_id=? AND draft_key=?", send.AccountID, send.DraftID).Scan(&kind); err != nil || kind != "upsert" {
				t.Fatalf("remote draft operation = %q, %v", kind, err)
			}
		})
	}
}

func TestDraftCleanupAfterConfirmedRetry(t *testing.T) {
	for _, status := range []string{storage.OutgoingSendFailed, storage.OutgoingSendAmbiguous} {
		t.Run(status, func(t *testing.T) {
			h, db := newDraftTestHandler(t)
			ctx := t.Context()
			form := url.Values{"account_id": {"victim-account"}, "to": {"alex@example.com"}, "subject": {"Friday"}, "body": {"Lunch?"}, "compose_format": {"plain"}}
			form.Set("draft_id", saveTestDraft(t, h, form))
			form.Set("body", "Lunch at noon?")
			send, _ := queuedComposeSend(t, h, db, form)
			claimed, err := db.ClaimDueOutgoingSends(ctx, time.Now().Add(time.Minute), 1)
			if err != nil || len(claimed) != 1 {
				t.Fatalf("claim send: %v", err)
			}
			h.finishOutgoingSend(claimed[0], status, nil)
			// Even a late cleanup for this attempt must keep the draft.
			h.cleanupDeliveredDraft(ctx, claimed[0])
			if draft, err := h.outgoingMessageFromDraft(ctx, send.MessageID); err != nil || draft.TextBody != "Lunch?" {
				t.Fatalf("unconfirmed delivery changed the saved draft: %v", err)
			}
			retry, err := db.RetryOutgoingSend(ctx, "owner", send.ID, true)
			if err != nil || !bytes.Equal(retry.MessageJSON, send.MessageJSON) {
				t.Fatalf("retry changed the snapshot: %v", err)
			}
			h.cleanupDeliveredDraft(ctx, retry)
			if info, err := db.GetDraftProviderInfoInternal(ctx, send.AccountID, send.DraftID); err != nil || info != nil {
				t.Fatalf("draft left after successful retry: %+v, %v", info, err)
			}
		})
	}
}
