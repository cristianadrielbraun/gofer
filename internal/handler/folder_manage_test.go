package handler

import (
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/emersion/go-imap/v2/imapclient"
)

func (f *mailExportFixture) serverFolders(t *testing.T) []string {
	t.Helper()
	client, err := imapclient.DialInsecure(f.imapAddr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.Login("robin@example.test", "mailbox-secret").Wait(); err != nil {
		t.Fatal(err)
	}
	listed, err := client.List("", "*", nil).Collect()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, mailbox := range listed {
		names = append(names, mailbox.Mailbox)
	}
	slices.Sort(names)
	return names
}

func (f *mailExportFixture) createServerFolder(t *testing.T, name string) {
	t.Helper()
	client, err := imapclient.DialInsecure(f.imapAddr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := client.Login("robin@example.test", "mailbox-secret").Wait(); err != nil {
		t.Fatal(err)
	}
	if err := client.Create(name, nil).Wait(); err != nil {
		t.Fatal(err)
	}
}

func decodeFolderChange(t *testing.T, body string) folderChange {
	t.Helper()
	var change folderChange
	if err := json.Unmarshal([]byte(body), &change); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return change
}

// Folders are made, renamed and deleted on the server, and Gofer's copy
// follows: a renamed folder keeps its ID, and a deleted one goes with the
// folders inside it.
func TestManageIMAPFolders(t *testing.T) {
	f := newMailExportFixture(t)
	h, ctx := f.h, t.Context()
	accountID := f.account.ID
	account := map[string]string{"id": accountID}

	rec := identityRequest(t, h, h.handleCreateFolder, http.MethodPost, "/", account, url.Values{"name": {" Projects "}}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("create = %d %q", rec.Code, rec.Body.String())
	}
	projects := decodeFolderChange(t, rec.Body.String())
	if projects.ID == "" || projects.Name != "Projects" {
		t.Fatalf("create = %+v", projects)
	}
	rec = identityRequest(t, h, h.handleCreateFolder, http.MethodPost, "/", account, url.Values{"name": {"Garden"}, "parent": {projects.ID}}, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("create subfolder = %d %q", rec.Code, rec.Body.String())
	}
	garden := decodeFolderChange(t, rec.Body.String())
	var parent string
	if err := f.db.Read().QueryRowContext(ctx, `SELECT COALESCE(parent_id, '') FROM folders WHERE id = ?`, garden.ID).Scan(&parent); err != nil || parent != projects.ID {
		t.Fatalf("subfolder parent = %q, %v; want %q", parent, err, projects.ID)
	}
	if got, want := f.serverFolders(t), []string{"Archive", "Archive/2024", "INBOX", "Projects", "Projects/Garden"}; !slices.Equal(got, want) {
		t.Fatalf("server folders = %v, want %v", got, want)
	}

	// Refused before the server is asked.
	for name, form := range map[string]url.Values{
		"taken":     {"name": {"projects"}},
		"empty":     {"name": {"  "}},
		"delimiter": {"name": {"A/B"}},
	} {
		if rec := identityRequest(t, h, h.handleCreateFolder, http.MethodPost, "/", account, form, true); rec.Code != http.StatusBadRequest {
			t.Errorf("create %s = %d %q, want 400", name, rec.Code, rec.Body.String())
		}
	}

	folder := func(id string) map[string]string { return map[string]string{"id": id} }
	rec = identityRequest(t, h, h.handleFolderInfo, http.MethodGet, "/", folder(projects.ID), nil, true)
	var info folderInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || info.Subfolders != 1 || info.Provider != "imap" || info.Fixed || len(info.IDs) != 2 {
		t.Fatalf("info = %+v, %v (%q)", info, err, rec.Body.String())
	}

	rec = identityRequest(t, h, h.handleRenameFolder, http.MethodPost, "/", folder(projects.ID), url.Values{"name": {"Plans"}}, true)
	if rec.Code != http.StatusOK || decodeFolderChange(t, rec.Body.String()).Name != "Plans" {
		t.Fatalf("rename = %d %q", rec.Code, rec.Body.String())
	}
	if got, want := f.serverFolders(t), []string{"Archive", "Archive/2024", "INBOX", "Plans", "Plans/Garden"}; !slices.Equal(got, want) {
		t.Fatalf("server folders after rename = %v, want %v", got, want)
	}
	ids, err := f.db.IMAPFolderIDs(ctx, accountID)
	if err != nil || ids["Plans"] != projects.ID || ids["Plans/Garden"] != garden.ID {
		t.Fatalf("ids after rename = %v, %v", ids, err)
	}

	// The account's own folders stay as they are.
	if rec := identityRequest(t, h, h.handleRenameFolder, http.MethodPost, "/", folder(f.folders["inbox"]), url.Values{"name": {"Mail"}}, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("rename inbox = %d, want 400", rec.Code)
	}
	if rec := identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder(f.folders["trash"]), nil, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("delete trash = %d, want 400", rec.Code)
	}
	// Another's folders can't be reached.
	for name, rec := range map[string]int{
		"info":   identityRequest(t, h, h.handleFolderInfo, http.MethodGet, "/", folder(projects.ID), nil, false).Code,
		"rename": identityRequest(t, h, h.handleRenameFolder, http.MethodPost, "/", folder(projects.ID), url.Values{"name": {"Mine"}}, false).Code,
		"delete": identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder(projects.ID), nil, false).Code,
		"create": identityRequest(t, h, h.handleCreateFolder, http.MethodPost, "/", account, url.Values{"name": {"Mine"}}, false).Code,
	} {
		if rec != http.StatusNotFound {
			t.Errorf("foreign %s = %d, want 404", name, rec)
		}
	}

	// Deleting moves the folder into Trash; it can come back out.
	f.createServerFolder(t, "Trash")
	rec = identityRequest(t, h, h.handleFolderInfo, http.MethodGet, "/", folder(projects.ID), nil, true)
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || info.TrashName != "Trash" || info.InTrash {
		t.Fatalf("info before delete = %+v, %v", info, err)
	}
	rec = identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder(projects.ID), nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %q", rec.Code, rec.Body.String())
	}
	if got, want := f.serverFolders(t), []string{"Archive", "Archive/2024", "INBOX", "Trash", "Trash/Plans", "Trash/Plans/Garden"}; !slices.Equal(got, want) {
		t.Fatalf("server folders after delete = %v, want %v", got, want)
	}
	moved, err := f.db.ManagedFolderForUser(ctx, "owner", projects.ID)
	if err != nil || !moved.InTrash || moved.ParentID != f.folders["trash"] || moved.RemoteID != "Trash/Plans" || len(moved.Descendants) != 1 {
		t.Fatalf("folder in Trash = %+v, %v", moved, err)
	}
	// Deleting from Trash is for good, and only when asked to be.
	if rec := identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder(projects.ID), nil, true); rec.Code != http.StatusConflict {
		t.Fatalf("delete in Trash without permanent = %d %q, want 409", rec.Code, rec.Body.String())
	}

	rec = identityRequest(t, h, h.handleRestoreFolder, http.MethodPost, "/", folder(projects.ID), nil, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore = %d %q", rec.Code, rec.Body.String())
	}
	if got, want := f.serverFolders(t), []string{"Archive", "Archive/2024", "INBOX", "Plans", "Plans/Garden", "Trash"}; !slices.Equal(got, want) {
		t.Fatalf("server folders after restore = %v, want %v", got, want)
	}
	if back, err := f.db.ManagedFolderForUser(ctx, "owner", projects.ID); err != nil || back.InTrash || back.ParentID != "" {
		t.Fatalf("restored folder = %+v, %v", back, err)
	}
	if rec := identityRequest(t, h, h.handleRestoreFolder, http.MethodPost, "/", folder(projects.ID), nil, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("restore outside Trash = %d, want 400", rec.Code)
	}

	// Emptying Trash deletes the folders in it for good.
	if rec := identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder(projects.ID), nil, true); rec.Code != http.StatusOK {
		t.Fatalf("second delete = %d %q", rec.Code, rec.Body.String())
	}
	rec = identityRequest(t, h, h.handleDeleteTrashFolders, http.MethodPost, "/", folder("trash"), nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":1`) {
		t.Fatalf("delete folders in Trash = %d %q", rec.Code, rec.Body.String())
	}
	if got, want := f.serverFolders(t), []string{"Archive", "Archive/2024", "INBOX", "Trash"}; !slices.Equal(got, want) {
		t.Fatalf("server folders after emptying Trash = %v, want %v", got, want)
	}
	var removed int
	if err := f.db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM folders WHERE id IN (?, ?) AND discovery_state = 'removed'`, projects.ID, garden.ID).Scan(&removed); err != nil || removed != 2 {
		t.Fatalf("removed folders = %d, %v; want 2", removed, err)
	}
	if rec := identityRequest(t, h, h.handleFolderInfo, http.MethodGet, "/", folder(projects.ID), nil, true); rec.Code != http.StatusNotFound {
		t.Fatalf("deleted folder info = %d, want 404", rec.Code)
	}
}

// A folder whose account has no Trash isn't deleted unless the delete is
// asked to be permanent.
func TestDeleteIMAPFolderWithoutTrash(t *testing.T) {
	f := newMailExportFixture(t)
	h := f.h
	if _, err := f.db.Write().ExecContext(t.Context(), `DELETE FROM folders WHERE id = ?`, f.folders["trash"]); err != nil {
		t.Fatal(err)
	}
	folder := map[string]string{"id": f.folders["archive-2024"]}
	if rec := identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder, nil, true); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no Trash folder") {
		t.Fatalf("delete without Trash = %d %q, want 409", rec.Code, rec.Body.String())
	}
	if got := f.serverFolders(t); !slices.Contains(got, "Archive/2024") {
		t.Fatalf("server folders = %v; the folder went without being asked", got)
	}
	if rec := identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder, url.Values{"permanent": {"1"}}, true); rec.Code != http.StatusOK {
		t.Fatalf("permanent delete = %d %q", rec.Code, rec.Body.String())
	}
	if got, want := f.serverFolders(t), []string{"Archive", "INBOX"}; !slices.Equal(got, want) {
		t.Fatalf("server folders after delete = %v, want %v", got, want)
	}
}

func TestCleanFolderName(t *testing.T) {
	for _, tt := range []struct {
		provider, name, want string
		ok                   bool
	}{
		{"imap", "  Receipts ", "Receipts", true},
		{"imap", "", "", false},
		{"outlook", "Work/Old", "", false},
		{"gmail", "Work/Old", "Work/Old", true},
		{"gmail", "Work/", "", false},
		{"jmap", "Line\nbreak", "", false},
		{"imap", strings.Repeat("a", folderNameMaxLength+1), "", false},
	} {
		got, err := cleanFolderName(tt.provider, tt.name)
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("cleanFolderName(%q, %q) = %q, %v", tt.provider, tt.name, got, err)
		}
	}
}

// folderMenuActions are the actions the folders dialog's menus offer, as
// "action folder-id". The New folder button above them is for no folder.
func folderMenuActions(body string) map[string]bool {
	actions := map[string]bool{}
	attr := func(tag, name string) string {
		if m := regexp.MustCompile(` ` + name + `="([^"]*)"`).FindStringSubmatch(tag); m != nil {
			return m[1]
		}
		return ""
	}
	for _, tag := range regexp.MustCompile(`<button[^>]*data-folder-action="[^"]*"[^>]*>`).FindAllString(body, -1) {
		if id := attr(tag, "data-folder-id"); id != "" {
			actions[attr(tag, "data-folder-action")+" "+id] = true
		}
	}
	return actions
}

