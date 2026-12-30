package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// accountSenderNameFromForm is the sender name the account wizard chose:
// the display name while "Use as sender name" is on, or else the name typed
// under it. A form without the wizard's choice, such as an API call, sends
// under the account name as before, so it is empty.
func accountSenderNameFromForm(r *http.Request) string {
	if r.FormValue("sender_name_choice") == "" {
		return ""
	}
	if r.FormValue("sender_name_same") != "" {
		return strings.TrimSpace(r.FormValue("display_name"))
	}
	return strings.TrimSpace(r.FormValue("sender_name"))
}

func accountRequestFromForm(r *http.Request) models.CreateAccountRequest {
	req := models.CreateAccountRequest{
		Provider: r.FormValue("provider"), EmailAddress: r.FormValue("email_address"), DisplayName: r.FormValue("display_name"),
		IMAPHost: r.FormValue("imap_host"), IMAPPort: atoiDefault(r.FormValue("imap_port"), 993), IMAPTLSMode: r.FormValue("imap_tls_mode"),
		SMTPHost: r.FormValue("smtp_host"), SMTPPort: atoiDefault(r.FormValue("smtp_port"), 465), SMTPTLSMode: r.FormValue("smtp_tls_mode"),
		Username: r.FormValue("username"), Password: r.FormValue("password"), AuthMethod: r.FormValue("auth_method"),
		SmtpUsername: r.FormValue("smtp_username"), SmtpPassword: r.FormValue("smtp_password"),
		JMAPSessionURL: r.FormValue("jmap_session_url"), ProxyID: strings.TrimSpace(r.FormValue("proxy")),
		SenderName: accountSenderNameFromForm(r),
	}
	switch r.FormValue("mail_service") {
	case providers.MailServiceICloud:
		providers.ApplyICloud(&req)
	case providers.ProviderJMAP:
		req.Provider = providers.ProviderJMAP
	}
	return req
}

