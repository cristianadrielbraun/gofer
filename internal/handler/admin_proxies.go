package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// Saved outbound proxies are managed on the Mail security page, next to the
// exceptions: by an administrator, or by the owner in personal and open mode.
// On a managed installation, policies say who may use each one and which is
// the default (mail.proxies). People only pick one of them for their
// accounts.

func outboundProxyView(p storage.OutboundProxy) models.OutboundProxyView {
	return models.OutboundProxyView{ID: p.ID, Name: p.Name, Type: p.Type, Host: p.Host, Port: p.Port,
		Username: p.Username, HasPassword: len(p.EncryptedPassword) > 0}
}

// addOutboundProxyData fills in the administrator's proxies of the Mail
// security page whose forms post under base, with their forms' CSRF tokens,
// and which is the Default policy's default. On a managed installation's
// admin page it adds the policies that offer each and whether people may
// add their own.
func (h *Handler) addOutboundProxyData(ctx context.Context, data *models.MailSecurityAdminData, base string) error {
	if h.accountStore == nil {
		return nil
	}
	saved, err := h.accountStore.ListOutboundProxies(ctx)
	if err != nil {
		return err
	}
	defaultID, err := h.accountStore.DefaultOutboundProxyID(ctx, "")
	if err != nil {
		return err
	}
	data.ProxyPolicies = h.ownedMailbox != nil && base == "/admin/security"
	var offers map[string][]storage.ProxyOffer
	if data.ProxyPolicies {
		if data.PeopleMayAddProxies, err = h.accountStore.PeopleMayAddOutboundProxies(ctx); err != nil {
			return err
		}
		if offers, err = h.mailAllowlistDB().ProxyOffers(ctx); err != nil {
			return err
		}
	}
	for _, p := range saved {
		view := outboundProxyView(p)
		view.IsDefault = p.ID == defaultID
		for _, offer := range offers[p.ID] {
			shown := models.OutboundProxyOffer{Name: offer.PolicyName, Href: views.AdminPolicyPath(offer.PolicyID, views.AdminPolicyTabSecurity), Default: offer.Default}
			if offer.DefaultPolicy {
				shown.Name = i18n.T(ctx, "admin.policies.default_name")
			}
			view.OfferedBy = append(view.OfferedBy, shown)
		}
		data.Proxies = append(data.Proxies, view)
	}
	for _, action := range outboundProxyActions(base, data.Proxies) {
		data.CSRFTokens[action] = auth.CSRFToken(ctx, http.MethodPost, action)
	}
	return nil
}

func outboundProxyActions(base string, proxies []models.OutboundProxyView) []string {
	actions := []string{base + "/proxies"}
	for _, p := range proxies {
		actions = append(actions, base+"/proxies/"+p.ID+"/delete")
	}
	return actions
}

// handleSaveOutboundProxy adds a proxy, or changes the one named by the
// form's id. A password left empty keeps the saved one, unless the proxy is
// now another server.
func (h *Handler) handleSaveOutboundProxy(w http.ResponseWriter, r *http.Request) {
	if h.ownedMailbox != nil {
		ctx, cancel := h.ownedAdminDiagnosticContext(r.Context())
		defer cancel()
		r = r.WithContext(ctx)
	}
	if !h.prepareMailSecurityChange(w, r) {
		return
	}
	input := outboundProxyInputFromForm(r)
	if h.ownedMailbox == nil {
		// Without Policies pages, the proxy's form chooses the default.
		makeDefault := r.FormValue("default") == "yes"
		input.MakeDefault = &makeDefault
	}
	action := "security.proxy_changed"
	if input.ID == "" {
		action = "security.proxy_added"
	}
	// The record never carries the password.
	recorded := h.withAdminAudit(r.Context(), audit.Event{
		Action: action,
		Target: audit.Target{Kind: auditTargetProxy, ID: input.ID, Label: strings.TrimSpace(input.Name)},
		Metadata: map[string]any{
			"type": input.Type, "host": strings.TrimSpace(input.Host), "port": input.Port,
			"default": input.MakeDefault, "password_changed": input.Password != nil,
		},
	})
	if _, err := h.accountStore.SaveOutboundProxy(recorded, input, h.userID(r.Context())); err != nil {
		switch {
		case errors.Is(err, storage.ErrOutboundProxyNameTaken):
			h.redirectAdminSecurity(w, r, "", i18n.T(r.Context(), "admin.proxies.name_taken"))
		case errors.Is(err, storage.ErrOutboundProxyNotFound):
			h.redirectAdminSecurity(w, r, "", i18n.T(r.Context(), "admin.proxies.not_found"))
		case errors.Is(err, config.ErrOutboundProxyPasswordNeeded):
			h.redirectAdminSecurity(w, r, "", i18n.T(r.Context(), "admin.proxies.password_needed"))
		default:
			h.redirectAdminSecurity(w, r, "", i18n.T(r.Context(), "admin.proxies.invalid", "reason", err.Error()))
		}
		return
	}
	h.reconnectAllAccounts(r.Context())
	h.redirectAdminSecurity(w, r, i18n.T(r.Context(), "admin.proxies.saved", "name", strings.TrimSpace(input.Name)), "")
}

