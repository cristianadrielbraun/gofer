package handler

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestFolderRoleRoutes(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO folders (id, account_id, remote_id, name, role, selectable) VALUES
		('f-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox', 1),
		('f-sent', 'victim-account', 'Sent', 'Sent', 'sent', 1),
		('f-bin', 'victim-account', 'Corbeille', 'Corbeille', 'custom', 1),
		('f-old', 'victim-account', 'Old deleted', 'Old deleted', 'custom', 1),
		('f-other', 'attacker-account', 'Corbeille', 'Corbeille', 'custom', 1)`); err != nil {
		t.Fatalf("insert folders: %v", err)
	}
	account := map[string]string{"id": "victim-account"}

	rec := identityRequest(t, h, h.handleManageFolderRoles, http.MethodGet, "/api/accounts/victim-account/folder-roles/manage", account, nil, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "folder-roles-dialog") || !strings.Contains(body, "Detected: Sent") || strings.Count(body, "data-folder-role-missing") != 4 {
		t.Fatalf("manage = %d %q", rec.Code, body)
	}
	// The inbox is shown but cannot be given to another folder.
	if !regexp.MustCompile(`disabled [^>]*data-folder-field-choice="f-inbox"`).MatchString(body) || regexp.MustCompile(`disabled [^>]*data-folder-field-choice="f-bin"`).MatchString(body) ||
		!strings.Contains(body, `data-folder-field-choice="f-bin"`) || strings.Contains(body, "data-folder-roles-sync") {
		t.Fatalf("manage folders = %q", body)
	}

	rec = identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/api/accounts/victim-account/folder-roles", account, url.Values{"role_trash": {"f-bin"}, "role_archive": {"f-old"}, "role_sent": {""}}, true)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "data-folder-roles-saved") || !strings.Contains(body, "/api/mail/sync/accounts/victim-account") || strings.Count(body, "Chosen by you") != 2 {
		t.Fatalf("save = %d %q", rec.Code, body)
	}
	// The account's alerts are swapped in place, still naming Drafts and Spam.
	if strings.Count(body, `hx-swap-oob="true"`) != 2 || !strings.Contains(body, `id="account-missing-folder-roles-victim-account"`) || !strings.Contains(body, `id="folder-roles-menu-alert-victim-account"`) || !strings.Contains(body, "Couldn&#39;t find the Drafts and Spam folders.") {
		t.Fatalf("save alerts = %q", body)
	}
	if got, _ := db.FolderRoleChoices(ctx, "victim-account"); !maps.Equal(got, map[string]string{"Corbeille": "trash", "Old deleted": "archive"}) {
		t.Fatalf("choices = %v", got)
	}

	rec = identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/api/accounts/victim-account/folder-roles", account, url.Values{"role_trash": {"f-old"}, "role_archive": {"f-old"}}, true)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "data-folder-roles-error") || strings.Contains(body, "data-folder-roles-sync") {
		t.Fatalf("refused save = %d %q", rec.Code, body)
	}
	if got, _ := db.FolderRoleChoices(ctx, "victim-account"); !maps.Equal(got, map[string]string{"Corbeille": "trash", "Old deleted": "archive"}) {
		t.Fatalf("choices after refused save = %v", got)
	}

	// Another's folder can't be chosen, and another's account can't be reached.
	rec = identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/", account, url.Values{"role_trash": {"f-other"}}, true)
	if !strings.Contains(rec.Body.String(), "data-folder-roles-error") {
		t.Fatalf("foreign folder = %d %q", rec.Code, rec.Body.String())
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"manage": identityRequest(t, h, h.handleManageFolderRoles, http.MethodGet, "/", account, nil, false),
		"save":   identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/", account, url.Values{"role_trash": {"f-bin"}}, false),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("foreign %s = %d %q, want 404", name, rec.Code, rec.Body.String())
		}
	}

	// Creating a folder for a role says why it failed: this account's server
	// can't be reached.
	rec = identityRequest(t, h, h.handleCreateFolderRoleFolder, http.MethodPost, "/api/accounts/victim-account/folder-roles/create?role=junk", account, nil, true)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "Couldn&#39;t create the folder") || strings.Contains(body, "data-folder-roles-sync") {
		t.Fatalf("create = %d %q", rec.Code, body)
	}
	if rec = identityRequest(t, h, h.handleCreateFolderRoleFolder, http.MethodPost, "/api/accounts/victim-account/folder-roles/create?role=inbox", account, nil, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("create inbox = %d, want 400", rec.Code)
	}
	if rec = identityRequest(t, h, h.handleCreateFolderRoleFolder, http.MethodPost, "/api/accounts/victim-account/folder-roles/create?role=trash", account, nil, false); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign create = %d, want 404", rec.Code)
	}

	// Only IMAP accounts have the dialog.
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET provider = 'gmail' WHERE id = 'victim-account'`); err != nil {
		t.Fatal(err)
	}
	rec = identityRequest(t, h, h.handleManageFolderRoles, http.MethodGet, "/", account, nil, true)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("gmail manage = %d, want 404", rec.Code)
	}
	if rec = identityRequest(t, h, h.handleCreateFolderRoleFolder, http.MethodPost, "/?role=trash", account, nil, true); rec.Code != http.StatusNotFound {
		t.Fatalf("gmail create = %d, want 404", rec.Code)
	}
}