func (h *Handler) handleUserAccounts(w http.ResponseWriter, r *http.Request) {
	var accounts []models.Account
	err := h.withUserDB(r.Context(), h.userID(r.Context()), func(db *storage.DB) error {
		var err error
		accounts, err = db.GetAccounts(r.Context(), h.userID(r.Context()))
		return err
	})
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	if accounts == nil {
		accounts = []models.Account{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(accounts)
}

func (h *Handler) handleUserAccountSettings(w http.ResponseWriter, r *http.Request) {
	h.handleUserSyncSettingsView(w, r, "accounts")
}

func (h *Handler) handleUserSyncSettingsView(w http.ResponseWriter, r *http.Request, tab string) {
	ctx := r.Context()
	statuses := make(map[string]map[string]mail.IDLEFolderRuntimeStatus)
	if h.userIMAP != nil {
		snapshot, err := h.userIMAP.IdleStatusesForUser(ctx, h.userID(ctx))
		if err != nil {
			userAccountError(w, r, err)
			return
		}
		for _, status := range snapshot {
			if statuses[status.AccountID] == nil {
				statuses[status.AccountID] = make(map[string]mail.IDLEFolderRuntimeStatus)
			}
			statuses[status.AccountID][status.FolderID] = status
		}
	}
	var login ownMailLogin
	if tab == "accounts" {
		// Checking it opens the person's database, so it's done before the
		// page holds it.
		login = h.ownMailLogin(ctx, h.userID(ctx))
	}
	h.renderMailboxView(w, r, &ctx, func(local *Handler) (templ.Component, error) {
		local.userIdleStatuses = statuses
		local.userIMAP = h.userIMAP
		userID := local.userID(ctx)
		accounts, err := local.db.GetAccounts(ctx, userID)
		if err != nil {
			return nil, err
		}
		display, err := local.db.GetAccountsIncludingDeleting(ctx, userID)
		if err != nil {
			return nil, err
		}
		if tab == "accounts" {
			// Grants are in the central database, which only h reaches.
			h.markOutlookMailAccess(ctx, userID, display)
			login.mark(display)
		}
		settings := local.db.GetUISettings(ctx, userID)
		syncSettings := local.buildSyncSettings(ctx, accounts)
		// The policies are in the central database, which only h reaches.
		h.applySyncMinimum(ctx, userID, &syncSettings)
		signatures := local.buildAccountSignatureData(ctx, accounts)
		var page templ.Component
		switch {
		case r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "settings-content":
			page = views.SettingsPage(display, syncSettings, tab, settings, signatures)
		case r.Header.Get("HX-Request") == "true":
			page = views.SettingsPartial(display, syncSettings, tab, settings, signatures)
		default:
			page = views.SettingsLayout(display, syncSettings, tab, settings, signatures)
		}
		switch tab {
		case "accounts":
			page = views.WithAccountAdding(page, h.accountAdding(ctx, userID, display))
		case "export-import":
			page = views.WithDataTransfersOff(page, h.dataTransfersOff(ctx, userID))
		}
		return page, nil
	})
}

func (h *Handler) userEditData(ctx context.Context, owner, id string) (*models.EditAccountData, error) {
	var data *models.EditAccountData
	err := h.userAccounts.WithAccountForUser(ctx, owner, id, func(local *config.AccountStore, _ *storage.DB) error {
		var err error
		data, err = local.GetEditData(ctx, id)
		return err
	})
	if err == nil {
		h.markUserCalendarCreateAccess(ctx, owner, data)
	}
	return data, err
}

func (h *Handler) handleUserEditAccount(w http.ResponseWriter, r *http.Request) {
	data, err := h.userEditData(r.Context(), h.userID(r.Context()), r.PathValue("id"))
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if data.Provider == providers.ProviderDAV {
		// Its "Add email" is there when the person may have IMAP or JMAP.
		adding := views.AccountAdding{}
		if list, err := h.mailAllowlist(r.Context()); err == nil {
			adding.Types = list.Types
		}
		_ = views.WithAccountAdding(views.DAVAccountDialog(davAccountDialogData(*data)), adding).Render(r.Context(), w)
		return
	}
	if login := h.ownMailLogin(r.Context(), h.userID(r.Context())); login.accountID == data.AccountID {
		data.MailLogin = login.AccountMailLogin
	}
	_ = views.EditAccountDialog(*data).Render(r.Context(), w)
}

func (h *Handler) handleUserCreateAccount(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form"), http.StatusBadRequest)
		return
	}
	req := accountRequestFromForm(r)
	var ok bool
	if r, ok = h.withProxyChoice(w, r); !ok {
		return
	}
	if err := h.checkNewAccount(r.Context(), req.Provider); err != nil {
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
	// OAuth mailboxes must come through the session-bound authorization callback.
	if (req.Provider != "" && req.Provider != "imap" && req.Provider != providers.ProviderJMAP) || (req.AuthMethod != "" && req.AuthMethod != "plain") {
		http.Error(w, i18n.T(r.Context(), "server.error.this_account_connection_method_is_not_available"), http.StatusNotImplemented)
		return
	}
	account, err := h.userAccounts.CreateAccount(r.Context(), h.userID(r.Context()), &req)
	if err != nil {
		var pending *config.PendingAccountCreationError
		if errors.As(err, &pending) {
			w.Header().Set("X-Gofer-Account-ID", pending.AccountID)
		}
		userAccountError(w, r, err)
		return
	}
	w.Header().Set("X-Gofer-Account-ID", account.ID)
	if err := h.userStorage.WithAccountActivityForUser(r.Context(), h.userID(r.Context()), account.ID, func() error {
		return h.userAccountHooks.Created(r.Context(), account.ID)
	}); err != nil {
		log.Printf("routed account %s created but worker start failed: %v", account.ID, err)
		http.Error(w, i18n.T(r.Context(), "server.error.account_saved_synchronization_could_not_be_started"), http.StatusServiceUnavailable)
		return
	}
	data, err := h.userEditData(r.Context(), h.userID(r.Context()), account.ID)
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.AddAccountPostCreateStep(*data).Render(r.Context(), w)
}

func (h *Handler) handleUserUpdateAccount(w http.ResponseWriter, r *http.Request) {
	owner, id := h.userID(r.Context()), r.PathValue("id")
	existing, err := h.userEditData(r.Context(), owner, id)
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form"), http.StatusBadRequest)
		return
	}
	req := accountRequestFromForm(r)
	if req.Provider == "" {
		req.Provider = existing.Provider
	}
	if req.AuthMethod == "" {
		req.AuthMethod = existing.AuthMethod
	}
	if existing.AuthMethod == "oauth2" && (existing.Provider == "gmail" || existing.Provider == "outlook") {
		if req.Provider != existing.Provider || req.AuthMethod != "oauth2" || (req.EmailAddress != "" && !strings.EqualFold(req.EmailAddress, existing.EmailAddress)) {
			http.Error(w, i18n.T(r.Context(), "server.error.authorize_this_mailbox_again_to_change_its"), http.StatusBadRequest)
			return
		}
		req.EmailAddress, req.ProviderAccountID = existing.EmailAddress, existing.ProviderAccountID
		if err := h.userAccounts.UpdateOAuthMetadata(r.Context(), owner, id, &req); err != nil {
			userAccountError(w, r, err)
			return
		}
		w.Header().Set("X-Gofer-Account-ID", id)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = views.AccountChangesSaved().Render(r.Context(), w)
		return
	}
	if (req.Provider != "imap" && req.Provider != providers.ProviderJMAP) || req.Provider != existing.Provider || req.AuthMethod != "plain" || existing.AuthMethod != "plain" {
		http.Error(w, i18n.T(r.Context(), "server.error.this_account_connection_method_is_not_available"), http.StatusNotImplemented)
		return
	}
	if req.Provider == providers.ProviderJMAP {
		if err := h.resolveJMAPAccountChanges(r, id, &req); err != nil {
			http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
			return
		}
	} else if req.EmailAddress == "" || req.IMAPHost == "" || req.SMTPHost == "" || req.Username == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.all_required_fields_must_be_filled_in"), http.StatusBadRequest)
		return
	}
	if err := h.checkOwnMailLoginChange(r.Context(), owner, id, &req); err != nil {
		if errors.Is(err, auth.ErrLastAuthenticator) {
			http.Error(w, i18n.T(r.Context(), "settings.account.mail_sign_in.edit_only_way"), http.StatusConflict)
			return
		}
		userAccountError(w, r, err)
		return
	}
	if err := h.userAccounts.UpdateAccount(r.Context(), owner, id, &req); err != nil {
		userAccountError(w, r, err)
		return
	}
	if err := h.resolveImportedMailLogin(w, r.Context(), owner, id, &req); err != nil {
		log.Printf("routed account %s: turn on imported services: %v", id, err)
	}
	w.Header().Set("X-Gofer-Account-ID", id)
	if err := h.userStorage.WithAccountActivityForUser(r.Context(), owner, id, func() error {
		return h.userAccountHooks.Updated(r.Context(), id)
	}); err != nil {
		log.Printf("routed account %s updated but worker restart failed: %v", id, err)
		http.Error(w, i18n.T(r.Context(), "server.error.account_saved_synchronization_could_not_be_restarted"), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.AccountChangesSaved().Render(r.Context(), w)
}

func (h *Handler) handleUserAccountColor(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form"), http.StatusBadRequest)
		return
	}
	color, ok := normalizeAccountColor(r.FormValue("color"))
	if !ok {
		http.Error(w, i18n.T(r.Context(), "server.error.choose_a_valid_hex_color"), http.StatusBadRequest)
		return
	}
	owner, id := h.userID(r.Context()), r.PathValue("id")
	if err := h.userAccounts.WithAccountForUser(r.Context(), owner, id, func(local *config.AccountStore, _ *storage.DB) error {
		return local.UpdateAccountColor(r.Context(), owner, id, color)
	}); err != nil {
		userAccountError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"color": color})
}