func (h *Handler) handleDeleteOutboundProxy(w http.ResponseWriter, r *http.Request) {
	if h.ownedMailbox != nil {
		ctx, cancel := h.ownedAdminDiagnosticContext(r.Context())
		defer cancel()
		r = r.WithContext(ctx)
	}
	if !h.prepareMailSecurityChange(w, r) {
		return
	}
	recorded := h.withAdminAudit(r.Context(), audit.Event{
		Action: "security.proxy_deleted",
		Target: proxyAuditTarget(r.Context(), h, r.PathValue("id")),
	})
	if err := h.accountStore.DeleteOutboundProxy(recorded, "", r.PathValue("id")); err != nil {
		if errors.Is(err, storage.ErrOutboundProxyNotFound) {
			h.redirectAdminSecurity(w, r, "", i18n.T(r.Context(), "admin.proxies.not_found"))
			return
		}
		log.Printf("mail security: delete proxy: %v", err)
		h.redirectAdminSecurity(w, r, "", i18n.T(r.Context(), "admin.proxies.delete_failed"))
		return
	}
	h.reconnectAllAccounts(r.Context())
	h.redirectAdminSecurity(w, r, i18n.T(r.Context(), "admin.proxies.deleted"), "")
}

// prepareMailSecurityChange runs the checks every change on the Mail
// security page runs first, and answers the request when one fails.
func (h *Handler) prepareMailSecurityChange(w http.ResponseWriter, r *http.Request) bool {
	if !h.requireRecentAdminSecurityStepUp(w, r) {
		return false
	}
	if err := r.ParseForm(); err != nil {
		h.redirectAdminSecurity(w, r, "", i18n.T(r.Context(), "auth.admin.form_invalid"))
		return false
	}
	if err := h.validateMailSecurityAdministrator(r.Context()); err != nil {
		h.redirectAdminSecurity(w, r, "", i18n.T(r.Context(), "auth.admin.access_lost"))
		return false
	}
	if h.accountStore == nil {
		h.redirectAdminSecurity(w, r, "", i18n.T(r.Context(), "admin.proxies.unavailable"))
		return false
	}
	return true
}

// reconnectAllAccounts reconnects every account after a proxy changed, so
// long-lived connections, such as IMAP IDLE, don't keep the old route. New
// connections take the new one anyway.
func (h *Handler) reconnectAllAccounts(ctx context.Context) {
	if owned := h.ownedMailbox; owned != nil {
		if owned.userIMAP == nil || owned.userStorage == nil {
			return
		}
		rows, err := owned.userStorage.System().Read().QueryContext(ctx, `SELECT account_id FROM gofer_account_directory WHERE state = 'active'`)
		if err != nil {
			log.Printf("mail security: list accounts to reconnect: %v", err)
			return
		}
		var ids []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
		for _, id := range ids {
			if err := owned.userIMAP.RestartAccount(ctx, id); err != nil && !errors.Is(err, storage.ErrAccountRoute) {
				log.Printf("mail security: reconnect account %s: %v", id, err)
			}
		}
		return
	}
	if h.syncer == nil {
		return
	}
	rows, err := h.db.Read().QueryContext(ctx, `SELECT id FROM accounts WHERE COALESCE(is_deleting, 0) = 0`)
	if err != nil {
		log.Printf("mail security: list accounts to reconnect: %v", err)
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		h.reconnectAccount(id)
	}
}

// reconnectAccount drops the account's open connections in open and personal
// mode, so its next ones take its current proxy.
func (h *Handler) reconnectAccount(id string) {
	if h.syncer == nil {
		return
	}
	h.closeBodyClient(id)
	h.syncer.RestartAccount(id)
}

// outboundProxyInputFromForm reads a proxy's fields from its form. A
// password left empty keeps the saved one, unless clear_password is ticked.
func outboundProxyInputFromForm(r *http.Request) config.OutboundProxyInput {
	port, err := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
	if err != nil {
		port = 0
	}
	input := config.OutboundProxyInput{
		ID:       strings.TrimSpace(r.FormValue("id")),
		Name:     r.FormValue("name"),
		Type:     r.FormValue("type"),
		Host:     r.FormValue("host"),
		Port:     port,
		Username: r.FormValue("username"),
	}
	if password := r.FormValue("password"); password != "" {
		input.Password = &password
	} else if r.FormValue("clear_password") == "yes" || input.ID == "" {
		empty := ""
		input.Password = &empty
	}
	return input
}
