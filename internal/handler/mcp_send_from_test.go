package handler

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type mcpFromCall = func(string, map[string]any) (map[string]any, bool, string)

// mcpFromNote is a send_message call, with more.
func mcpFromNote(more map[string]any) map[string]any {
	args := map[string]any{"to": []string{"sam@example.net"}, "subject": "Lunch on Friday?", "body": "Are you free?"}
	maps.Copy(args, more)
	return args
}

// mcpFromAnswers are the calls that answer and pass on a message of sender's,
// with more.
func mcpFromAnswers(message, sender string, more map[string]any) map[string]map[string]any {
	reply := map[string]any{"message_id": message, "recipients": []string{sender}, "body": "Yes, at noon."}
	forward := map[string]any{"message_id": message, "to": []string{"sam@example.net"}, "body": "See below."}
	maps.Copy(reply, more)
	maps.Copy(forward, more)
	return map[string]map[string]any{"reply_to_message": reply, "forward_message": forward}
}

// mcpNeedsFrom checks that a call is refused without from, or with a blank
// one, that the refusal names usual as the address Gofer would have used and
// nothing of secret, and that nothing is sent or saved.
func mcpNeedsFrom(t *testing.T, db *storage.DB, call mcpFromCall, tool string, args map[string]any, usual string, secret ...string) {
	t.Helper()
	for _, from := range []any{nil, "", " \t\n"} {
		try := maps.Clone(args)
		if from != nil {
			try["from"] = from
		}
		before := mcpWritten(t, db)
		_, isErr, text := call(tool, try)
		if !isErr || !strings.Contains(text, "from is needed") || !strings.HasSuffix(text, "would have used "+usual) {
			t.Errorf("%s %v: %v %s\nwant a refusal that names %s", tool, try, isErr, text, usual)
		}
		for _, address := range secret {
			if strings.Contains(text, address) {
				t.Errorf("%s %v tells of %s: %s", tool, try, address, text)
			}
		}
		if after := mcpWritten(t, db); after != before {
			t.Errorf("%s %v was refused and wrote %d messages or sends", tool, try, after-before)
		}
	}
}

// mcpSendsAs checks that a call goes out, and returns the From header it has.
func mcpSendsAs(t *testing.T, db *storage.DB, call mcpFromCall, tool string, args map[string]any, want string) string {
	t.Helper()
	out, isErr, text := call(tool, args)
	if isErr || out["from"] != want {
		t.Errorf("%s %v: from %v, want %s. %s", tool, args, out["from"], want, text)
		return ""
	}
	send, err := db.GetOutgoingSend(t.Context(), fmt.Sprint(out["send_id"]))
	if err != nil || send.EnvelopeFrom != want {
		t.Errorf("%s %v is queued from %q, want %s (%v)", tool, args, send.EnvelopeFrom, want, err)
	}
	return fmt.Sprint(mimeAddresses(t, send.MIMEData, "From"))
}

// With an account's own address and a shared mailbox's to send from, a message
// needs its From, sent now, later or in a draft's place. The refusal names the
// address the account given, or the first, has.
func TestMCPSendNeedsFromAmongSeveralAddresses(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(5 * time.Minute).Format(time.RFC3339)
	draft, isErr, text := call("save_draft", mcpFromNote(map[string]any{"from": "support@example.com"}))
	if isErr {
		t.Fatal(text)
	}
	hows := map[string]map[string]any{"now": nil, "later": {"send_at": at}, "account": {"account_id": "victim-account"}, "attachment": {"attachments": []map[string]any{{"filename": "menu.txt", "content_base64": "aGVsbG8="}}}}
	for _, more := range hows {
		mcpNeedsFrom(t, db, call, "send_message", mcpFromNote(more), "owner@example.com")
	}
	mcpNeedsFrom(t, db, call, "send_message", mcpFromNote(map[string]any{"draft_id": draft["draft_id"]}), "owner@example.com")

	for given, want := range map[string]string{
		"owner@example.com": "owner@example.com", " OWNER@Example.com\n": "owner@example.com",
		"support@example.com": "support@example.com", "\tSupport@EXAMPLE.com ": "support@example.com",
	} {
		for _, more := range hows {
			args := mcpFromNote(more)
			args["from"] = given
			out, isErr, text := call("send_message", args)
			if isErr || !strings.EqualFold(fmt.Sprint(out["from"]), want) {
				t.Errorf("send from %q with %v: %+v %s", given, more, out, text)
				continue
			}
			if send, err := db.GetOutgoingSend(t.Context(), fmt.Sprint(out["send_id"])); err != nil || send.EnvelopeFrom != want {
				t.Errorf("send from %q with %v leaves from %q, %v", given, more, send.EnvelopeFrom, err)
			}
		}
	}
	mcpSendsAs(t, db, call, "send_message", mcpFromNote(map[string]any{"draft_id": draft["draft_id"], "from": "support@example.com"}), "support@example.com")
}

