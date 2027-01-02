package handler

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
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

// A conversation can reach into a mailbox a limited token may not: its count,
// and whether it is read, come only from the mailboxes the token may reach.
func TestMCPLimitedTokenCountsOnlyItsMailboxesConversations(t *testing.T) {
	own, shared := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "Support@Example.com")
	for _, tc := range []struct {
		name          string
		mailboxes     []string
		folder        string
		count, unread int // of the conversation, as the token should see them
	}{
		{"every mailbox", nil, "own-inbox", 3, 1},
		{"its own mailbox", []string{own}, "own-inbox", 2, 0},
		{"the shared mailbox", []string{shared}, "support-inbox", 0, 1},
		{"both mailboxes", []string{own, shared}, "own-inbox", 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, db, _, call := mcpWriteSessionFor(t, tc.mailboxes, MCPScopeMailRead)
			ctx := t.Context()
			if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "victim-account", FolderID: "own-sent", InternetMessageID: "<answer@example.com>", FromEmail: "owner@example.com", Subject: "Re: Hello there", Snippet: "Of course", ToRecipients: []storage.Recipient{{Email: "customer@example.net"}}}); err != nil {
				t.Fatal(err)
			}
			mcpSaveTestBodies(t, db)
			// The customer's message, the answer and the shared mailbox's
			// ticket are one conversation, and only the ticket is unread.
			if _, err := db.Write().ExecContext(ctx, `UPDATE messages SET thread_id = 'order' WHERE account_id = 'victim-account'`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Write().ExecContext(ctx, `UPDATE message_folder_state SET is_read = (folder_id != 'support-inbox')`); err != nil {
				t.Fatal(err)
			}
			for _, args := range []map[string]any{{"folder_id": tc.folder}, {"folder_id": tc.folder, "from": "customer"}} {
				page, isErr, text := call("list_messages", args)
				if isErr {
					t.Fatalf("list_messages %v: %s", args, text)
				}
				messages, _ := page["messages"].([]any)
				if len(messages) != 1 {
					t.Fatalf("list_messages %v = %+v, want one conversation", args, messages)
				}
				row := messages[0].(map[string]any)
				if got, _ := row["thread_count"].(float64); int(got) != tc.count {
					t.Errorf("list_messages %v: thread_count = %v, want %d", args, row["thread_count"], tc.count)
				}
				read, isErr, text := call("read_message", map[string]any{"message_id": row["id"]})
				if isErr {
					t.Fatalf("read_message: %s", text)
				}
				if got, _ := read["thread_count"].(float64); int(got) != tc.count {
					t.Errorf("read_message: thread_count = %v, want %d", read["thread_count"], tc.count)
				}
				if read["read"] != (tc.unread == 0) {
					t.Errorf("read_message: read = %v with %d unread in the token's mailboxes", read["read"], tc.unread)
				}
			}
		})
	}
}

// A limited token gets the signatures its mailboxes use, not the others'.
func TestMCPLimitedTokenListsItsMailboxesSignatures(t *testing.T) {
	own, shared := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "support@example.com")
	for _, tc := range []struct {
		name      string
		mailboxes []string
		want      string
	}{
		{"every mailbox", nil, "Alias Forward New Reply Shared Unused"},
		{"its own mailbox", []string{own}, "Alias Forward New Reply"},
		{"the shared mailbox", []string{shared}, "Shared"},
		{"another account", []string{mcpOwnMailboxKey("second-account")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, db, _, call := mcpWriteSessionFor(t, tc.mailboxes, MCPScopeMailRead)
			ctx := t.Context()
			mcpSecondAccount(t, db)
			ids := map[string]string{}
			for _, name := range []string{"New", "Reply", "Forward", "Alias", "Shared", "Unused"} {
				signature, err := db.SaveSignature(ctx, "owner", models.Signature{Name: name, TextBody: name + " signature"})
				if err != nil {
					t.Fatal(err)
				}
				ids[name] = signature.ID
			}
			if err := db.SaveAccountSignatureSettings(ctx, "owner", models.AccountSignatureSettings{AccountID: "victim-account", NewSignatureID: ids["New"], ReplySignatureID: ids["Reply"], ForwardSignatureID: ids["Forward"], NewEnabled: true, ReplyEnabled: true, ForwardEnabled: true}); err != nil {
				t.Fatal(err)
			}
			if _, err := db.SaveAccountIdentityGuarded(ctx, "owner", models.Identity{AccountID: "victim-account", Name: "Sales", Email: "sales@example.com", SignatureID: ids["Alias"]}, nil); err != nil {
				t.Fatal(err)
			}
			if result, err := db.Write().ExecContext(ctx, `UPDATE account_identities SET signature_id = ? WHERE id IN (SELECT identity_id FROM shared_mailbox_identities WHERE mailbox_email = 'support@example.com')`, ids["Shared"]); err != nil {
				t.Fatal(err)
			} else if n, _ := result.RowsAffected(); n != 1 {
				t.Fatalf("the shared mailbox has %d identities", n)
			}
			out, isErr, text := call("list_signatures", map[string]any{})
			if isErr {
				t.Fatalf("list_signatures: %s", text)
			}
			var names []string
			for _, s := range out["signatures"].([]any) {
				names = append(names, s.(map[string]any)["name"].(string))
			}
			if got := strings.Join(names, " "); got != tc.want {
				t.Fatalf("signatures = %q, want %q", got, tc.want)
			}
		})
	}
}