// The folders dialog lists the owner's folders, each with a menu: rename and
// delete only on folders without a role, Move out of Trash only inside
// Trash, and the rules that move mail there on any folder but Sent and
// Drafts. On Gmail it lists labels.
func TestManageFoldersDialog(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO folders (id, account_id, parent_id, remote_id, name, role, selectable, sort_order) VALUES
		('f-inbox', 'victim-account', NULL, 'INBOX', 'Inbox', 'inbox', 1, 0),
		('f-trash', 'victim-account', NULL, 'Trash', 'Trash', 'trash', 1, 1),
		('f-old', 'victim-account', 'f-trash', 'Trash/Old plans', 'Old plans', 'custom', 1, 2),
		('f-trips', 'victim-account', NULL, 'Trips', 'Trips', 'custom', 1, 3),
		('f-sent', 'victim-account', NULL, 'Sent', 'Sent', 'sent', 1, 4)`); err != nil {
		t.Fatalf("insert folders: %v", err)
	}
	account := map[string]string{"id": "victim-account"}
	rec := identityRequest(t, h, h.handleManageFolders, http.MethodGet, "/api/accounts/victim-account/folders/manage", account, nil, true)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `id="folders-dialog"`) || !strings.Contains(body, "Old plans") {
		t.Fatalf("dialog = %d %q", rec.Code, body)
	}
	if !strings.Contains(body, `aria-label="More actions for Trips"`) || !strings.Contains(body, `aria-label="More actions for Inbox"`) {
		t.Errorf("dialog lacks the folders' menus: %q", body)
	}
	actions := folderMenuActions(body)
	for _, want := range []string{"rename-folder f-trips", "delete-folder f-trips", "restore-folder f-old", "new-subfolder f-inbox", "folder-appearance f-inbox", "folder-rules f-inbox", "folder-rules f-trips", "folder-rules f-trash"} {
		if !actions[want] {
			t.Errorf("menus lack %s: %v", want, actions)
		}
	}
	for _, unwanted := range []string{"rename-folder f-inbox", "delete-folder f-trash", "restore-folder f-trips", "move-folder f-trips", "folder-rules f-sent"} {
		if actions[unwanted] {
			t.Errorf("menus have %s", unwanted)
		}
	}
	rec = identityRequest(t, h, h.handleManageFolders, http.MethodGet, "/?panel=1", account, nil, true)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `id="folders-dialog"`) || !strings.Contains(rec.Body.String(), `id="folders-panel"`) {
		t.Fatalf("panel = %d %q", rec.Code, rec.Body.String())
	}
	if rec := identityRequest(t, h, h.handleManageFolders, http.MethodGet, "/", account, nil, false); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign dialog = %d, want 404", rec.Code)
	}

	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET provider = 'gmail' WHERE id = 'victim-account'`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertLabels(ctx, []storage.LabelInput{{AccountID: "victim-account", Name: "Receipts", ProviderID: "Label_1", ProviderType: storage.LabelProviderGmail}}); err != nil {
		t.Fatal(err)
	}
	rec = identityRequest(t, h, h.handleManageFolders, http.MethodGet, "/", account, nil, true)
	body = rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `aria-label="More actions for Receipts"`) || !strings.Contains(body, "New label") || strings.Contains(body, "Trips") {
		t.Fatalf("gmail dialog = %d %q", rec.Code, body)
	}
	// A label's menu has no rules: rules add labels, they don't move mail
	// into them.
	labels := 0
	for action := range folderMenuActions(body) {
		labels++
		if name, _, _ := strings.Cut(action, " "); name != "folder-appearance" && name != "hide-tag" && name != "rename-label" && name != "delete-label" {
			t.Errorf("label menu has %s", action)
		}
	}
	if labels != 4 {
		t.Errorf("label menu = %v", folderMenuActions(body))
	}
}

