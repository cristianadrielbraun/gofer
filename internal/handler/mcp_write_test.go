package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func mcpWriteSession(t *testing.T, scopes ...string) (*Handler, *storage.DB, string, func(string, map[string]any) (map[string]any, bool, string)) {
	t.Helper()
	return mcpWriteSessionFor(t, nil, scopes...)
}

// mcpWriteSessionFor is mcpWriteSession with a token that may reach only
// mailboxes (all of them when empty).
func mcpWriteSessionFor(t *testing.T, mailboxes []string, scopes ...string) (*Handler, *storage.DB, string, func(string, map[string]any) (map[string]any, bool, string)) {
	t.Helper()
	h, db, srv := mcpTestServer(t)
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "own-sent", AccountID: "victim-account", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true},
		{ID: "own-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
		{ID: "own-trash", AccountID: "victim-account", RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true},
		{ID: "support-drafts", AccountID: "victim-account", RemoteID: "Shared Folders/support@example.com/Drafts", Name: "Drafts", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "drafts"},
		{ID: "support-trash", AccountID: "victim-account", RemoteID: "Shared Folders/support@example.com/Trash", Name: "Trash", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "trash"},
	}); err != nil {
		t.Fatal(err)
	}
	// From addresses for shared mailboxes are made only once chosen.
	if err := db.MergeUISettings(ctx, "owner", map[string]string{sharedmailbox.KeyAutoIdentities: "true"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "victim-account", []string{"support@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A message in the shared mailbox, sent to the person only.
	if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "victim-account", FolderID: "support-inbox", InternetMessageID: "<ticket@example.net>", FromName: "Customer", FromEmail: "customer@example.net", Subject: "Ticket", Snippet: "Please help", ToRecipients: []storage.Recipient{{Email: "owner@example.com"}}}); err != nil {
		t.Fatal(err)
	}
	mcpSaveTestBodies(t, db)
	_, secret, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: scopes, Mailboxes: mailboxes})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	call := func(tool string, args map[string]any) (map[string]any, bool, string) {
		t.Helper()
		out, r := mcpCall[map[string]any](t, session, tool, args)
		return out, r.IsError, mcpResultText(r)
	}
	id, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<ticket@example.net>")
	return h, db, strconv.FormatInt(id, 10), call
}