// mcpSecondAccount adds another account of the owner's, with a folder.
func mcpSecondAccount(t *testing.T, db *storage.DB) {
	t.Helper()
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, display_name, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username)
		VALUES ('second-account', 'owner', 'imap', 'club@example.com', 'Club', '127.0.0.1', 1, 'tls', '127.0.0.1', 1, 'tls', 'club@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "second-inbox", AccountID: "second-account", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
		{ID: "second-drafts", AccountID: "second-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true},
	}); err != nil {
		t.Fatal(err)
	}
}

// To a limited token, an ID of something in another mailbox reads just like
// an ID of nothing, so it can't find out what those mailboxes hold.
func TestMCPLimitedTokenCannotTellOtherMailboxesIDsApart(t *testing.T) {
	_, db, ticket, call := mcpWriteSessionFor(t, []string{mcpOwnMailboxKey("victim-account")}, MCPScopeMailRead, MCPScopeMailOrganize, MCPScopeMailSend)
	ctx := t.Context()
	mcpSecondAccount(t, db)
	for _, draft := range []storage.DraftMessageInput{
		{AccountID: "victim-account", FolderID: "support-drafts", InternetMessageID: "<refund@example.com>", FromEmail: "support@example.com", Subject: "Refund"},
		{AccountID: "second-account", FolderID: "second-drafts", InternetMessageID: "<picnic@example.com>", FromEmail: "club@example.com", Subject: "Picnic"},
	} {
		if _, err := db.SaveDraftMessage(ctx, draft); err != nil {
			t.Fatal(err)
		}
	}
	picnic, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "second-account", "<picnic@example.com>")

	type args = map[string]any
	folder := func(folderID, path, account string) args {
		return args{"folder_id": folderID, "folder": path, "account": account, "confirm": true}
	}
	discard := func(accountID, draftID, subject, account string) args {
		return args{"account_id": accountID, "draft_id": draftID, "subject": subject, "account": account}
	}
	compose := func(accountID, draftID string) args {
		return args{"account_id": accountID, "draft_id": draftID, "to": []string{"alex@example.org"}, "subject": "Replaced", "body": "Not yours"}
	}
	for _, try := range []struct {
		tool  string
		none  args
		other []args
	}{
		{"read_message", args{"message_id": "999999"}, []args{{"message_id": ticket}, {"message_id": fmt.Sprint(picnic)}}},
		{"mark_messages", args{"message_ids": []string{"999999"}, "read": true}, []args{{"message_ids": []string{ticket}, "read": true}}},
		{"reply_to_message", args{"message_id": "999999", "recipients": []string{"customer@example.net"}, "body": "On it."}, []args{{"message_id": ticket, "recipients": []string{"customer@example.net"}, "body": "On it."}}},
		{"forward_message", args{"message_id": "999999", "to": []string{"alex@example.org"}}, []args{{"message_id": ticket, "to": []string{"alex@example.org"}}}},
		{"list_messages", args{"folder_id": "no-such-folder"}, []args{{"folder_id": "support-inbox"}, {"folder_id": "second-inbox"}}},
		{"search_messages", args{"folder_ids": []string{"no-such-folder"}}, []args{{"folder_ids": []string{"support-inbox"}}, {"folder_ids": []string{"second-inbox"}}}},
		{"mark_folder_read", args{"folder_id": "no-such-folder"}, []args{{"folder_id": "support-inbox"}, {"folder_id": "second-inbox"}}},
		// A right name is answered like a wrong one: it confirms nothing.
		{"empty_folder", folder("no-such-folder", "Trash", "owner@example.com"), []args{
			folder("support-trash", "support@example.com/Trash", "owner@example.com"), folder("support-trash", "Trash", "owner@example.com"), folder("second-inbox", "Inbox", "club@example.com"), folder("second-inbox", "x", "x")}},
		{"discard_draft", discard("victim-account", "<none@example.com>", "Refund", "owner@example.com"), []args{
			discard("victim-account", "<refund@example.com>", "Refund", "owner@example.com"), discard("victim-account", "<refund@example.com>", "x", "x"), discard("second-account", "<picnic@example.com>", "Picnic", "club@example.com"),
			discard("second-account", "<picnic@example.com>", "x", "x"), discard("second-account", "<none@example.com>", "Picnic", "club@example.com")}},
		{"save_draft", compose("victim-account", "<none@example.com>"), []args{compose("victim-account", "<refund@example.com>")}},
		{"save_draft", compose("no-such-account", ""), []args{compose("second-account", ""), compose("second-account", "<picnic@example.com>")}},
		{"list_folders", args{"account_id": "no-such-account"}, []args{{"account_id": "second-account"}}},
		{"list_identities", args{"account_id": "no-such-account"}, []args{{"account_id": "second-account"}}},
		{"search_messages", args{"account_id": "no-such-account", "query": "Picnic"}, []args{{"account_id": "second-account", "query": "Picnic"}}},
	} {
		_, isErr, want := call(try.tool, try.none)
		if !isErr || want == "" {
			t.Fatalf("%s %v isn't refused: %q", try.tool, try.none, want)
		}
		for _, other := range try.other {
			if _, isErr, got := call(try.tool, other); !isErr || got != want {
				t.Errorf("%s %v = %q, want the answer to an ID of nothing, %q", try.tool, other, got, want)
			}
		}
	}
	// Nothing was changed on the way.
	for account, draft := range map[string]string{"victim-account": "<refund@example.com>", "second-account": "<picnic@example.com>"} {
		if info, err := db.GetDraftProviderInfoInternal(ctx, account, draft); err != nil || info == nil {
			t.Errorf("draft %s is gone: %v", draft, err)
		}
	}
}