func (h *Handler) handleUserAccountDeletionStatus(w http.ResponseWriter, r *http.Request) {
	state, err := h.userStorage.AccountStateForUser(r.Context(), h.userID(r.Context()), r.PathValue("id"))
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"status": string(state)})
}

type userAccountDeletionJob struct {
	ready     chan struct{}
	intentErr error
}

func (h *Handler) handleUserDeleteAccount(w http.ResponseWriter, r *http.Request) {
	owner, id := h.userID(r.Context()), r.PathValue("id")
	state, err := h.userStorage.AccountStateForUser(r.Context(), owner, id)
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	accepted := func() {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "accepted", "account_id": id})
	}
	if state == storage.AccountDeleted {
		accepted()
		return
	}
	// An account already being deleted is not Local folders, so a retried
	// deletion skips the check.
	if state == storage.AccountActive {
		var provider string
		if err := h.userAccounts.WithAccountForUser(r.Context(), owner, id, func(_ *config.AccountStore, db *storage.DB) error {
			var err error
			provider, err = db.GetAccountProvider(r.Context(), id)
			return err
		}); err != nil {
			userAccountError(w, r, err)
			return
		}
		if provider == providers.ProviderLocal {
			http.Error(w, serverText(r.Context(), localFoldersNoDelete), http.StatusConflict)
			return
		}
	}
	h.accountDeleteMu.Lock()
	if running := h.userDeletions[id]; running != nil {
		h.accountDeleteMu.Unlock()
		select {
		case <-running.ready:
			if running.intentErr != nil {
				userAccountError(w, r, running.intentErr)
				return
			}
			accepted()
		case <-r.Context().Done():
			userAccountError(w, r, r.Context().Err())
		}
		return
	}
	// Bound active drains/cleanup without opening or pinning queued databases.
	if len(h.userDeletions) >= 4 {
		h.accountDeleteMu.Unlock()
		w.Header().Set("Retry-After", "1")
		http.Error(w, i18n.T(r.Context(), "server.error.account_cleanup_busy_retry_deletion"), http.StatusServiceUnavailable)
		return
	}
	job := &userAccountDeletionJob{ready: make(chan struct{})}
	h.userDeletions[id] = job
	h.accountDeleteMu.Unlock()
	release := func() { h.accountDeleteMu.Lock(); delete(h.userDeletions, id); h.accountDeleteMu.Unlock() }
	// Persist the intent before returning 202. Draining and external cleanup run
	// with application cancellation, not the short-lived HTTP request context.
	err = h.removeOwnMailLogin(r.Context(), owner, id)
	if err == nil {
		err = h.userStorage.RequestAccountDeletion(r.Context(), owner, id)
	}
	if err != nil {
		job.intentErr = err
		close(job.ready)
		release()
		userAccountError(w, r, err)
		return
	}
	close(job.ready)
	cleanup := func(root context.Context) {
		defer release()
		ctx, cancel := context.WithTimeout(root, 30*time.Minute)
		defer cancel()
		if err := h.userAccounts.DeleteAccount(ctx, owner, id, h.userAccountHooks.Cleanup); err != nil {
			log.Printf("routed account %s deletion remains pending: %v", id, err)
			return
		}
		h.healthChanged(owner)
	}
	if h.userIMAP != nil {
		if err := h.userIMAP.StartBackgroundService(h.userStorageContext, cleanup); err != nil {
			release()
			userAccountError(w, r, err)
			return
		}
	} else {
		// Partial repository-hook fixtures have no provider runtime to join.
		go cleanup(h.userStorageContext)
	}
	accepted()
}

