package storage

import (
	"errors"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func findVisibilityTestFolder(folders []models.Folder, id string) (models.Folder, bool) {
	for _, folder := range folders {
		if folder.ID == id {
			return folder, true
		}
		if found, ok := findVisibilityTestFolder(folder.Children, id); ok {
			return found, true
		}
	}
	return models.Folder{}, false
}

func TestFolderVisibilityPersistsAndSurvivesSync(t *testing.T) {
	db := seedManagedFolders(t)
	ctx := t.Context()

	get := func(id string) models.Folder {
		t.Helper()
		tree, err := db.AccountFolderTree(ctx, "acc")
		if err != nil {
			t.Fatal(err)
		}
		folder, ok := findVisibilityTestFolder(tree, id)
		if !ok {
			t.Fatalf("folder %s missing", id)
		}
		return folder
	}

	// Existing folders must be visible by default.
	if get("acc_dunes").Hidden || get("acc_trips").Hidden {
		t.Fatal("folders must be visible by default")
	}

	// Hide a nested folder.
	if err := db.SetFolderVisibility(ctx, "default", "acc_dunes", false); err != nil {
		t.Fatal(err)
	}
	if !get("acc_dunes").Hidden {
		t.Fatal("folder was not hidden")
	}

	// Provider synchronization must preserve visibility.
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{
			ID: "acc_dunes", AccountID: "acc",
			ParentID: "acc_coast",
			RemoteID: "Trips/Coast/Dunes",
			Name:     "Dunes Updated",
			Icon:     "folder", Role: "custom",
			Selectable: true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if !get("acc_dunes").Hidden {
		t.Fatal("sync reset visibility")
	}

	// Parent visibility must not overwrite child preferences.
	if err := db.SetFolderVisibility(ctx, "default", "acc_trips", false); err != nil {
		t.Fatal(err)
	}
	if !get("acc_trips").Hidden || !get("acc_dunes").Hidden {
		t.Fatal("nested visibility was not preserved")
	}

	if err := db.SetFolderVisibility(ctx, "default", "acc_trips", true); err != nil {
		t.Fatal(err)
	}
	if get("acc_trips").Hidden || !get("acc_dunes").Hidden {
		t.Fatal("showing parent changed child preference")
	}

	// Show the nested folder again.
	if err := db.SetFolderVisibility(ctx, "default", "acc_dunes", true); err != nil {
		t.Fatal(err)
	}
	if get("acc_dunes").Hidden {
		t.Fatal("folder remained hidden")
	}

	// Visible is the default: no stored override is needed.
	var count int
	err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM app_settings
		 WHERE user_id = ? AND key = ?`,
		"default", "folder_visible:acc_dunes",
	).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("visible preference remains: count=%d err=%v", count, err)
	}
}

func TestFolderVisibilityRefusesUnauthorizedAndInactive(t *testing.T) {
	db := seedManagedFolders(t)
	ctx := t.Context()

	if err := db.SetFolderVisibility(
		ctx, "someone-else", "acc_dunes", false,
	); !errors.Is(err, ErrFolderNotManaged) {
		t.Fatalf("foreign write = %v", err)
	}

	if _, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET discovery_state = 'missing'
		 WHERE id = 'acc_dunes'`,
	); err != nil {
		t.Fatal(err)
	}

	if err := db.SetFolderVisibility(
		ctx, "default", "acc_dunes", false,
	); !errors.Is(err, ErrFolderNotManaged) {
		t.Fatalf("inactive folder write = %v", err)
	}

	var count int
	err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM app_settings
		 WHERE key = 'folder_visible:acc_dunes'`,
	).Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("unauthorized preference written: count=%d err=%v", count, err)
	}
}

func TestFolderVisibilityRejectsSystemRoles(t *testing.T) {
	db := seedManagedFolders(t)
	ctx := t.Context()

	protectedRoles := []string{
		"inbox",
		"sent",
		"drafts",
		"trash",
		"junk",
		"spam",
		"archive",
		"outbox",
		"starred",
		"scheduled",
		"snoozed",
		"future-system-role",
		"",
	}

	for _, role := range protectedRoles {
		t.Run("role="+role, func(t *testing.T) {
			_, err := db.Write().ExecContext(ctx,
				`UPDATE folders SET role = ? WHERE id = 'acc_dunes'`,
				role,
			)
			if err != nil {
				t.Fatal(err)
			}

			// Neither Hide nor Show may modify a protected folder.
			for _, visible := range []bool{false, true} {
				err := db.SetFolderVisibility(
					ctx, "default", "acc_dunes", visible,
				)
				if !errors.Is(err, ErrFolderNotManaged) {
					t.Fatalf(
						"role=%q visible=%v: expected rejection, got %v",
						role, visible, err,
					)
				}
			}

			// Rejected operations must not create preferences.
			var count int
			err = db.Read().QueryRowContext(ctx,
				`SELECT COUNT(*) FROM app_settings
                 WHERE user_id = 'default'
                   AND key = 'folder_visible:acc_dunes'`,
			).Scan(&count)

			if err != nil || count != 0 {
				t.Fatalf(
					"role=%q unexpected preference: count=%d err=%v",
					role, count, err,
				)
			}
		})
	}

	// Restore a normal folder role and verify it remains manageable.
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET role = 'custom'
         WHERE id = 'acc_dunes'`,
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := db.SetFolderVisibility(
		ctx, "default", "acc_dunes", false,
	); err != nil {
		t.Fatalf("custom folder cannot be hidden: %v", err)
	}

	if err := db.SetFolderVisibility(
		ctx, "default", "acc_dunes", true,
	); err != nil {
		t.Fatalf("custom folder cannot be shown: %v", err)
	}
}

func TestFolderVisibilitySystemRoleOverridesSavedPreference(t *testing.T) {
	db := seedManagedFolders(t)
	ctx := t.Context()

	get := func() models.Folder {
		t.Helper()
		tree, err := db.AccountFolderTree(ctx, "acc")
		if err != nil {
			t.Fatal(err)
		}
		folder, ok := findVisibilityTestFolder(tree, "acc_dunes")
		if !ok {
			t.Fatal("folder missing")
		}
		return folder
	}

	// Initially custom: hiding is allowed.
	if err := db.SetFolderVisibility(
		ctx, "default", "acc_dunes", false,
	); err != nil {
		t.Fatal(err)
	}
	if !get().Hidden {
		t.Fatal("custom folder should be hidden")
	}

	// IMAP reclassifies the folder as a system folder.
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET role = 'inbox'
         WHERE id = 'acc_dunes'`)
	if err != nil {
		t.Fatal(err)
	}

	// The old preference must not hide a system folder.
	if get().Hidden {
		t.Fatal("system folder hidden by old preference")
	}

	// If it becomes custom again, its preference is preserved.
	_, err = db.Write().ExecContext(ctx,
		`UPDATE folders SET role = 'custom'
         WHERE id = 'acc_dunes'`)
	if err != nil {
		t.Fatal(err)
	}

	if !get().Hidden {
		t.Fatal("original custom visibility preference was lost")
	}
}

func TestFolderVisibilityOnEveryAccountType(t *testing.T) {
	// Gmail's own folders are only its special ones; its labels have
	// TestLabelVisibility.
	for _, provider := range []string{"imap", "outlook", "jmap", "local"} {
		t.Run(provider, func(t *testing.T) {
			db := seedManagedFolders(t)
			ctx := t.Context()
			if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET provider = ? WHERE id = 'acc'`, provider); err != nil {
				t.Fatal(err)
			}
			if err := db.SetFolderVisibility(ctx, "default", "acc_trips", false); err != nil {
				t.Fatalf("hide: %v", err)
			}
			tree, err := db.AccountFolderTree(ctx, "acc")
			if err != nil {
				t.Fatal(err)
			}
			if folder, ok := findVisibilityTestFolder(tree, "acc_trips"); !ok || !folder.Hidden {
				t.Fatalf("Trips on %s isn't hidden: %+v", provider, folder)
			}
		})
	}
}