// What is being sent from another mailbox isn't named to a limited token
// either.
func TestMCPLimitedTokenCannotSeeOtherMailboxesSends(t *testing.T) {
	_, db, _, call := mcpWriteSessionFor(t, []string{mcpOwnMailboxKey("victim-account")}, MCPScopeMailSend)
	ctx := t.Context()
	mine, isErr, text := call("send_message", map[string]any{"to": []string{"a@example.net"}, "subject": "Lunch on Friday?", "body": "Noon?"})
	if isErr {
		t.Fatalf("send_message: %s", text)
	}
	id := fmt.Sprint(mine["send_id"])
	if _, isErr, text := call("get_send_status", map[string]any{"send_id": id}); isErr {
		t.Fatalf("get_send_status of its own: %s", text)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE outgoing_sends SET envelope_from = 'support@example.com' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	_, _, want := call("get_send_status", map[string]any{"send_id": "no-such-send"})
	if _, isErr, got := call("get_send_status", map[string]any{"send_id": id, "cancel": true}); !isErr || got != want {
		t.Fatalf("get_send_status of the shared mailbox's = %q, want %q", got, want)
	}
}

// Space around a folder's ID doesn't get a limited token into it: the routes
// ignore the space, so the check does too.
func TestMCPLimitedTokenSpacesAroundAFolderID(t *testing.T) {
	_, db, ticket, call := mcpWriteSessionFor(t, []string{mcpOwnMailboxKey("victim-account")}, MCPScopeMailRead, MCPScopeMailOrganize)
	ctx := t.Context()
	if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "victim-account", FolderID: "support-trash", InternetMessageID: "<old@example.net>", FromEmail: "customer@example.net", Subject: "Old question", ToRecipients: []storage.Recipient{{Email: "support@example.com"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE message_folder_state SET is_read = 0 WHERE message_id = ?`, ticket); err != nil {
		t.Fatal(err)
	}
	for _, space := range []string{" ", "\t", "\u00a0"} {
		for _, try := range []struct {
			tool   string
			folder string
		}{{"list_messages", "support-inbox"}, {"mark_folder_read", "support-inbox"}, {"empty_folder", "support-trash"}, {"list_messages", "inbox"}, {"mark_folder_read", "inbox"}} {
			for _, id := range []string{space + try.folder, try.folder + space} {
				args := map[string]any{"folder_id": id}
				if try.tool == "empty_folder" {
					args["folder"], args["account"], args["confirm"] = "support@example.com/Trash", "owner@example.com", true
				}
				if _, isErr, text := call(try.tool, args); !isErr || !strings.Contains(text, "mailboxes") {
					t.Errorf("%s of %q: %v %s", try.tool, id, isErr, text)
				}
			}
		}
	}
	var unread, trashed int
	if err := db.Read().QueryRowContext(ctx, `
		SELECT (SELECT COUNT(*) FROM message_folder_state WHERE message_id = ? AND is_read = 0),
		       (SELECT COUNT(*) FROM message_folder_state WHERE folder_id = 'support-trash' AND is_deleted = 0)`, ticket).Scan(&unread, &trashed); err != nil {
		t.Fatal(err)
	}
	if unread != 1 || trashed != 1 {
		t.Fatalf("the shared mailbox has %d unread and %d in Trash, want 1 and 1", unread, trashed)
	}
	// A folder it may reach still opens with a space.
	if _, isErr, text := call("list_messages", map[string]any{"folder_id": " own-inbox"}); isErr {
		t.Fatalf("list_messages of its own Inbox: %s", text)
	}
}

// A token without the shared mailbox can't send or save a draft as its
// address, however it is written and whether or not Gofer has a From address
// for it, and can't see or cancel what is sent as it.
func TestMCPLimitedTokenCannotSendAsTheSharedMailbox(t *testing.T) {
	for _, state := range []struct {
		name  string
		setup string
	}{
		{"with a From address", ""},
		{"without a From address", `DELETE FROM account_identities WHERE LOWER(email) = 'support@example.com'`},
		{"with a From address of the person's own", `DELETE FROM shared_mailbox_identities WHERE mailbox_email = 'support@example.com'`},
		{"turned off", `UPDATE shared_mailboxes SET enabled = 0 WHERE email = 'support@example.com'`},
	} {
		t.Run(state.name, func(t *testing.T) {
			_, db, _, call := mcpWriteSessionFor(t, []string{mcpOwnMailboxKey("victim-account")}, MCPScopeMailSend)
			ctx := t.Context()
			if state.setup != "" {
				if result, err := db.Write().ExecContext(ctx, state.setup); err != nil {
					t.Fatal(err)
				} else if n, _ := result.RowsAffected(); n != 1 {
					t.Fatalf("the setup changed %d rows", n)
				}
			}
			for _, from := range []string{"support@example.com", " support@example.com", "support@example.com\t", " Support@Example.com "} {
				for _, tool := range []string{"send_message", "save_draft"} {
					for _, account := range []string{"", "victim-account"} {
						if _, isErr, _ := call(tool, map[string]any{"account_id": account, "from": from, "to": []string{"alex@example.org"}, "subject": "Refund", "body": "Approved."}); !isErr {
							t.Errorf("%s as %q with account_id %q went through", tool, from, account)
						}
					}
				}
			}
			var saved int
			if err := db.Read().QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM outgoing_sends) + (SELECT COUNT(*) FROM messages WHERE subject = 'Refund')`).Scan(&saved); err != nil || saved != 0 {
				t.Fatalf("%d sends and drafts were made, %v", saved, err)
			}

			mine, isErr, text := call("send_message", map[string]any{"from": " owner@example.com", "to": []string{"alex@example.org"}, "subject": "Lunch on Friday?", "body": "Noon?"})
			if isErr || mine["from"] != "owner@example.com" {
				t.Fatalf("send as its own address: %+v %s", mine, text)
			}
			id := fmt.Sprint(mine["send_id"])
			if _, isErr, text := call("get_send_status", map[string]any{"send_id": id}); isErr {
				t.Fatalf("get_send_status of its own: %s", text)
			}
			if _, err := db.Write().ExecContext(ctx, `UPDATE outgoing_sends SET envelope_from = 'support@example.com' WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
			if _, isErr, _ := call("get_send_status", map[string]any{"send_id": id, "cancel": true}); !isErr {
				t.Fatal("canceled what the shared mailbox sends")
			}
		})
	}
}

// A draft moved to another mailbox belongs to that mailbox from then on: a
// token for the mailbox it left can't change, send or discard it, and one for
// the mailbox it is in can.
func TestMCPLimitedTokenDraftMovedToAnotherMailbox(t *testing.T) {
	own, shared := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "support@example.com")
	for _, tc := range []struct {
		name, mailbox, from string
		allowed             bool
	}{
		{"the mailbox it left", own, "owner@example.com", false},
		{"the mailbox it is in", shared, "support@example.com", true},
	} {
		for _, tool := range []string{"save_draft", "send_message", "discard_draft"} {
			t.Run(tc.name+"/"+tool, func(t *testing.T) {
				_, db, _, call := mcpWriteSessionFor(t, []string{tc.mailbox}, MCPScopeMailRead, MCPScopeMailSend)
				ctx := t.Context()
				if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{AccountID: "victim-account", FolderID: "own-drafts", InternetMessageID: "<plan@example.com>", FromEmail: "owner@example.com", Subject: "Team plan"}); err != nil {
					t.Fatal(err)
				}
				id, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<plan@example.com>")
				if err := db.MoveMessagesAndQueueForUser(ctx, []int64{id}, "own-drafts", "support-drafts", "owner"); err != nil {
					t.Fatal(err)
				}
				args := map[string]any{"account_id": "victim-account", "draft_id": "<plan@example.com>"}
				if tool != "discard_draft" {
					args["from"], args["to"], args["subject"], args["body"] = tc.from, []string{"alex@example.org"}, "Changed plan", "New text"
				} else {
					args["subject"], args["account"] = "Team plan", "owner@example.com"
				}
				_, isErr, text := call(tool, args)
				if tc.allowed {
					if isErr {
						t.Fatalf("%s in its own mailbox: %s", tool, text)
					}
					return
				}
				if !isErr || !strings.Contains(text, "no draft with that ID") {
					t.Fatalf("%s of a draft now in another mailbox: %v %s", tool, isErr, text)
				}
				var subject, folder string
				if err := db.Read().QueryRowContext(ctx, `SELECT m.subject, mfs.folder_id FROM messages m JOIN message_folder_state mfs ON mfs.message_id = m.id AND mfs.is_deleted = 0 WHERE m.id = ?`, id).Scan(&subject, &folder); err != nil || subject != "Team plan" || folder != "support-drafts" {
					t.Fatalf("the draft is now %q in %q, %v", subject, folder, err)
				}
			})
		}
	}
}

// mcpTwoCopies puts the ticket in the person's own Inbox too, unread and not
// starred, while the shared mailbox's copy is read and starred.
func mcpTwoCopies(t *testing.T, db *storage.DB, ticket string) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE message_folder_state SET remote_uid = 7, is_read = 1, is_starred = 1, is_draft = 0 WHERE message_id = ?`, ticket); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read, is_starred) VALUES (?, 'own-inbox', 77, 0, 0)`, ticket); err != nil {
		t.Fatal(err)
	}
}

// mcpCopies describes a message's copies, as "folder read starred" each.
func mcpCopies(t *testing.T, db *storage.DB, ticket string) string {
	t.Helper()
	rows, err := db.Read().QueryContext(t.Context(), `SELECT folder_id, is_read, is_starred FROM message_folder_state WHERE message_id = ? AND is_deleted = 0 ORDER BY folder_id`, ticket)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var folder string
		var read, starred int
		if err := rows.Scan(&folder, &read, &starred); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%s %d %d", folder, read, starred))
	}
	return strings.Join(out, ", ")
}

// A message in two mailboxes is one message to Gofer. A limited token sees
// and changes the copy in its own mailbox, and the other stays as it was.
func TestMCPLimitedTokenMessageInTwoMailboxes(t *testing.T) {
	own, shared := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "support@example.com")
	const ownCopy, sharedCopy = "own-inbox 0 0", "support-inbox 1 1"
	scopes := []string{MCPScopeMailRead, MCPScopeMailOrganize, MCPScopeMailSend}

	t.Run("read", func(t *testing.T) {
		for _, tc := range []struct {
			mailbox, folder string
			state           bool
		}{{own, "own-inbox", false}, {shared, "support-inbox", true}} {
			_, db, ticket, call := mcpWriteSessionFor(t, []string{tc.mailbox}, scopes...)
			mcpTwoCopies(t, db, ticket)
			read, isErr, text := call("read_message", map[string]any{"message_id": ticket})
			if isErr || read["folder_id"] != tc.folder || read["read"] != tc.state || (read["starred"] == true) != tc.state {
				t.Errorf("read_message for %s: %+v %s", tc.folder, read, text)
			}
			found, isErr, text := call("search_messages", map[string]any{"query": "Ticket"})
			messages, _ := found["messages"].([]any)
			if isErr || len(messages) != 1 {
				t.Fatalf("search_messages for %s: %+v %s", tc.folder, found, text)
			}
			if row := messages[0].(map[string]any); row["folder_id"] != tc.folder || row["read"] != tc.state || (row["starred"] == true) != tc.state {
				t.Errorf("search_messages for %s: %+v", tc.folder, row)
			}
		}
	})

	for _, tc := range []struct {
		name      string
		mailboxes []string
		tool      string
		args      map[string]any
		want      string
	}{
		{"mark its own", []string{own}, "mark_messages", map[string]any{"read": true, "starred": false}, "own-inbox 1 0, " + sharedCopy},
		{"mark the shared mailbox's", []string{shared}, "mark_messages", map[string]any{"read": false, "starred": false}, ownCopy + ", support-inbox 0 0"},
		{"mark with every mailbox", nil, "mark_messages", map[string]any{"read": true, "starred": false}, "own-inbox 1 0, support-inbox 1 0"},
		{"mark with both mailboxes", []string{own, shared}, "mark_messages", map[string]any{"read": true, "starred": false}, "own-inbox 1 0, support-inbox 1 0"},
		{"delete its own", []string{own}, "delete_messages", nil, "own-trash 0 0, " + sharedCopy},
		{"delete the shared mailbox's", []string{shared}, "delete_messages", nil, ownCopy + ", support-trash 1 1"},
		{"move the shared mailbox's", []string{shared}, "move_messages", map[string]any{"folder_id": "support-trash"}, ownCopy + ", support-trash 1 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, db, ticket, call := mcpWriteSessionFor(t, tc.mailboxes, scopes...)
			mcpTwoCopies(t, db, ticket)
			args := map[string]any{"message_ids": []string{ticket}}
			for key, value := range tc.args {
				args[key] = value
			}
			if _, isErr, text := call(tc.tool, args); isErr {
				t.Fatalf("%s: %s", tc.tool, text)
			}
			if got := mcpCopies(t, db, ticket); got != tc.want {
				t.Fatalf("the copies are now %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("delete the shared mailbox's for good", func(t *testing.T) {
		_, db, ticket, call := mcpWriteSessionFor(t, []string{shared}, scopes...)
		mcpTwoCopies(t, db, ticket)
		read, _, _ := call("read_message", map[string]any{"message_id": ticket})
		if _, isErr, text := call("delete_messages", toTrash(ticket)); isErr {
			t.Fatalf("delete_messages: %s", text)
		}
		out, isErr, text := call("delete_messages_for_good", forGood(ticket, fmt.Sprint(read["subject"])))
		if isErr {
			t.Fatalf("delete_messages_for_good: %s", text)
		}
		if result, _ := out["result"].(map[string]any); result["still_in"] != nil {
			t.Errorf("the answer tells of the other mailbox's copy: %v", result)
		}
		if got := mcpCopies(t, db, ticket); got != ownCopy {
			t.Fatalf("the copies are now %q, want %q", got, ownCopy)
		}
	})

	t.Run("mark a folder read", func(t *testing.T) {
		_, db, ticket, call := mcpWriteSessionFor(t, []string{own}, scopes...)
		mcpTwoCopies(t, db, ticket)
		if _, err := db.Write().ExecContext(t.Context(), `UPDATE message_folder_state SET is_read = 0 WHERE message_id = ?`, ticket); err != nil {
			t.Fatal(err)
		}
		if _, isErr, text := call("mark_folder_read", map[string]any{"folder_id": "own-inbox"}); isErr {
			t.Fatalf("mark_folder_read: %s", text)
		}
		if got := mcpCopies(t, db, ticket); got != "own-inbox 1 0, support-inbox 0 1" {
			t.Fatalf("the copies are now %q", got)
		}
	})

	// It was sent to the shared mailbox, and a rule on the server copied it to
	// the person: each token answers as the mailbox it is for.
	t.Run("reply", func(t *testing.T) {
		for mailbox, from := range map[string]string{own: "owner@example.com", shared: "support@example.com"} {
			_, db, ticket, call := mcpWriteSessionFor(t, []string{mailbox}, scopes...)
			mcpTwoCopies(t, db, ticket)
			if _, err := db.Write().ExecContext(t.Context(), `UPDATE message_recipients SET email = 'support@example.com' WHERE message_id = ? AND kind = 'to'`, ticket); err != nil {
				t.Fatal(err)
			}
			out, isErr, text := call("reply_to_message", map[string]any{"message_id": ticket, "recipients": []string{"customer@example.net"}, "body": "On it."})
			if isErr || out["from"] != from {
				t.Errorf("reply with a token for %s: %+v %s", mailbox, out, text)
			}
		}
	})

	// A tag, and on JMAP the word to the server that it is spam, go on every
	// copy, so those are refused rather than reaching the other mailbox.
	t.Run("changes to every copy", func(t *testing.T) {
		_, db, ticket, call := mcpWriteSessionFor(t, []string{own}, scopes...)
		mcpTwoCopies(t, db, ticket)
		for _, remove := range []bool{false, true} {
			if _, isErr, text := call("tag_messages", map[string]any{"message_ids": []string{ticket}, "tag": "Urgent", "remove": remove}); !isErr || !strings.Contains(text, "every copy") {
				t.Errorf("tag_messages with remove %v: %v %s", remove, isErr, text)
			}
		}
		if _, err := db.Write().ExecContext(t.Context(), `UPDATE accounts SET provider = 'jmap' WHERE id = 'victim-account'`); err != nil {
			t.Fatal(err)
		}
		if _, isErr, text := call("mark_spam", map[string]any{"message_ids": []string{ticket}}); !isErr || !strings.Contains(text, "every copy") {
			t.Errorf("mark_spam on JMAP: %v %s", isErr, text)
		}
		if got := mcpCopies(t, db, ticket); got != ownCopy+", "+sharedCopy {
			t.Errorf("the copies are now %q", got)
		}
		var labels int
		if err := db.Read().QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM message_labels WHERE message_id = ?) + (SELECT COUNT(*) FROM label_mutation_queue)`, ticket).Scan(&labels); err != nil || labels != 0 {
			t.Errorf("%d tags were set, %v", labels, err)
		}
	})
}