func TestMCPOrganizeMail(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailOrganize)
	ctx := t.Context()

	if _, isErr, text := call("mark_messages", map[string]any{"message_ids": []string{ticket}, "read": false, "starred": true}); isErr {
		t.Fatalf("mark_messages: %s", text)
	}
	var read, starred int
	_ = db.Read().QueryRowContext(ctx, `SELECT is_read, is_starred FROM message_folder_state WHERE message_id = ? AND folder_id = 'support-inbox'`, ticket).Scan(&read, &starred)
	if read != 0 || starred != 1 {
		t.Fatalf("read=%d starred=%d", read, starred)
	}

	// Deleted from a shared mailbox, it goes to that mailbox's Trash.
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{ticket}}); isErr {
		t.Fatalf("delete_messages: %s", text)
	}
	var folder string
	_ = db.Read().QueryRowContext(ctx, `SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, ticket).Scan(&folder)
	if folder != "support-trash" {
		t.Fatalf("deleted message is in %q, want the shared mailbox's Trash", folder)
	}
	if _, isErr, text := call("move_messages", map[string]any{"message_ids": []string{ticket}, "folder_id": "own-inbox"}); isErr {
		t.Fatalf("move_messages: %s", text)
	}
	if _, isErr, _ := call("send_message", map[string]any{"to": []string{"a@example.net"}, "subject": "x", "body": "y"}); !isErr {
		t.Fatal("sent without the mail.send scope")
	}
}

// Emptying Spam moves its mail to Trash, and only emptying Trash deletes it
// for good. The tool says so, where a client reads it and where it is told to
// ask the person first.
func TestMCPEmptyFolderSaysWhereTheMailGoes(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailOrganize)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{
		{ID: "own-spam", AccountID: "victim-account", RemoteID: "Spam", Name: "Spam", Role: "spam", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE message_folder_state SET folder_id = 'own-spam' WHERE message_id = ?`, ticket); err != nil {
		t.Fatal(err)
	}
	for _, tool := range mcpListTools(t, MCPScopeMailOrganize) {
		if tool.Name == "empty_folder" && !strings.Contains(tool.Description, "Spam folder to Trash") {
			t.Errorf("description = %q", tool.Description)
		}
	}
	where := func() string {
		t.Helper()
		var folder string
		err := db.Read().QueryRowContext(t.Context(), `SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, ticket).Scan(&folder)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(err)
		}
		return folder
	}
	if _, isErr, text := call("empty_folder", map[string]any{"folder_id": "own-spam"}); !isErr || !strings.Contains(text, "emptying Spam moves its mail to Trash") || where() != "own-spam" {
		t.Fatalf("empty Spam without confirm: %v %s, message in %q", isErr, text, where())
	}
	if _, isErr, text := call("empty_folder", map[string]any{"folder_id": "own-spam", "confirm": true}); isErr || where() != "own-trash" {
		t.Fatalf("empty Spam: %v %s, message in %q", isErr, text, where())
	}
	if _, isErr, text := call("empty_folder", map[string]any{"folder_id": "own-trash", "confirm": true}); isErr || where() != "" {
		t.Fatalf("empty Trash: %v %s, message in %q", isErr, text, where())
	}
}

func TestMCPOutlookSharedReplyRequiresItsSender(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	if _, err := db.Write().Exec(`UPDATE accounts SET provider='outlook' WHERE id='victim-account'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE shared_mailboxes SET enabled=0 WHERE account_id='victim-account' AND email='support@example.com'`); err != nil {
		t.Fatal(err)
	}
	before := mcpWritten(t, db)
	_, failed, _ := call("reply_to_message", map[string]any{"message_id": ticket, "recipients": []string{"customer@example.net"}, "body": "We are on it."})
	if !failed || mcpWritten(t, db) != before {
		t.Fatal("reply to a disabled Outlook mailbox fell back to the personal account")
	}
}

func TestMCPOutlookSharedBlankFrom(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	if _, err := db.Write().Exec(`UPDATE accounts SET provider='outlook' WHERE id='victim-account'`); err != nil {
		t.Fatal(err)
	}
	out, failed, _ := call("reply_to_message", map[string]any{"message_id": ticket, "recipients": []string{"customer@example.net"}, "body": "We are on it.", "from": "  "})
	if !failed && out["from"] != "support@example.com" {
		t.Errorf("blank sender defaulted to personal mail: %v", out["from"])
	}
}

func TestMCPSendAsASharedMailbox(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()

	out, isErr, text := call("reply_to_message", map[string]any{"message_id": ticket, "recipients": []string{"customer@example.net"}, "body": "We are on it."})
	if isErr {
		t.Fatalf("reply: %s", text)
	}
	if out["from"] != "support@example.com" || out["subject"] != "Re: Ticket" || out["status"] != "sending" || out["send_id"] == "" {
		t.Fatalf("reply = %+v", out)
	}
	send, err := db.GetOutgoingSend(ctx, out["send_id"].(string))
	if err != nil || send.EnvelopeFrom != "support@example.com" || len(send.EnvelopeRecipients) != 1 || send.EnvelopeRecipients[0] != "customer@example.net" {
		t.Fatalf("queued reply = %+v, %v", send, err)
	}
	if mime := string(send.MIMEData); !strings.Contains(mime, "In-Reply-To: <ticket@example.net>") || !strings.Contains(mime, "> Please help") {
		t.Fatalf("reply MIME:\n%s", mime)
	}

	draft, isErr, text := call("save_draft", map[string]any{"from": "support@example.com", "to": []string{"b@example.net"}, "subject": "Later", "body": "draft"})
	if isErr || draft["draft_id"] == "" {
		t.Fatalf("save_draft: %+v %s", draft, text)
	}
	draftID, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", draft["draft_id"].(string))
	var folder string
	_ = db.Read().QueryRowContext(ctx, `SELECT folder_id FROM message_folder_state WHERE message_id = ?`, draftID).Scan(&folder)
	if folder != "support-drafts" {
		t.Fatalf("draft is in %q, want the shared mailbox's Drafts", folder)
	}

	out, isErr, text = call("send_message", map[string]any{
		"to": []string{"c@example.net"}, "subject": "Report", "body": "Attached.",
		"attachments": []map[string]any{{"filename": "report.txt", "content_base64": "aGVsbG8="}},
	})
	if isErr || out["from"] != "owner@example.com" {
		t.Fatalf("send_message: %+v %s", out, text)
	}
	send, _ = db.GetOutgoingSend(ctx, out["send_id"].(string))
	if !strings.Contains(string(send.MIMEData), "report.txt") {
		t.Fatal("attachment missing from the message")
	}
	if _, isErr, _ := call("send_message", map[string]any{"subject": "nobody"}); !isErr {
		t.Fatal("sent a message without recipients")
	}
	status, isErr, text := call("get_send_status", map[string]any{"send_id": out["send_id"]})
	if isErr || status["result"] == nil {
		t.Fatalf("get_send_status: %+v %s", status, text)
	}
}

// A short message written only in HTML, whose whole text is its preview, is
// forwarded with that text, not empty.
func TestMCPForwardHTMLOnlyMessage(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "body.html")
	if err := os.WriteFile(path, []byte(`<html><body><p>Please <b>help</b></p></body></html>`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE messages SET body_text_path = NULL, body_html_path = ? WHERE id = ?`, path, ticket); err != nil {
		t.Fatal(err)
	}
	out, isErr, text := call("forward_message", map[string]any{"message_id": ticket, "to": []string{"sam@example.net"}, "body": "See below."})
	if isErr {
		t.Fatalf("forward: %s", text)
	}
	send, err := db.GetOutgoingSend(ctx, out["send_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	mime := string(send.MIMEData)
	for _, want := range []string{"See below.", "Forwarded message", "Please help"} {
		if !strings.Contains(mime, want) {
			t.Fatalf("forward lacks %q:\n%s", want, mime)
		}
	}
}

// A forward sends the message's attachments along: they are the forwarded
// message's own, which compose sends again.
func TestMCPForwardKeepsTheMessagesAttachments(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "agenda.txt")
	if err := os.WriteFile(path, []byte("Agenda for Friday"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO attachments (message_id, filename, content_type, size_bytes, storage_path, content_id) VALUES (?, 'agenda.txt', 'text/plain', 17, ?, '')`, ticket, path); err != nil {
		t.Fatal(err)
	}
	out, isErr, text := call("forward_message", map[string]any{"message_id": ticket, "to": []string{"sam@example.net"}, "body": "See below."})
	if isErr {
		t.Fatalf("forward: %s", text)
	}
	send, err := db.GetOutgoingSend(ctx, out["send_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(send.MIMEData), "agenda.txt") {
		t.Fatalf("forward lacks the attachment:\n%s", send.MIMEData)
	}
}

// Tools never act on the first account in place of one they weren't told:
// a From address of no account needs the account that sends it, and a tool
// that changes one account needs its ID.
func TestMCPToolsDoNotFallBackToTheFirstAccount(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend, MCPScopeAccounts, MCPScopeSettings)
	ctx := t.Context()
	sends := func() int {
		t.Helper()
		var n int
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM outgoing_sends`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	message := map[string]any{"from": "alex@example.org", "to": []string{"sam@example.net"}, "subject": "Lunch on Friday?", "body": "Are you free?"}
	if _, isErr, text := call("send_message", message); !isErr || !strings.Contains(text, "account_id") || sends() != 0 {
		t.Fatalf("sent as an address of no account without its account: %s", text)
	}
	message["account_id"] = "victim-account"
	if _, isErr, text := call("send_message", message); isErr || sends() != 1 {
		t.Fatalf("send as another address through a given account: %s", text)
	}

	for tool, args := range map[string]map[string]any{
		"set_account_services": {"account_id": "", "mail": false},
		"update_account":       {"account_id": "", "sender_name": "Alex"},
		"remove_account":       {"account_id": ""},
		"create_folder":        {"account_id": "", "name": "Receipts"},
	} {
		if _, isErr, text := call(tool, args); !isErr || !strings.Contains(text, "account_id is required") {
			t.Errorf("%s without an account: %s", tool, text)
		}
	}
	accounts, err := db.GetAccounts(ctx, "owner")
	if err != nil || len(accounts) == 0 || !accounts[0].EmailSyncEnabled {
		t.Fatalf("accounts after the refusals = %+v, %v", accounts, err)
	}
}

// A message that names no account goes out from the first account that can
// send: Local folders and a calendar account come first here and have no
// address to send from. Named, either is refused in words.
func TestMCPSendsFromAnAccountThatCanSend(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()
	for _, insert := range []string{
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username, sort_order) VALUES ('owner-local', 'owner', 'local', '', 'Local folders', '', -2)`,
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username, sort_order) VALUES ('owner-calendar', 'owner', 'dav', '', 'Family calendar', 'owner', -1)`,
	} {
		if _, err := db.Write().ExecContext(ctx, insert); err != nil {
			t.Fatal(err)
		}
	}
	accounts, err := db.GetAccounts(ctx, "owner")
	if err != nil || accounts[0].ID != "owner-local" {
		t.Fatalf("Local folders is not the first account: %+v, %v", accounts, err)
	}
	message := map[string]any{"to": []string{"sam@example.net"}, "subject": "Lunch on Friday?", "body": "Are you free?"}
	out, isErr, text := call("send_message", message)
	if isErr || out["from"] != "owner@example.com" {
		t.Fatalf("send without an account: %+v %s", out, text)
	}
	for _, id := range []string{"owner-local", "owner-calendar"} {
		message["account_id"] = id
		if _, isErr, text := call("send_message", message); !isErr || !strings.Contains(text, "no address to send from") {
			t.Errorf("send from %s: %v %s", id, isErr, text)
		}
	}
}

// Gmail gives a sent message a Message-ID of its own. Answering that message,
// as a reminder to someone who did not write back does, names the ID the
// recipient has, not the one Gofer submitted.
func TestMCPReplyToASentMessageNamesTheProvidersMessageID(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()
	id := mcpSaveMessage(t, db, "<submitted@gofer.local>", "owner@example.com", []string{"sam@example.net"}, nil)
	if _, err := db.Write().ExecContext(ctx, `UPDATE messages SET message_id_normalized = 'CAx+1=renamed@mail.example.com', "references" = '<earlier@example.net>' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if _, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "recipients": []string{"sam@example.net"}, "body": "Any news?"}); isErr {
		t.Fatalf("reply: %s", text)
	}
	var raw []byte
	if err := db.Read().QueryRowContext(ctx, `SELECT mime_data FROM outgoing_sends`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	inReplyTo, references := message.ParseThreadHeaders(raw)
	if inReplyTo != "CAx+1=renamed@mail.example.com" || references != "<earlier@example.net> <CAx+1=renamed@mail.example.com>" {
		t.Fatalf("In-Reply-To %q, References %q", inReplyTo, references)
	}
}

// Local folders send nothing, so a reply to mail kept there goes out from
// another account, as one does when From is changed while replying. It still
// names that mail, or the conversation would split for everyone in it. Mail
// only somebody else has isn't named.
func TestReplyNamesMailInAnotherAccountOfTheOwner(t *testing.T) {
	h, db, _, _ := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()
	for _, insert := range []string{
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username) VALUES ('owner-local', 'owner', 'local', '', 'Local folders', '')`,
		`INSERT INTO users (id, username, username_normalized) VALUES ('neighbor', 'neighbor', 'neighbor')`,
		`INSERT INTO accounts (id, user_id, email_address, display_name, username) VALUES ('neighbor-account', 'neighbor', 'neighbor@example.org', 'Neighbor', 'neighbor')`,
	} {
		if _, err := db.Write().ExecContext(ctx, insert); err != nil {
			t.Fatal(err)
		}
	}
	id := mcpSaveMessage(t, db, "<lunch-2@example.net>", "sam@example.net", []string{"owner@example.com"}, nil)
	for account, want := range map[string]string{"victim-account": "<lunch-2@example.net>", "owner-local": "<lunch-2@example.net>", "neighbor-account": ""} {
		if _, err := db.Write().ExecContext(ctx, `UPDATE messages SET account_id = ? WHERE id = ?`, account, id); err != nil {
			t.Fatal(err)
		}
		inReplyTo, references := h.validComposeThreadHeaders(ctx, "victim-account", "owner@example.com", "Re: Lunch on Friday?", "<lunch-2@example.net>", "<lunch-1@example.net>")
		if inReplyTo != want || want != "" && references != "<lunch-1@example.net> "+want || want == "" && references != "" {
			t.Errorf("original in %s: In-Reply-To %q, References %q", account, inReplyTo, references)
		}
		// A new subject starts a new conversation, wherever the original is.
		if inReplyTo, _ := h.validComposeThreadHeaders(ctx, "victim-account", "owner@example.com", "Re: Dinner", "<lunch-2@example.net>", ""); inReplyTo != "" {
			t.Errorf("original in %s, other subject: In-Reply-To %q", account, inReplyTo)
		}
	}
}

// A reply through MCP to mail in Local folders goes out from the account the
// mail came to, in its conversation.
func TestMCPReplyToLocalMail(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()
	id := mcpSaveMessage(t, db, "<lunch-2@example.net>", "sam@example.net", []string{"owner@example.com"}, nil)
	for _, change := range []string{
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username, sort_order) VALUES ('owner-local', 'owner', 'local', '', 'Local folders', '', -1)`,
		`INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('local-mail', 'owner-local', 'Mail', 'Mail', 'custom')`,
		`UPDATE messages SET account_id = 'owner-local' WHERE internet_message_id = '<lunch-2@example.net>'`,
		`UPDATE message_folder_state SET folder_id = 'local-mail' WHERE message_id = (SELECT id FROM messages WHERE internet_message_id = '<lunch-2@example.net>')`,
	} {
		if _, err := db.Write().ExecContext(ctx, change); err != nil {
			t.Fatal(err)
		}
	}
	out, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "recipients": []string{"sam@example.net"}, "body": "Yes, at noon."})
	if isErr || out["from"] != "owner@example.com" {
		t.Fatalf("reply: %+v %s", out, text)
	}
	var raw []byte
	if err := db.Read().QueryRowContext(ctx, `SELECT mime_data FROM outgoing_sends WHERE account_id = 'victim-account'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if inReplyTo, _ := message.ParseThreadHeaders(raw); inReplyTo != "lunch-2@example.net" {
		t.Fatalf("In-Reply-To %q", inReplyTo)
	}
}

// Syncing contacts and calendars says what happened to each, and is an
// error when nothing synced, rather than reporting success with the
// failures inside it.
func TestMCPSyncContactsAndCalendarsReportsFailures(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeAccounts)
	// The account doesn't sync contacts; the calendars, none here, sync.
	out, isErr, text := call("sync_contacts_and_calendars", map[string]any{"account_id": "victim-account"})
	result, _ := out["result"].(map[string]any)
	if isErr || !strings.Contains(fmt.Sprint(result["contacts_error"]), "contact sync") || result["calendars"] == nil || result["calendars"] == "syncing" {
		t.Fatalf("sync with contacts off: %+v %s", out, text)
	}
	// The calendar's saved events can't be read either: nothing synced.
	if _, err := db.Write().ExecContext(t.Context(), `DROP TABLE calendar_events`); err != nil {
		t.Fatal(err)
	}
	if _, isErr, text := call("sync_contacts_and_calendars", map[string]any{"account_id": "victim-account"}); !isErr || !strings.Contains(text, "contacts:") || !strings.Contains(text, "calendars:") {
		t.Fatalf("sync where nothing synced: %v %s", isErr, text)
	}
	if _, isErr, text := call("sync_contacts_and_calendars", map[string]any{"account_id": ""}); !isErr || !strings.Contains(text, "calendars:") {
		t.Fatalf("calendar sync that failed: %v %s", isErr, text)
	}
}

// The part of an address before the "@" may hold a comma, in quotes. Mail to
// such an address goes to that one address, also when it is sent later.
func TestMCPSendLaterKeepsAQuotedAddressWhole(t *testing.T) {
	h, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(5 * time.Minute).Format(time.RFC3339)
	const address = "sam@example.org, x@example.net"
	for _, to := range []string{`"sam@example.org, x"@example.net`, `Sam <"sam@example.org, x"@example.net>`} {
		out, isErr, text := call("send_message", map[string]any{"to": []string{to}, "subject": "Lunch on Friday?", "body": "Shall we?", "send_at": at})
		if isErr || out["status"] != "scheduled" {
			t.Fatalf("send later to %s: %+v %s", to, out, text)
		}
		sendID, _ := out["send_id"].(string)
		send, err := db.GetOutgoingSend(t.Context(), sendID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(send.EnvelopeRecipients, []string{address}) {
			t.Fatalf("%s is sent to %q", to, send.EnvelopeRecipients)
		}
		if !strings.Contains(string(send.MIMEData), `<"sam@example.org, x"@example.net>`) {
			t.Fatalf("message to %s:\n%s", to, send.MIMEData)
		}
		// Opening the draft and saving it again keeps it one address too.
		draft, err := h.outgoingMessageFromDraft(t.Context(), send.MessageID)
		if err != nil || len(draft.To) != 1 || draft.To[0].Address != address {
			t.Fatalf("draft to %s = %v, %v", to, draft, err)
		}
	}
}

// send_at is an instant: a user whose settings name a time zone gets the send
// at that instant, not at the same wall-clock time in their zone.
func TestMCPSendAtKeepsTheInstantInTheUsersZone(t *testing.T) {
	h, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	if err := h.db.SetUISettings(t.Context(), "owner", map[string]string{"timezone": "Europe/Berlin"}); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(5 * time.Minute)
	out, isErr, text := call("send_message", map[string]any{"to": []string{"alex@example.net"}, "subject": "Lunch on Friday?", "body": "Shall we?", "send_at": at.Format(time.RFC3339)})
	if isErr || out["status"] != "scheduled" {
		t.Fatalf("send later: %+v %s", out, text)
	}
	sendID, _ := out["send_id"].(string)
	status, isErr, text := call("get_send_status", map[string]any{"send_id": sendID})
	if result, _ := status["result"].(map[string]any); isErr || result["status"] != "pending" || result["is_scheduled"] != true {
		t.Fatalf("status of the scheduled send %q: %+v %s", sendID, status, text)
	}
	send, err := db.GetOutgoingSend(t.Context(), sendID)
	if err != nil {
		t.Fatal(err)
	}
	if !send.SendAfter.Equal(at) {
		t.Fatalf("scheduled for %s, asked for %s", send.SendAfter.UTC(), at)
	}
	// The schedule runs on five-minute steps.
	offStep := at.Add(3 * time.Minute).Format(time.RFC3339)
	if _, isErr, text := call("send_message", map[string]any{"to": []string{"alex@example.net"}, "subject": "Lunch on Friday?", "body": "Shall we?", "send_at": offStep}); !isErr || !strings.Contains(text, "valid schedule time") {
		t.Fatalf("send at %s: %v %s", offStep, isErr, text)
	}
}

// mcpSaveMessage puts a message, with its body, in the person's own inbox and
// returns its ID.
func mcpSaveMessage(t *testing.T, db *storage.DB, internetID, from string, to, cc []string) string {
	t.Helper()
	in := storage.DraftMessageInput{AccountID: "victim-account", FolderID: "own-inbox", InternetMessageID: internetID, FromEmail: from, Subject: "Lunch on Friday?", Snippet: "Shall we?"}
	for _, address := range to {
		in.ToRecipients = append(in.ToRecipients, storage.Recipient{Email: address})
	}
	for _, address := range cc {
		in.CCRecipients = append(in.CCRecipients, storage.Recipient{Email: address})
	}
	if _, err := db.SaveDraftMessage(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	// A reply quotes the message, so its body must be there to read.
	mcpSaveTestBodies(t, db)
	id, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", internetID)
	if err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(id, 10)
}

// mcpWritten counts the sends queued and the messages stored, drafts
// included.
func mcpWritten(t *testing.T, db *storage.DB) int {
	t.Helper()
	var sends, messages int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM outgoing_sends), (SELECT COUNT(*) FROM messages)`).Scan(&sends, &messages); err != nil {
		t.Fatal(err)
	}
	return sends + messages
}

// mcpQueuedTo is who the send a tool reported goes to, sorted.
func mcpQueuedTo(t *testing.T, db *storage.DB, out map[string]any) []string {
	t.Helper()
	id, _ := out["send_id"].(string)
	send, err := db.GetOutgoingSend(t.Context(), id)
	if err != nil {
		t.Fatalf("queued send %q: %v", id, err)
	}
	got := slices.Clone(send.EnvelopeRecipients)
	slices.Sort(got)
	return got
}

// mcpListTools is what tools/list shows a token holding scopes.
func mcpListTools(t *testing.T, scopes ...string) []*mcp.Tool {
	t.Helper()
	_, db, srv := mcpTestServer(t)
	_, secret, err := db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := mcpConnect(t, srv, secret).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return tools.Tools
}

func TestMCPReplyRecipientsRequired(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	before := mcpWritten(t, db)
	if _, isErr, text := call("reply_to_message", map[string]any{"message_id": ticket, "body": "Sure."}); !isErr || !strings.Contains(text, "validating") || !strings.Contains(text, "recipients") {
		t.Fatalf("reply without recipients: %v %s", isErr, text)
	}
	// null passes the schema; the tool refuses it as it does an empty list.
	for _, recipients := range []any{nil, []string{}} {
		if _, isErr, text := call("reply_to_message", map[string]any{"message_id": ticket, "recipients": recipients, "body": "Sure."}); !isErr || !strings.Contains(text, "recipients must be exactly the addresses this reply goes to: customer@example.net") {
			t.Fatalf("reply with recipients %v: %v %s", recipients, isErr, text)
		}
	}
	if after := mcpWritten(t, db); after != before {
		t.Fatalf("a refused reply wrote %d messages or sends", after-before)
	}
}

func TestMCPReplyRecipientsMismatchRefused(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
	before := mcpWritten(t, db)
	// A draft is checked too: sending it later goes to the addresses it holds.
	for _, draftOnly := range []bool{false, true} {
		_, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "recipients": []string{"blake@example.net"}, "body": "Sure.", "draft_only": draftOnly,
			"attachments": []map[string]any{{"filename": "menu.txt", "content_base64": "aGVsbG8="}}})
		if !isErr || !strings.Contains(text, "alex@example.net") {
			t.Fatalf("draft_only %v: %v %s", draftOnly, isErr, text)
		}
	}
	if after := mcpWritten(t, db); after != before {
		t.Fatalf("a refused reply wrote %d messages or sends", after-before)
	}
}

func TestMCPReplyRecipientsMatchReplyAll(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com", "casey@example.net"}, []string{"dana@example.net"})
	before := mcpWritten(t, db)
	if _, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "reply_all": true, "recipients": []string{"alex@example.net", "casey@example.net"}, "body": "Sure."}); !isErr || !strings.Contains(text, "dana@example.net") {
		t.Fatalf("reply to all without its Cc: %v %s", isErr, text)
	}
	if after := mcpWritten(t, db); after != before {
		t.Fatalf("a refused reply wrote %d messages or sends", after-before)
	}
	// The user's own address is not one the reply goes to, so naming it
	// changes nothing.
	out, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "reply_all": true, "recipients": []string{"alex@example.net", "casey@example.net", "dana@example.net", "owner@example.com"}, "body": "Sure."})
	if isErr {
		t.Fatalf("reply to all: %s", text)
	}
	if got := mcpQueuedTo(t, db, out); !slices.Equal(got, []string{"alex@example.net", "casey@example.net", "dana@example.net"}) {
		t.Fatalf("queued to %v", got)
	}

	// A message the user sent is answered to its recipients.
	sent := mcpSaveMessage(t, db, "<sent@example.com>", "owner@example.com", []string{"blake@example.net"}, nil)
	if _, isErr, text := call("reply_to_message", map[string]any{"message_id": sent, "recipients": []string{"owner@example.com"}, "body": "And?"}); !isErr || !strings.Contains(text, "blake@example.net") {
		t.Fatalf("reply to the user's own message, to the user: %v %s", isErr, text)
	}
	out, isErr, text = call("reply_to_message", map[string]any{"message_id": sent, "recipients": []string{"blake@example.net"}, "body": "And?"})
	if isErr {
		t.Fatalf("reply to the user's own message: %s", text)
	}
	if got := mcpQueuedTo(t, db, out); !slices.Equal(got, []string{"blake@example.net"}) {
		t.Fatalf("queued to %v", got)
	}
}

func TestMCPReplyRecipientsCompareAddressesOnly(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
	out, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "recipients": []string{"Alex <ALEX@EXAMPLE.NET>", "alex@example.net"}, "body": "Sure."})
	if isErr {
		t.Fatalf("reply: %s", text)
	}
	if got := mcpQueuedTo(t, db, out); !slices.Equal(got, []string{"alex@example.net"}) {
		t.Fatalf("queued to %v", got)
	}
}

func TestMCPReplyRecipientsLeaveOutTheCallersCc(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, []string{"dana@example.net"})
	out, isErr, text := call("reply_to_message", map[string]any{"message_id": id, "reply_all": true, "recipients": []string{"alex@example.net"}, "cc": []string{"Dana <dana@example.net>", "eve@example.org"}, "body": "Sure."})
	if isErr {
		t.Fatalf("reply: %s", text)
	}
	// Dana, in the reply's Cc and the caller's cc, is in the envelope twice.
	if got := slices.Compact(mcpQueuedTo(t, db, out)); !slices.Equal(got, []string{"alex@example.net", "dana@example.net", "eve@example.org"}) {
		t.Fatalf("queued to %v", got)
	}
}

func TestMCPSendToolsDeclareRecipientFields(t *testing.T) {
	want := map[string][]any{
		"send_message":     {"to", "cc", "bcc"},
		"forward_message":  {"to", "cc"},
		"reply_to_message": {"recipients", "cc"},
		"create_event":     {"guests"},
		"update_event":     {"recipients", "guests"},
		"delete_event":     {"recipients"},
		"respond_to_event": {"recipients"},
	}
	declared := 0
	for _, tool := range mcpListTools(t, MCPScopes...) {
		fields, ok := tool.Meta[mcpRecipientFieldsKey]
		if !ok {
			if want[tool.Name] != nil {
				t.Errorf("%s declares no recipient_fields", tool.Name)
			}
			continue
		}
		list, _ := fields.([]any)
		if !slices.Equal(list, want[tool.Name]) {
			t.Errorf("%s recipient_fields = %v, want %v", tool.Name, fields, want[tool.Name])
		}
		// A client reads each declared field from the call's arguments, so
		// each must be one the tool takes.
		var schema struct {
			Properties map[string]any `json:"properties"`
		}
		raw, _ := json.Marshal(tool.InputSchema)
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		for _, field := range list {
			if name, _ := field.(string); schema.Properties[name] == nil {
				t.Errorf("%s declares recipient field %v, which is not in its input schema", tool.Name, field)
			}
		}
		declared++
	}
	if declared != len(want) {
		t.Errorf("%d tools declare recipient_fields, want %d", declared, len(want))
	}
}

func TestMCPSaveDraftIsClosedWorld(t *testing.T) {
	for _, tool := range mcpListTools(t, MCPScopeMailSend) {
		if tool.Name != "save_draft" {
			continue
		}
		a := tool.Annotations
		if a == nil || a.OpenWorldHint == nil || *a.OpenWorldHint || a.DestructiveHint == nil || *a.DestructiveHint {
			t.Fatalf("save_draft annotations = %+v", a)
		}
		return
	}
	t.Fatal("save_draft is not listed")
}

func TestMCPSaveDraftUpdatesADraft(t *testing.T) {
	_, _, _, call := mcpWriteSession(t, MCPScopeMailSend)
	draft, isErr, text := call("save_draft", map[string]any{"to": []string{"alex@example.net"}, "subject": "Lunch", "body": "first"})
	if isErr {
		t.Fatalf("save_draft: %s", text)
	}
	if again, isErr, text := call("save_draft", map[string]any{"draft_id": draft["draft_id"], "to": []string{"blake@example.net"}, "subject": "Lunch", "body": "second"}); isErr || again["draft_id"] != draft["draft_id"] {
		t.Fatalf("update the draft: %+v %s", again, text)
	}
}

// send_message sends the message in the call, never the one a draft holds. A
// call that names a draft and has no text would send the message without it,
// even under the draft's subject, so it is refused, and the draft stays.
func TestMCPSendDraftNeedsItsText(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	to := []string{"alex@example.net"}
	// send names a new draft each time, as one that is queued can't be sent
	// again.
	send := func(more map[string]any) (map[string]any, bool, string, int) {
		t.Helper()
		draft, isErr, text := call("save_draft", map[string]any{"to": to, "subject": "Lunch", "body": "Noon at the usual place?"})
		if isErr {
			t.Fatal(text)
		}
		args := map[string]any{"draft_id": draft["draft_id"], "to": to}
		for key, value := range more {
			args[key] = value
		}
		before := mcpWritten(t, db)
		out, isErr, text := call("send_message", args)
		return out, isErr, text, mcpWritten(t, db) - before
	}

	for _, more := range []map[string]any{
		nil,
		{"subject": "Lunch"},
		{"subject": " ", "body": "\n", "html_body": " "},
		{"html_body": "<p><br></p>"},
		{"subject": "Lunch", "html_body": "<div>&nbsp;</div>"},
		{"subject": "Lunch", "send_at": "2126-12-01T10:00:00Z"},
	} {
		_, isErr, text, written := send(more)
		if !isErr || !strings.Contains(text, "the draft's subject, text and attachments are not used, so give them") {
			t.Errorf("a draft sent with %v: %v %s", more, isErr, text)
		}
		if written != 0 {
			t.Errorf("a draft sent with %v wrote %d messages or sends", more, written)
		}
	}

	// A picture is a text to send, also without words for those who can't
	// see it. The subject may be left out.
	for want, more := range map[string]map[string]any{
		"One o'clock?":           {"subject": "Lunch", "body": "One o'clock?"},
		"Without a subject?":     {"body": "Without a subject?"},
		"<p>In <b>HTML</b>?</p>": {"subject": "Lunch", "html_body": "<p>In <b>HTML</b>?</p>"},
		"menu.png":               {"subject": "Lunch", "html_body": `<p><IMG src="https://example.com/menu.png"></p>`},
	} {
		out, isErr, text, _ := send(more)
		if isErr {
			t.Errorf("a draft sent with %v: %s", more, text)
			continue
		}
		queued, err := db.GetOutgoingSend(t.Context(), out["send_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		parts := mimeParts(t, queued.MIMEData)
		if all := parts["text/plain"] + parts["text/html"]; !strings.Contains(all, want) || strings.Contains(all, "Noon") {
			t.Errorf("a draft sent with %v is queued as %q", more, all)
		}
	}

	// A draft's attachments are not sent either, so the tools say to give them
	// again.
	menu := []map[string]any{{"filename": "menu.txt", "content_base64": "aGVsbG8="}}
	for _, again := range []bool{false, true} {
		draft, isErr, text := call("save_draft", map[string]any{"to": to, "subject": "Lunch", "body": "See the menu.", "attachments": menu})
		if isErr {
			t.Fatal(text)
		}
		args := map[string]any{"draft_id": draft["draft_id"], "to": to, "subject": "Lunch", "body": "See the menu."}
		if again {
			args["attachments"] = menu
		}
		out, isErr, text := call("send_message", args)
		if isErr {
			t.Fatal(text)
		}
		queued, err := db.GetOutgoingSend(t.Context(), out["send_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(queued.MIMEData), "menu.txt"); got != again {
			t.Errorf("the draft's attachment given again: %v, sent: %v", again, got)
		}
	}

	// When no draft is named, an empty text is the caller's choice.
	for _, args := range []map[string]any{{"to": to}, {"to": to, "subject": "Lunch"}} {
		if _, isErr, text := call("send_message", args); isErr {
			t.Errorf("a new message without a text, %v: %s", args, text)
		}
	}
}

// A draft waiting to be sent is not saved over: its send would go to the new
// addresses, which only send_message may name.
func TestMCPSaveDraftRefusesAQueuedDraft(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	// Gofer schedules on five-minute steps.
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(5 * time.Minute).Format(time.RFC3339)
	out, isErr, text := call("send_message", map[string]any{"to": []string{"alex@example.net"}, "subject": "Lunch on Friday?", "body": "Shall we?", "send_at": at})
	if isErr || out["status"] != "scheduled" {
		t.Fatalf("send later: %+v %s", out, text)
	}
	sendID, _ := out["send_id"].(string)
	send, err := db.GetOutgoingSend(t.Context(), sendID)
	if err != nil || send.DraftID == "" {
		t.Fatalf("scheduled send = %+v, %v", send, err)
	}
	if _, isErr, text := call("save_draft", map[string]any{"draft_id": send.DraftID, "to": []string{"eve@example.org"}, "subject": "Lunch on Friday?", "body": "Shall we?"}); !isErr || !strings.Contains(text, "waiting to be sent") || !strings.Contains(text, sendID) {
		t.Fatalf("save over a scheduled draft: %v %s", isErr, text)
	}
	if got := mcpQueuedTo(t, db, out); !slices.Equal(got, []string{"alex@example.net"}) {
		t.Fatalf("the scheduled send now goes to %v", got)
	}

	// Once cancelled, it is an ordinary draft again.
	if _, isErr, text := call("get_send_status", map[string]any{"send_id": sendID, "cancel": true}); isErr {
		t.Fatalf("cancel: %s", text)
	}
	if saved, isErr, text := call("save_draft", map[string]any{"draft_id": send.DraftID, "to": []string{"eve@example.org"}, "subject": "Lunch on Friday?", "body": "Shall we?"}); isErr || saved["draft_id"] != send.DraftID {
		t.Fatalf("save the cancelled draft: %+v %s", saved, text)
	}
	if got := mcpQueuedTo(t, db, out); !slices.Equal(got, []string{"alex@example.net"}) {
		t.Fatalf("the cancelled send now goes to %v", got)
	}
}

// A send queued after save_draft looked, but before it saved, still stops
// the save: the check is made where the save is.
func TestMCPSaveDraftRefusesADraftQueuedWhileSaving(t *testing.T) {
	h, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	saved, isErr, text := call("save_draft", map[string]any{"to": []string{"alex@example.net"}, "subject": "Lunch on Friday?", "body": "Shall we?"})
	draftID, _ := saved["draft_id"].(string)
	if isErr || draftID == "" {
		t.Fatalf("save_draft: %+v %s", saved, text)
	}
	out := map[string]any{}
	mcpQueueBeforeDraftSave(h, func() {
		localID, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", draftID)
		if err != nil {
			t.Error(err)
			return
		}
		send, err := db.QueueOutgoingSend(t.Context(), storage.QueueOutgoingSendInput{AccountID: "victim-account", MessageID: localID, DraftID: draftID,
			Transport: storage.OutgoingTransportSMTP, EnvelopeFrom: "owner@example.com", EnvelopeRecipients: []string{"alex@example.net"},
			MIMEData: []byte("Subject: Lunch on Friday?\r\n\r\nShall we?"), MessageJSON: []byte("{}"), SendAfter: time.Now().Add(2 * time.Hour), IsScheduled: true})
		if err != nil {
			t.Error(err)
		}
		out["send_id"] = send.ID
	})
	_, isErr, text = call("save_draft", map[string]any{"draft_id": draftID, "to": []string{"eve@example.org"}, "subject": "Lunch on Friday?", "body": "Shall we?"})
	if sendID, _ := out["send_id"].(string); sendID == "" || !isErr || !strings.Contains(text, "waiting to be sent") || !strings.Contains(text, sendID) {
		t.Fatalf("save over a draft queued while saving: %v %s", isErr, text)
	}
	if got := mcpQueuedTo(t, db, out); !slices.Equal(got, []string{"alex@example.net"}) {
		t.Fatalf("the waiting send now goes to %v", got)
	}
}

// An AI client's reply to mail sent to an address at a catch-all domain goes
// out from that address, as in the web app, unless it names a From itself.
func TestMCPReplyFromCatchAllAddress(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailRead, MCPScopeMailSend)
	ctx := t.Context()
	if err := db.SetChosenCatchAllDomainsGuarded(ctx, "owner", "victim-account", []string{"robin.example"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "victim-account", FolderID: "own-inbox", InternetMessageID: "<order@example.net>", FromName: "Store", FromEmail: "store@example.net", Subject: "Your order", Snippet: "Shipped", ToRecipients: []storage.Recipient{{Email: "orders@robin.example"}}}); err != nil {
		t.Fatal(err)
	}
	mcpSaveTestBodies(t, db)
	id, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<order@example.net>")
	order := strconv.FormatInt(id, 10)
	out, isErr, text := call("reply_to_message", map[string]any{"message_id": order, "recipients": []string{"store@example.net"}, "body": "Thanks.", "draft_only": true})
	if isErr || out["from"] != "orders@robin.example" {
		t.Fatalf("reply: %+v %s", out, text)
	}
	out, isErr, text = call("reply_to_message", map[string]any{"message_id": order, "from": "owner@example.com", "recipients": []string{"store@example.net"}, "body": "Thanks.", "draft_only": true})
	if isErr || out["from"] != "owner@example.com" {
		t.Fatalf("reply with a From of its own: %+v %s", out, text)
	}
}

// An AI client's reply and forward date the original as the reading pane
// does, in the time zone set in Settings.
func TestMCPReplyAndForwardDateTheOriginalInTheUsersZone(t *testing.T) {
	h, db, _, call := mcpWriteSession(t, MCPScopeMailRead, MCPScopeMailSend)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE messages SET date_received = '2026-12-31 20:26:00+00:00' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	draft := func(tool string, args map[string]any) string {
		t.Helper()
		args["message_id"], args["body"], args["draft_only"] = id, "Yes.", true
		out, isErr, text := call(tool, args)
		if isErr {
			t.Fatalf("%s: %s", tool, text)
		}
		local, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", out["draft_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		read, isErr, text := call("read_message", map[string]any{"message_id": strconv.FormatInt(local, 10)})
		if isErr {
			t.Fatal(text)
		}
		body, _ := read["body"].(string)
		return body
	}
	// Two zones, so that the server running the test can't be in both.
	for zone, date := range map[string]string{
		"Asia/Tokyo":       "Fri, Jan 1, 2027, 5:26 AM",
		"America/New_York": "Thu, Dec 31, 2026, 3:26 PM",
	} {
		if err := h.db.SetUISettings(t.Context(), "owner", map[string]string{"timezone": zone}); err != nil {
			t.Fatal(err)
		}
		if body, want := draft("reply_to_message", map[string]any{"recipients": []string{"alex@example.net"}}), "On "+date+", alex@example.net wrote:"; !strings.Contains(body, want) {
			t.Errorf("reply in %s = %q, want %q in it", zone, body, want)
		}
		if body, want := draft("forward_message", map[string]any{"to": []string{"sam@example.org"}}), "\nDate: "+date+"\n"; !strings.Contains(body, want) {
			t.Errorf("forward in %s = %q, want %q in it", zone, body, want)
		}
	}
}

// A reply written in HTML says the same to someone who reads plain text: the
// answer first, then the quoted original.
func TestMCPReplyInHTMLKeepsItsAnswerInTheTextPart(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend, MCPScopeMailRead)
	id := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
	const html = `<p>Yes, <b>one o'clock</b> at the usual place.</p><p>Bring the contract.</p>`
	reply := func(more map[string]any) map[string]any {
		args := map[string]any{"message_id": id, "recipients": []string{"alex@example.net"}, "html_body": html}
		for key, value := range more {
			args[key] = value
		}
		return args
	}
	sentParts := func(tool string, args map[string]any) map[string]string {
		t.Helper()
		out, isErr, text := call(tool, args)
		if isErr {
			t.Fatal(text)
		}
		send, err := db.GetOutgoingSend(t.Context(), out["send_id"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return mimeParts(t, send.MIMEData)
	}
	inOrder := func(text string) bool {
		answer, contract, quote := strings.Index(text, "Yes, one o'clock at the usual place."), strings.Index(text, "Bring the contract."), strings.Index(text, "alex@example.net wrote:")
		return answer == 0 && contract > answer && quote > contract && strings.Contains(text, "> ")
	}

	// A blank body is no body.
	for _, more := range []map[string]any{nil, {"body": " \n"}} {
		parts := sentParts("reply_to_message", reply(more))
		if !inOrder(parts["text/plain"]) {
			t.Errorf("text part with %v = %q, want the answer above the quote", more, parts["text/plain"])
		}
		if !strings.Contains(parts["text/html"], "Bring the contract.</p>") {
			t.Errorf("HTML part with %v = %q", more, parts["text/html"])
		}
	}

	// A draft reads back as what it says.
	out, isErr, text := call("reply_to_message", reply(map[string]any{"draft_only": true}))
	if isErr {
		t.Fatal(text)
	}
	local, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", out["draft_id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	read, isErr, text := call("read_message", map[string]any{"message_id": strconv.FormatInt(local, 10)})
	if body, _ := read["body"].(string); isErr || !inOrder(body) {
		t.Errorf("the draft reads %q (%v %s)", body, isErr, text)
	}

	// Without a quote there is only the HTML, as in a new message.
	for tool, args := range map[string]map[string]any{
		"reply_to_message": reply(map[string]any{"body": " \n", "no_quote": true}),
		"send_message":     {"to": []string{"alex@example.net"}, "subject": "Lunch", "body": " \n", "html_body": html},
	} {
		parts := sentParts(tool, args)
		if text, found := parts["text/plain"]; found || !strings.Contains(parts["text/html"], "Bring the contract.") {
			t.Errorf("%s with a blank body and no quote: text part %q, HTML part %q", tool, text, parts["text/html"])
		}
	}
}