// seedVisibilityLabels gives the default user a Gmail account with one of
// its own labels and one of Gmail's, and an IMAP account with two keywords:
// Travel, which Gmail has too, and $Junk, which the sidebar never shows.
func seedVisibilityLabels(t *testing.T) *DB {
	t.Helper()
	db := newContactsTestDB(t)
	ctx := t.Context()
	for _, stmt := range []string{
		`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('mail', 'default', 'gmail', 'alex@example.com')`,
		`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('work', 'default', 'imap', 'alex@example.org')`,
		`INSERT INTO labels (id, account_id, name, provider_id, provider_type) VALUES ('travel-label', 'mail', 'Travel', 'Label_1', 'gmail')`,
		`INSERT INTO labels (id, account_id, name, provider_id, provider_type, is_system) VALUES ('important', 'mail', 'Important', 'IMPORTANT', 'gmail', 1)`,
		`INSERT INTO labels (id, account_id, name, provider_id, provider_type) VALUES ('travel-keyword', 'work', 'Travel', 'Travel', 'imap_keyword')`,
		`INSERT INTO labels (id, account_id, name, provider_id, provider_type) VALUES ('junk', 'work', '$Junk', '$Junk', 'imap_keyword')`,
	} {
		if _, err := db.Write().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed labels: %v", err)
		}
	}
	return db
}

