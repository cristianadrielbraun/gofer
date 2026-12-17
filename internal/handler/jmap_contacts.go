package handler

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/google/uuid"
)

var errJMAPContactBooksMissing = errors.New("no JMAP address book is selected for this account")

// jmapContactBooks gives the JMAP ids of the synced address books, which are
// saved where CardDAV keeps a book's URL, and maps each to Gofer's book id.
func jmapContactBooks(cfg models.ContactSyncConfig) ([]string, map[string]string) {
	ids := make([]string, 0, len(cfg.AddressBooks))
	gofer := make(map[string]string, len(cfg.AddressBooks))
	for _, book := range cfg.AddressBooks {
		if id := strings.TrimSpace(book.URL); id != "" {
			ids = append(ids, id)
			gofer[id] = book.ID
		}
	}
	return ids, gofer
}

// jmapInboundContacts turns a pulled page into contacts to store, each in
// Gofer's copy of its address book.
func jmapInboundContacts(page *mail.JMAPContactsPage, books map[string]string) []storage.InboundContact {
	out := make([]storage.InboundContact, 0, len(page.Contacts))
	for _, card := range page.Contacts {
		out = append(out, storage.InboundContact{Contact: card.Contact, RemoteID: card.ID, AddressBookID: books[card.AddressBookID]})
	}
	return out
}

// jmap pulls a JMAP account's contacts for the per-user stores.
func (p *userContactPull) jmap(ctx context.Context) (int, error) {
	cfg := p.snapshot.ContactConfig()
	ids, books := jmapContactBooks(cfg)
	if len(ids) == 0 {
		return 0, errJMAPContactBooksMissing
	}
	account, err := p.snapshot.JMAPConfig(ctx)
	if err != nil {
		return 0, err
	}
	password, err := p.snapshot.MailboxPassword()
	if err != nil {
		return 0, err
	}
	if err := p.ready(ctx); err != nil {
		return 0, err
	}
	page, err := mail.PullJMAPContacts(ctx, account, password, cfg.LastSyncToken, ids)
	if err != nil {
		return 0, p.recordRetry(ctx, err)
	}
	results, next, err := p.h.userAccounts.PublishInboundJMAPContacts(ctx, p.snapshot, storage.InboundJMAPContactPage{
		Contacts:             jmapInboundContacts(page, books),
		DeletedRemoteIDs:     page.Removed,
		SeenRemoteIDs:        page.Seen,
		Full:                 page.Full,
		SyncToken:            page.State,
		KeptRemoteIDPrefixes: page.Kept,
	})
	if err != nil {
		return 0, err
	}
	p.snapshot = next
	p.wakeFanout(ctx, results)
	return len(results), nil
}

// syncJMAPContacts pulls a JMAP account's contacts for the shared store, as
// syncCardDAVContacts does for a CardDAV one.
func (h *Handler) syncJMAPContacts(ctx context.Context, userID string, account contactSyncAccount) (int, error) {
	cfg, err := h.accountStore.GetContactSyncConfig(ctx, userID, account.ID)
	if err != nil {
		return 0, err
	}
	ids, books := jmapContactBooks(cfg)
	if len(ids) == 0 {
		return 0, errJMAPContactBooksMissing
	}
	mailCfg, err := h.accountStore.GetConfig(ctx, account.ID)
	if err != nil {
		return 0, err
	}
	if mailCfg.Provider != providers.ProviderJMAP {
		return 0, errors.New("the account does not use JMAP")
	}
	password, err := h.accountStore.DecryptPassword(ctx, account.ID)
	if err != nil {
		return 0, err
	}
	page, err := mail.PullJMAPContacts(ctx, mailCfg, password, cfg.LastSyncToken, ids)
	if err != nil {
		return 0, err
	}

	imported := 0
	for _, input := range jmapInboundContacts(page, books) {
		contactID, canonicalChanged, err := h.upsertInboundSyncedContact(ctx, userID, providers.ProviderJMAP, account.ID, input.RemoteID, input.Contact)
		if err != nil {
			return imported, err
		}
		if contactID == "" {
			continue
		}
		if err := h.db.UpsertContactSource(ctx, storage.ContactSource{
			ContactID: contactID, UserID: userID, Provider: providers.ProviderJMAP,
			AccountID: account.ID, AddressBookID: input.AddressBookID, RemoteID: input.RemoteID,
		}); err != nil {
			return imported, err
		}
		if canonicalChanged {
			if err := h.scheduleInboundContactFanout(ctx, userID, contactID, account.ID); err != nil {
				return imported, err
			}
		}
		imported++
	}
	for _, remoteID := range page.Removed {
		if err := h.db.RemoveDeletedContactSource(ctx, userID, providers.ProviderJMAP, account.ID, remoteID); err != nil {
			return imported, err
		}
	}
	if page.Full {
		seen := make(map[string]bool, len(page.Seen))
		for _, remoteID := range page.Seen {
			seen[remoteID] = true
		}
		sources, err := h.db.ListContactSourcesForAccount(ctx, userID, providers.ProviderJMAP, account.ID)
		if err != nil {
			return imported, err
		}
		for _, source := range sources {
			if remoteID := strings.TrimSpace(source.RemoteID); remoteID != "" && !seen[remoteID] && !page.Keeps(remoteID) {
				if err := h.db.RemoveDeletedContactSource(ctx, userID, providers.ProviderJMAP, account.ID, remoteID); err != nil {
					return imported, err
				}
			}
		}
	}
	return imported, h.accountStore.MarkContactSyncSuccess(ctx, userID, account.ID, page.State)
}

