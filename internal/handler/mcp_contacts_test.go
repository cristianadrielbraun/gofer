package handler

import (
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestMCPContactsAddChangeFindAndDelete(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	ctx := t.Context()
	theirs, err := db.SaveContact(ctx, "attacker", models.Contact{Name: "Alex Hidden", Email: "alex.hidden@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeContactsRead, MCPScopeContactsManage}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)

	saved, r := mcpCall[mcpChangeOut](t, session, "save_contact", map[string]any{"name": "Alex Example", "organization": "Example Ltd", "notes": "Lunch on Friday?",
		"emails": []map[string]string{{"value": "alex@example.com", "label": "work"}, {"value": "alex.home@example.net", "label": "home"}},
		"phones": []map[string]string{{"value": "+39 055 0100", "label": "mobile"}}})
	id, _ := saved.Result["contact_id"].(string)
	if r.IsError || id == "" {
		t.Fatalf("save_contact = %+v %s", saved, mcpResultText(r))
	}

	found, r := mcpCall[mcpContactsOut](t, session, "search_contacts", map[string]any{"query": "Alex"})
	if r.IsError || len(found.Contacts) != 1 || found.Contacts[0].ID != id {
		t.Fatalf("search_contacts = %+v %s", found, mcpResultText(r))
	}

	// Only the title changes; the addresses, numbers and notes stay.
	if _, r := mcpCall[mcpChangeOut](t, session, "save_contact", map[string]any{"contact_id": id, "title": "Buyer"}); r.IsError {
		t.Fatalf("change title: %s", mcpResultText(r))
	}
	got, r := mcpCall[mcpContact](t, session, "read_contact", map[string]any{"contact_id": id})
	if r.IsError || got.Title != "Buyer" || got.Notes != "Lunch on Friday?" || got.Organization != "Example Ltd" || len(got.Emails) != 2 ||
		got.Emails[0] != (mcpLabeled{Value: "alex@example.com", Label: "work"}) || got.Emails[1].Value != "alex.home@example.net" ||
		len(got.Phones) != 1 || got.Phones[0].Value != "+39 055 0100" {
		t.Fatalf("read_contact = %+v %s", got, mcpResultText(r))
	}

	for name, args := range map[string]map[string]any{
		"another user's contact": {"contact_id": theirs.ID, "title": "x"},
		"nothing to call it":     {"name": " "},
	} {
		if _, r := mcpCall[mcpChangeOut](t, session, "save_contact", args); !r.IsError {
			t.Errorf("%s: saved", name)
		}
	}
	if _, r := mcpCall[mcpContact](t, session, "read_contact", map[string]any{"contact_id": theirs.ID}); !r.IsError {
		t.Fatal("read another user's contact")
	}

	if _, r := mcpCall[mcpChangeOut](t, session, "delete_contact", map[string]any{"contact_id": id, "name": "Alex Example"}); !r.IsError || !strings.Contains(mcpResultText(r), "confirm") {
		t.Fatalf("delete without confirm: %s", mcpResultText(r))
	}
	if out, r := mcpCall[mcpChangeOut](t, session, "delete_contact", map[string]any{"contact_id": id, "name": "Alex Example", "confirm": true}); r.IsError || out.Result["deleted"] != true {
		t.Fatalf("delete_contact = %+v %s", out, mcpResultText(r))
	}
	if trashed, err := db.ContactInTrash(ctx, "owner", id); err != nil || !trashed {
		t.Fatalf("deleted contact not in the Trash: %v", err)
	}
	if _, r := mcpCall[mcpContact](t, session, "read_contact", map[string]any{"contact_id": id}); !r.IsError {
		t.Fatal("read a contact in the Trash")
	}
	if _, r := mcpCall[mcpChangeOut](t, session, "delete_contact", map[string]any{"contact_id": theirs.ID, "name": "Alex Hidden", "confirm": true}); !r.IsError || !strings.Contains(mcpResultText(r), "no such contact") {
		t.Fatal("deleted another user's contact")
	}
}

func TestMCPContactsRefusedToLimitedTokensAndReadOnlyOnes(t *testing.T) {
	_, db, srv := mcpTestServer(t)
	ctx := t.Context()
	_, limited, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeContactsRead}, Mailboxes: []string{mcpOwnMailboxKey("victim-account")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, r := mcpCall[mcpContactsOut](t, mcpConnect(t, srv, limited), "search_contacts", map[string]any{"query": "a"}); !r.IsError || !strings.Contains(mcpResultText(r), "contacts") {
		t.Fatalf("limited token searched contacts: %s", mcpResultText(r))
	}
	_, reader, err := db.CreateMCPToken(ctx, storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeContactsRead}})
	if err != nil {
		t.Fatal(err)
	}
	if _, r := mcpCall[mcpChangeOut](t, mcpConnect(t, srv, reader), "save_contact", map[string]any{"name": "Alex Example"}); !r.IsError || !strings.Contains(mcpResultText(r), MCPScopeContactsManage) {
		t.Fatalf("read-only token saved a contact: %s", mcpResultText(r))
	}
}

// A change made through MCP must never take a contact off the accounts and
// address books Gofer Sync keeps it on: the form carries them as the
// editor does, without the contact's home and Gofer Local.
func TestMCPContactFormKeepsSyncPlaces(t *testing.T) {
	contact := models.Contact{ID: "c1", Name: "Alex Example", Email: "alex@example.com", EmailLabel: "work",
		SaveTargets: []string{"local", "account:a1", "book:b1", "book:b2"}}
	form := mcpContactForm(contact, &models.ContactProfile{Home: "account:a1", SyncEnabled: true})
	if form.Get("save_targets") != "book:b1,book:b2" || form.Get("sync_enabled") != "on" || form.Get("email") != "alex@example.com" || form.Get("email_label") != "work" {
		t.Fatalf("form = %v", form)
	}
	if form := mcpContactForm(contact, &models.ContactProfile{Home: "local"}); form.Has("sync_enabled") || form.Get("save_targets") != "account:a1,book:b1,book:b2" {
		t.Fatalf("form with Gofer Sync off = %v", form)
	}
}
