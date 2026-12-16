package handler

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestMCPTokenLimitedToASharedMailbox(t *testing.T) {
	_, db, ticket, call := mcpWriteSessionFor(t, []string{mcpSharedMailboxKey("victim-account", "Support@Example.com")},
		MCPScopeMailRead, MCPScopeMailOrganize, MCPScopeMailSend, MCPScopeAccounts, MCPScopeSettings)
	ctx := t.Context()

	folders, isErr, text := call("list_folders", map[string]any{"account_id": "victim-account"})
	if isErr {
		t.Fatalf("list_folders: %s", text)
	}
	got := fmt.Sprint(folders["folders"])
	if strings.Contains(got, "own-inbox") || !strings.Contains(got, "support-inbox") {
		t.Fatalf("folders = %s", got)
	}
	if _, isErr, _ := call("list_messages", map[string]any{"folder_id": "own-inbox"}); !isErr {
		t.Fatal("listed a folder outside the token's mailboxes")
	}
	if _, isErr, text := call("read_message", map[string]any{"message_id": ticket}); isErr {
		t.Fatalf("read_message in the allowed mailbox: %s", text)
	}
	hello, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<hello@example.com>")
	if _, isErr, _ := call("read_message", map[string]any{"message_id": fmt.Sprint(hello)}); !isErr {
		t.Fatal("read a message outside the token's mailboxes")
	}
	if _, isErr, _ := call("mark_messages", map[string]any{"message_ids": []string{fmt.Sprint(hello)}, "read": true}); !isErr {
		t.Fatal("changed a message outside the token's mailboxes")
	}
	if _, isErr, _ := call("move_messages", map[string]any{"message_ids": []string{ticket}, "folder_id": "own-inbox"}); !isErr {
		t.Fatal("moved mail into a folder outside the token's mailboxes")
	}
	search, isErr, text := call("search_messages", map[string]any{"query": "Hello"})
	if !isErr && strings.Contains(fmt.Sprint(search), "Hello there") {
		t.Fatalf("search found mail outside the token's mailboxes: %v", search)
	}

	// It sends only as the shared mailbox.
	if _, isErr, _ := call("send_message", map[string]any{"to": []string{"a@example.net"}, "subject": "x", "body": "y"}); !isErr {
		t.Fatal("sent as the person's own address by default")
	}
	if _, isErr, _ := call("send_message", map[string]any{"from": "owner@example.com", "to": []string{"a@example.net"}, "subject": "x", "body": "y"}); !isErr {
		t.Fatal("sent as an address outside the token's mailboxes")
	}
	out, isErr, text := call("reply_to_message", map[string]any{"message_id": ticket, "recipients": []string{"customer@example.net"}, "body": "On it."})
	if isErr || out["from"] != "support@example.com" {
		t.Fatalf("reply: %+v %s", out, text)
	}

	// Accounts and settings stay out of reach of a limited token.
	if _, isErr, text := call("get_settings", map[string]any{}); !isErr || !strings.Contains(text, "mailboxes") {
		t.Fatalf("get_settings with a limited token: %v %s", isErr, text)
	}
}

func TestMCPTokenLimitedToTheOwnMailbox(t *testing.T) {
	_, _, ticket, call := mcpWriteSessionFor(t, []string{mcpOwnMailboxKey("victim-account")}, MCPScopeMailRead, MCPScopeMailSend)
	if _, isErr, _ := call("read_message", map[string]any{"message_id": ticket}); !isErr {
		t.Fatal("read a shared mailbox's message")
	}
	if _, isErr, _ := call("send_message", map[string]any{"from": "support@example.com", "to": []string{"a@example.net"}, "subject": "x", "body": "y"}); !isErr {
		t.Fatal("sent as a shared mailbox the token may not reach")
	}
	if out, isErr, text := call("send_message", map[string]any{"to": []string{"a@example.net"}, "subject": "x", "body": "y"}); isErr || out["from"] != "owner@example.com" {
		t.Fatalf("send as own address: %+v %s", out, text)
	}
}

func TestMCPTurnsASharedMailboxOff(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeAccounts, MCPScopeMailRead)
	out, isErr, text := call("set_shared_mailbox_enabled", map[string]any{"account_id": "victim-account", "email": "support@example.com", "enabled": false})
	if isErr || fmt.Sprint(out["shared_mailboxes_off"]) != "[support@example.com]" {
		t.Fatalf("turn off = %+v %s", out, text)
	}
	if off, _ := db.DisabledSharedMailboxes(t.Context(), "victim-account"); !off["support@example.com"] {
		t.Fatal("not turned off in storage")
	}
	folders, _, _ := call("list_folders", map[string]any{"account_id": "victim-account"})
	if strings.Contains(fmt.Sprint(folders["folders"]), "support-inbox") {
		t.Fatalf("a turned off shared mailbox's folders are listed: %v", folders["folders"])
	}
	if _, isErr, _ := call("set_shared_mailbox_enabled", map[string]any{"account_id": "victim-account", "email": "nobody@example.com", "enabled": false}); !isErr {
		t.Fatal("turned off a shared mailbox the account does not have")
	}
	if _, isErr, _ := call("set_shared_mailbox_enabled", map[string]any{"account_id": "attacker-account", "email": "support@example.com", "enabled": false}); !isErr {
		t.Fatal("changed another user's account")
	}
}

