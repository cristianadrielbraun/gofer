package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func contactTestConfig(r *http.Request, owner, id string) models.ContactSyncConfig {
	cfg := models.ContactSyncConfig{AccountID: id, UserID: owner, Provider: providers.ProviderCardDAV, Enabled: true,
		BaseURL: strings.TrimSpace(r.FormValue("base_url")), AddressBookURL: strings.TrimSpace(r.FormValue("addressbook_url")), Username: strings.TrimSpace(r.FormValue("username"))}
	cfg.AddressBooks = contactSyncAddressBooksFromForm(r, cfg.AddressBookURL)
	if cfg.AddressBookURL == "" && len(cfg.AddressBooks) == 0 {
		cfg.AddressBookURL = cfg.BaseURL
		cfg.AddressBooks = contactSyncAddressBooksFromURL(cfg.AddressBookURL)
	}
	return cfg
}
func userContactSetupError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, config.ErrAccountServicesChanged) {
		http.Error(w, i18n.T(r.Context(), "server.error.account_settings_changed_retry_the_connection_test"), http.StatusConflict)
		return
	}
	userAccountError(w, r, err)
}

func parseUserContactSetupForm(w http.ResponseWriter, r *http.Request) error {
	const limit = 64 << 10
	if r.ContentLength > limit {
		return errors.New("contact setup form is too large")
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	return r.ParseForm()
}

func (h *Handler) handleUserSaveAccountContactSync(w http.ResponseWriter, r *http.Request) {
	if err := parseUserContactSetupForm(w, r); err != nil {
		htmlStatus(w, r, http.StatusBadRequest, "Invalid contact sync settings.")
		return
	}
	owner, id := h.userID(r.Context()), r.PathValue("id")
	if jmapContactSetupRequested(r) {
		h.saveUserJMAPContactSync(w, r, owner, id)
		return
	}
	cfg := contactTestConfig(r, owner, id)
	password := r.FormValue("password")
	cfg.Enabled = cfg.BaseURL != "" || len(cfg.AddressBooks) > 0 || cfg.Username != "" || password != ""
	savedHosts, err := h.accountServerHostsFor(r.Context(), owner, id)
	if err != nil {
		userContactSetupError(w, r, err)
		return
	}
	inputMessage := ""
	err = h.userIMAP.RunAccountService(r.Context(), owner, id, mail.AccountServiceContacts, 2*time.Minute, func(ctx context.Context) error {
		snapshot, err := h.userAccounts.SnapshotServices(ctx, owner, id)
		if err != nil {
			return err
		}
		if cfg.Enabled {
			if cfg.Username == "" || r.FormValue("use_account_credentials") == "1" {
				identity := snapshot.Identity()
				cfg.Username = identity.Username
				if cfg.Username == "" {
					cfg.Username = identity.EmailAddress
				}
			}
			if len(cfg.AddressBooks) == 0 || cfg.Username == "" {
				inputMessage = i18n.T(ctx, "server.msg.choose_at_least_one_carddav_address_book")
				return nil
			}
			if password == "" {
				// The saved password only goes to the servers the account
				// already uses. The server's own address isn't contacted
				// here, only its address books, so it is checked now.
				ctx = withSavedPasswordHosts(ctx, savedHosts)
				if cfg.BaseURL != "" {
					if err := checkSavedPasswordURL(ctx, cfg.BaseURL); err != nil {
						inputMessage = err.Error()
						return nil
					}
				}
			}
			password, err = snapshot.ContactSyncPassword(password)
			if err != nil || password == "" {
				inputMessage = i18n.T(ctx, "server.msg.carddav_password_is_required")
				return nil
			}
			if err := snapshot.BindDAVLogin(password, cfg.Username); err != nil {
				return err
			}
			for _, book := range cfg.AddressBooks {
				bookCfg := cfg
				bookCfg.AddressBookURL = book.URL
				if err := testCardDAVAddressBook(ctx, bookCfg, password); err != nil {
					inputMessage = "CardDAV save failed: could not connect to " + contactAddressBookLabel(book) + ": " + err.Error()
					return h.userAccounts.ValidateContactServices(ctx, snapshot)
				}
			}
		}
		return h.userAccounts.SaveContactServices(ctx, snapshot, cfg, password)
	})
	if err != nil {
		userContactSetupError(w, r, err)
		return
	}
	if inputMessage != "" {
		htmlStatus(w, r, http.StatusBadRequest, inputMessage)
		return
	}
	if cfg.Enabled && (r.FormValue("password") != "" || r.FormValue("use_account_credentials") == "1") {
		if remaining, waiting, err := h.resolveImportedLogin(r.Context(), owner, id, storage.ImportedLoginContacts); err != nil {
			log.Printf("routed account %s: turn on imported contacts: %v", id, err)
		} else if waiting {
			markImportedLoginResolved(w, storage.ImportedLoginContacts, remaining)
		}
	}
	if err := h.WakeUserContactAccount(r.Context(), owner, id); err != nil {
		htmlStatus(w, r, http.StatusServiceUnavailable, "Contact settings saved; worker refresh failed, retry saving.")
		return
	}
	w.Header().Set("X-Gofer-Contact-Sync-Enabled", strconv.FormatBool(cfg.Enabled))
	if !cfg.Enabled {
		htmlStatus(w, r, http.StatusOK, "Contact sync is disabled for this account.")
		return
	}
	htmlContactSyncSaved(w, id, cfg)
}

func (h *Handler) handleUserTestAccountContactSync(w http.ResponseWriter, r *http.Request) {
	if err := parseUserContactSetupForm(w, r); err != nil {
		htmlStatus(w, r, http.StatusBadRequest, "Invalid contact sync test.")
		return
	}
	owner, id := h.userID(r.Context()), r.PathValue("id")
	savedHosts, err := h.accountServerHostsFor(r.Context(), owner, id)
	if err != nil {
		userContactSetupError(w, r, err)
		return
	}
	var result string
	inputStatus := 0
	err = h.userIMAP.RunAccountService(r.Context(), owner, id, mail.AccountServiceContacts, cardDAVDiscoveryOverallTimeout, func(ctx context.Context) error {
		snapshot, err := h.userAccounts.SnapshotServices(ctx, owner, id)
		if err != nil {
			return err
		}
		cfg := contactTestConfig(r, owner, id)
		if r.FormValue("password") == "" {
			ctx = withSavedPasswordHosts(ctx, savedHosts)
		}
		password, err := snapshot.ContactSyncPassword(r.FormValue("password"))
		if err != nil || password == "" {
			inputStatus = http.StatusBadRequest
			result = "Enter the CardDAV password before testing."
			return nil
		}
		if err := snapshot.BindDAVLogin(password, cfg.Username); err != nil {
			return err
		}
		if len(cfg.AddressBooks) == 0 {
			inputStatus = http.StatusBadRequest
			result = "Choose at least one CardDAV address book before testing."
			return nil
		}
		result = "CardDAV connection succeeded."
		for _, book := range cfg.AddressBooks {
			bookCfg := cfg
			bookCfg.AddressBookURL = book.URL
			if err := testCardDAVAddressBook(ctx, bookCfg, password); err != nil {
				result = "CardDAV test failed: " + err.Error()
				break
			}
		}
		return h.userAccounts.ValidateContactServices(ctx, snapshot)
	})
	if err != nil {
		userContactSetupError(w, r, err)
		return
	}
	if inputStatus != 0 {
		htmlStatus(w, r, inputStatus, result)
		return
	}
	htmlStatus(w, r, http.StatusOK, result)
}

func (h *Handler) handleUserDiscoverAccountContactSync(w http.ResponseWriter, r *http.Request) {
	if err := parseUserContactSetupForm(w, r); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "invalid discovery request")
		return
	}
	owner, id := h.userID(r.Context()), r.PathValue("id")
	if jmapContactSetupRequested(r) {
		h.discoverUserJMAPContactBooks(w, r, owner, id)
		return
	}
	streaming := strings.Contains(r.Header.Get("Accept"), "application/x-ndjson")
	streamed := false
	savedHosts, err := h.accountServerHostsFor(r.Context(), owner, id)
	if err != nil {
		userContactSetupError(w, r, err)
		return
	}
	err = h.userIMAP.RunAccountService(r.Context(), owner, id, mail.AccountServiceContacts, cardDAVDiscoveryOverallTimeout, func(ctx context.Context) error {
		snapshot, err := h.userAccounts.SnapshotServices(ctx, owner, id)
		if err != nil {
			return err
		}
		identity := snapshot.Identity()
		baseURL := strings.TrimSpace(r.FormValue("base_url"))
		if baseURL == "" {
			baseURL = strings.TrimSpace(r.FormValue("addressbook_url"))
		}
		username := strings.TrimSpace(r.FormValue("username"))
		if username == "" {
			username = strings.TrimSpace(identity.Username)
			if username == "" {
				username = strings.TrimSpace(identity.EmailAddress)
			}
		}
		autodiscover := r.FormValue("autodiscover") == "1"
		candidates := contactSyncDiscoveryCandidates(baseURL)
		if autodiscover {
			candidates = contactSyncDiscoveryCandidates(baseURL, jmapServerAddress(identity.JMAPSessionURL), identity.IMAPHost, identity.SMTPHost, username, identity.EmailAddress)
		} else if len(candidates) == 0 {
			writeJSONError(w, r, http.StatusBadRequest, "enter a CardDAV base URL, or use Attempt URL autodiscover")
			return nil
		}
		if r.FormValue("password") == "" {
			ctx = withSavedPasswordHosts(ctx, savedHosts)
		}
		password, err := snapshot.ContactSyncPassword(r.FormValue("password"))
		if err != nil || password == "" {
			writeJSONError(w, r, http.StatusBadRequest, "enter the CardDAV password before discovery")
			return nil
		}
		if err := snapshot.BindDAVLogin(password, username); err != nil {
			return err
		}
		create, err := davChangeFromForm(r)
		if err != nil {
			writeJSONError(w, r, http.StatusBadRequest, err.Error())
			return nil
		}
		if streaming {
			streamed = true
			return h.streamUserCardDAVDiscovery(w, ctx, snapshot, candidates, username, password, autodiscover, create)
		}
		books, discoveryErr := discoverCardDAVAddressBooksCandidates(ctx, candidates, username, password, nil, autodiscover, create)
		if err := h.userAccounts.ValidateContactServices(ctx, snapshot); err != nil {
			return err
		}
		if discoveryErr != nil {
			writeJSONError(w, r, http.StatusBadRequest, discoveryErr.Error())
			return nil
		}
		if err := h.dropUserDeletedAddressBook(ctx, snapshot, create); err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(cardDAVDiscoveryResult(books, create))
	})
	if err != nil && !streamed {
		userContactSetupError(w, r, err)
	}
}