// Two accounts with an address each are two addresses, also when the call says
// which account sends: its ID doesn't show whose it is.
func TestMCPSendNeedsFromAmongTwoAccounts(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	if err := db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	mcpSecondAccount(t, db)
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE accounts SET sort_order = 9 WHERE id = 'second-account'`); err != nil {
		t.Fatal(err)
	}
	mcpNeedsFrom(t, db, call, "send_message", mcpFromNote(nil), "owner@example.com")
	mcpNeedsFrom(t, db, call, "send_message", mcpFromNote(map[string]any{"account_id": "second-account"}), "club@example.com")
	mcpSendsAs(t, db, call, "send_message", mcpFromNote(map[string]any{"from": "club@example.com"}), "club@example.com")
	hello, _ := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", "<hello@example.com>")
	for tool, args := range mcpFromAnswers(fmt.Sprint(hello), "customer@example.net", nil) {
		mcpNeedsFrom(t, db, call, tool, args, "owner@example.com")
	}
}

// With one address there is nothing to mix up, so from can be left out. An
// address turned off doesn't count, one added by hand included, nor does an
// account that sends no mail, a second identity with the same address or
// another person's account.
func TestMCPSendNeedsNoFromWithOneAddress(t *testing.T) {
	_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
	ctx := t.Context()
	if err := db.SetSharedMailboxEnabled(ctx, "victim-account", "support@example.com", false); err != nil {
		t.Fatal(err)
	}
	for _, insert := range []string{
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username, sort_order) VALUES ('owner-local', 'owner', 'local', '', 'Local folders', '', -2)`,
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username, sort_order) VALUES ('owner-calendar', 'owner', 'dav', 'family@example.com', 'Family calendar', 'owner', -1)`,
	} {
		if _, err := db.Write().ExecContext(ctx, insert); err != nil {
			t.Fatal(err)
		}
	}
	for name, address := range map[string]string{"Front desk": "Owner@example.com", "By hand": "support@example.com"} {
		if _, err := db.SaveAccountIdentityGuarded(ctx, "owner", models.Identity{AccountID: "victim-account", Name: name, Email: address}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mcpSendsAs(t, db, call, "send_message", mcpFromNote(nil), "owner@example.com")
	hello, _ := db.GetMessageLocalIDByInternetIDInternal(ctx, "victim-account", "<hello@example.com>")
	for tool, args := range mcpFromAnswers(fmt.Sprint(hello), "customer@example.net", map[string]any{"from": " "}) {
		mcpSendsAs(t, db, call, tool, args, "owner@example.com")
	}
}

// A reply and a forward name the address they would go out from: the shared
// mailbox the message is in, the address it came to, or, when it came to none
// that the user has, as a blind copy does, the account's own.
func TestMCPAnswersNeedFromAndNameTheirAddress(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	seedSalesIdentity(t, db)
	for _, c := range []struct{ name, message, sender, usual string }{
		{"in the shared mailbox", ticket, "customer@example.net", "support@example.com"},
		{"to an identity", mcpSaveMessage(t, db, "<sales@example.net>", "alex@example.net", []string{"Sales@example.com"}, nil), "alex@example.net", "sales@example.com"},
		{"copied to an identity", mcpSaveMessage(t, db, "<copy@example.net>", "alex@example.net", []string{"dana@example.net"}, []string{"sales@example.com"}), "alex@example.net", "sales@example.com"},
		{"as a blind copy", mcpSaveMessage(t, db, "<blind@example.net>", "alex@example.net", []string{"dana@example.net"}, nil), "alex@example.net", "owner@example.com"},
		{"to an address the user no longer has", mcpSaveMessage(t, db, "<old@example.net>", "alex@example.net", []string{"former@example.com"}, nil), "alex@example.net", "owner@example.com"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for tool, args := range mcpFromAnswers(c.message, c.sender, nil) {
				mcpNeedsFrom(t, db, call, tool, args, c.usual)
				args["draft_only"] = false
				mcpNeedsFrom(t, db, call, tool, args, c.usual)
			}
			// Any address allowed today still is, one of no identity too.
			for _, from := range []string{"owner@example.com", "sales@example.com", "support@example.com", "alex@example.org"} {
				for tool, args := range mcpFromAnswers(c.message, c.sender, map[string]any{"from": from}) {
					mcpSendsAs(t, db, call, tool, args, from)
				}
			}
		})
	}
}

// A draft sends nothing, so it needs no from and is saved from the address
// Gofer uses by itself.
func TestMCPDraftsNeedNoFrom(t *testing.T) {
	_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
	drafts := mcpFromAnswers(ticket, "customer@example.net", map[string]any{"draft_only": true})
	drafts["save_draft"] = mcpFromNote(nil)
	for tool, args := range drafts {
		want := "support@example.com"
		if tool == "save_draft" {
			want = "owner@example.com"
		}
		if out, isErr, text := call(tool, args); isErr || out["status"] != "saved" || out["from"] != want {
			t.Errorf("%s without from: %+v %s, want a draft from %s", tool, out, text, want)
		}
		args["from"] = "owner@example.com"
		if out, isErr, text := call(tool, args); isErr || out["status"] != "saved" || out["from"] != "owner@example.com" {
			t.Errorf("%s with from: %+v %s", tool, out, text)
		}
	}
	var sends int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM outgoing_sends`).Scan(&sends); err != nil || sends != 0 {
		t.Fatalf("drafts queued %d sends, %v", sends, err)
	}
}