// A folder in a shared mailbox goes into that mailbox's own Trash and comes
// back out inside the mailbox, never into or out of the account's own
// folders, so it stays where everyone who uses the mailbox has it. The
// mailbox's own folders, such as its Sent, are kept as they are, and a
// mailbox without a Trash has its folders deleted only when asked to be
// for good.
func TestManageSharedMailboxFolders(t *testing.T) {
	f := newMailExportFixture(t)
	h, ctx := f.h, t.Context()
	accountID := f.account.ID
	for _, name := range []string{"Trash", "Shared", "Shared/team", "Shared/team/Sent", "Shared/team/Deleted Items", "Shared/team/Plans"} {
		f.createServerFolder(t, name)
	}
	shared := func(id, parent, remote, name, role string) storage.UpsertFolderInput {
		return storage.UpsertFolderInput{ID: id, AccountID: accountID, ParentID: parent, RemoteID: remote, Name: name, Role: "custom", Selectable: true, SharedMailbox: "team@example.test", SharedRole: role}
	}
	if err := f.db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		shared("team", "", "Shared/team", "team", "root"),
		shared("team-sent", "team", "Shared/team/Sent", "Sent", "sent"),
		shared("team-bin", "team", "Shared/team/Deleted Items", "Deleted Items", "trash"),
		shared("team-plans", "team", "Shared/team/Plans", "Plans", "custom"),
	}); err != nil {
		t.Fatal(err)
	}
	folder := func(id string) map[string]string { return map[string]string{"id": id} }

	rec := identityRequest(t, h, h.handleFolderInfo, http.MethodGet, "/", folder("team-plans"), nil, true)
	var info folderInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || info.TrashName != "Deleted Items" || !info.Shared || info.Fixed {
		t.Fatalf("info = %+v, %v; want the shared mailbox's Trash", info, err)
	}
	rec = identityRequest(t, h, h.handleFolderInfo, http.MethodGet, "/", folder("team-sent"), nil, true)
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil || !info.Fixed {
		t.Fatalf("shared Sent info = %+v, %v; want it fixed", info, err)
	}
	if rec := identityRequest(t, h, h.handleRenameFolder, http.MethodPost, "/", folder("team-sent"), url.Values{"name": {"Outbox"}}, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("rename shared Sent = %d %q, want 400", rec.Code, rec.Body.String())
	}
	if rec := identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder("team-sent"), url.Values{"permanent": {"1"}}, true); rec.Code != http.StatusBadRequest {
		t.Fatalf("delete shared Sent = %d %q, want 400", rec.Code, rec.Body.String())
	}

	if rec := identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder("team-plans"), nil, true); rec.Code != http.StatusOK {
		t.Fatalf("delete = %d %q", rec.Code, rec.Body.String())
	}
	if got, want := f.serverFolders(t), []string{"Archive", "Archive/2024", "INBOX", "Shared", "Shared/team", "Shared/team/Deleted Items", "Shared/team/Deleted Items/Plans", "Shared/team/Sent", "Trash"}; !slices.Equal(got, want) {
		t.Fatalf("server folders after delete = %v, want %v", got, want)
	}
	if moved, err := f.db.ManagedFolderForUser(ctx, "owner", "team-plans"); err != nil || !moved.InTrash || moved.ParentID != "team-bin" {
		t.Fatalf("folder in the shared Trash = %+v, %v", moved, err)
	}

	if rec := identityRequest(t, h, h.handleRestoreFolder, http.MethodPost, "/", folder("team-plans"), nil, true); rec.Code != http.StatusOK {
		t.Fatalf("restore = %d %q", rec.Code, rec.Body.String())
	}
	if got, want := f.serverFolders(t), []string{"Archive", "Archive/2024", "INBOX", "Shared", "Shared/team", "Shared/team/Deleted Items", "Shared/team/Plans", "Shared/team/Sent", "Trash"}; !slices.Equal(got, want) {
		t.Fatalf("server folders after restore = %v, want %v", got, want)
	}

	if _, err := f.db.Write().ExecContext(ctx, `DELETE FROM folders WHERE id = 'team-bin'`); err != nil {
		t.Fatal(err)
	}
	rec = identityRequest(t, h, h.handleDeleteFolder, http.MethodPost, "/", folder("team-plans"), nil, true)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "shared mailbox has no Trash") {
		t.Fatalf("delete without a shared Trash = %d %q, want 409", rec.Code, rec.Body.String())
	}
	if got := f.serverFolders(t); !slices.Contains(got, "Shared/team/Plans") || slices.Contains(got, "Trash/Plans") {
		t.Fatalf("server folders = %v; the folder left its shared mailbox", got)
	}
}