func (h *Handler) streamUserCardDAVDiscovery(w http.ResponseWriter, parent context.Context, snapshot *config.AccountServiceSnapshot, candidates []string, username, password string, autodiscover bool, create *davCreate) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	encoder := json.NewEncoder(w)
	flusher, _ := w.(http.Flusher)
	var writeErr error
	writeEvent := func(event map[string]any) {
		if writeErr != nil {
			return
		}
		writeErr = encoder.Encode(event)
		if writeErr != nil {
			cancel()
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
	}
	writeEvent(map[string]any{"type": "start", "message": i18n.T(parent, "server.msg.preparing_carddav_discovery")})
	books, discoveryErr := discoverCardDAVAddressBooksCandidates(ctx, candidates, username, password, func(completed, total int, endpoint string) {
		if ctx.Err() != nil {
			return
		}
		writeEvent(map[string]any{"type": "progress", "completed": completed, "total": total, "endpoint": endpoint})
	}, autodiscover, create)
	if writeErr != nil {
		return writeErr
	}
	if err := h.userAccounts.ValidateContactServices(ctx, snapshot); err != nil {
		writeEvent(map[string]any{"type": "error", "error": i18n.T(parent, "server.msg.account_settings_changed_or_the_connection_was")})
		return err
	}
	if discoveryErr != nil {
		writeEvent(map[string]any{"type": "error", "error": serverText(parent, discoveryErr.Error())})
		return writeErr
	}
	if err := h.dropUserDeletedAddressBook(ctx, snapshot, create); err != nil {
		writeEvent(map[string]any{"type": "error", "error": i18n.T(parent, "server.msg.the_address_book_was_deleted_but_its")})
		return err
	}
	done := cardDAVDiscoveryResult(books, create)
	done["type"] = "done"
	writeEvent(done)
	if writeErr != nil {
		return fmt.Errorf("write CardDAV discovery: %w", writeErr)
	}
	return nil
}
