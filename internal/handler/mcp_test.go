package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return http.DefaultTransport.RoundTrip(r)
}

// mcpTestServer serves the MCP server of a handler with the owner's
// account, its folders and one message.
func mcpTestServer(t *testing.T) (*Handler, *storage.DB, *httptest.Server) {
	t.Helper()
	h, db := newAccountOwnershipTestHandler(t)
	// Set before any mail is saved: half a second after that, storage tells
	// the handler whose contacts changed, on a goroutine that reads syncer.
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	h.auth = auth.NewManager(&auth.Config{Enabled: true, BaseURL: "https://gofer.example"}, db)
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "own-inbox", AccountID: "victim-account", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "support-inbox", AccountID: "victim-account", RemoteID: "Shared Folders/support@example.com/INBOX", Name: "INBOX", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "inbox"},
		{ID: "attacker-inbox", AccountID: "attacker-account", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	for _, m := range []storage.DraftMessageInput{
		{AccountID: "victim-account", FolderID: "own-inbox", InternetMessageID: "<hello@example.com>", FromName: "Customer", FromEmail: "customer@example.net", Subject: "Hello there", Snippet: "Can you help?"},
		{AccountID: "attacker-account", FolderID: "attacker-inbox", InternetMessageID: "<secret@example.com>", FromEmail: "x@example.net", Subject: "Not yours", Snippet: "private"},
	} {
		if _, err := db.SaveDraftMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	mcpSaveTestBodies(t, db)
	// Every route, as Gofer serves them, so a clash shows here.
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	h.SetMCPDispatch(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return h, db, srv
}

// mcpSaveTestBodies gives each test message without a body its preview as
// a saved text body, as if it had been downloaded: there's no mail server
// to download it from.
func mcpSaveTestBodies(t *testing.T, db *storage.DB) {
	t.Helper()
	rows, err := db.Read().QueryContext(t.Context(), `SELECT id, COALESCE(snippet, '') FROM messages WHERE COALESCE(body_text_path, '') = '' AND COALESCE(body_html_path, '') = ''`)
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[int64]string{}
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			t.Fatal(err)
		}
		bodies[id] = text
	}
	rows.Close()
	dir := t.TempDir()
	for id, text := range bodies {
		path := filepath.Join(dir, fmt.Sprintf("%d.txt", id))
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().ExecContext(t.Context(), `UPDATE messages SET body_text_path = ? WHERE id = ?`, path, id); err != nil {
			t.Fatal(err)
		}
	}
}

func mcpConnect(t *testing.T, srv *httptest.Server, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearerTransport{token}, Timeout: 10 * time.Second},
		MaxRetries: -1, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func mcpCall[T any](t *testing.T, session *mcp.ClientSession, tool string, args map[string]any) (T, *mcp.CallToolResult) {
	t.Helper()
	var out T
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if !result.IsError && result.StructuredContent != nil {
		raw, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s output: %v", tool, err)
		}
	}
	return out, result
}

func mcpResultText(r *mcp.CallToolResult) string {
	var parts []string
	for _, c := range r.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, " ")
}

func TestMCPNeedsAValidToken(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	for _, token := range []string{"", "gofer_mcp_unknown"} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("token %q: status %d, want 401", token, resp.StatusCode)
		}
	}
	// A revoked token stops working.
	tok, secret, _ := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeMailRead}})
	_ = db.RevokeMCPToken(t.Context(), "owner", tok.ID, nil)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	if _, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", HTTPClient: &http.Client{Transport: bearerTransport{secret}}, MaxRetries: -1, DisableStandaloneSSE: true}, nil); err == nil {
		t.Fatal("a revoked token connected")
	}
}

func TestMCPToolsNeedTheirScope(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeSettings}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	_, result := mcpCall[mcpListAccountsOut](t, session, "list_accounts", nil)
	if !result.IsError || !strings.Contains(mcpResultText(result), MCPScopeMailRead) {
		t.Fatalf("list_accounts without mail.read = %+v", result)
	}
}

