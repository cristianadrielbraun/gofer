package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// A shared mailbox's identity the server gave no answer for says why for
// each provider: a JMAP server that won't let the login send from the
// mailbox sends from the login's own account, and an unreachable SMTP server
// just couldn't be asked.
func TestSharedIdentityUnknownSenderSaysWhy(t *testing.T) {
	identity := models.Identity{ID: "support", Email: "support@example.com", SharedMailbox: "support@example.com", SharedState: "active", SenderCheck: "unknown"}
	for provider, want := range map[string]string{
		"jmap": `data-account-identity-sender-check="own-account"`,
		"imap": `data-account-identity-sender-check="unknown"`,
	} {
		var out bytes.Buffer
		data := models.AccountIdentitiesData{Account: models.Account{ID: "work", Provider: provider}}
		if err := accountIdentitySharedStatus(data, identity).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("%s: missing %s in %s", provider, want, out.String())
		}
	}
	var out bytes.Buffer
	data := models.AccountIdentitiesData{Account: models.Account{ID: "work", Provider: "jmap"}}
	if err := accountIdentitySharedStatus(data, identity).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "goes out through your own account") {
		t.Errorf("JMAP text missing: %s", out.String())
	}
}

// A shared mailbox's identity is turned on or off with a switch, labelled
// with its name; one of a mailbox no longer shared or turned off has none.
func TestSharedIdentitySwitch(t *testing.T) {
	data := models.AccountIdentitiesData{Account: models.Account{ID: "work", Provider: "imap"}}
	render := func(identity models.Identity) string {
		var out bytes.Buffer
		if err := accountIdentitySharedSwitch(data, identity).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	identity := models.Identity{ID: "support", Name: "Support desk", Email: "support@example.com", SharedMailbox: "support@example.com", SharedState: "active"}
	on := render(identity)
	if !strings.Contains(on, `role="switch"`) || !strings.Contains(on, " checked") || !strings.Contains(on, `aria-label="Offer Support desk as a sender"`) || !strings.Contains(on, `type="checkbox"`) || !strings.Contains(on, `name="active" value="true"`) {
		t.Fatalf("switch of an identity on:\n%s", on)
	}
	identity.SharedState = "disabled"
	if off := render(identity); !strings.Contains(off, `role="switch"`) || strings.Contains(off, " checked") {
		t.Fatalf("switch of an identity off:\n%s", off)
	}
	for _, state := range []string{"inactive", "mailbox_off"} {
		identity.SharedState = state
		if html := render(identity); strings.Contains(html, "switch") {
			t.Errorf("%s: has a switch:\n%s", state, html)
		}
	}
	if html := render(models.Identity{ID: "own", Email: "owner@example.com"}); html != "" {
		t.Errorf("an identity of the account's own has a switch:\n%s", html)
	}
}

// A new name for a shared mailbox redraws only its row's summary, so focus
// stays where the user is, and any error above the list.
func TestSharedMailboxNameRedrawsOnlyItsSummary(t *testing.T) {
	var out bytes.Buffer
	data := SharedMailboxesPanelData{AccountID: "work", Mailboxes: []SharedMailboxChoice{{Email: "support@example.com", Name: "Support", DefaultName: "Support", Enabled: true}}}
	if err := SharedMailboxesPanel(data).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	for _, want := range []string{
		`id="shared-mailboxes-panel-work-0-summary"`,
		`hx-target="#shared-mailboxes-panel-work-0-summary" hx-select="#shared-mailboxes-panel-work-0-summary" hx-select-oob="#shared-mailboxes-panel-work-error"`,
		`id="shared-mailboxes-panel-work-error"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s in\n%s", want, html)
		}
	}
}

// A server's answer on a shared mailbox's sender is said in plain words; the
// server's own reply is kept apart, closed until opened.
func TestSharedSenderCheckKeepsTheServersReplyApart(t *testing.T) {
	data := models.AccountIdentitiesData{Account: models.Account{ID: "work", Provider: "imap"}}
	for check, sentence := range map[string]string{
		"rejected": "The server refused this address as a sender.</p>",
		"unknown":  "The server gave no final answer on this address as a sender.</p>",
	} {
		var out bytes.Buffer
		identity := models.Identity{ID: "support", Email: "support@example.com", SharedMailbox: "support@example.com", SharedState: "active", SenderCheck: check, SenderCheckMessage: "553 Not allowed"}
		if err := accountIdentitySharedStatus(data, identity).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		html := out.String()
		reply := strings.Index(html, "553 Not allowed")
		content := strings.Index(html, `data-slot="collapsible-content"`)
		if !strings.Contains(html, sentence) || !strings.Contains(html, "Server&#39;s reply") || reply < 0 || content < 0 || reply < content || strings.Count(html, "553 Not allowed") != 1 {
			t.Errorf("%s:\n%s", check, html)
		}
	}
}
