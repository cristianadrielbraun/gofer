package views

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// sharedListAccounts has one account with a folder of its own and, a level
// down, a shared mailbox's folder.
func sharedListAccounts() []models.Account {
	return []models.Account{{ID: "work", Folders: []models.Folder{
		{ID: "own-inbox", Name: "Inbox"},
		{ID: "shared", Name: "Shared", Children: []models.Folder{
			{ID: "support-inbox", Name: "Inbox", SharedMailbox: "support@example.com", SharedMailboxName: "Support desk"},
		}},
	}}}
}

// A list's cards find the shared mailbox of their folder in a lookup made
// once for the list, not by walking every folder for each card.
func TestMailListLooksSharedMailboxesUpOncePerList(t *testing.T) {
	accounts := sharedListAccounts()
	var address, name string
	look := templ.ComponentFunc(func(ctx context.Context, _ io.Writer) error {
		// No accounts to walk: the answer can only come from the lookup.
		address, name = mailListSharedMailbox(ctx, nil, models.Email{AccountID: "work", FolderID: "support-inbox"})
		return nil
	})
	if err := mailListSharedMailboxes(accounts).Render(templ.WithChildren(context.Background(), look), io.Discard); err != nil {
		t.Fatal(err)
	}
	if address != "support@example.com" || name != "Support desk" {
		t.Fatalf("looked up %q %q", address, name)
	}

	// A card rendered on its own still finds it.
	address, name = mailListSharedMailbox(context.Background(), accounts, models.Email{AccountID: "work", FolderID: "support-inbox"})
	if address != "support@example.com" || name != "Support desk" {
		t.Fatalf("walked to %q %q", address, name)
	}

	var out bytes.Buffer
	emails := []models.Email{
		{ID: "m1", AccountID: "work", FolderID: "support-inbox", Subject: "Lunch on Friday?"},
		{ID: "m2", AccountID: "work", FolderID: "own-inbox", Subject: "Team notes"},
	}
	if err := MailListItemsFragment(accounts, emails, "unified-inbox", 0, 2, 2, 2, "", false, "", "", "cards").Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(out.String(), `data-mail-card-shared-mailbox="support@example.com"`); got != 1 {
		t.Fatalf("%d cards marked with the shared mailbox, want 1", got)
	}
}