func TestMCPReadToolsSeeOnlyTheTokensUser(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Name: "Claude", Scopes: []string{MCPScopeMailRead}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)

	tools, err := session.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) < 6 {
		t.Fatalf("tools = %+v, %v", tools, err)
	}

	accounts, _ := mcpCall[mcpListAccountsOut](t, session, "list_accounts", nil)
	if len(accounts.Accounts) != 1 || accounts.Accounts[0].ID != "victim-account" {
		t.Fatalf("accounts = %+v", accounts)
	}
	if got := accounts.Accounts[0].SharedMailboxes; len(got) != 1 || got[0] != "support@example.com" {
		t.Fatalf("shared mailboxes = %v", got)
	}

	folders, _ := mcpCall[mcpListFoldersOut](t, session, "list_folders", nil)
	var shared *mcpFolder
	for i, f := range folders.Folders {
		if f.AccountID != "victim-account" {
			t.Fatalf("folder of another user: %+v", f)
		}
		if f.ID == "support-inbox" {
			shared = &folders.Folders[i]
		}
	}
	if shared == nil || shared.Role != "inbox" || shared.SharedMailbox != "support@example.com" || shared.Path != "support@example.com/Inbox" {
		t.Fatalf("shared folder = %+v", shared)
	}
	if _, r := mcpCall[mcpListFoldersOut](t, session, "list_folders", map[string]any{"account_id": "attacker-account"}); !r.IsError {
		t.Fatal("listed another user's account folders")
	}

	page, _ := mcpCall[mcpMessagePage](t, session, "list_messages", map[string]any{"folder_id": "own-inbox"})
	if len(page.Messages) != 1 || page.Messages[0].Subject != "Hello there" {
		t.Fatalf("messages = %+v", page)
	}
	// A client compares dates, so it gets a timestamp, not the web app's words.
	if _, err := time.Parse(time.RFC3339, page.Messages[0].Date); err != nil {
		t.Fatalf("date %q is not RFC 3339: %v", page.Messages[0].Date, err)
	}
	if other, r := mcpCall[mcpMessagePage](t, session, "list_messages", map[string]any{"folder_id": "attacker-inbox"}); !r.IsError && len(other.Messages) != 0 {
		t.Fatalf("listed another user's messages: %+v", other)
	}

	found, _ := mcpCall[mcpMessagePage](t, session, "search_messages", map[string]any{"subject": "Hello"})
	if len(found.Messages) != 1 {
		t.Fatalf("search = %+v", found)
	}
	if none, _ := mcpCall[mcpMessagePage](t, session, "search_messages", map[string]any{"subject": "Not yours"}); len(none.Messages) != 0 {
		t.Fatalf("search found another user's message: %+v", none)
	}

	msg, r := mcpCall[mcpMessage](t, session, "read_message", map[string]any{"message_id": page.Messages[0].ID})
	if r.IsError || msg.Subject != "Hello there" || msg.From.Email != "customer@example.net" {
		t.Fatalf("read = %+v %s", msg, mcpResultText(r))
	}
	attackerID, _ := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "attacker-account", "<secret@example.com>")
	if _, r := mcpCall[mcpMessage](t, session, "read_message", map[string]any{"message_id": attackerID}); !r.IsError {
		t.Fatal("read another user's message")
	}
}