// Naming the address a refusal gives sends the message as Gofer would have
// without being told: from the same identity when two have the address, and
// under the account's name from an address at a catch-all domain, which counts
// as a second address by itself.
func TestMCPAnswersAsTheAddressTheyWereTold(t *testing.T) {
	savedAs := func(t *testing.T, db *storage.DB, call mcpFromCall, message, sender string) string {
		t.Helper()
		out, isErr, text := call("reply_to_message", mcpFromAnswers(message, sender, map[string]any{"draft_only": true})["reply_to_message"])
		if isErr {
			t.Fatal(text)
		}
		var name, address string
		if err := db.Read().QueryRowContext(t.Context(), `SELECT from_name, from_email FROM messages WHERE internet_message_id = ?`, out["draft_id"]).Scan(&name, &address); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("[%q <%s>]", name, address)
	}
	check := func(t *testing.T, db *storage.DB, call mcpFromCall, message, sender, usual string) {
		t.Helper()
		want := savedAs(t, db, call, message, sender)
		for tool, args := range mcpFromAnswers(message, sender, nil) {
			mcpNeedsFrom(t, db, call, tool, args, usual)
			for _, from := range []string{usual, " " + strings.ToUpper(usual)} {
				args["from"] = from
				if got := mcpSendsAs(t, db, call, tool, args, usual); got != want {
					t.Errorf("%s as %q goes out from %s, want %s", tool, from, got, want)
				}
			}
		}
	}

	t.Run("two identities", func(t *testing.T) {
		_, db, ticket, call := mcpWriteSession(t, MCPScopeMailSend)
		if _, err := db.SaveAccountIdentityGuarded(t.Context(), "owner", models.Identity{AccountID: "victim-account", Name: "By hand", Email: "support@example.com"}, nil); err != nil {
			t.Fatal(err)
		}
		// The one made by hand comes first.
		if _, err := db.Write().ExecContext(t.Context(), `UPDATE account_identities SET sort_order = CASE name WHEN 'By hand' THEN -1 ELSE 9 END`); err != nil {
			t.Fatal(err)
		}
		check(t, db, call, ticket, "customer@example.net", "support@example.com")
	})
	t.Run("a catch-all domain", func(t *testing.T) {
		_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
		if err := db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
			t.Fatal(err)
		}
		if err := db.SetChosenCatchAllDomainsGuarded(t.Context(), "owner", "victim-account", []string{"robin.example"}, nil); err != nil {
			t.Fatal(err)
		}
		check(t, db, call, mcpSaveMessage(t, db, "<order@example.net>", "store@example.net", []string{"orders@robin.example"}, nil), "store@example.net", "orders@robin.example")
		// To the account's one address, a reply needs no from.
		message := mcpSaveMessage(t, db, "<lunch@example.net>", "alex@example.net", []string{"owner@example.com"}, nil)
		mcpSendsAs(t, db, call, "reply_to_message", mcpFromAnswers(message, "alex@example.net", nil)["reply_to_message"], "owner@example.com")
	})
}

