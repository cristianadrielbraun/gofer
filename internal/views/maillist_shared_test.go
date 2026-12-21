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

func TestMailTableAccountColumn(t *testing.T) {
	var menu, header bytes.Buffer
	if err := MailListColumnSelector().Render(t.Context(), &menu); err != nil {
		t.Fatal(err)
	}
	items := strings.Split(menu.String(), `data-mail-table-column-item="`)
	if len(items) < 4 || !strings.HasPrefix(items[1], `accountMarker"`) || !strings.HasPrefix(items[2], `account"`) || !strings.HasPrefix(items[3], `starred"`) {
		t.Error("Account must immediately follow Account Marker")
	}
	if err := MailListTableHeader("").Render(t.Context(), &header); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(header.String(), `data-mail-table-column-id="account"`) || !strings.Contains(header.String(), ">Account<") {
		t.Error("missing Account heading")
	}

	accounts := sharedListAccounts()
	accounts[0].Name = "Studio"
	accounts = append(accounts, models.Account{ID: "home", Email: "alex@example.org"})
	for _, tt := range []struct{ account, folder, label string }{
		{"work", "own-inbox", "Studio"},
		{"home", "home-inbox", "alex@example.org"},
		{"work", "support-inbox", "Support desk"},
	} {
		email := models.Email{ID: "1", AccountID: tt.account, FolderID: tt.folder, To: []models.Contact{{Name: "Project", Email: "list@example.org"}}}
		var out bytes.Buffer
		if err := MailListItemsFragment(accounts, []models.Email{email}, "inbox", 0, 1, 1, 1, "", false, "", "name", "table").Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		row := out.String()
		if strings.Count(row, `data-mail-table-cell="account"`) != 1 || strings.Count(row, "account-color-marker") != 1 ||
			!strings.Contains(row, `aria-label="`+tt.label) || !strings.Contains(row, ">"+tt.label+"<") || !strings.Contains(row, ">Project<") {
			t.Errorf("%s: want one accessible account cell and independent recipient", tt.label)
		}
		if tt.folder == "support-inbox" && (!strings.Contains(row, `data-lucide="users"`) || !strings.Contains(row, "Studio · support@example.com")) {
			t.Error("shared mailbox lacks its icon or parent")
		}
	}
}
