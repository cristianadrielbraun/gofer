package handler

import (
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// In managed mode the contact tools read and change the caller's own address
// book. The central database holds, as an instance upgraded from personal
// mode may, a contact under the same ID, which no tool may read or change.
func TestManagedMCPContactsAreTheUsersOwn(t *testing.T) {
	f := newManagedMCPFixture(t)
	ctx := t.Context()
	alex, sam := f.session(t, managedMCPAlex), f.session(t, managedMCPSam)
	var blakeID string
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		contact, err := db.SaveContact(ctx, managedMCPAlex, models.Contact{Name: "Blake Rivera", Email: "blake@example.com", Organization: "Example Bakery"})
		blakeID = contact.ID
		return err
	})
	if _, err := f.system.SaveContact(ctx, managedMCPAlex, models.Contact{ID: blakeID, Name: "CENTRAL-DECOY", Email: "decoy@example.org"}); err != nil {
		t.Fatal(err)
	}
	centralContact := func() string {
		t.Helper()
		contact, _, err := f.system.GetContactWithProfile(ctx, managedMCPAlex, blakeID)
		if err != nil || contact == nil {
			t.Fatalf("the central decoy: %+v, %v", contact, err)
		}
		return contact.Name + " " + contact.Email + " " + contact.Organization
	}
	decoy := centralContact()

	found, result := mcpCall[mcpContactsOut](t, alex, "search_contacts", map[string]any{"query": "Blake"})
	if result.IsError || len(found.Contacts) != 1 || found.Contacts[0].ID != blakeID || found.Contacts[0].Name != "Blake Rivera" {
		t.Fatalf("Alex finds %+v %s", found.Contacts, mcpResultText(result))
	}
	read, result := mcpCall[mcpContact](t, alex, "read_contact", map[string]any{"contact_id": blakeID})
	if result.IsError || read.Organization != "Example Bakery" || len(read.Emails) != 1 || read.Emails[0].Value != "blake@example.com" {
		t.Fatalf("Alex reads %+v %s", read, mcpResultText(result))
	}

	// Sam gets what a contact that does not exist gets, and finds nothing.
	found, result = mcpCall[mcpContactsOut](t, sam, "search_contacts", map[string]any{"query": "Blake"})
	if result.IsError || len(found.Contacts) != 0 {
		t.Fatalf("Sam finds %+v %s", found.Contacts, mcpResultText(result))
	}
	for _, tool := range []struct {
		name string
		args map[string]any
	}{
		{"read_contact", map[string]any{"contact_id": blakeID}},
		{"save_contact", map[string]any{"contact_id": blakeID, "name": "Sam was here"}},
		{"delete_contact", map[string]any{"contact_id": blakeID, "name": "Blake Rivera", "confirm": true}},
	} {
		_, result := mcpCall[map[string]any](t, sam, tool.name, tool.args)
		if !result.IsError || !strings.Contains(mcpResultText(result), "no such contact") {
			t.Fatalf("Sam's %s: %s", tool.name, mcpResultText(result))
		}
	}

	// A change keeps every field it doesn't name.
	if _, result := mcpCall[mcpChangeOut](t, alex, "save_contact", map[string]any{"contact_id": blakeID, "title": "Baker"}); result.IsError {
		t.Fatal(mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		contact, _, err := db.GetContactWithProfile(ctx, managedMCPAlex, blakeID)
		if err == nil && (contact.Title != "Baker" || contact.Name != "Blake Rivera" || contact.Email != "blake@example.com" || contact.Organization != "Example Bakery") {
			t.Errorf("Alex's contact after the change: %+v", contact)
		}
		return err
	})

	added, result := mcpCall[mcpChangeOut](t, alex, "save_contact", map[string]any{"name": "Casey Lee", "emails": []map[string]any{{"value": "casey@example.com", "label": "work"}}})
	if result.IsError {
		t.Fatal(mcpResultText(result))
	}
	caseyID, _ := added.Result["contact_id"].(string)
	if caseyID == "" {
		t.Fatalf("save_contact gave no contact_id: %v", added.Result)
	}
	if _, result := mcpCall[mcpChangeOut](t, alex, "delete_contact", map[string]any{"contact_id": caseyID, "name": "Casey Lee"}); !result.IsError || !strings.Contains(mcpResultText(result), "confirm: true") {
		t.Fatalf("a delete without confirm: %s", mcpResultText(result))
	}
	if _, result := mcpCall[mcpChangeOut](t, alex, "delete_contact", map[string]any{"contact_id": caseyID, "name": "Casey Lee", "confirm": true}); result.IsError {
		t.Fatal(mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		contact, err := db.GetContactIncludingTrash(ctx, managedMCPAlex, caseyID)
		if err == nil && (contact == nil || !contact.IsDeleted || contact.Email != "casey@example.com") {
			t.Errorf("Alex's deleted contact: %+v", contact)
		}
		return err
	})
	if _, result := mcpCall[mcpContact](t, alex, "read_contact", map[string]any{"contact_id": caseyID}); !result.IsError {
		t.Fatal("a contact in the Trash still reads")
	}

	if now := centralContact(); now != decoy {
		t.Fatalf("the central contact changed from %q to %q", decoy, now)
	}
}