// visibilitySettingCount counts the hidden tags' settings.
func visibilitySettingCount(t *testing.T, db *DB) int {
	t.Helper()
	var count int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM app_settings WHERE key LIKE 'tag_visible:%' OR key LIKE 'unified_tag_visible:%'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// Every account's tags can be hidden, not only Gmail's, and the tag of all
// accounts with the same name is hidden apart from them.
func TestTagVisibility(t *testing.T) {
	db := seedVisibilityLabels(t)
	ctx := t.Context()
	unified := models.UnifiedTagID("Travel")

	hidden := func() map[string]bool {
		t.Helper()
		accounts, err := db.GetAccounts(ctx, "default")
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, account := range accounts {
			for _, label := range account.Labels {
				got[label.ID] = label.Hidden
			}
		}
		listed, err := db.ProviderLabels(ctx, "mail", LabelProviderGmail)
		if err != nil {
			t.Fatal(err)
		}
		for _, label := range listed {
			if label.Hidden != got[label.ID] {
				t.Fatalf("the Folders dialog and the sidebar disagree about %s", label.ID)
			}
		}
		settings := db.GetUISettings(ctx, "default")
		got["unified"] = models.UnifiedTagAppearance(models.Label{Name: "Travel"}, settings).Hidden
		return got
	}

	if got := hidden(); got["travel-label"] || got["travel-keyword"] || got["unified"] {
		t.Fatalf("tags must show by default: %v", got)
	}
	if err := db.SetTagVisibility(ctx, "default", "travel-keyword", false); err != nil {
		t.Fatalf("hide the IMAP keyword: %v", err)
	}
	if got := hidden(); !got["travel-keyword"] || got["travel-label"] || got["unified"] {
		t.Fatalf("after hiding Work's Travel: %v", got)
	}
	if err := db.SetTagVisibility(ctx, "default", "travel-label", false); err != nil {
		t.Fatalf("hide the Gmail label: %v", err)
	}
	if err := db.SetUnifiedTagVisibility(ctx, "default", unified, false); err != nil {
		t.Fatalf("hide the unified tag: %v", err)
	}
	if got := hidden(); !got["travel-label"] || !got["unified"] {
		t.Fatalf("after hiding all three: %v", got)
	}
	if err := db.SetUnifiedTagVisibility(ctx, "default", unified, true); err != nil {
		t.Fatalf("show the unified tag: %v", err)
	}
	if got := hidden(); got["unified"] || !got["travel-label"] || !got["travel-keyword"] {
		t.Fatalf("showing the unified tag changed the accounts' copies: %v", got)
	}
	for _, id := range []string{"travel-keyword", "travel-label"} {
		if err := db.SetTagVisibility(ctx, "default", id, true); err != nil {
			t.Fatalf("show %s: %v", id, err)
		}
	}
	// Showing is the default, so it leaves no setting behind.
	if count := visibilitySettingCount(t, db); count != 0 {
		t.Fatalf("settings left: %d", count)
	}
}

func TestTagVisibilityRefusesTagsTheSidebarHasNot(t *testing.T) {
	db := seedVisibilityLabels(t)
	ctx := t.Context()

	for _, tc := range []struct {
		name, owner, id string
		unified         bool
	}{
		{"another user's", "someone-else", "travel-label", false},
		{"one of Gmail's own", "default", "important", false},
		{"Junk", "default", "junk", false},
		{"an unknown one", "default", "missing", false},
		{"another user's unified", "someone-else", models.UnifiedTagID("Travel"), true},
		{"a unified one no account has", "default", models.UnifiedTagID("Lunch on Friday"), true},
		{"a unified one by an account's ID", "default", "travel-label", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set := db.SetTagVisibility
			if tc.unified {
				set = db.SetUnifiedTagVisibility
			}
			if err := set(ctx, tc.owner, tc.id, false); !errors.Is(err, ErrFolderNotManaged) {
				t.Fatalf("hide = %v, want ErrFolderNotManaged", err)
			}
		})
	}
	if count := visibilitySettingCount(t, db); count != 0 {
		t.Fatalf("refused tags saved %d settings", count)
	}
}

// A shared mailbox's own folders, such as its Inbox or Trash, always show,
// like the account's own, though they are custom folders of the account;
// its other folders can be hidden.
func TestFolderVisibilityRejectsSharedMailboxRoles(t *testing.T) {
	db := seedManagedFolders(t)
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []UpsertFolderInput{
		{ID: "acc_team_inbox", AccountID: "acc", RemoteID: "Shared/team/INBOX", Name: "INBOX", Role: "custom", Selectable: true, SharedMailbox: "team@example.com", SharedRole: "inbox"},
		{ID: "acc_team_bin", AccountID: "acc", RemoteID: "Shared/team/Deleted Items", Name: "Deleted Items", Role: "custom", Selectable: true, SharedMailbox: "team@example.com", SharedRole: "trash"},
		{ID: "acc_team_plans", AccountID: "acc", RemoteID: "Shared/team/Plans", Name: "Plans", Role: "custom", Selectable: true, SharedMailbox: "team@example.com", SharedRole: "custom"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"acc_team_inbox", "acc_team_bin"} {
		if err := db.SetFolderVisibility(ctx, "default", id, false); !errors.Is(err, ErrFolderNotManaged) {
			t.Errorf("hide %s: err = %v, want ErrFolderNotManaged", id, err)
		}
	}
	if err := db.SetFolderVisibility(ctx, "default", "acc_team_plans", false); err != nil {
		t.Fatalf("hide a shared mailbox's own folder: %v", err)
	}
}
