package handler

import (
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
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
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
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

	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{ticket}, "permanent": true}); !isErr || !strings.Contains(text, "confirm") {
		t.Fatalf("permanent delete without confirm: %v %s", isErr, text)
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

func TestMCPSendAsASharedMailbox(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()

	out, isErr, text := call("reply_to_message", map[string]any{"message_id": ticket, "body": "We are on it."})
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

// Deleting a message already in Trash removes it for good, so it takes
// confirm, as permanent does; once confirmed it goes.
func TestMCPDeleteFromTrashNeedsConfirm(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailOrganize)
	ctx := t.Context()
	inFolder := func() string {
		t.Helper()
		var folder string
		_ = db.Read().QueryRowContext(ctx, `SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, ticket).Scan(&folder)
		return folder
	}
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{ticket}}); isErr || inFolder() != "support-trash" {
		t.Fatalf("delete_messages to Trash: %s, now in %q", text, inFolder())
	}
	_, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{ticket}})
	if !isErr || !strings.Contains(text, "confirm") || !strings.Contains(text, ticket) {
		t.Fatalf("delete from Trash without confirm: %v %s", isErr, text)
	}
	if inFolder() != "support-trash" {
		t.Fatalf("refused delete still removed the message (now in %q)", inFolder())
	}
	if _, isErr, text := call("delete_messages", map[string]any{"message_ids": []string{ticket}, "confirm": true}); isErr {
		t.Fatalf("delete from Trash with confirm: %s", text)
	}
	if folder := inFolder(); folder != "" {
		t.Fatalf("confirmed delete left the message in %q", folder)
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
	var sendID string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT id FROM outgoing_sends WHERE draft_id = ?`, out["draft_id"]).Scan(&sendID); err != nil {
		t.Fatalf("the scheduled send of draft %v: %v", out["draft_id"], err)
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