// A message row says which mailing list the message came from, so a client
// can set newsletters apart, and which conversation it is in, the same in
// Sent as in the inbox, so a client can tell a reply to something the user
// wrote. Personal mail has no list.
func TestMCPMessageRowsCarryTheListAndConversationIDs(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "own-sent", AccountID: "victim-account", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.UpsertSyncMessages(ctx, []storage.SyncMessage{
		{AccountID: "victim-account", FolderID: "own-inbox", RemoteUID: 10, MessageID: "<picnic-1@example.com>", Subject: "Picnic on Saturday?", FromEmail: "sam@example.com", DateSent: now.Add(-2 * time.Hour)},
		{AccountID: "victim-account", FolderID: "own-sent", RemoteUID: 1, MessageID: "<picnic-2@example.com>", InReplyTo: "<picnic-1@example.com>", References: "<picnic-1@example.com>", Subject: "Re: Picnic on Saturday?", FromEmail: "owner@example.com", DateSent: now.Add(-time.Hour)},
		{AccountID: "victim-account", FolderID: "own-inbox", RemoteUID: 11, MessageID: "<news-1@lists.example.org>", Subject: "Garden club news", FromEmail: "news@lists.example.org", DateSent: now, ListID: "<garden.lists.example.org>"},
	}); err != nil {
		t.Fatal(err)
	}
	mcpSaveTestBodies(t, db)
	_, secret, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Name: "Claude", Scopes: []string{MCPScopeMailRead}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)

	rows := map[string]mcpMessageSummary{}
	for _, folder := range []string{"own-inbox", "own-sent"} {
		page, r := mcpCall[mcpMessagePage](t, session, "list_messages", map[string]any{"folder_id": folder})
		if r.IsError {
			t.Fatalf("list_messages %s: %s", folder, mcpResultText(r))
		}
		for _, m := range page.Messages {
			rows[folder+"|"+m.Subject] = m
		}
	}
	question, reply, news := rows["own-inbox|Picnic on Saturday?"], rows["own-sent|Re: Picnic on Saturday?"], rows["own-inbox|Garden club news"]
	if question.ID == "" || reply.ID == "" || news.ID == "" {
		t.Fatalf("rows = %+v", rows)
	}
	if question.ThreadID == "" || question.ThreadID != reply.ThreadID {
		t.Fatalf("conversation of the question %q and of the reply in Sent %q, want the same", question.ThreadID, reply.ThreadID)
	}
	if news.ThreadID == "" || news.ThreadID == question.ThreadID {
		t.Fatalf("conversation of an unrelated message = %q, the question's = %q", news.ThreadID, question.ThreadID)
	}
	if news.ListID != "<garden.lists.example.org>" {
		t.Fatalf("list of the newsletter row = %q", news.ListID)
	}
	if question.ListID != "" || reply.ListID != "" {
		t.Fatalf("personal mail with a list: %q, %q", question.ListID, reply.ListID)
	}

	found, _ := mcpCall[mcpMessagePage](t, session, "search_messages", map[string]any{"subject": "Garden club"})
	if len(found.Messages) != 1 || found.Messages[0].ListID != "<garden.lists.example.org>" {
		t.Fatalf("search = %+v", found)
	}
	for _, want := range []mcpMessageSummary{news, question} {
		msg, r := mcpCall[mcpMessage](t, session, "read_message", map[string]any{"message_id": want.ID})
		if r.IsError || msg.ListID != want.ListID || msg.ThreadID != want.ThreadID {
			t.Fatalf("read %s = list %q, conversation %q; want %q, %q %s", want.Subject, msg.ListID, msg.ThreadID, want.ListID, want.ThreadID, mcpResultText(r))
		}
	}
}

// mcpOwnerSession signs the owner in, as a session cookie. A verified one
// verified it's them just now; otherwise the last verification is too old.
func mcpOwnerSession(t *testing.T, h *Handler, verified bool) *http.Cookie {
	t.Helper()
	session, err := h.auth.CreateAuthenticatedSession(t.Context(), "owner", "Browser", auth.AuthenticationMethodPassword, auth.AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	stepUp := time.Now().UTC().Add(-time.Hour)
	if verified {
		stepUp = time.Now().UTC()
	}
	if _, err := h.auth.DB().Write().ExecContext(t.Context(), `UPDATE sessions SET step_up_at = ?, step_up_method = ? WHERE id = ?`, stepUp, string(auth.AuthenticationMethodPassword), session.ID); err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: "gofer_session", Value: session.Token}
}

