package handler

import (
	"context"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The one service a calendar-only or contacts-only account is for.
const (
	davServiceCalendar = "calendar"
	davServiceContacts = "contacts"
)

// davAccountForm is what the dialog of a calendar-only or contacts-only
// account sends: its server and login, and the calendars or address books
// ticked to sync.
type davAccountForm struct {
	service, name, serverURL, username, password string
	items                                        []string
	defaultItem                                  string
}

func parseDAVAccountForm(w http.ResponseWriter, r *http.Request, saved *models.EditAccountData) (davAccountForm, string) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil || len(r.PostForm["item"]) > calendarDiscoveryMaxSources {
		return davAccountForm{}, "The account settings could not be read."
	}
	form := davAccountForm{
		service:     strings.TrimSpace(r.PostForm.Get("service")),
		name:        strings.TrimSpace(r.PostForm.Get("display_name")),
		serverURL:   strings.TrimSpace(r.PostForm.Get("server_url")),
		username:    strings.TrimSpace(r.PostForm.Get("username")),
		password:    r.PostForm.Get("password"),
		items:       r.PostForm["item"],
		defaultItem: strings.TrimSpace(r.PostForm.Get("default_item")),
	}
	if saved != nil {
		// An account keeps the service it was added for.
		form.service = davAccountService(*saved)
	}
	if form.service != davServiceCalendar && form.service != davServiceContacts {
		return form, "Choose calendars or contacts."
	}
	// An account imported from a profile has no password yet.
	needsPassword := saved == nil || saved.ReconnectPending
	if form.serverURL == "" || form.username == "" || (needsPassword && strings.TrimSpace(form.password) == "") {
		return form, "Enter the server URL, username and password."
	}
	if form.name == "" {
		form.name = davServerName(form.serverURL)
	}
	return form, ""
}

// davAccountService is the service an account with no mail is for: its
// calendars, once it has a CalDAV server, or else its contacts.
func davAccountService(data models.EditAccountData) string {
	if strings.TrimSpace(data.CalendarSync.CalDAVBaseURL) != "" {
		return davServiceCalendar
	}
	return davServiceContacts
}

// davServerName is the host of a server URL, to name an account nobody
// named.
func davServerName(raw string) string {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	if parsed, err := url.Parse(raw); err == nil && parsed.Hostname() != "" {
		return parsed.Hostname()
	}
	return "Calendar and contacts"
}

// davAccountDiscovery is what signing in to the server found: the calendars
// with the server they are on, or the address books.
type davAccountDiscovery struct {
	serverURL    string
	calendars    []storage.CalendarSource
	addressBooks []models.ContactAddressBook
}

// discoverDAVAccount signs in to the server and lists its calendars or
// address books, first making the one create asks for, when it isn't nil.
func discoverDAVAccount(ctx context.Context, form davAccountForm, create *davCreate) (davAccountDiscovery, error) {
	ctx, cancel := context.WithTimeout(ctx, cardDAVDiscoveryOverallTimeout)
	defer cancel()
	var found davAccountDiscovery
	var err error
	if form.service == davServiceCalendar {
		found.serverURL, err = normalizeCalDAVBaseURL(form.serverURL)
		if err == nil {
			found.calendars, err = discoverCalDAVCalendars(ctx, found.serverURL, form.username, form.password, "", "", create)
		}
		if err == nil && len(found.calendars) > calendarDiscoveryMaxSources {
			err = errors.New("CalDAV discovery exceeded its source limit")
		}
		if err != nil {
			return found, fmt.Errorf("Could not sign in to the CalDAV server: %w", err)
		}
		return found, nil
	}
	found.serverURL, err = normalizeCardDAVBaseURL(form.serverURL)
	if err == nil {
		found.addressBooks, err = discoverCardDAVAddressBooksCandidates(ctx, contactSyncDiscoveryCandidates(found.serverURL), form.username, form.password, nil, false, create)
	}
	if err != nil {
		return found, fmt.Errorf("Could not sign in to the CardDAV server: %w", err)
	}
	return found, nil
}

