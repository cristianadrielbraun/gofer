package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The reading pane is drawn before the body of a message is downloaded, and
// Gmail names its files only with the body. The first opening has to show them,
// in a conversation and alone.
func TestFirstOpeningShowsTheAttachments(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	if _, err := db.Write().Exec(`
		INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('owner-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox');
		INSERT INTO messages (id, account_id, thread_id, subject, from_email, snippet, date_received) VALUES
			(201, 'victim-account', 'lunch', 'Lunch on Friday?', 'pia@example.test', 'Shall we?', '2024-05-02 09:00:00'),
			(202, 'victim-account', 'lunch', 'Re: Lunch on Friday?', 'owner@example.com', 'Sounds good', '2024-05-02 10:00:00');
		INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (201, 'owner-inbox', 1), (202, 'owner-inbox', 2);`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	get := func(path string, as func(*http.Request) *http.Request) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, as(httptest.NewRequest(http.MethodGet, path, nil)))
		return rec
	}
	const asks = `hx-get="/email/202/attachments"`

	for _, page := range []string{"/email/202", "/email/202?single=1"} {
		if body := get(page, ownerRequest).Body.String(); strings.Count(body, asks) != 1 || strings.Contains(body, "menu.pdf") {
			t.Fatalf("%s before the body is here: want one list that asks for its files", page)
		}
	}
	// Downloading the body stores the files with it.
	if err := db.UpdateMessageBodyInternal(t.Context(), 202, "body.txt", "", "raw.eml", "Sounds good", 1); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertAttachmentsInternal(t.Context(), 202, []storage.AttachmentRow{
		{Filename: "menu.pdf", ContentType: "application/pdf", SizeBytes: 2048},
		{Filename: "sun.png", ContentType: "image/png", ContentID: "sun", Inline: true},
	}); err != nil {
		t.Fatal(err)
	}
	list := get("/email/202/attachments", ownerRequest)
	if body := list.Body.String(); list.Code != http.StatusOK || !strings.Contains(body, "menu.pdf") || !strings.Contains(body, "/download") || strings.Contains(body, "sun.png") {
		t.Fatalf("files = %d %q, want the attached one only", list.Code, body)
	}
	for _, page := range []string{"/email/202", "/email/202?single=1"} {
		if body := get(page, ownerRequest).Body.String(); strings.Count(body, "menu.pdf") != 1 || strings.Contains(body, asks) {
			t.Fatalf("%s opened again: want the file in the page and nothing more to ask", page)
		}
	}
	// The other message of the conversation still has its own to ask for.
	if body := get("/email/202", ownerRequest).Body.String(); !strings.Contains(body, `hx-get="/email/201/attachments"`) {
		t.Fatal("the unopened message of the conversation doesn't ask for its files")
	}

	for _, path := range []string{"/email/202/attachments", "/email/999/attachments", "/email/x/attachments"} {
		if rec := get(path, attackerRequest); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "menu") {
			t.Fatalf("%s for someone else = %d %q, want not found", path, rec.Code, rec.Body.String())
		}
	}
}

// Without private storage the body is shown before its files are stored, and the
// list asks only once.
func TestAttachmentsWaitForABodyStillBeingStored(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	if _, err := db.Write().Exec(`
		INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('owner-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox');
		INSERT INTO messages (id, account_id, thread_id, subject, from_email, date_received) VALUES (202, 'victim-account', 'lunch', 'Lunch', 'pia@example.test', '2024-05-02 10:00:00');
		INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (202, 'owner-inbox', 2);`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	get := func(ctx context.Context) string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, ownerRequest(httptest.NewRequestWithContext(ctx, http.MethodGet, "/email/202/attachments", nil)))
		return rec.Body.String()
	}

	// Another download of the same body keeps this one from being stored.
	other := make(chan struct{})
	h.bodyFetches[202] = other
	h.persistParsedBodyAsync(202, "victim-account", &fetchedBody{ParsedMessage: &message.ParsedMessage{
		TextBody:    "Sounds good",
		Attachments: []message.AttachmentMeta{{Filename: "menu.pdf", ContentType: "application/pdf", Size: 4}},
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if body := get(ctx); strings.Contains(body, "menu.pdf") {
		t.Fatal("the file is listed before it is stored")
	}
	answer := make(chan string, 1)
	go func() { answer <- get(t.Context()) }()
	select {
	case body := <-answer:
		t.Fatalf("answered %q before the files were stored", body)
	case <-time.After(200 * time.Millisecond):
	}
	h.bodyFetchMu.Lock()
	delete(h.bodyFetches, 202)
	h.bodyFetchMu.Unlock()
	close(other)
	if body := <-answer; !strings.Contains(body, "menu.pdf") {
		t.Fatalf("files = %q, want the one just stored", body)
	}
}

func TestMCPMailToolsFollowTheAttachmentFlag(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Name: "Client", Scopes: []string{MCPScopeMailRead}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	for _, want := range []bool{false, true} {
		if want {
			// The check is for mail that hasn't been opened.
			if _, err := db.Write().Exec(`UPDATE messages SET body_text_path = '' WHERE account_id = 'victim-account'`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Write().Exec(`UPDATE message_folder_state SET remote_message_id = 'm1' WHERE folder_id = 'own-inbox'`); err != nil {
				t.Fatal(err)
			}
			if err := db.SaveAttachmentCheck(t.Context(), "victim-account", []string{"m1"}, "done"); err != nil {
				t.Fatal(err)
			}
		}
		for tool, args := range map[string]map[string]any{
			"list_messages":   {"folder_id": "own-inbox"},
			"search_messages": {"subject": "Hello"},
		} {
			page, result := mcpCall[mcpMessagePage](t, session, tool, args)
			if result.IsError || len(page.Messages) != 1 || page.Messages[0].HasAttachments != want {
				t.Fatalf("%s = %+v %s, want has_attachments %v", tool, page, mcpResultText(result), want)
			}
			args["has_attachments"] = true
			page, result = mcpCall[mcpMessagePage](t, session, tool, args)
			if result.IsError || (len(page.Messages) == 1) != want {
				t.Fatalf("%s with attachments = %+v %s, want found %v", tool, page, mcpResultText(result), want)
			}
		}
	}
}
