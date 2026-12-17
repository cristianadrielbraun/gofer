package handler

import (
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// An assistant sees and changes how much of an account's mail is kept on
// the server as the Keep mail and Folders dialogs do, for the caller's own
// accounts only.
func TestManagedMCPKeepsMailLocally(t *testing.T) {
	f := newManagedMCPFixture(t)
	ctx := t.Context()
	accounts := map[string]string{}
	for user, email := range map[string]string{managedMCPAlex: "alex@example.com", managedMCPSam: "sam@example.com"} {
		account, err := f.accounts.CreateAccount(ctx, user, &models.CreateAccountRequest{Provider: "imap", EmailAddress: email, DisplayName: "Work",
			IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com", Username: email, Password: "synthetic"})
		if err != nil {
			t.Fatal(err)
		}
		accounts[user] = account.ID
		f.inStore(t, user, func(db *storage.DB) error {
			return db.UpsertFolders(ctx, []storage.UpsertFolderInput{
				{ID: account.ID + "-inbox", AccountID: account.ID, RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true},
				{ID: account.ID + "-trash", AccountID: account.ID, RemoteID: "Trash", Name: "Trash", Role: "trash", Selectable: true},
			})
		})
	}
	alex := accounts[managedMCPAlex]
	session := f.session(t, managedMCPAlex)

	listed, _ := mcpCall[mcpListAccountsOut](t, session, "list_accounts", nil)
	if len(listed.Accounts) != 1 || listed.Accounts[0].KeepMailLocally != "when_opened" {
		t.Fatalf("list_accounts = %+v, want when_opened", listed.Accounts)
	}
	status, result := mcpCall[mcpKeepMailOut](t, session, "get_keep_mail_locally", map[string]any{"account_id": alex})
	if result.IsError || status.Level != "when_opened" || len(status.Levels) != 4 || !status.FolderSwitches || status.MaxMessageBytes == 0 {
		t.Fatalf("get_keep_mail_locally = %+v (%s)", status, mcpResultText(result))
	}
	// Keeping only opened mail, folders have nothing to include.
	if _, result := mcpCall[mcpFolder](t, session, "set_folder_kept_locally", map[string]any{"folder_id": alex + "-trash", "included": true}); !result.IsError {
		t.Fatal("folder switched while keeping only opened mail")
	}
	if _, result := mcpCall[mcpKeepMailOut](t, session, "download_keep_mail_over_limit", map[string]any{"account_id": alex}); !result.IsError {
		t.Fatal("downloaded over the limit while keeping only opened mail")
	}
	for _, level := range []string{"", "days:7", "sometimes"} {
		if _, result := mcpCall[mcpKeepMailOut](t, session, "set_keep_mail_locally", map[string]any{"account_id": alex, "level": level}); !result.IsError || !strings.Contains(mcpResultText(result), "when_opened, days:30") {
			t.Fatalf("level %q: %s, want refused", level, mcpResultText(result))
		}
	}
	status, result = mcpCall[mcpKeepMailOut](t, session, "set_keep_mail_locally", map[string]any{"account_id": alex, "level": "days:90"})
	if result.IsError || status.Level != "days:90" {
		t.Fatalf("set_keep_mail_locally = %+v (%s)", status, mcpResultText(result))
	}

	folders, _ := mcpCall[mcpListFoldersOut](t, session, "list_folders", map[string]any{"account_id": alex})
	included := map[string]bool{}
	for _, folder := range folders.Folders {
		if folder.KeptLocally == nil {
			t.Fatalf("list_folders: %s has no kept_locally", folder.ID)
		}
		included[folder.ID] = folder.KeptLocally.Included
	}
	if !included[alex+"-inbox"] || included[alex+"-trash"] || len(included) != 2 {
		t.Fatalf("list_folders included = %v, want the Inbox only", included)
	}
	folder, result := mcpCall[mcpFolder](t, session, "set_folder_kept_locally", map[string]any{"folder_id": alex + "-trash", "included": true})
	if result.IsError || folder.ID != alex+"-trash" || folder.KeptLocally == nil || !folder.KeptLocally.Included {
		t.Fatalf("set_folder_kept_locally = %+v (%s)", folder, mcpResultText(result))
	}
	f.inStore(t, managedMCPAlex, func(db *storage.DB) error {
		choice, err := db.FolderKeepContent(ctx, managedMCPAlex, alex+"-trash")
		if err == nil && choice != models.FolderKeepContentOn {
			t.Errorf("Trash stored %q, want on", choice)
		}
		return err
	})
	if _, result := mcpCall[mcpKeepMailOut](t, session, "retry_keep_mail_locally", map[string]any{"account_id": alex}); result.IsError {
		t.Fatalf("retry_keep_mail_locally: %s", mcpResultText(result))
	}
	if _, result := mcpCall[mcpKeepMailOut](t, session, "download_keep_mail_over_limit", map[string]any{"account_id": alex}); result.IsError {
		t.Fatalf("download_keep_mail_over_limit: %s", mcpResultText(result))
	}

	// Sam's account and folders are out of reach.
	sam := accounts[managedMCPSam]
	if _, result := mcpCall[mcpKeepMailOut](t, session, "set_keep_mail_locally", map[string]any{"account_id": sam, "level": "all"}); !result.IsError {
		t.Fatal("changed another person's account")
	}
	if _, result := mcpCall[mcpFolder](t, session, "set_folder_kept_locally", map[string]any{"folder_id": sam + "-inbox", "included": false}); !result.IsError {
		t.Fatal("changed another person's folder")
	}
	f.inStore(t, managedMCPSam, func(db *storage.DB) error {
		level, err := db.AccountKeepContent(ctx, managedMCPSam, sam)
		if err == nil && level != models.KeepContentWhenOpened {
			t.Errorf("Sam's level = %q", level)
		}
		return err
	})
}