// davItems lists what signing in found, ticked as checked says: whether an
// item syncs, and whether it is the default address book.
func davItems(found davAccountDiscovery, checked func(id string) (bool, bool)) []views.DAVItem {
	var items []views.DAVItem
	for _, source := range found.calendars {
		item := views.DAVItem{ID: source.RemoteID, Name: source.Name, Detail: source.Description, Color: source.Color, Primary: source.IsPrimary}
		item.Checked, _ = checked(source.RemoteID)
		items = append(items, item)
	}
	for _, book := range found.addressBooks {
		item := views.DAVItem{ID: book.URL, Name: contactAddressBookLabel(book)}
		if item.Name != book.URL {
			item.Detail = book.URL
		}
		item.Checked, item.Default = checked(book.URL)
		items = append(items, item)
	}
	return items
}

// davSavedChoices ticks what an account already syncs, or for an account
// imported from a profile what the profile synced; anything else the server
// has starts unticked.
func davSavedChoices(data models.EditAccountData) func(string) (bool, bool) {
	return func(id string) (bool, bool) {
		for _, source := range data.CalendarSync.Sources {
			if source.RemoteID == id {
				return source.IsSelected || (data.ReconnectPending && slices.Contains(data.ReconnectCalendars, id)), false
			}
		}
		for _, book := range data.ContactSync.AddressBooks {
			if book.URL == id {
				return true, book.Default
			}
		}
		return false, false
	}
}

// davNewChoices ticks, for a new account, the primary calendar, or every
// address book.
func davNewChoices(found davAccountDiscovery) func(string) (bool, bool) {
	return func(id string) (bool, bool) {
		for _, source := range found.calendars {
			if source.RemoteID == id {
				return source.IsSelected, false
			}
		}
		return true, false
	}
}

// handleFindDAVItems signs in to the server in the dialog of a
// calendar-only or contacts-only account and lists its calendars or address
// books to choose from. Nothing is saved.
func (h *Handler) handleFindDAVItems(w http.ResponseWriter, r *http.Request) {
	var saved *models.EditAccountData
	owner, id := h.userID(r.Context()), r.PathValue("id")
	// Signing in with the typed login goes through the account's proxy, or,
	// for one being added, the proxy its form chose.
	var ok bool
	if id == "" {
		r, ok = h.withProxyChoice(w, r)
	} else {
		r, ok = h.withAccountProxyFor(w, r, id)
	}
	if !ok {
		return
	}
	if id != "" {
		var err error
		if saved, err = h.davAccountEditData(r.Context(), owner, id); err != nil {
			userAccountError(w, r, err)
			return
		}
	}
	form, problem := parseDAVAccountForm(w, r, saved)
	if problem != "" {
		http.Error(w, serverText(r.Context(), problem), http.StatusBadRequest)
		return
	}
	// Nothing is looked up for an account that couldn't be added.
	if saved == nil {
		if err := h.checkAccountLimit(r.Context(), owner); err != nil {
			userAccountError(w, r, err)
			return
		}
	}
	if saved != nil && strings.TrimSpace(form.password) == "" {
		var err error
		if form.password, err = h.davAccountPassword(r.Context(), owner, id); err != nil {
			userAccountError(w, r, err)
			return
		}
	}
	// Address books can also be renamed and deleted here; calendars are
	// renamed and deleted from the Calendar sidebar.
	readChange := davCreateFromForm
	if form.service == davServiceContacts {
		readChange = davChangeFromForm
	}
	create, err := readChange(r)
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}
	if !h.checkDAVLogin(w, r, form.username) {
		return
	}
	found, err := discoverDAVAccount(r.Context(), form, create)
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}
	if saved != nil && create != nil && create.Delete && h.userAccounts == nil {
		h.dropDeletedAddressBook(r.Context(), owner, id, create)
	} else if saved != nil && create != nil && create.Delete {
		if err := h.userIMAP.RunAccountService(r.Context(), owner, id, mail.AccountServiceContacts, cardDAVDiscoveryOverallTimeout, func(ctx context.Context) error {
			snapshot, err := h.userAccounts.SnapshotServices(ctx, owner, id)
			if err != nil {
				return err
			}
			return h.dropUserDeletedAddressBook(ctx, snapshot, create)
		}); err != nil {
			log.Printf("routed account %s: drop deleted address book: %v", id, err)
		}
	}
	checked := davNewChoices(found)
	if create != nil {
		checked = davCreatedChoices(form, create.Created)
	} else if saved != nil {
		checked = davSavedChoices(*saved)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.DAVItems(form.service, davItems(found, checked)).Render(r.Context(), w)
}