// A limited token is told only the tags on mail it may reach.
func TestMCPLimitedTokenListsItsMailboxesTags(t *testing.T) {
	own, shared := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "Support@Example.com")
	for _, tc := range []struct {
		name      string
		mailboxes []string
		want      string
	}{
		{"every mailbox", nil, "Family Refunds Trips Unused"},
		{"its own mailbox", []string{own}, "Family Trips"},
		{"the shared mailbox", []string{shared}, "Refunds Trips"},
		{"another account", []string{mcpOwnMailboxKey("second-account")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, db, ticket, call := mcpWriteSessionFor(t, tc.mailboxes, MCPScopeMailRead)
			ctx := t.Context()
			mcpSecondAccount(t, db)
			hello, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<hello@example.com>")
			var shared int64
			if _, err := fmt.Sscan(ticket, &shared); err != nil {
				t.Fatal(err)
			}
			for tag, messages := range map[string][]int64{"Family": {hello}, "Refunds": {shared}, "Trips": {hello, shared}} {
				for _, id := range messages {
					if _, err := db.AddMessageLabel(ctx, id, "victim-account", storage.LabelInput{Name: tag, ProviderID: tag, ProviderType: storage.LabelProviderKeyword}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := db.UpsertLabels(ctx, []storage.LabelInput{{AccountID: "victim-account", Name: "Unused", ProviderID: "Unused", ProviderType: storage.LabelProviderKeyword}}); err != nil {
				t.Fatal(err)
			}
			out, isErr, text := call("list_tags", map[string]any{})
			if isErr {
				t.Fatalf("list_tags: %s", text)
			}
			var names []string
			for _, tag := range out["tags"].([]any) {
				names = append(names, tag.(map[string]any)["name"].(string))
			}
			if got := strings.Join(names, " "); got != tc.want {
				t.Fatalf("tags = %q, want %q", got, tc.want)
			}
		})
	}
}

// A token without an account's own mailbox isn't told what is wrong with that
// mailbox's sync, which can name its folders.
func TestMCPLimitedTokenSyncError(t *testing.T) {
	own, shared := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "support@example.com")
	for _, tc := range []struct {
		name      string
		mailboxes []string
		told      bool
	}{{"every mailbox", nil, true}, {"its own mailbox", []string{own}, true}, {"the shared mailbox", []string{shared}, false}} {
		t.Run(tc.name, func(t *testing.T) {
			_, db, _, call := mcpWriteSessionFor(t, tc.mailboxes, MCPScopeMailRead)
			if _, err := db.Write().ExecContext(t.Context(), `UPDATE accounts SET email_sync_error = 'could not open the folder Club' WHERE id = 'victim-account'`); err != nil {
				t.Fatal(err)
			}
			out, isErr, text := call("list_accounts", map[string]any{})
			if isErr {
				t.Fatalf("list_accounts: %s", text)
			}
			account := out["accounts"].([]any)[0].(map[string]any)
			if account["email"] != "owner@example.com" || (account["sync_error"] != nil) != tc.told {
				t.Fatalf("list_accounts = %+v, want the sync error told: %v", account, tc.told)
			}
		})
	}
}

// Trying addresses doesn't tell a limited token which ones exist in a mailbox
// it may not reach: its answers name only the address it gave.
func TestMCPLimitedTokenCannotTellOtherMailboxesAddressesApart(t *testing.T) {
	const stranger = "nobody@example.com"
	own, shared := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "support@example.com")
	for _, tc := range []struct {
		name, mailbox, message, other string
		setup                         string
	}{
		{"the shared mailbox's", own, "own", "support@example.com", ""},
		{"a shared mailbox's turned off", own, "own", "support@example.com", `UPDATE shared_mailboxes SET enabled = 0 WHERE email = 'support@example.com'`},
		{"the person's", shared, "shared", "owner@example.com", ""},
		{"the person's other one", shared, "shared", "sales@example.com", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, db, ticket, call := mcpWriteSessionFor(t, []string{tc.mailbox}, MCPScopeMailRead, MCPScopeMailSend)
			ctx := t.Context()
			if _, err := db.SaveAccountIdentityGuarded(ctx, "owner", models.Identity{AccountID: "victim-account", Name: "Sales", Email: "sales@example.com"}, nil); err != nil {
				t.Fatal(err)
			}
			if tc.setup != "" {
				if _, err := db.Write().ExecContext(ctx, tc.setup); err != nil {
					t.Fatal(err)
				}
			}
			message := ticket
			if tc.message == "own" {
				id, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<hello@example.com>")
				message = fmt.Sprint(id)
			}
			// answer is a refusal, with the address tried taken out of it.
			answer := func(tool string, args map[string]any, address string) string {
				t.Helper()
				_, isErr, text := call(tool, args)
				if !isErr {
					t.Fatalf("%s with %s went through", tool, address)
				}
				return strings.ReplaceAll(text, address, "ADDRESS")
			}
			send := func(address, account string) string {
				return answer("send_message", map[string]any{"account_id": account, "from": address, "to": []string{"alex@example.org"}, "subject": "Lunch on Friday?", "body": "Noon?"}, address)
			}
			reply := func(address string) string {
				return answer("reply_to_message", map[string]any{"message_id": message, "recipients": []string{"customer@example.net", address}, "body": "On it."}, address)
			}
			if got, want := send(tc.other, ""), send(stranger, ""); got != want {
				t.Errorf("send as %s: %q, want the answer to an unknown address, %q", tc.other, got, want)
			}
			if got, want := reply(tc.other), reply(stranger); got != want {
				t.Errorf("reply to %s: %q, want the answer to an unknown address, %q", tc.other, got, want)
			}
			// With the account named, a token for its own mailbox may send as
			// an address Gofer doesn't know, so only the other compares.
			if tc.mailbox == shared {
				if got, want := send(tc.other, "victim-account"), send(stranger, "victim-account"); got != want {
					t.Errorf("send as %s through the account: %q, want %q", tc.other, got, want)
				}
			}
		})
	}
}