func userAccountError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, storage.ErrAccountRoute) || errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if errors.Is(err, config.ErrMailboxExists) {
		http.Error(w, i18n.T(r.Context(), "server.error.this_mailbox_is_already_connected_to_gofer"), http.StatusConflict)
		return
	}
	if errors.Is(err, config.ErrPasswordForNewServer) || errors.Is(err, config.ErrOAuthServersFixed) {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}
	if errors.Is(err, auth.ErrLastAuthenticator) {
		// Only deleting the account someone signs in with gets here.
		http.Error(w, i18n.T(r.Context(), "settings.account.mail_sign_in.delete_only_way"), http.StatusConflict)
		return
	}
	if storage.IsMailAllowlistError(err) || config.IsAccountLimitError(err) {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusForbidden)
		return
	}
	if isPermanentOAuthError(err) {
		// Retrying cannot help until the user grants access again.
		log.Printf("routed account needs reconnect: %v", err)
		w.Header().Set(accountReconnectHeader, "true")
		http.Error(w, serverText(r.Context(), "Reconnect account: "+oauthReconnectReason(err)), http.StatusConflict)
		return
	}
	log.Printf("routed account operation failed: %v", err)
	http.Error(w, i18n.T(r.Context(), "server.error.account_operation_unavailable"), http.StatusServiceUnavailable)
}

// accountReconnectHeader marks responses whose account must be reconnected.
const accountReconnectHeader = "X-Gofer-Account-Reconnect"
