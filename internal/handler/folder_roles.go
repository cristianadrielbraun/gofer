package handler

import (
	"context"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/config"
	imapclient "github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// missingFolderHeader names, on a mail action a missing folder held back, the
// account and the role of the folder it lacks, as "<account> <role>", so the
// page can offer to choose one. A batch names the first such account.
const missingFolderHeader = "X-Gofer-Missing-Folder"

func noteMissingFolder(w http.ResponseWriter, accountID, role string) {
	if w.Header().Get(missingFolderHeader) == "" {
		w.Header().Set(missingFolderHeader, accountID+" "+role)
	}
}

// missingFolder reports whether a folder lookup found no folder of role for
// a mail action: none of the account's own (no folder and no error), or none
// in the shared mailbox the mail is in (*storage.SharedFolderMissingError).
// It names which in missingFolderHeader, a shared mailbox's as
// "<account> <role> shared", followed by the mailbox's address when its
// folders' roles can be chosen, as on an IMAP account, so the page offers to.
func missingFolder(w http.ResponseWriter, accountID, role, folderID string, err error) bool {
	var shared *storage.SharedFolderMissingError
	if errors.As(err, &shared) {
		if w.Header().Get(missingFolderHeader) == "" {
			value := accountID + " " + shared.Role + " shared"
			if shared.Choosable {
				// The page offers to choose the folder in that mailbox.
				value += " " + shared.Mailbox
			}
			w.Header().Set(missingFolderHeader, value)
		}
		return true
	}
	if err == nil && folderID == "" {
		noteMissingFolder(w, accountID, role)
		return true
	}
	return false
}

// missingFolderText is what a refused mail action says: ownKey's text for an
// account without the folder, or that the shared mailbox has none.
func missingFolderText(ctx context.Context, err error, ownKey string) string {
	var shared *storage.SharedFolderMissingError
	if errors.As(err, &shared) {
		return i18n.T(ctx, "server.error.shared_mailbox_has_no_folder")
	}
	return i18n.T(ctx, ownKey)
}

// loadFolderRolesData gathers what the folder roles dialog of an IMAP account
// or of Local folders shows, or writes the error response and returns false.
func (h *Handler) loadFolderRolesData(w http.ResponseWriter, r *http.Request) (models.FolderRolesData, bool) {
	ctx := r.Context()
	accountID := r.PathValue("id")
	if _, err := h.ownedAccount(ctx, accountID); err != nil {
		log.Printf("folder roles account=%s: %v", accountID, err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_account"), http.StatusInternalServerError)
		return models.FolderRolesData{}, false
	}
	data, err := folderRolesData(ctx, h.accountStore, h.db, h.userID(ctx), accountID)
	if errors.Is(err, errFolderRolesAccount) {
		http.NotFound(w, r)
		return models.FolderRolesData{}, false
	}
	if err != nil {
		log.Printf("folder roles account=%s: %v", accountID, err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_folders"), http.StatusInternalServerError)
		return models.FolderRolesData{}, false
	}
	return data, true
}

// errFolderRolesAccount means the account isn't one of the owner's whose
// folders' roles can be chosen: an IMAP account or Local folders.
var errFolderRolesAccount = errors.New("not an account of the owner with folder roles to choose")

func folderRolesData(ctx context.Context, accounts *config.AccountStore, db *storage.DB, owner, accountID string) (models.FolderRolesData, error) {
	account, err := accounts.GetAccountByIDForUser(ctx, owner, accountID)
	if err != nil {
		return models.FolderRolesData{}, err
	}
	if account == nil || len(storage.FolderRolesFor(account.Provider)) == 0 {
		return models.FolderRolesData{}, errFolderRolesAccount
	}
	folders, err := db.ListFolderRoleFolders(ctx, accountID)
	if err != nil {
		return models.FolderRolesData{}, err
	}
	data := models.FolderRolesData{Account: *account}
	// The folder picker shows the account's folders as a tree.
	if data.Account.Folders, err = db.AccountFolderTree(ctx, accountID); err != nil {
		return models.FolderRolesData{}, err
	}
	if account.Provider == providers.ProviderLocal {
		data.Account.Name = i18n.AccountName(ctx, account.Provider, account.Name)
		data.Roles, data.Folders = localFolderRoleSet(folders, data.Account.Folders)
		return data, nil
	}
	// Each set of folders gives its roles among its own folders: the
	// account's own, then each shared mailbox's, by the role the folder has
	// inside that mailbox. A turned-off mailbox's folders aren't listed.
	bySet := map[string][]storage.FolderRoleFolder{}
	for _, folder := range folders {
		bySet[folder.SharedMailbox] = append(bySet[folder.SharedMailbox], folder)
	}
	data.Roles, data.Folders = folderRoleSet(bySet[""], func(f storage.FolderRoleFolder) string { return f.Role })
	mailboxes, err := db.ListSharedMailboxes(ctx, accountID)
	if err != nil {
		return models.FolderRolesData{}, err
	}
	for _, mailbox := range mailboxes {
		set := bySet[mailbox.Email]
		if len(set) == 0 || !mailbox.Enabled || mailbox.State == storage.SharedMailboxRemoved {
			continue
		}
		shared := models.SharedFolderRoles{Mailbox: mailbox.Email, Name: mailbox.Name}
		shared.Roles, shared.Folders = folderRoleSet(set, func(f storage.FolderRoleFolder) string { return f.SharedRole })
		if len(shared.Folders) > 0 {
			data.Shared = append(data.Shared, shared)
		}
	}
	return data, nil
}

// folderRoleSet gives the roles of one set of folders, with the folder
// chosen for each or the one found, and the folders a role can be given:
// those that hold mail, but not the inbox or a shared mailbox's top folder.
// role reads a folder's role within the set.
func folderRoleSet(folders []storage.FolderRoleFolder, role func(storage.FolderRoleFolder) string) ([]models.FolderRole, []models.FolderOption) {
	var options []models.FolderOption
	for _, folder := range folders {
		switch role(folder) {
		case "inbox", "root", "namespace":
			continue
		}
		if folder.Selectable {
			options = append(options, models.FolderOption{ID: folder.ID, Name: folder.RemoteID})
		}
	}
	var roles []models.FolderRole
	for _, name := range storage.ChoosableFolderRoles {
		entry := models.FolderRole{Role: name}
		for _, folder := range folders {
			if folder.RoleChoice == name {
				entry.Chosen = folder.ID
			}
		}
		if entry.Chosen == "" {
			for _, folder := range folders {
				if role(folder) == name {
					entry.Detected = folder.RemoteID
					break
				}
			}
		}
		roles = append(roles, entry)
	}
	return roles, options
}

// localFolderRoleSet gives the roles of Local folders, with the folder
// chosen for each, and the folders that can be given one: those people made,
// outside Trash. tree is the same folders as the sidebar nests them.
func localFolderRoleSet(folders []storage.FolderRoleFolder, tree []models.Folder) ([]models.FolderRole, []models.FolderOption) {
	inTrash := map[string]bool{}
	var walk func([]models.Folder, bool)
	walk = func(folders []models.Folder, trashed bool) {
		for _, folder := range folders {
			inTrash[folder.ID] = trashed
			walk(folder.Children, trashed || folder.Role == "trash")
		}
	}
	walk(tree, false)
	roles := make([]models.FolderRole, len(storage.LocalChoosableFolderRoles))
	for i, name := range storage.LocalChoosableFolderRoles {
		roles[i].Role = name
	}
	var options []models.FolderOption
	for _, folder := range folders {
		choosable := folder.Role == "custom"
		for i := range roles {
			if folder.Role == roles[i].Role {
				roles[i].Chosen, choosable = folder.ID, true
			}
		}
		if choosable && folder.Selectable && !inTrash[folder.ID] {
			options = append(options, models.FolderOption{ID: folder.ID, Name: folder.RemoteID})
		}
	}
	return roles, options
}

// handleManageFolderRoles renders the folder roles dialog of an IMAP account
// or of Local folders.
func (h *Handler) handleManageFolderRoles(w http.ResponseWriter, r *http.Request) {
	data, ok := h.loadFolderRolesData(w, r)
	if !ok {
		return
	}
	data.Focus = strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mailbox")))
	w.Header().Set("Content-Type", "text/html")
	views.FolderRolesDialog(data).Render(r.Context(), w)
}

// handleSaveFolderRoles saves the folders chosen for each role, a role left
// on Automatic following the server, and shows the roles again. A refused
// change shows why, with the choices as they were.
func (h *Handler) handleSaveFolderRoles(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}
	data, ok := h.loadFolderRolesData(w, r)
	if !ok {
		return
	}
	// The account's own roles are role_<role>; a shared mailbox's,
	// shared_role_<role> with the mailbox shown named by shared_mailbox in
	// the same order. Only the mailboxes shown are saved, so one turned
	// off meanwhile keeps its choices.
	choices := map[string]map[string]string{"": folderRoleChoicesFromForm(r, storage.FolderRolesFor(data.Account.Provider), "role_", -1)}
	for i, mailbox := range r.PostForm["shared_mailbox"] {
		if mailbox = strings.TrimSpace(mailbox); mailbox != "" {
			choices[mailbox] = folderRoleChoicesFromForm(r, storage.ChoosableFolderRoles, "shared_role_", i)
		}
	}
	err := h.db.SetFolderRoleChoicesIn(r.Context(), h.userID(r.Context()), data.Account.ID, choices)
	if errors.Is(err, storage.ErrFolderRoleChoice) {
		for i := range data.Roles {
			data.Roles[i].Chosen = choices[""][data.Roles[i].Role]
		}
		for i := range data.Shared {
			for j := range data.Shared[i].Roles {
				data.Shared[i].Roles[j].Chosen = choices[data.Shared[i].Mailbox][data.Shared[i].Roles[j].Role]
			}
		}
		data.Error = i18n.T(r.Context(), "server.msg.give_each_folder_one_role_at_most")
		h.renderFolderRolesPanel(w, r, data)
		return
	}
	if err != nil {
		log.Printf("save folder roles account=%s: %v", data.Account.ID, err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_save_folder_roles"), http.StatusInternalServerError)
		return
	}
	if data, ok = h.loadFolderRolesData(w, r); !ok {
		return
	}
	data.Saved = true
	h.renderFolderRolesPanel(w, r, data)
}

// folderRoleChoicesFromForm reads one set's choices of roles from the folder
// roles form: prefix plus the role, and for a shared mailbox the index of its
// place among the shared_mailbox fields (prefix<role>_<index>), -1 for the
// account's own. A role left on Automatic, or with no folder, is left out.
func folderRoleChoicesFromForm(r *http.Request, roles []string, prefix string, index int) map[string]string {
	choices := map[string]string{}
	for _, role := range roles {
		name := prefix + role
		if index >= 0 {
			name += "_" + strconv.Itoa(index)
		}
		if folderID := strings.TrimSpace(r.PostFormValue(name)); folderID != "" {
			choices[role] = folderID
		}
	}
	return choices
}

func (h *Handler) renderFolderRolesPanel(w http.ResponseWriter, r *http.Request, data models.FolderRolesData) {
	w.Header().Set("Content-Type", "text/html")
	views.FolderRolesPanel(data).Render(r.Context(), w)
}

// handleCreateFolderRoleFolder makes a folder on the server for a role no
// folder has, such as Trash, and syncs the account, which gives it the role.
// The dialog shows the roles again, with why it failed if it did. Local
// folders have no server; their folder picker makes folders instead.
func (h *Handler) handleCreateFolderRoleFolder(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	owner := h.userID(ctx)
	accountID := r.PathValue("id")
	role := r.URL.Query().Get("role")
	var data models.FolderRolesData
	var cfg *models.AccountConfig
	var password string
	err := h.withProfileAccount(ctx, owner, accountID, func(accounts *config.AccountStore, db *storage.DB) error {
		var err error
		if data, err = folderRolesData(ctx, accounts, db, owner, accountID); err != nil {
			return err
		}
		if data.Account.Provider != providers.ProviderIMAP {
			return errFolderRolesAccount
		}
		if cfg, err = accounts.GetConfig(ctx, accountID); err != nil {
			return err
		}
		if h.userIMAP == nil {
			password, err = h.resolvePassword(ctx, cfg, accountID)
		} else {
			password, err = accounts.DecryptPassword(ctx, accountID)
		}
		return err
	})
	if errors.Is(err, errFolderRolesAccount) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	if !slices.Contains(storage.ChoosableFolderRoles, role) {
		http.Error(w, i18n.T(r.Context(), "server.error.unknown_folder_role"), http.StatusBadRequest)
		return
	}
	// The connection is made with no account store held, as with sending.
	name, err := createRoleFolder(ctx, cfg, password, role)
	if err != nil {
		log.Printf("create %s folder account=%s: %v", role, accountID, err)
		data.Error = serverText(r.Context(), "Couldn't create the folder: "+err.Error())
	} else {
		data.Created = name
	}
	h.renderFolderRolesPanel(w, r, data)
}

func createRoleFolder(ctx context.Context, cfg *models.AccountConfig, password, role string) (string, error) {
	client, err := imapclient.NewContextClient(ctx, cfg, password)
	if err != nil {
		return "", err
	}
	defer client.Close()
	return client.CreateRoleMailbox(ctx, role)
}