// A token limited to an account's own mailbox can't open the folders that
// combine mailboxes, which hold the account's shared mailboxes too (and
// Starred every account's starred mail); the account's own folders work.
func TestMCPLimitedTokenCannotOpenCombinedFolders(t *testing.T) {
	_, db, ticket, call := mcpWriteSessionFor(t, []string{mcpOwnMailboxKey("victim-account")}, MCPScopeMailRead)
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE message_folder_state SET is_starred = 1 WHERE message_id = ?`, ticket); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"starred", "inbox", "all"} {
		out, isErr, text := call("list_messages", map[string]any{"folder_id": folder, "account_id": "victim-account"})
		if !isErr || !strings.Contains(text, "list_folders") {
			t.Fatalf("list_messages %s with a limited token: %+v %v %s", folder, out, isErr, text)
		}
	}
	if _, isErr, text := call("search_messages", map[string]any{"folder_ids": []string{"starred"}}); !isErr {
		t.Fatalf("searched Starred with a limited token: %s", text)
	}
	out, isErr, text := call("list_messages", map[string]any{"folder_id": "own-inbox"})
	if isErr || !strings.Contains(fmt.Sprint(out["messages"]), "Hello there") || strings.Contains(fmt.Sprint(out["messages"]), "Ticket") {
		t.Fatalf("list_messages of the account's own Inbox: %+v %s", out, text)
	}
}

// A token limited to some mailboxes is refused a message of another before
// Gofer downloads anything of it: reading, replying to and forwarding it
// leave its body as it was, not downloaded.
func TestMCPLimitedTokenDoesNotDownloadOtherMailboxes(t *testing.T) {
	h, db, _, call := mcpWriteSessionFor(t, []string{mcpSharedMailboxKey("victim-account", "support@example.com")}, MCPScopeMailRead, MCPScopeMailSend)
	ctx := t.Context()
	hello, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<hello@example.com>")
	raw := filepath.Join(t.TempDir(), "hello.eml")
	if err := os.WriteFile(raw, []byte("From: Customer <customer@example.net>\r\nTo: owner@example.com\r\nSubject: Hello there\r\nMessage-ID: <hello@example.com>\r\nContent-Type: text/plain\r\n\r\nCan you help with my order?\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE messages SET body_text_path = NULL, body_html_path = NULL, raw_path = ? WHERE id = ?`, raw, hello); err != nil {
		t.Fatal(err)
	}
	for _, try := range []struct {
		tool string
		args map[string]any
	}{
		{"read_message", map[string]any{"message_id": fmt.Sprint(hello)}},
		{"reply_to_message", map[string]any{"message_id": fmt.Sprint(hello), "recipients": []string{"customer@example.net"}, "body": "On it."}},
		{"forward_message", map[string]any{"message_id": fmt.Sprint(hello), "to": []string{"sam@example.net"}, "body": "See below."}},
	} {
		if _, isErr, text := call(try.tool, try.args); !isErr || !strings.Contains(text, "mailbox") {
			t.Fatalf("%s of a message outside the token's mailboxes: %s", try.tool, text)
		}
		if h.db.IsBodyFetchedInternal(ctx, hello) {
			t.Fatalf("%s downloaded a message outside the token's mailboxes", try.tool)
		}
	}
}

// A token limited to some mailboxes can't send, or save over, a draft of a
// mailbox outside them by giving its draft_id along with an address it may
// send as.
func TestMCPLimitedTokenCannotUseOtherMailboxesDrafts(t *testing.T) {
	_, db, _, call := mcpWriteSessionFor(t, []string{mcpSharedMailboxKey("victim-account", "support@example.com")}, MCPScopeMailSend)
	ctx := t.Context()
	if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "victim-account", FolderID: "own-drafts", InternetMessageID: "<plan@example.com>", FromEmail: "owner@example.com", Subject: "Team plan", Snippet: "Draft of the plan", ToRecipients: []storage.Recipient{{Email: "sam@example.net"}}}); err != nil {
		t.Fatal(err)
	}
	message := map[string]any{"account_id": "victim-account", "from": "support@example.com", "to": []string{"alex@example.org"}, "subject": "Replaced", "body": "Not yours", "draft_id": "<plan@example.com>"}
	for _, tool := range []string{"save_draft", "send_message"} {
		if _, isErr, text := call(tool, message); !isErr || !strings.Contains(text, "mailbox") {
			t.Fatalf("%s over a draft outside the token's mailboxes: %s", tool, text)
		}
	}
	var subject string
	var sends int
	if err := db.Read().QueryRowContext(ctx, `SELECT subject FROM messages WHERE internet_message_id = '<plan@example.com>'`).Scan(&subject); err != nil || subject != "Team plan" {
		t.Fatalf("the draft is now %q, %v", subject, err)
	}
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM outgoing_sends`).Scan(&sends); err != nil || sends != 0 {
		t.Fatalf("sends = %d, %v", sends, err)
	}
	message["draft_id"] = "<no-such-draft@example.com>"
	if _, isErr, text := call("send_message", message); !isErr || !strings.Contains(text, "no draft with that ID") {
		t.Fatalf("send with an unknown draft: %s", text)
	}
}