// davCreatedChoices keeps, after a calendar or address book was made, what
// the dialog had ticked, and ticks the new one too. A new address book is the
// default when none was.
func davCreatedChoices(form davAccountForm, created string) func(string) (bool, bool) {
	return func(id string) (bool, bool) {
		isNew := created != "" && davSameCollection(id, created)
		if form.defaultItem != "" {
			return isNew || slices.Contains(form.items, id), id == form.defaultItem
		}
		return isNew || slices.Contains(form.items, id), isNew
	}
}

// handleCreateDAVAccount adds an account with no mail, only a CalDAV or
// CardDAV server. It signs in first, so nothing is saved for a server or login
// that doesn't work, then saves the calendars or address books ticked.
func (h *Handler) handleCreateDAVAccount(w http.ResponseWriter, r *http.Request) {
	r, ok := h.withProxyChoice(w, r)
	if !ok {
		return
	}
	form, problem := parseDAVAccountForm(w, r, nil)
	if problem == "" && len(form.items) == 0 {
		problem = davChooseOne(form.service)
	}
	if problem != "" {
		http.Error(w, serverText(r.Context(), problem), http.StatusBadRequest)
		return
	}
	if !h.checkDAVLogin(w, r, form.username) {
		return
	}
	found, err := discoverDAVAccount(r.Context(), form, nil)
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}
	owner := h.userID(r.Context())
	req := &models.CreateAccountRequest{
		Provider: providers.ProviderDAV, DisplayName: form.name, Username: form.username, Password: form.password,
		ProxyID:                strings.TrimSpace(r.FormValue("proxy")),
		BackgroundSyncDisabled: parseBackgroundSyncDisabled(r),
	}
	var account *models.Account
	if h.userAccounts == nil {
		account, err = h.accountStore.CreateAccount(r.Context(), owner, req)
	} else {
		account, err = h.userAccounts.CreateAccount(r.Context(), owner, req)
	}
	if err != nil {
		var pending *config.PendingAccountCreationError
		if errors.As(err, &pending) {
			w.Header().Set("X-Gofer-Account-ID", pending.AccountID)
		}
		userAccountError(w, r, err)
		return
	}
	w.Header().Set("X-Gofer-Account-ID", account.ID)
	if err := h.saveDAVAccountServices(r.Context(), owner, account.ID, form, found); err != nil {
		log.Printf("routed account %s: save %s after creating it: %v", account.ID, form.service, err)
		http.Error(w, i18n.T(r.Context(), "server.error.dav_services_not_saved_"+form.service), http.StatusServiceUnavailable)
		return
	}
	if h.userAccounts == nil {
		// With no mail there is nothing for the mail sync to start.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if req.BackgroundSyncDisabled {
		h.applyAccountBackgroundSync(r.Context(), owner, account.ID, false)
		h.healthAccountChanged(r.Context(), account.ID)
	} else {
		if err := h.userStorage.WithAccountActivityForUser(r.Context(), owner, account.ID, func() error {
			return h.userAccountHooks.Created(r.Context(), account.ID)
		}); err != nil {
			log.Printf("routed account %s created but its sync could not be started: %v", account.ID, err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleUpdateDAVAccount saves the dialog of a calendar-only or
// contacts-only account: its name, server and login, signing in with them
// first, and the calendars or address books ticked.
func (h *Handler) handleUpdateDAVAccount(w http.ResponseWriter, r *http.Request) {
	owner, id := h.userID(r.Context()), r.PathValue("id")
	r, ok := h.withAccountProxyFor(w, r, id)
	if !ok {
		return
	}
	saved, err := h.davAccountEditData(r.Context(), owner, id)
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	form, problem := parseDAVAccountForm(w, r, saved)
	if problem == "" && len(form.items) == 0 {
		problem = davChooseOne(form.service)
	}
	if problem != "" {
		http.Error(w, serverText(r.Context(), problem), http.StatusBadRequest)
		return
	}
	login := form
	if strings.TrimSpace(login.password) == "" {
		if login.password, err = h.davAccountPassword(r.Context(), owner, id); err != nil {
			userAccountError(w, r, err)
			return
		}
	}
	if !h.checkDAVLogin(w, r, login.username) {
		return
	}
	found, err := discoverDAVAccount(r.Context(), login, nil)
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}
	req := &models.CreateAccountRequest{
		Provider: providers.ProviderDAV, DisplayName: form.name, Username: form.username, Password: form.password,
		ProxyID: strings.TrimSpace(r.FormValue("proxy")),
	}
	if h.userAccounts == nil {
		err = h.accountStore.UpdateAccount(r.Context(), id, req)
	} else {
		err = h.userAccounts.UpdateAccount(r.Context(), owner, id, req)
	}
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	if r.FormValue("background_sync_present") == "1" || r.FormValue("background_sync") != "" {
		bgEnabled := !parseBackgroundSyncDisabled(r)
		if bgEnabled != saved.BackgroundSyncEnabled {
			if h.userAccounts == nil {
				err = h.db.SetAccountBackgroundSyncEnabled(r.Context(), owner, id, bgEnabled)
			} else {
				err = h.userAccounts.WithAccountForUser(r.Context(), owner, id, func(_ *config.AccountStore, db *storage.DB) error {
					return db.SetAccountBackgroundSyncEnabled(r.Context(), owner, id, bgEnabled)
				})
			}
			if err != nil {
				userAccountError(w, r, err)
				return
			}
			h.applyAccountBackgroundSync(r.Context(), owner, id, bgEnabled)
		}
	}
	if saved.ReconnectPending {
		// It came from a profile; with its password it syncs again, with the
		// calendars or address books ticked below.
		if _, _, err := h.resolveImportedLogin(r.Context(), owner, id, storage.ImportedLoginMail); err != nil {
			log.Printf("routed account %s: turn on imported services: %v", id, err)
		}
	}
	if err := h.saveDAVAccountServices(r.Context(), owner, id, form, found); err != nil {
		log.Printf("routed account %s: save %s: %v", id, form.service, err)
		userContactSetupError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkDAVLogin refuses, before signing in, a login the allowed mail lists
// don't let the person use, or any when accounts with only calendars or
// contacts aren't allowed, and reports whether it may go on.
func (h *Handler) checkDAVLogin(w http.ResponseWriter, r *http.Request, username string) bool {
	list, err := h.mailAllowlist(r.Context())
	if err == nil {
		err = list.CheckType(providers.ProviderDAV)
	}
	if err == nil {
		err = list.CheckLogin(username)
	}
	if err != nil {
		userAccountError(w, r, err)
		return false
	}
	return true
}

func davChooseOne(service string) string {
	if service == davServiceCalendar {
		return "Find the calendars, then choose at least one."
	}
	return "Find the address books, then choose at least one."
}

// davAccountEditData is the saved settings of an account with no mail.
func (h *Handler) davAccountEditData(ctx context.Context, owner, id string) (*models.EditAccountData, error) {
	data, err := h.accountEditData(ctx, owner, id)
	if err == nil && data.Provider != providers.ProviderDAV {
		return nil, storage.ErrAccountRoute
	}
	return data, err
}

// accountEditData is the saved settings of one of owner's accounts, from
// their own store in managed mode or the shared one otherwise.
func (h *Handler) accountEditData(ctx context.Context, owner, id string) (*models.EditAccountData, error) {
	if h.userAccounts != nil {
		return h.userEditData(ctx, owner, id)
	}
	account, err := h.accountStore.GetAccountByIDForUser(ctx, owner, id)
	if err == nil && account == nil {
		err = storage.ErrAccountRoute
	}
	if err != nil {
		return nil, err
	}
	data, err := h.accountStore.GetEditData(ctx, id)
	if err == nil {
		h.markCalendarCreateAccess(ctx, data)
	}
	return data, err
}

func (h *Handler) davAccountPassword(ctx context.Context, owner, id string) (string, error) {
	if h.userAccounts == nil {
		password, err := h.accountStore.DecryptPassword(ctx, id)
		if err != nil {
			return "", err
		}
		return password, h.accountStore.BindDAVLogin(ctx, id, password)
	}
	snapshot, err := h.userAccounts.SnapshotServices(ctx, owner, id)
	if err != nil {
		return "", err
	}
	password, err := snapshot.MailboxPassword()
	if err != nil {
		return "", err
	}
	return password, snapshot.BindDAVLogin(password)
}

// saveDAVAccountServices saves what signing in found, using the account's
// own login: the calendars, with the ones ticked selected, or the address
// books ticked.
func (h *Handler) saveDAVAccountServices(ctx context.Context, owner, id string, form davAccountForm, found davAccountDiscovery) error {
	if h.userAccounts == nil {
		return h.saveSharedDAVAccountServices(ctx, owner, id, form, found)
	}
	if form.service == davServiceCalendar {
		err := h.userIMAP.RunAccountService(ctx, owner, id, mail.AccountServiceCalendar, cardDAVDiscoveryOverallTimeout, func(ctx context.Context) error {
			snapshot, err := h.userAccounts.SnapshotCalendarDiscovery(ctx, owner, id)
			if err != nil {
				return err
			}
			_, err = h.userAccounts.PublishCalendarDiscovery(ctx, snapshot, found.calendars,
				&config.DiscoveredCalDAVSettings{BaseURL: found.serverURL, UseAccountCredentials: true})
			return err
		})
		if err != nil {
			return err
		}
		data, err := h.userEditData(ctx, owner, id)
		if err != nil {
			return err
		}
		var selected []string
		for _, source := range data.CalendarSync.Sources {
			if slices.Contains(form.items, source.RemoteID) {
				selected = append(selected, source.ID)
			}
		}
		if err := h.userAccounts.SetCalendarSourcesSelected(ctx, owner, id, selected); err != nil {
			return err
		}
		if data.BackgroundSyncEnabled {
			h.wakeUserCalendarAccount(ctx, owner, id)
		}
		return nil
	}
	var books []models.ContactAddressBook
	for _, book := range found.addressBooks {
		if slices.Contains(form.items, book.URL) {
			book.Default = book.URL == form.defaultItem
			books = append(books, book)
		}
	}
	bgEnabled := true
	err := h.userIMAP.RunAccountService(ctx, owner, id, mail.AccountServiceContacts, cardDAVDiscoveryOverallTimeout, func(ctx context.Context) error {
		snapshot, err := h.userAccounts.SnapshotServices(ctx, owner, id)
		if err != nil {
			return err
		}
		bgEnabled = snapshot.BackgroundSyncEnabled()
		cfg := models.ContactSyncConfig{Provider: providers.ProviderCardDAV, Enabled: true,
			BaseURL: found.serverURL, Username: form.username, AddressBooks: books}
		return h.userAccounts.SaveContactServices(ctx, snapshot, cfg, "")
	})
	if err != nil {
		return err
	}
	if !bgEnabled {
		return nil
	}
	return h.WakeUserContactAccount(ctx, owner, id)
}

// saveSharedDAVAccountServices is saveDAVAccountServices for the shared store
// of open and personal mode. The calendar worker picks up the calendars on
// its next round; contacts sync right away.
func (h *Handler) saveSharedDAVAccountServices(ctx context.Context, owner, id string, form davAccountForm, found davAccountDiscovery) error {
	if form.service == davServiceCalendar {
		if err := h.accountStore.SaveCalDAVConfig(ctx, owner, id, found.serverURL, "", "", true); err != nil {
			return err
		}
		if err := h.db.ReplaceCalendarSources(ctx, owner, id, storage.CalendarSourceProviderCalDAV, found.calendars); err != nil {
			return err
		}
		data, err := h.accountStore.GetEditData(ctx, id)
		if err != nil {
			return err
		}
		selected := []string{}
		for _, source := range data.CalendarSync.Sources {
			if slices.Contains(form.items, source.RemoteID) {
				selected = append(selected, source.ID)
			}
		}
		return h.db.SetCalendarSourceSelection(ctx, owner, id, selected)
	}
	var books []models.ContactAddressBook
	for _, book := range found.addressBooks {
		if slices.Contains(form.items, book.URL) {
			book.Default = book.URL == form.defaultItem
			books = append(books, book)
		}
	}
	cfg := models.ContactSyncConfig{AccountID: id, UserID: owner, Provider: providers.ProviderCardDAV, Enabled: true,
		BaseURL: found.serverURL, Username: form.username, AddressBooks: books}
	if err := h.accountStore.SaveContactSyncConfig(ctx, owner, id, cfg, ""); err != nil {
		return err
	}
	go func() {
		bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := h.syncBackgroundContactAccount(bg, id); err != nil && !errors.Is(err, errContactSyncAlreadyRunning) {
			log.Printf("contacts sync %s after saving its address books: %v", id, err)
		}
	}()
	return nil
}

// davAccountDialogData fills the dialog of an account with no mail from its
// saved settings.
func davAccountDialogData(data models.EditAccountData) views.DAVAccountDialogData {
	dialog := views.DAVAccountDialogData{AccountID: data.AccountID, Service: davAccountService(data), Name: data.DisplayName, Username: data.Username, NeedsPassword: data.ReconnectPending, BackgroundSyncEnabled: data.BackgroundSyncEnabled}
	checked := davSavedChoices(data)
	if dialog.Service == davServiceCalendar {
		dialog.ServerURL = data.CalendarSync.CalDAVBaseURL
		for _, source := range data.CalendarSync.Sources {
			item := views.DAVItem{ID: source.RemoteID, Name: calendarSourceLabel(source), Color: source.Color, Primary: source.IsPrimary}
			item.Checked, _ = checked(source.RemoteID)
			dialog.Items = append(dialog.Items, item)
		}
		return dialog
	}
	dialog.ServerURL = data.ContactSync.BaseURL
	for _, book := range data.ContactSync.AddressBooks {
		item := views.DAVItem{ID: book.URL, Name: contactAddressBookLabel(book), Checked: true, Default: book.Default}
		if item.Name != book.URL {
			item.Detail = book.URL
		}
		dialog.Items = append(dialog.Items, item)
	}
	return dialog
}

func calendarSourceLabel(source models.CalendarSource) string {
	if name := strings.TrimSpace(source.Name); name != "" {
		return name
	}
	return source.RemoteID
}

// handleAddAccountMail adds a mailbox to an account with no mail, which
// the add-account wizard does in place of creating one. It answers with the
// wizard's contacts and calendar steps, as creating does.
func (h *Handler) handleAddAccountMail(w http.ResponseWriter, r *http.Request) {
	owner, id := h.userID(r.Context()), r.PathValue("id")
	existing, err := h.accountEditData(r.Context(), owner, id)
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	if existing.Provider != providers.ProviderDAV {
		http.Error(w, serverText(r.Context(), config.ErrAccountHasMail.Error()), http.StatusConflict)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form"), http.StatusBadRequest)
		return
	}
	req := accountRequestFromForm(r)
	// The account exists already, with its proxy.
	r, ok := h.withAccountProxyFor(w, r, id)
	if !ok {
		return
	}
	// It counts toward the limit already; its new type must be allowed.
	if err := h.checkTypeAllowed(r.Context(), req.Provider); err != nil {
		userAccountError(w, r, err)
		return
	}
	if req.Provider == providers.ProviderJMAP {
		if err := h.prepareJMAPAccount(r, &req); err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
			return
		}
	} else if req.EmailAddress == "" || req.IMAPHost == "" || req.SMTPHost == "" || req.Username == "" || req.Password == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.all_required_fields_must_be_filled_in"), http.StatusBadRequest)
		return
	}
	if (req.Provider != "" && req.Provider != providers.ProviderIMAP && req.Provider != providers.ProviderJMAP) || (req.AuthMethod != "" && req.AuthMethod != "plain") {
		http.Error(w, i18n.T(r.Context(), "server.error.this_account_connection_method_is_not_available"), http.StatusNotImplemented)
		return
	}
	if h.userAccounts == nil {
		err = h.accountStore.AddMail(r.Context(), owner, id, &req)
	} else {
		err = h.userAccounts.AddMail(r.Context(), owner, id, &req)
	}
	if err != nil {
		if errors.Is(err, config.ErrAccountHasMail) {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusConflict)
			return
		}
		userAccountError(w, r, err)
		return
	}
	w.Header().Set("X-Gofer-Account-ID", id)
	if h.userAccounts == nil {
		h.syncer.StartAccount(r.Context(), id)
		h.renderAddMailNextStep(w, r, owner, id)
		return
	}
	if existing.BackgroundSyncEnabled {
		if err := h.userStorage.WithAccountActivityForUser(r.Context(), owner, id, func() error {
			return h.userAccountHooks.Updated(r.Context(), id)
		}); err != nil {
			log.Printf("routed account %s got mail but its sync could not be started: %v", id, err)
			http.Error(w, i18n.T(r.Context(), "server.error.email_added_synchronization_could_not_be_started"), http.StatusServiceUnavailable)
			return
		}
	} else {
		h.applyAccountBackgroundSync(r.Context(), owner, id, false)
	}
	h.renderAddMailNextStep(w, r, owner, id)
}

func (h *Handler) renderAddMailNextStep(w http.ResponseWriter, r *http.Request, owner, id string) {
	data, err := h.accountEditData(r.Context(), owner, id)
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.AddAccountPostCreateStep(*data).Render(r.Context(), w)
}