// jmapContactSetupRequested reports whether a contacts setup form asks for
// JMAP contacts rather than CardDAV.
func jmapContactSetupRequested(r *http.Request) bool {
	return strings.TrimSpace(r.FormValue("provider")) == providers.ProviderJMAP
}

// jmapFormAddressBooks lists a JMAP account's address books the way CardDAV
// discovery does, with the book id where a CardDAV book has its URL. Only the
// default book starts selected.
func jmapFormAddressBooks(books []jmap.AddressBook) []models.ContactAddressBook {
	out := make([]models.ContactAddressBook, 0, len(books))
	for _, book := range books {
		if !book.MyRights.MayRead && book.MyRights != (jmap.AddressBookRights{}) {
			continue
		}
		out = append(out, models.ContactAddressBook{URL: book.ID, Name: book.Name, Default: book.IsDefault, Selected: book.IsDefault})
	}
	return out
}

// jmapChosenAddressBooks keeps the books chosen in the form that the server
// still has, named as the server names them. Books of the shared accounts
// whose address books couldn't be read, by the id prefixes
// mail.JMAPAddressBooks gave, can't be checked: those chosen in the form or
// in saved, the settings saved before, stay chosen, so a shared account that
// fails for a while doesn't lose them.
func jmapChosenAddressBooks(r *http.Request, available []jmap.AddressBook, unread []string, saved models.ContactSyncConfig) []models.ContactAddressBook {
	names := make(map[string]string, len(available))
	for _, book := range available {
		names[book.ID] = book.Name
	}
	unchecked := func(id string) bool {
		for _, prefix := range unread {
			if strings.HasPrefix(id, prefix) {
				return true
			}
		}
		return false
	}
	var chosen []models.ContactAddressBook
	seen := map[string]bool{}
	for _, book := range contactSyncAddressBooksFromForm(r, "") {
		if name, ok := names[book.URL]; ok {
			book.Name = name
		} else if !unchecked(book.URL) {
			continue
		}
		seen[book.URL] = true
		chosen = append(chosen, book)
	}
	if saved.Provider == providers.ProviderJMAP {
		for _, book := range saved.AddressBooks {
			if !seen[book.URL] && unchecked(book.URL) {
				seen[book.URL] = true
				chosen = append(chosen, book)
			}
		}
	}
	return chosen
}