// Making a token in Settings takes a recent verification. Without one the
// panel asks for it instead of offering the form, and nothing is made; a
// token asked for without an expiry lasts 90 days.
func TestMCPSettingsTokenNeedsRecentVerification(t *testing.T) {
	h, db, _ := mcpTestServer(t)
	create := func(session *http.Cookie, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/settings/mcp/tokens", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(session)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner"}))
		rec := httptest.NewRecorder()
		h.handleCreateMCPToken(rec, req)
		return rec
	}
	form := url.Values{"name": {"Laptop"}, "scope": {MCPScopeMailRead}}

	rec := create(mcpOwnerSession(t, h, false), form)
	if strings.Contains(rec.Body.String(), "data-mcp-created-token") || strings.Contains(rec.Body.String(), "data-mcp-create") ||
		!strings.Contains(rec.Body.String(), `href="/settings/security?return_to=%2Fsettings%2Fadvanced"`) {
		t.Fatalf("token made without a recent verification:\n%s", rec.Body.String())
	}
	if tokens, _ := db.ListMCPTokens(t.Context(), "owner"); len(tokens) != 0 {
		t.Fatalf("tokens = %+v", tokens)
	}

	rec = create(mcpOwnerSession(t, h, true), form)
	if !strings.Contains(rec.Body.String(), "data-mcp-created-token") {
		t.Fatalf("token not made after verifying:\n%s", rec.Body.String())
	}
	tokens, err := db.ListMCPTokens(t.Context(), "owner")
	if err != nil || len(tokens) != 1 || tokens[0].ExpiresAt == nil {
		t.Fatalf("tokens = %+v, %v", tokens, err)
	}
	if days := time.Until(*tokens[0].ExpiresAt).Hours() / 24; days < 89 || days > 90 {
		t.Fatalf("a token asked for without an expiry lasts %.1f days", days)
	}
}

// AI access makes tokens in a dialog like the one for service accounts:
// the lifetime is one of its choices, a mistake opens the dialog again with
// what was chosen, the new token shows once in its own dialog, and the list
// tells tokens apart by their last characters. Revoking asks in a dialog
// that sends the page's proof, not in the browser's confirm box.
func TestMCPSettingsTokenDialogs(t *testing.T) {
	h, db, _ := mcpTestServer(t)
	session := mcpOwnerSession(t, h, true)
	post := func(form url.Values) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/settings/mcp/tokens", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(session)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner"}))
		rec := httptest.NewRecorder()
		h.handleCreateMCPToken(rec, req)
		return rec.Body.String()
	}
	mailbox := mcpOwnMailboxKey("victim-account")
	opened := regexp.MustCompile(`id="mcp-create-dialog"[^>]*data-templ-default-open`)

	// No name: the dialog opens again, keeping the lifetime, what it may do
	// and the one mailbox ticked, instead of falling back to all of them.
	body := post(url.Values{"name": {" "}, "lifetime": {"365"}, "scope": {MCPScopeMailSend}, "mailbox_choice": {"1"}, "mailbox": {mailbox}})
	// checked reports whether the input with attr is ticked.
	checked := func(body, attr string) bool {
		t.Helper()
		tag := regexp.MustCompile(`<input[^>]*` + regexp.QuoteMeta(attr) + `[^>]*>`).FindString(body)
		if tag == "" {
			t.Fatalf("no input with %s", attr)
		}
		// Tailwind's "checked:" classes aren't the attribute.
		return regexp.MustCompile(`\schecked[\s/>]`).MatchString(tag)
	}
	for what, ok := range map[string]bool{
		"the dialog is open":             opened.MatchString(body),
		"it says what to fix":            strings.Contains(body, "data-mcp-create-error"),
		"1 year is chosen":               checked(body, `id="mcp-token-lifetime-365"`) && !checked(body, `id="mcp-token-lifetime-90"`),
		"sending is ticked, not reading": checked(body, `value="`+MCPScopeMailSend+`"`) && !checked(body, `value="`+MCPScopeMailRead+`"`),
		"only the one mailbox is ticked": checked(body, `value="`+mailbox+`"`) && !checked(body, `name="mailbox_all"`),
		"the mailboxes can be changed":   !mcpInputDisabled(t, body, `value="`+mailbox+`"`),
	} {
		if !ok {
			t.Errorf("after a mistake, %s is false", what)
		}
	}
	if tokens, _ := db.ListMCPTokens(t.Context(), "owner"); len(tokens) != 0 {
		t.Fatalf("tokens = %+v", tokens)
	}

	body = post(url.Values{"name": {"Laptop"}, "lifetime": {"never"}, "scope": {MCPScopeMailRead}})
	raw := regexp.MustCompile(storage.MCPTokenPrefix + `[A-Za-z0-9_-]+`).FindString(body)
	tokens, err := db.ListMCPTokens(t.Context(), "owner")
	if err != nil || len(tokens) != 1 || tokens[0].ExpiresAt != nil || raw == "" {
		t.Fatalf("tokens = %+v, %v; token shown %q", tokens, err, raw)
	}
	if opened.MatchString(body) || !strings.Contains(body, `id="mcp-created-dialog"`) || !strings.Contains(body, "data-mcp-created-token") ||
		!strings.Contains(body, "…"+raw[len(raw)-4:]) || tokens[0].Hint != raw[len(raw)-4:] {
		t.Fatalf("panel after making a token:\n%s", body)
	}
	// The token shows only this once. (The session middleware fills in the
	// revoke forms' proof and refuses a revoke without it, see csrf_test.)
	req := httptest.NewRequest(http.MethodGet, "/api/settings/mcp", nil)
	req.AddCookie(session)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner"}))
	rec := httptest.NewRecorder()
	h.handleMCPSettingsPanel(rec, req)
	panel := rec.Body.String()
	if strings.Contains(panel, raw) || strings.Contains(panel, "mcp-created-dialog") ||
		strings.Contains(panel, "hx-confirm") ||
		!strings.Contains(panel, `id="mcp-token-revoke-`+tokens[0].ID+`"`) ||
		!regexp.MustCompile(`hx-post="/api/settings/mcp/tokens/`+tokens[0].ID+`/revoke"[^>]*>\s*<input type="hidden" name="_csrf"`).MatchString(panel) {
		t.Fatalf("panel later:\n%s", panel)
	}
	// A new token starts with every mailbox, and the mailboxes under it are
	// off until that is unticked (mcp-mailboxes.js turns them on).
	if !mcpInputDisabled(t, panel, `value="`+mailbox+`"`) || mcpInputDisabled(t, panel, `name="mailbox_all"`) {
		t.Fatal("a mailbox can be ticked while all of them are")
	}
}