// An address the person added for a shared mailbox by hand is the shared
// mailbox's, so it is listed to the tokens that may send as it.
func TestMCPLimitedTokenListsTheAddressesItMaySendAs(t *testing.T) {
	own, shared := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "support@example.com")
	for mailbox, want := range map[string]bool{own: false, shared: true} {
		_, db, _, call := mcpWriteSessionFor(t, []string{mailbox}, MCPScopeMailRead)
		if _, err := db.Write().ExecContext(t.Context(), `DELETE FROM shared_mailbox_identities WHERE mailbox_email = 'support@example.com'`); err != nil {
			t.Fatal(err)
		}
		for _, tool := range []string{"list_accounts", "list_identities"} {
			args := map[string]any{}
			out, isErr, text := call(tool, args)
			if isErr {
				t.Fatalf("%s: %s", tool, text)
			}
			listed := fmt.Sprint(out["identities"])
			if tool == "list_accounts" {
				listed = fmt.Sprint(out["accounts"].([]any)[0].(map[string]any)["identities"])
			}
			if strings.Contains(listed, "support@example.com") != want {
				t.Errorf("%s for %s lists %s, want the shared mailbox's address %v", tool, mailbox, listed, want)
			}
		}
	}
}

// How much mail an account keeps on the server is counted for all of its
// mailboxes, so a token for only some of them doesn't get it.
func TestManagedMCPLimitedTokenKeptMailNumbers(t *testing.T) {
	f := newManagedMCPFixture(t)
	ctx := t.Context()
	var ids []string
	for _, email := range []string{"alex@example.com", "club@example.com"} {
		account, err := f.accounts.CreateAccount(ctx, managedMCPAlex, &models.CreateAccountRequest{Provider: "imap", EmailAddress: email, DisplayName: "Work",
			IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com", Username: email, Password: "synthetic"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, account.ID)
		f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
			return db.UpsertFolders(ctx, []storage.UpsertFolderInput{
				{ID: account.ID + "-inbox", AccountID: account.ID, RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
			})
		})
	}
	mine, other := ids[0], ids[1]
	_, secret, err := f.system.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: managedMCPAlex, Scopes: []string{MCPScopeMailRead}, Mailboxes: []string{mcpOwnMailboxKey(mine)}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, f.server, secret)
	if status, r := mcpCall[mcpKeepMailOut](t, session, "get_keep_mail_locally", map[string]any{"account_id": mine}); r.IsError || status.AccountID != mine {
		t.Fatalf("get_keep_mail_locally of the token's account = %+v (%s)", status, mcpResultText(r))
	}
	_, none := mcpCall[mcpKeepMailOut](t, session, "get_keep_mail_locally", map[string]any{"account_id": "no-such-account"})
	if _, r := mcpCall[mcpKeepMailOut](t, session, "get_keep_mail_locally", map[string]any{"account_id": other}); !r.IsError || mcpResultText(r) != mcpResultText(none) {
		t.Fatalf("get_keep_mail_locally of another account = %s", mcpResultText(r))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		return db.UpsertFolders(ctx, []storage.UpsertFolderInput{
			{ID: mine + "-support", AccountID: mine, RemoteID: "Shared Folders/support@example.com/INBOX", Name: "INBOX", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "inbox"},
		})
	})
	if _, r := mcpCall[mcpKeepMailOut](t, session, "get_keep_mail_locally", map[string]any{"account_id": mine}); !r.IsError || !strings.Contains(mcpResultText(r), "some of the account's mailboxes") {
		t.Fatalf("get_keep_mail_locally with a mailbox out of reach = %s", mcpResultText(r))
	}
	// How much is kept is chosen for the account's own mailbox, so a token for
	// the shared one alone isn't told in list_accounts either.
	for mailbox, told := range map[string]bool{mcpOwnMailboxKey(mine): true, mcpSharedMailboxKey(mine, "support@example.com"): false} {
		_, secret, err := f.system.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: managedMCPAlex, Scopes: []string{MCPScopeMailRead}, Mailboxes: []string{mailbox}})
		if err != nil {
			t.Fatal(err)
		}
		list, r := mcpCall[mcpListAccountsOut](t, mcpConnect(t, f.server, secret), "list_accounts", map[string]any{})
		if r.IsError || len(list.Accounts) != 1 || (list.Accounts[0].KeepMailLocally != "") != told {
			t.Fatalf("list_accounts for %s = %+v (%s), want the kept mail told: %v", mailbox, list.Accounts, mcpResultText(r), told)
		}
	}
}