// Each shared mailbox the user has on gets its own roles in the dialog, among
// its own folders, saved with the account's; the dialog opens at the mailbox
// asked for. A mailbox turned off isn't shown, and keeps what was chosen.
func TestFolderRolesForSharedMailboxes(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO folders (id, account_id, remote_id, name, role, selectable, shared_mailbox, shared_role) VALUES
		('f-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox', 1, '', ''),
		('f-bin', 'victim-account', 'Corbeille', 'Corbeille', 'custom', 1, '', ''),
		('s-inbox', 'victim-account', 'Shared/support/INBOX', 'Inbox', 'custom', 1, 'support@example.com', 'inbox'),
		('s-papierkorb', 'victim-account', 'Shared/support/Papierkorb', 'Papierkorb', 'custom', 1, 'support@example.com', 'custom'),
		('p-bin', 'victim-account', 'Shared/sales/Bin', 'Bin', 'custom', 1, 'sales@example.com', 'custom')`); err != nil {
		t.Fatalf("insert folders: %v", err)
	}
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "victim-account", []string{"support@example.com", "sales@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	account := map[string]string{"id": "victim-account"}

	rec := identityRequest(t, h, h.handleManageFolderRoles, http.MethodGet, "/api/accounts/victim-account/folder-roles/manage?mailbox=support@example.com", account, nil, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `data-folder-roles-mailbox="support@example.com"`) || !strings.Contains(body, `data-folder-roles-mailbox="sales@example.com"`) ||
		!strings.Contains(body, `data-folder-roles-focus="support@example.com"`) || !strings.Contains(body, `name="shared_role_trash_0"`) {
		t.Fatalf("manage = %d %q", rec.Code, body)
	}
	// Only the account's own roles offer to create their folder.
	if got := strings.Count(body, "data-folder-role-create="); got != 5 {
		t.Fatalf("create buttons = %d, want the account's own 5", got)
	}

	// A shared folder can't be the account's own Trash.
	rec = identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/", account, url.Values{"role_trash": {"s-papierkorb"}}, true)
	if !strings.Contains(rec.Body.String(), "data-folder-roles-error") {
		t.Fatalf("shared folder as the account's = %d %q", rec.Code, rec.Body.String())
	}
	rec = identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/", account, url.Values{
		"role_trash":     {"f-bin"},
		"shared_mailbox": {"support@example.com", "sales@example.com"}, "shared_role_trash_0": {"s-papierkorb"}, "shared_role_trash_1": {"p-bin"},
	}, true)
	if body = rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "data-folder-roles-saved") || strings.Count(body, "Chosen by you") != 3 {
		t.Fatalf("save = %d %q", rec.Code, body)
	}
	want := map[string]string{"Corbeille": "trash", "Shared/support/Papierkorb": "trash", "Shared/sales/Bin": "trash"}
	if got, _ := db.FolderRoleChoices(ctx, "victim-account"); !maps.Equal(got, want) {
		t.Fatalf("choices = %v", got)
	}

	// Sales turned off leaves the dialog and keeps its choice when the rest
	// is saved.
	if err := db.SetSharedMailboxEnabled(ctx, "victim-account", "sales@example.com", false); err != nil {
		t.Fatal(err)
	}
	rec = identityRequest(t, h, h.handleManageFolderRoles, http.MethodGet, "/", account, nil, true)
	if strings.Contains(rec.Body.String(), `data-folder-roles-mailbox="sales@example.com"`) {
		t.Fatalf("turned-off mailbox shown: %q", rec.Body.String())
	}
	rec = identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/", account, url.Values{"role_trash": {"f-bin"}, "shared_mailbox": {"support@example.com"}}, true)
	if !strings.Contains(rec.Body.String(), "data-folder-roles-saved") {
		t.Fatalf("save without sales = %d %q", rec.Code, rec.Body.String())
	}
	want = map[string]string{"Corbeille": "trash", "Shared/sales/Bin": "trash"}
	if got, _ := db.FolderRoleChoices(ctx, "victim-account"); !maps.Equal(got, want) {
		t.Fatalf("choices after saving without sales = %v", got)
	}
}

// Local folders have the dialog too, for the Inbox and the Spam folder. It
// offers the folders people made, not the ones Gofer made or those in Trash,
// says nothing about a server, and starts no sync.
func TestFolderRolesForLocalFolders(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	local, err := db.EnsureLocalFoldersAccount(ctx, "owner")
	if err != nil {
		t.Fatal(err)
	}
	owner := ownerRequest(httptest.NewRequest(http.MethodGet, "/", nil)).Context()
	folder := func(parent, name string) string {
		t.Helper()
		change, err := h.createFolder(owner, "owner", local, parent, name)
		if err != nil {
			t.Fatal(err)
		}
		return change.ID
	}
	received, unwanted := folder("", "Received"), folder("", "Unwanted")
	discarded := folder("", "Discarded")
	managed, provider, err := h.managedFolder(owner, "owner", discarded)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.trashFolder(owner, "owner", managed, provider); err != nil {
		t.Fatal(err)
	}
	account := map[string]string{"id": local}

	rec := identityRequest(t, h, h.handleManageFolderRoles, http.MethodGet, "/", account, nil, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("manage = %d %q", rec.Code, body)
	}
	for _, want := range []string{`data-folder-role="inbox"`, `data-folder-role="junk"`, `name="role_inbox"`, `name="role_junk"`, "No folder", "Its mail also shows in the unified Inbox.", "data-folder-picker-create-account"} {
		if !strings.Contains(body, want) {
			t.Errorf("manage has no %q", want)
		}
	}
	for _, not := range []string{`data-folder-role="sent"`, `data-folder-role="trash"`, "INBOX", "Automatic", "data-folder-role-missing", "data-folder-role-create", "other mail apps", "&lt;"} {
		if strings.Contains(body, not) {
			t.Errorf("manage has %q", not)
		}
	}
	for id, offered := range map[string]bool{received: true, unwanted: true, discarded: false, storage.LocalFolderID(local, "archive"): false, storage.LocalFolderID(local, "trash"): false} {
		choice := `data-folder-field-choice="` + regexp.QuoteMeta(id) + `"`
		disabled := regexp.MustCompile(`<button [^>]*\bdisabled [^>]*` + choice).MatchString(body)
		if shown := regexp.MustCompile(choice).MatchString(body); offered && (!shown || disabled) || !offered && shown && !disabled {
			t.Errorf("folder %s: shown %v, disabled %v; want offered %v", id, shown, disabled, offered)
		}
	}

	rec = identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/", account, url.Values{"role_inbox": {received}, "role_junk": {unwanted}}, true)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "data-folder-roles-saved") || strings.Contains(body, "syncing") || strings.Contains(body, "data-folder-roles-sync") || strings.Contains(body, "hx-swap-oob") {
		t.Fatalf("save = %d %q", rec.Code, body)
	}
	if !strings.Contains(body, `value="`+received+`" data-folder-field-value`) || !strings.Contains(body, `value="`+unwanted+`" data-folder-field-value`) {
		t.Fatalf("saved choices aren't shown: %q", body)
	}
	for role, want := range map[string]string{"inbox": received, "junk": unwanted} {
		if got, _, err := db.GetFolderIDByRole(ctx, local, role); err != nil || got != want {
			t.Fatalf("%s folder = %q, %v; want %q", role, got, err, want)
		}
	}
	// As in other accounts, a folder with a role keeps its name.
	managed, provider, err = h.managedFolder(owner, "owner", received)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.renameFolder(owner, "owner", managed, provider, "Old mail"); err == nil {
		t.Fatal("renamed the Inbox")
	}

	rec = identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/", account, url.Values{"role_inbox": {received}, "role_junk": {received}}, true)
	if body = rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "data-folder-roles-error") {
		t.Fatalf("refused save = %d %q", rec.Code, body)
	}
	if got, _, _ := db.GetFolderIDByRole(ctx, local, "junk"); got != unwanted {
		t.Fatalf("Spam after a refused save = %q", got)
	}

	for name, rec := range map[string]*httptest.ResponseRecorder{
		"another's manage": identityRequest(t, h, h.handleManageFolderRoles, http.MethodGet, "/", account, nil, false),
		"another's save":   identityRequest(t, h, h.handleSaveFolderRoles, http.MethodPost, "/", account, url.Values{}, false),
		"create":           identityRequest(t, h, h.handleCreateFolderRoleFolder, http.MethodPost, "/?role=junk", account, nil, true),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d %q, want 404", name, rec.Code, rec.Body.String())
		}
	}
	if got, _, _ := db.GetFolderIDByRole(ctx, local, "inbox"); got != received {
		t.Fatalf("Inbox after another's save = %q", got)
	}
}

// Mark as spam, Not spam and Move to inbox move mail in Local folders between
// the folders chosen for it. With none chosen the mail stays where it is, and
// the answer names the missing folder so the page can offer to choose one.
// It works the same in a shared database and in a user's own.
func TestLocalFoldersSpamAndInbox(t *testing.T) {
	for name, state := range map[string]*userMessageMutationState{
		"shared database": nil,
		"user's own":      {owner: "owner", checked: map[string]bool{}},
	} {
		t.Run(name, func(t *testing.T) {
			h, db := newAccountOwnershipTestHandler(t)
			ctx := t.Context()
			local, err := db.EnsureLocalFoldersAccount(ctx, "owner")
			if err != nil {
				t.Fatal(err)
			}
			h.syncer = mail.NewSyncOrchestrator(db, nil, nil, nil)
			if state != nil {
				state.checked[local] = true
				h.userMutationState = state
			}
			archive := storage.LocalFolderID(local, "archive")
			if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
				{ID: "l-received", AccountID: local, RemoteID: "Received", Name: "Received", Role: "custom", Selectable: true},
				{ID: "l-unwanted", AccountID: local, RemoteID: "Unwanted", Name: "Unwanted", Role: "custom", Selectable: true},
			}); err != nil {
				t.Fatal(err)
			}
			result, err := db.Write().Exec(`INSERT INTO messages (account_id, subject) VALUES (?, 'A great offer')`, local)
			if err != nil {
				t.Fatal(err)
			}
			messageID, _ := result.LastInsertId()
			if _, err := db.Write().Exec(`INSERT INTO message_folder_state (message_id, folder_id) VALUES (?, ?)`, messageID, archive); err != nil {
				t.Fatal(err)
			}
			where := func() string {
				t.Helper()
				var folderID string
				if err := db.Read().QueryRow(`SELECT folder_id FROM message_folder_state WHERE message_id = ? AND is_deleted = 0`, messageID).Scan(&folderID); err != nil {
					t.Fatal(err)
				}
				return folderID
			}
			act := func(action string, status int, missing, to string) {
				t.Helper()
				from := where()
				req := ownerRequest(httptest.NewRequest(http.MethodPost, "/api/messages/"+action, strings.NewReader(`{"targets":[{"id":"`+strconv.FormatInt(messageID, 10)+`"}],"folder_id":"`+from+`"}`)))
				rec := httptest.NewRecorder()
				map[string]http.HandlerFunc{"spam": h.handleMarkMessagesSpam, "not-spam": h.handleMarkMessagesNotSpam, "unarchive": h.handleUnarchiveMessages}[action](rec, req)
				if rec.Code != status || rec.Header().Get(missingFolderHeader) != missing {
					t.Fatalf("%s from %s = %d %q, missing folder %q; want %d, %q", action, from, rec.Code, rec.Body.String(), rec.Header().Get(missingFolderHeader), status, missing)
				}
				if got := where(); got != to {
					t.Fatalf("%s from %s left the mail in %s, want %s", action, from, got, to)
				}
			}

			act("spam", http.StatusBadRequest, local+" junk", archive)
			act("not-spam", http.StatusBadRequest, local+" inbox", archive)
			act("unarchive", http.StatusOK, local+" inbox", archive)
			if err := db.SetFolderRoleChoices(ctx, "owner", local, map[string]string{"inbox": "l-received", "junk": "l-unwanted"}); err != nil {
				t.Fatal(err)
			}
			act("unarchive", http.StatusOK, "", "l-received")
			act("spam", http.StatusOK, "", "l-unwanted")
			act("not-spam", http.StatusOK, "", "l-received")
			for _, queue := range []string{"message_mutations", "label_mutation_queue"} {
				var queued int
				if err := db.Read().QueryRow(`SELECT COUNT(*) FROM ` + queue).Scan(&queued); err != nil || queued != 0 {
					t.Fatalf("%s holds %d changes, %v; Local folders have no server", queue, queued, err)
				}
			}
		})
	}
}