// mcpInputDisabled reports whether the input with attr is turned off.
func mcpInputDisabled(t *testing.T, body, attr string) bool {
	t.Helper()
	tag := regexp.MustCompile(`<input[^>]*` + regexp.QuoteMeta(attr) + `[^>]*>`).FindString(body)
	if tag == "" {
		t.Fatalf("no input with %s", attr)
	}
	return regexp.MustCompile(`\sdisabled[\s/>]`).MatchString(tag)
}

// mcpAccessEvents counts the owner's AI access events in sign-in activity,
// each of which must name what happened and the device, and nothing else.
func mcpAccessEvents(t *testing.T, h *Handler) map[auth.AuthEventType]int {
	t.Helper()
	rows, err := h.auth.DB().Read().QueryContext(t.Context(), `
		SELECT event_type, success, reason, user_agent, metadata_json FROM auth_events
		WHERE subject_user_id = 'owner' AND actor_user_id = 'owner' AND event_type LIKE 'ai_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[auth.AuthEventType]int{}
	for rows.Next() {
		var kind auth.AuthEventType
		var success bool
		var reason, userAgent, metadata string
		if err := rows.Scan(&kind, &success, &reason, &userAgent, &metadata); err != nil {
			t.Fatal(err)
		}
		if !success || reason != string(auth.AuthEventReasonUserAction) || userAgent == "" || metadata != "{}" {
			t.Fatalf("%s event: success %v, reason %q, device %q, details %s", kind, success, reason, userAgent, metadata)
		}
		out[kind]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Making and revoking a token in Settings shows in sign-in activity, under
// its own title. A revoke that changes nothing, such as of a token already
// revoked, doesn't.
func TestMCPTokenChangesShowInSignInActivity(t *testing.T) {
	h, db, _ := mcpTestServer(t)
	session := mcpOwnerSession(t, h, true)
	owner := func(req *http.Request) *http.Request {
		req.AddCookie(session)
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0")
		return req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner"}))
	}
	req := owner(httptest.NewRequest(http.MethodPost, "/api/settings/mcp/tokens", strings.NewReader(url.Values{"name": {"Laptop"}, "scope": {MCPScopeMailRead}}.Encode())))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	h.handleCreateMCPToken(httptest.NewRecorder(), req)
	tokens, err := db.ListMCPTokens(t.Context(), "owner")
	if err != nil || len(tokens) != 1 {
		t.Fatalf("tokens = %+v, %v", tokens, err)
	}
	revoke := func() int {
		t.Helper()
		req := owner(httptest.NewRequest(http.MethodPost, "/api/settings/mcp/tokens/"+tokens[0].ID+"/revoke", nil))
		req.SetPathValue("id", tokens[0].ID)
		rec := httptest.NewRecorder()
		h.handleRevokeMCPToken(rec, req)
		return rec.Code
	}
	if code := revoke(); code != http.StatusOK {
		t.Fatalf("revoke = %d", code)
	}
	if code := revoke(); code != http.StatusNotFound {
		t.Fatalf("revoke again = %d", code)
	}
	if events := mcpAccessEvents(t, h); len(events) != 2 || events[auth.AuthEventAITokenCreated] != 1 || events[auth.AuthEventAITokenRevoked] != 1 {
		t.Fatalf("AI access events = %v", events)
	}
	generic := securityEventTitle(t.Context(), "something_else", true)
	for _, kind := range []auth.AuthEventType{auth.AuthEventAITokenCreated, auth.AuthEventAITokenRevoked, auth.AuthEventAIAppAllowed, auth.AuthEventAIAppRevoked} {
		if title := securityEventTitle(t.Context(), kind, true); title == generic {
			t.Errorf("%s shows as %q", kind, title)
		}
	}
}

// mcpTokenPost sends a form to one of the owner's tokens and returns the
// panel it answers with.
func mcpTokenPost(t *testing.T, handle http.HandlerFunc, session *http.Cookie, id string, form url.Values) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/settings/mcp/tokens/"+id, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) Firefox/140.0")
	req.SetPathValue("id", id)
	req.AddCookie(session)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner"}))
	rec := httptest.NewRecorder()
	handle(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// A token that no longer works can be removed from the list, after a dialog;
// one that works offers to revoke it instead, and stays when asked anyway.
func TestMCPSettingsRemoveEndedToken(t *testing.T) {
	h, db, _ := mcpTestServer(t)
	session := mcpOwnerSession(t, h, true)
	ctx := t.Context()
	make := func(name string) string {
		t.Helper()
		token, _, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Name: name, Scopes: []string{MCPScopeMailRead}})
		if err != nil {
			t.Fatal(err)
		}
		return token.ID
	}
	works, ended := make("Laptop"), make("Old laptop")
	if err := db.RevokeMCPToken(ctx, "owner", ended, nil); err != nil {
		t.Fatal(err)
	}
	panel := mcpTokenPost(t, h.handleRemoveMCPToken, session, works, nil)
	for what, ok := range map[string]bool{
		"the working token stays": strings.Contains(panel, `data-mcp-token="`+works+`"`),
		"it can be revoked":       strings.Contains(panel, `id="mcp-token-revoke-`+works+`"`),
		"it can't be removed":     !strings.Contains(panel, `id="mcp-token-remove-`+works+`"`),
		"the revoked one can":     regexp.MustCompile(`hx-post="/api/settings/mcp/tokens/` + ended + `/remove"[^>]*>\s*<input type="hidden" name="_csrf"`).MatchString(panel),
		"with a question":         strings.Contains(panel, "Remove the token Old laptop?"),
		"but not be revoked":      !strings.Contains(panel, `id="mcp-token-revoke-`+ended+`"`),
	} {
		if !ok {
			t.Errorf("%s: false", what)
		}
	}
	for range 2 { // once more, as from a page that still shows it
		panel = mcpTokenPost(t, h.handleRemoveMCPToken, session, ended, nil)
		if strings.Contains(panel, ended) || !strings.Contains(panel, works) || strings.Contains(panel, "data-mcp-error") {
			t.Fatalf("panel after removing:\n%s", panel)
		}
	}
}

// Verifying on the Security page leads back only to AI access, the accounts,
// the page an app asks to be allowed on, or an administration page.
func TestSecurityVerificationReturnTo(t *testing.T) {
	for value, want := range map[string]string{
		"/settings/advanced":                       "/settings/advanced",
		"/settings/advanced?x=1":                   "",
		"/oauth/authorize?client_id=c1&state=s":    "/oauth/authorize?client_id=c1&state=s",
		"/oauth/authorize":                         "",
		"https://evil.example/oauth/authorize?x=1": "",
		"//evil.example/settings/advanced":         "",
		"/settings/accounts":                       "/settings/accounts",
		"/settings/accounts?edit=a-1":              "",
		"/settings/sync":                           "",
	} {
		if got := securityVerificationReturnTo(value); got != want {
			t.Errorf("securityVerificationReturnTo(%q) = %q, want %q", value, got, want)
		}
	}
}

// When a message's body can't be downloaded, reading it says so instead of
// giving the message with an empty body, and replying to it is refused
// instead of quoting nothing.
func TestMCPReadMessageSaysWhenTheBodyIsMissing(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailRead, MCPScopeMailSend)
	// No saved body and no saved copy; the test account has no server to
	// download it from.
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE messages SET body_text_path = NULL, body_html_path = NULL, raw_path = NULL WHERE id = ?`, ticket); err != nil {
		t.Fatal(err)
	}
	for _, try := range []struct {
		tool string
		args map[string]any
	}{
		{"read_message", map[string]any{"message_id": ticket}},
		{"reply_to_message", map[string]any{"message_id": ticket, "recipients": []string{"customer@example.net"}, "body": "On it."}},
	} {
		if out, isErr, text := call(try.tool, try.args); !isErr || !strings.Contains(text, "couldn't be downloaded") {
			t.Fatalf("%s without a body: %+v %v %s", try.tool, out, isErr, text)
		}
	}
}