// writeJMAPContactBooks answers a discovery request with a JMAP account's
// address books, streamed like CardDAV discovery when the client asks for it.
func writeJMAPContactBooks(w http.ResponseWriter, r *http.Request, books []jmap.AddressBook, create *davCreate, err error) {
	if !strings.Contains(r.Header.Get("Accept"), "application/x-ndjson") {
		if err != nil {
			writeJSONError(w, r, http.StatusBadRequest, err.Error())
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cardDAVDiscoveryResult(jmapFormAddressBooks(books), create))
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	encoder := json.NewEncoder(w)
	_ = encoder.Encode(map[string]any{"type": "start", "message": i18n.T(r.Context(), "server.msg.looking_up_jmap_address_books")})
	if err != nil {
		_ = encoder.Encode(map[string]any{"type": "error", "error": serverText(r.Context(), err.Error())})
		return
	}
	done := cardDAVDiscoveryResult(jmapFormAddressBooks(books), create)
	done["type"] = "done"
	_ = encoder.Encode(done)
}

// jmapAccountConnection is a shared-store JMAP account's connection and
// password, which its contacts and calendars use too.
func (h *Handler) jmapAccountConnection(ctx context.Context, accountID string) (*models.AccountConfig, string, error) {
	cfg, err := h.accountStore.GetConfig(ctx, accountID)
	if err != nil {
		return nil, "", err
	}
	if cfg.Provider != providers.ProviderJMAP || cfg.AuthMethod != "plain" {
		return nil, "", errors.New("contacts over JMAP need a JMAP account")
	}
	password, err := h.accountStore.DecryptPassword(ctx, accountID)
	return cfg, password, err
}

func (h *Handler) discoverJMAPContactBooks(w http.ResponseWriter, r *http.Request, accountID string) {
	ctx, cancel := context.WithTimeout(r.Context(), cardDAVDiscoveryOverallTimeout)
	defer cancel()
	cfg, password, err := h.jmapAccountConnection(ctx, accountID)
	create, createErr := davChangeFromForm(r)
	if err == nil {
		err = createErr
	}
	if err == nil {
		err = changeJMAPAddressBook(ctx, cfg, password, create)
	}
	var books []jmap.AddressBook
	if err == nil {
		books, _, err = mail.JMAPAddressBooks(ctx, cfg, password)
	}
	if err == nil {
		h.dropDeletedAddressBook(ctx, h.userID(ctx), accountID, create)
	}
	writeJMAPContactBooks(w, r, books, create, err)
}

// changeJMAPAddressBook makes, renames or deletes the JMAP address book
// change asks for, if any.
func changeJMAPAddressBook(ctx context.Context, cfg *models.AccountConfig, password string, change *davCreate) error {
	var err error
	switch {
	case change == nil:
	case change.Target == "":
		change.Created, err = mail.CreateJMAPAddressBook(ctx, cfg, password, change.Name)
	case change.Delete:
		err = mail.DeleteJMAPAddressBook(ctx, cfg, password, change.Target)
	default:
		err = mail.RenameJMAPAddressBook(ctx, cfg, password, change.Target, change.Name)
	}
	return err
}

// saveJMAPContactSync saves contacts over JMAP for the shared store: the
// chosen address books, checked against the server, or off when none are.
func (h *Handler) saveJMAPContactSync(w http.ResponseWriter, r *http.Request, userID, accountID string) {
	ctx := r.Context()
	cfg := models.ContactSyncConfig{AccountID: accountID, UserID: userID, Provider: providers.ProviderJMAP}
	if len(contactSyncAddressBooksFromForm(r, "")) > 0 {
		mailCfg, password, err := h.jmapAccountConnection(ctx, accountID)
		var available []jmap.AddressBook
		var unread []string
		if err == nil {
			available, unread, err = mail.JMAPAddressBooks(ctx, mailCfg, password)
		}
		if err != nil {
			htmlStatus(w, r, http.StatusBadRequest, "JMAP contacts save failed: "+err.Error())
			return
		}
		var saved models.ContactSyncConfig
		if len(unread) > 0 {
			if saved, err = h.accountStore.GetContactSyncConfig(ctx, userID, accountID); err != nil {
				htmlStatus(w, r, http.StatusInternalServerError, "Could not save contact sync settings.")
				return
			}
		}
		cfg.AddressBooks = jmapChosenAddressBooks(r, available, unread, saved)
		if len(cfg.AddressBooks) == 0 {
			htmlStatus(w, r, http.StatusBadRequest, i18n.T(r.Context(), "server.msg.choose_at_least_one_jmap_address_book"))
			return
		}
		cfg.Enabled = true
	}
	if err := h.accountStore.SaveContactSyncConfig(ctx, userID, accountID, cfg, ""); err != nil {
		htmlStatus(w, r, http.StatusInternalServerError, "Could not save contact sync settings.")
		return
	}
	w.Header().Set("X-Gofer-Contact-Sync-Enabled", strconv.FormatBool(cfg.Enabled))
	if !cfg.Enabled {
		htmlStatus(w, r, http.StatusOK, "Contact sync is disabled for this account.")
		return
	}
	if cfg.Enabled {
		go func() {
			bg, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if _, err := h.syncBackgroundContactAccount(bg, accountID); err != nil && !errors.Is(err, errContactSyncAlreadyRunning) {
				log.Printf("contacts sync %s after save: %v", accountID, err)
			}
		}()
	}
	htmlContactSyncSaved(w, accountID, cfg)
}

// discoverUserJMAPContactBooks lists a JMAP account's address books for the
// per-user stores.
func (h *Handler) discoverUserJMAPContactBooks(w http.ResponseWriter, r *http.Request, owner, id string) {
	var books []jmap.AddressBook
	create, lookupErr := davChangeFromForm(r)
	if lookupErr != nil {
		writeJMAPContactBooks(w, r, nil, nil, lookupErr)
		return
	}
	err := h.userIMAP.RunAccountService(r.Context(), owner, id, mail.AccountServiceContacts, cardDAVDiscoveryOverallTimeout, func(ctx context.Context) error {
		snapshot, err := h.userAccounts.SnapshotServices(ctx, owner, id)
		if err != nil {
			return err
		}
		cfg, err := snapshot.JMAPConfig(ctx)
		if err != nil {
			lookupErr = err
			return nil
		}
		password, err := snapshot.MailboxPassword()
		if err != nil {
			return err
		}
		if lookupErr = changeJMAPAddressBook(ctx, cfg, password, create); lookupErr != nil {
			return h.userAccounts.ValidateContactServices(ctx, snapshot)
		}
		if books, _, lookupErr = mail.JMAPAddressBooks(ctx, cfg, password); lookupErr != nil {
			return h.userAccounts.ValidateContactServices(ctx, snapshot)
		}
		return h.dropUserDeletedAddressBook(ctx, snapshot, create)
	})
	if err != nil {
		userContactSetupError(w, r, err)
		return
	}
	writeJMAPContactBooks(w, r, books, create, lookupErr)
}

// saveUserJMAPContactSync is saveJMAPContactSync for the per-user stores.
func (h *Handler) saveUserJMAPContactSync(w http.ResponseWriter, r *http.Request, owner, id string) {
	cfg := models.ContactSyncConfig{AccountID: id, UserID: owner, Provider: providers.ProviderJMAP}
	inputMessage := ""
	bgEnabled := true
	err := h.userIMAP.RunAccountService(r.Context(), owner, id, mail.AccountServiceContacts, 2*time.Minute, func(ctx context.Context) error {
		snapshot, err := h.userAccounts.SnapshotServices(ctx, owner, id)
		if err != nil {
			return err
		}
		bgEnabled = snapshot.BackgroundSyncEnabled()
		if len(contactSyncAddressBooksFromForm(r, "")) > 0 {
			mailCfg, err := snapshot.JMAPConfig(ctx)
			if err != nil {
				inputMessage = "JMAP contacts save failed: " + err.Error()
				return nil
			}
			password, err := snapshot.MailboxPassword()
			if err != nil {
				return err
			}
			available, unread, err := mail.JMAPAddressBooks(ctx, mailCfg, password)
			if err != nil {
				inputMessage = "JMAP contacts save failed: " + err.Error()
				return h.userAccounts.ValidateContactServices(ctx, snapshot)
			}
			cfg.AddressBooks = jmapChosenAddressBooks(r, available, unread, snapshot.ContactConfig())
			if len(cfg.AddressBooks) == 0 {
				inputMessage = i18n.T(ctx, "server.msg.choose_at_least_one_jmap_address_book")
				return nil
			}
			cfg.Enabled = true
		}
		return h.userAccounts.SaveContactServices(ctx, snapshot, cfg, "")
	})
	if err != nil {
		userContactSetupError(w, r, err)
		return
	}
	if inputMessage != "" {
		htmlStatus(w, r, http.StatusBadRequest, inputMessage)
		return
	}
	if bgEnabled {
		if err := h.WakeUserContactAccount(r.Context(), owner, id); err != nil {
			htmlStatus(w, r, http.StatusServiceUnavailable, "Contact settings saved; worker refresh failed, retry saving.")
			return
		}
	}
	w.Header().Set("X-Gofer-Contact-Sync-Enabled", strconv.FormatBool(cfg.Enabled))
	if !cfg.Enabled {
		htmlStatus(w, r, http.StatusOK, "Contact sync is disabled for this account.")
		return
	}
	htmlContactSyncSaved(w, id, cfg)
}

// jmapContactUID names the card Gofer makes for a contact in one address
// book, the same on every try, so a retry finds a card whose creation reply
// was lost.
func jmapContactUID(owner, account, book, contact string) string {
	return "urn:uuid:" + uuid.NewSHA1(uuid.NameSpaceURL, []byte(owner+"\x00"+account+"\x00"+book+"\x00"+contact)).String()
}

// pushJMAP writes a contact to its card in one JMAP address book for the
// per-user stores.
func (p *userContactPull) pushJMAP(ctx context.Context, contact models.Contact, book models.ContactAddressBook, source *storage.ContactSource) (string, error) {
	account, err := p.snapshot.JMAPConfig(ctx)
	if err != nil {
		return "", err
	}
	password, err := p.snapshot.MailboxPassword()
	if err != nil {
		return "", err
	}
	remoteID := ""
	if source != nil {
		remoteID = strings.TrimSpace(source.RemoteID)
	}
	if remoteID != "" {
		if err := p.h.userAccounts.ValidateContactSyncRemote(ctx, p.destination, remoteID); err != nil {
			return "", err
		}
		p.remoteAlias = remoteID
	}
	if err := p.ready(ctx); err != nil {
		return "", err
	}
	uid := jmapContactUID(p.snapshot.OwnerID(), p.snapshot.AccountID(), book.ID, contact.ID)
	id, err := mail.PushJMAPContact(ctx, account, password, book.URL, remoteID, uid, contact)
	if err != nil {
		return "", p.recordRetry(ctx, err)
	}
	return id, nil
}

// pushContactToJMAPAccount writes a contact to a JMAP account for the shared
// store, as pushContactToCardDAVAccount does: into the books it was saved to,
// else the books it already has cards in, else the default book.
func (h *Handler) pushContactToJMAPAccount(ctx context.Context, userID string, contact models.Contact, accountID string) error {
	cfg, err := h.accountStore.GetContactSyncConfig(ctx, userID, accountID)
	if err != nil {
		return err
	}
	if cfg.Provider != providers.ProviderJMAP || !cfg.Enabled {
		return errors.New("contacts over JMAP are not set up for this account")
	}
	mailCfg, password, err := h.jmapAccountConnection(ctx, accountID)
	if err != nil {
		return err
	}
	sources, err := h.db.GetContactSources(ctx, userID, contact.ID, providers.ProviderJMAP)
	if err != nil {
		return err
	}
	byBook := make(map[string]*storage.ContactSource)
	for i := range sources {
		if sources[i].AccountID == accountID && sources[i].RemoteID != "" {
			byBook[sources[i].AddressBookID] = &sources[i]
		}
	}
	books := cardDAVTargetBooks(cfg, contact.SaveTargets)
	if len(books) == 0 {
		for _, book := range cfg.AddressBooks {
			if byBook[book.ID] != nil {
				books = append(books, book)
			}
		}
	}
	if len(books) == 0 {
		if _, book := cardDAVConfigForSource(cfg, nil); book.URL != "" {
			books = []models.ContactAddressBook{book}
		}
	}
	if len(books) == 0 {
		return errJMAPContactBooksMissing
	}
	for _, book := range books {
		remoteID := ""
		if source := byBook[book.ID]; source != nil {
			remoteID = source.RemoteID
		}
		id, err := mail.PushJMAPContact(ctx, mailCfg, password, book.URL, remoteID, jmapContactUID(userID, accountID, book.ID, contact.ID), contact)
		if err != nil {
			return err
		}
		if err := h.upsertContactSourceAndSnapshot(ctx, userID, contact, storage.ContactSource{ContactID: contact.ID, UserID: userID, Provider: providers.ProviderJMAP, AccountID: accountID, AddressBookID: book.ID, RemoteID: id}); err != nil {
			return err
		}
	}
	return nil
}

// deleteJMAPContact destroys a shared-store contact's card on its JMAP
// account.
func (h *Handler) deleteJMAPContact(ctx context.Context, source storage.ContactSource) error {
	cfg, password, err := h.jmapAccountConnection(ctx, source.AccountID)
	if err != nil {
		return err
	}
	return mail.DeleteJMAPContact(ctx, cfg, password, source.RemoteID)
}