// For a token limited to some mailboxes only the addresses it may send as
// count, and a refusal tells of no other.
func TestMCPLimitedTokenNeedsFromAmongItsOwnAddresses(t *testing.T) {
	own, shared := mcpOwnMailboxKey("victim-account"), mcpSharedMailboxKey("victim-account", "support@example.com")
	second := mcpOwnMailboxKey("second-account")
	session := func(t *testing.T, identity bool, mailboxes ...string) (*storage.DB, string, string, mcpFromCall) {
		_, db, ticket, call := mcpWriteSessionFor(t, mailboxes, MCPScopeMailSend)
		mcpSecondAccount(t, db)
		if identity {
			seedSalesIdentity(t, db)
		}
		hello, _ := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", "<hello@example.com>")
		return db, ticket, fmt.Sprint(hello), call
	}
	answers := func(message string) map[string]map[string]any {
		return mcpFromAnswers(message, "customer@example.net", nil)
	}

	t.Run("one address of several", func(t *testing.T) {
		db, _, hello, call := session(t, false, own)
		mcpSendsAs(t, db, call, "send_message", mcpFromNote(nil), "owner@example.com")
		for tool, args := range answers(hello) {
			mcpSendsAs(t, db, call, tool, args, "owner@example.com")
		}
	})
	t.Run("the shared mailbox alone", func(t *testing.T) {
		db, ticket, _, call := session(t, true, shared)
		for tool, args := range answers(ticket) {
			mcpSendsAs(t, db, call, tool, args, "support@example.com")
		}
		// It has no address of its own to send a new message from.
		before := mcpWritten(t, db)
		_, isErr, text := call("send_message", mcpFromNote(nil))
		if !isErr || strings.Contains(text, "@") || mcpWritten(t, db) != before {
			t.Errorf("send without from: %v %s", isErr, text)
		}
	})
	t.Run("an account and its identity", func(t *testing.T) {
		db, _, hello, call := session(t, true, own)
		mcpNeedsFrom(t, db, call, "send_message", mcpFromNote(nil), "owner@example.com", "support@", "club@")
		for tool, args := range answers(hello) {
			mcpNeedsFrom(t, db, call, tool, args, "owner@example.com", "support@", "club@")
		}
	})
	t.Run("the second account and the shared mailbox", func(t *testing.T) {
		db, ticket, _, call := session(t, true, shared, second)
		mcpNeedsFrom(t, db, call, "send_message", mcpFromNote(nil), "club@example.com", "owner@", "sales@", "support@")
		for tool, args := range answers(ticket) {
			mcpNeedsFrom(t, db, call, tool, args, "support@example.com", "owner@", "sales@", "club@")
		}
	})
	// It came to the shared mailbox too, which the token may not know of.
	t.Run("a message to an address out of reach", func(t *testing.T) {
		db, _, _, call := session(t, true, own)
		message := mcpSaveMessage(t, db, "<both@example.net>", "customer@example.net", []string{"support@example.com", "owner@example.com"}, nil)
		for tool, args := range answers(message) {
			mcpNeedsFrom(t, db, call, tool, args, "owner@example.com", "support@", "club@")
		}
	})
}

// A From that can't be sent from sends nothing, and no other is used in its
// place.
func TestMCPWrongFromSendsNothing(t *testing.T) {
	refuse := func(t *testing.T, db *storage.DB, call mcpFromCall, tool string, args map[string]any) {
		t.Helper()
		before := mcpWritten(t, db)
		if out, isErr, _ := call(tool, args); !isErr {
			t.Errorf("%s %v went out from %v", tool, args, out["from"])
		}
		if after := mcpWritten(t, db); after != before {
			t.Errorf("%s %v was refused and wrote %d messages or sends", tool, args, after-before)
		}
	}
	everyTool := func(t *testing.T, db *storage.DB, call mcpFromCall, from any) {
		t.Helper()
		hello, _ := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", "<hello@example.com>")
		calls := mcpFromAnswers(fmt.Sprint(hello), "customer@example.net", map[string]any{"from": from})
		calls["send_message"] = mcpFromNote(map[string]any{"account_id": "victim-account", "from": from})
		for tool, args := range calls {
			refuse(t, db, call, tool, args)
		}
	}

	t.Run("not an address", func(t *testing.T) {
		_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
		for _, from := range []any{nil, "owner", "owner@example.com, support@example.com", "@example.com"} {
			everyTool(t, db, call, from)
		}
		// One of no account needs the account that sends it.
		refuse(t, db, call, "send_message", mcpFromNote(map[string]any{"from": "alex@example.org"}))
	})
	t.Run("turned off", func(t *testing.T) {
		_, db, _, call := mcpWriteSession(t, MCPScopeMailSend)
		if err := db.SetSharedMailboxEnabled(t.Context(), "victim-account", "support@example.com", false); err != nil {
			t.Fatal(err)
		}
		everyTool(t, db, call, "support@example.com")
	})
	t.Run("out of the token's reach", func(t *testing.T) {
		_, db, _, call := mcpWriteSessionFor(t, []string{mcpOwnMailboxKey("victim-account")}, MCPScopeMailSend)
		everyTool(t, db, call, "support@example.com")
	})
}