// The AI access panel names what each token and app may do and the
// mailboxes it reaches as people know them, never by internal keys, and
// an app is signed out where a token is revoked.
func TestMCPSettingsShowNamesNotKeys(t *testing.T) {
	h, db, _ := mcpTestServer(t)
	session := mcpOwnerSession(t, h, true)
	ctx := t.Context()
	now := time.Now()
	if _, _, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Name: "Laptop", Scopes: []string{MCPScopeMailRead, MCPScopeMailSend}, Mailboxes: []string{mcpOwnMailboxKey("removed-account")}}); err != nil {
		t.Fatal(err)
	}
	client, err := db.RegisterOAuthClient(ctx, "Notes app", []string{"https://notes.example.com/callback"})
	if err != nil {
		t.Fatal(err)
	}
	code := storage.OAuthCode{ClientID: client.ID, UserID: "owner", RedirectURI: client.RedirectURIs[0], Scopes: []string{MCPScopeMailRead}, CodeChallenge: "challenge"}
	secret, err := db.CreateOAuthCode(ctx, code, nil)
	if err != nil {
		t.Fatal(err)
	}
	if code, err = db.ConsumeOAuthCode(ctx, secret, client.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateOAuthGrantFromCode(ctx, client, code, now); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/settings/mcp", nil)
	req.AddCookie(session)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner"}))
	rec := httptest.NewRecorder()
	h.handleMCPSettingsPanel(rec, req)
	panel := rec.Body.String()
	text := func(attr string) string {
		t.Helper()
		m := regexp.MustCompile(attr + `[^>]*>([^<]*)<`).FindStringSubmatch(panel)
		if m == nil {
			t.Fatalf("no %s in the panel:\n%s", attr, panel)
		}
		return m[1]
	}
	for what, ok := range map[string]bool{
		"the token's scopes are named":      text("data-mcp-token-scopes") == "Read mail · Send mail",
		"the app's scopes are named":        text("data-mcp-grant-scopes") == "Read mail",
		"a removed mailbox says so":         text("data-mcp-token-mailboxes") == "Removed mailbox",
		"no mailbox key shows":              !strings.Contains(panel, "removed-account"),
		"the app is signed out":             strings.Contains(panel, `aria-label="Sign Notes app out"`) && strings.Contains(panel, "Sign Notes app out?"),
		"the token is revoked":              strings.Contains(panel, `aria-label="Revoke Laptop"`) && strings.Contains(panel, "Revoke the token Laptop?"),
		"no service account title borrowed": !strings.Contains(panel, "Revoke Notes app?"),
	} {
		if !ok {
			t.Errorf("%s: false", what)
		}
	}
}
