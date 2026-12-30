package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// Settings > Advanced > AI access: the tokens AI clients sign in to the MCP
// server with.

// mcpAccessAudit records, in sign-in activity, that the person signed in
// on r made the AI access change kind, from that device.
func (h *Handler) mcpAccessAudit(r *http.Request, kind auth.AuthEventType) storage.MCPAccessAudit {
	if h.auth == nil {
		return nil
	}
	userID := h.userID(r.Context())
	var sessionID string
	if session := auth.SessionFromContext(r.Context()); session != nil {
		sessionID = session.ID
	}
	userAgent := r.UserAgent()
	return func(ctx context.Context, tx *sql.Tx) error {
		return h.auth.AppendAIAccessEvent(ctx, tx, userID, sessionID, kind, userAgent)
	}
}

func (h *Handler) registerMCPSettingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/settings/mcp", h.handleMCPSettingsPanel)
	mux.HandleFunc("POST "+mcpTokensPath, h.handleCreateMCPToken)
	mux.HandleFunc("POST /api/settings/mcp/tokens/{id}", h.handleUpdateMCPToken)
	mux.HandleFunc("POST /api/settings/mcp/tokens/{id}/revoke", h.handleRevokeMCPToken)
	mux.HandleFunc("POST /api/settings/mcp/tokens/{id}/remove", h.handleRemoveMCPToken)
	mux.HandleFunc("POST /api/settings/mcp/grants/{id}/revoke", h.handleRevokeMCPGrant)
}

// mcpSettingsPath is the page that holds AI access.
const mcpSettingsPath = "/settings/advanced"

// mcpTokensPath is where a new token is asked for.
const mcpTokensPath = "/api/settings/mcp/tokens"

// mcpNeedsVerification reports whether the signed-in user must verify it's
// them before making a token or allowing an app. A token reaches the mail
// as a signed-in browser does, so where Gofer has sign-in it takes the same
// recent verification as the security settings; open mode has none. A
// session that can't be checked counts as unverified.
func (h *Handler) mcpNeedsVerification(r *http.Request) bool {
	if h.auth == nil || !h.auth.Config().Enabled {
		return false
	}
	err := h.auth.RequireRecentSecurityStepUp(r.Context(), auth.GetSessionToken(r))
	if err != nil && !errors.Is(err, auth.ErrRecentStepUpRequired) {
		log.Printf("mcp: check recent verification: %v", err)
	}
	return err != nil
}

// mcpVerifyURL is the Security page's verification, leading back to
// returnTo afterwards (securityVerificationReturnTo).
func mcpVerifyURL(returnTo string) string {
	return "/settings/security?" + url.Values{"return_to": {returnTo}}.Encode()
}

// mcpTokenExpiry is when a token asked for with a lifetime choice of the
// dialog that makes one ends, as for API tokens (adminAPITokenLifetime):
// nil for never, and after 90 days for no choice or one it doesn't know.
func mcpTokenExpiry(choice string, now time.Time) *time.Time {
	lifetime, ok := adminAPITokenLifetime(choice)
	if !ok {
		lifetime, _ = adminAPITokenLifetime(views.AdminServiceAccountDefaultLifetime)
	}
	if lifetime == 0 {
		return nil
	}
	at := now.UTC().Add(lifetime)
	return &at
}

func (h *Handler) mcpSettingsData(r *http.Request) (views.MCPSettingsData, error) {
	data := views.MCPSettingsData{Scopes: MCPScopes}
	if !h.mcpEnabled() {
		return data, nil
	}
	userID := h.userID(r.Context())
	allowed, err := h.mcpAllowed(r.Context(), userID)
	if err != nil || !allowed {
		return data, err
	}
	data.Enabled = true
	if h.mcpNeedsVerification(r) {
		data.VerifyURL = mcpVerifyURL(mcpSettingsPath)
	}
	data.CreateCSRF = auth.CSRFToken(r.Context(), http.MethodPost, mcpTokensPath)
	data.Form.Lifetime = views.AdminServiceAccountDefaultLifetime
	data.Endpoint = strings.TrimRight(h.auth.Config().BaseURL, "/") + httpguard.MCPPath
	mailboxes, err := h.mcpMailboxChoices(r.Context(), userID)
	if err != nil {
		return data, err
	}
	data.Mailboxes = mailboxes
	tokens, err := h.db.ListMCPTokens(r.Context(), userID)
	if err != nil {
		return data, err
	}
	now := time.Now()
	for _, t := range tokens {
		// Tokens given to OAuth apps are shown by app (Grants).
		if t.Kind != "personal" {
			continue
		}
		row := views.MCPTokenRow{
			ID: t.ID, Name: t.Name, Hint: t.Hint, Scopes: t.Scopes,
			RevokeCSRF: auth.CSRFToken(r.Context(), http.MethodPost, "/api/settings/mcp/tokens/"+t.ID+"/revoke"), Mailboxes: h.mcpMailboxLabels(r.Context(), userID, t.Mailboxes), Kind: t.Kind,
			CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, LastUsedAt: t.LastUsedAt,
			Revoked: t.RevokedAt != nil || t.SignedOut, Expired: t.RevokedAt == nil && !t.SignedOut && !t.Active(now),
			EditCSRF:      auth.CSRFToken(r.Context(), http.MethodPost, mcpTokensPath+"/"+t.ID),
			RemoveCSRF:    auth.CSRFToken(r.Context(), http.MethodPost, mcpTokensPath+"/"+t.ID+"/remove"),
			EditMailboxes: mcpWithRemovedMailboxes(r.Context(), mailboxes, t.Mailboxes),
			Edit:          views.MCPTokenForm{Name: t.Name, Scopes: append([]string{}, t.Scopes...), Mailboxes: t.Mailboxes},
		}
		data.Tokens = append(data.Tokens, row)
	}
	grants, err := h.db.ListOAuthGrants(r.Context(), h.userID(r.Context()))
	if err != nil {
		return data, err
	}
	for _, g := range grants {
		data.Grants = append(data.Grants, views.MCPGrantRow{
			ID: g.ID, ClientName: g.ClientName, Scopes: g.Scopes, Mailboxes: h.mcpMailboxLabels(r.Context(), userID, g.Mailboxes), CreatedAt: g.CreatedAt, LastUsedAt: g.LastUsedAt,
			RevokeCSRF: auth.CSRFToken(r.Context(), http.MethodPost, "/api/settings/mcp/grants/"+g.ID+"/revoke"),
		})
	}
	return data, nil
}

func (h *Handler) handleRevokeMCPGrant(w http.ResponseWriter, r *http.Request) {
	if !h.mcpEnabled() {
		http.NotFound(w, r)
		return
	}
	err := h.db.RevokeOAuthGrant(r.Context(), h.userID(r.Context()), r.PathValue("id"), h.mcpAccessAudit(r, auth.AuthEventAIAppRevoked))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	data, loadErr := h.mcpSettingsData(r)
	if err != nil || loadErr != nil {
		log.Printf("mcp settings: revoke app: %v %v", err, loadErr)
		data.Error = i18n.T(r.Context(), "settings.mcp.sign_out_failed")
	}
	h.renderMCPSettings(w, r, data)
}

func (h *Handler) renderMCPSettings(w http.ResponseWriter, r *http.Request, data views.MCPSettingsData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.MCPSettingsPanel(data).Render(r.Context(), w)
}

func (h *Handler) handleMCPSettingsPanel(w http.ResponseWriter, r *http.Request) {
	data, err := h.mcpSettingsData(r)
	if err != nil {
		log.Printf("mcp settings: %v", err)
		data.Error = i18n.T(r.Context(), "settings.mcp.load_failed")
	}
	h.renderMCPSettings(w, r, data)
}

// mcpRefused answers a request to give the signed-in user AI access they
// may not have, and reports whether it answered.
func (h *Handler) mcpRefused(w http.ResponseWriter, r *http.Request) bool {
	if !h.mcpEnabled() {
		http.NotFound(w, r)
		return true
	}
	allowed, err := h.mcpAllowed(r.Context(), h.userID(r.Context()))
	switch {
	case err != nil:
		log.Printf("mcp settings: check AI access: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.settings_unavailable"), http.StatusServiceUnavailable)
	case !allowed:
		http.Error(w, i18n.T(r.Context(), "settings.mcp.not_allowed"), http.StatusForbidden)
	default:
		return false
	}
	return true
}

// mcpTokenFormProblem says what to fix in a token's name or in what it may
// do, "" for nothing.
func mcpTokenFormProblem(ctx context.Context, name string, scopes []string) string {
	switch {
	case name == "":
		return i18n.T(ctx, "settings.mcp.name_required")
	case len(name) > 80:
		return i18n.T(ctx, "settings.mcp.name_too_long")
	case len(scopes) == 0:
		return i18n.T(ctx, "settings.mcp.scope_required")
	}
	return ""
}

func (h *Handler) handleCreateMCPToken(w http.ResponseWriter, r *http.Request) {
	if h.mcpRefused(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}
	scopes := validMCPScopes(r.Form["scope"])
	name := strings.TrimSpace(r.FormValue("name"))
	var created *views.MCPCreatedToken
	var failure string
	switch {
	case h.mcpNeedsVerification(r):
		// The panel rendered below asks to verify first.
	default:
		if failure = mcpTokenFormProblem(r.Context(), name, scopes); failure != "" {
			break
		}
		expires := mcpTokenExpiry(r.FormValue("lifetime"), time.Now())
		mailboxes, mailboxErr := h.mcpChosenMailboxes(r.Context(), h.userID(r.Context()), mcpFormAllMailboxes(r.Form), r.Form["mailbox"], nil)
		if mailboxErr != nil {
			failure = i18n.T(r.Context(), "settings.mcp.mailbox_required")
			break
		}
		_, secret, err := h.db.CreateMCPToken(r.Context(), storage.MCPTokenInput{
			UserID: h.userID(r.Context()), Name: name, Scopes: scopes, Mailboxes: mailboxes, ExpiresAt: expires,
			Audit: h.mcpAccessAudit(r, auth.AuthEventAITokenCreated),
		})
		if err != nil {
			log.Printf("mcp settings: create token: %v", err)
			failure = i18n.T(r.Context(), "settings.mcp.create_failed")
		} else {
			created = &views.MCPCreatedToken{Name: name, Token: secret, ExpiresAt: expires}
		}
	}
	data, err := h.mcpSettingsData(r)
	if err != nil {
		log.Printf("mcp settings: %v", err)
	}
	data.Created = created
	if failure != "" {
		// The dialog opens again with what was chosen and what to fix.
		data.Form = views.MCPTokenForm{Open: true, Name: name, Lifetime: r.FormValue("lifetime"), Scopes: scopes, Error: failure}
		if _, ok := adminAPITokenLifetime(data.Form.Lifetime); !ok {
			data.Form.Lifetime = views.AdminServiceAccountDefaultLifetime
		}
		if data.Form.Scopes == nil {
			data.Form.Scopes = []string{}
		}
		if !mcpFormAllMailboxes(r.Form) {
			data.Form.Mailboxes = append([]string{}, r.Form["mailbox"]...)
		}
	}
	h.renderMCPSettings(w, r, data)
}

func (h *Handler) handleRevokeMCPToken(w http.ResponseWriter, r *http.Request) {
	if !h.mcpEnabled() {
		http.NotFound(w, r)
		return
	}
	err := h.db.RevokeMCPToken(r.Context(), h.userID(r.Context()), r.PathValue("id"), h.mcpAccessAudit(r, auth.AuthEventAITokenRevoked))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	data, loadErr := h.mcpSettingsData(r)
	if err != nil || loadErr != nil {
		log.Printf("mcp settings: revoke: %v %v", err, loadErr)
		data.Error = i18n.T(r.Context(), "settings.mcp.revoke_failed")
	}
	h.renderMCPSettings(w, r, data)
}

// handleUpdateMCPToken changes a token's name, what it may do and which
// mailboxes it reaches. That can give it more access, so it takes the same
// verification as making one.
func (h *Handler) handleUpdateMCPToken(w http.ResponseWriter, r *http.Request) {
	if h.mcpRefused(w, r) {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}
	ctx, userID, id := r.Context(), h.userID(r.Context()), r.PathValue("id")
	name := strings.TrimSpace(r.FormValue("name"))
	scopes := validMCPScopes(r.Form["scope"])
	all := mcpFormAllMailboxes(r.Form)
	var problem, failure string
	if !h.mcpNeedsVerification(r) {
		problem = mcpTokenFormProblem(ctx, name, scopes)
		if problem == "" {
			problem, failure = h.updateMCPToken(r, userID, id, name, scopes, all)
		}
	}
	data, err := h.mcpSettingsData(r)
	if err != nil {
		log.Printf("mcp settings: %v", err)
		failure = i18n.T(ctx, "settings.mcp.load_failed")
	}
	data.Error = failure
	if problem != "" {
		for i := range data.Tokens {
			if data.Tokens[i].ID != id {
				continue
			}
			// The dialog opens again with what was chosen and what to fix.
			form := views.MCPTokenForm{Open: true, Name: name, Scopes: append([]string{}, scopes...), Error: problem}
			if !all {
				form.Mailboxes = append([]string{}, r.Form["mailbox"]...)
			}
			data.Tokens[i].Edit = form
		}
	}
	h.renderMCPSettings(w, r, data)
}

// updateMCPToken saves a change to a token. problem is something to fix in
// the form, failure what went wrong otherwise.
func (h *Handler) updateMCPToken(r *http.Request, userID, id, name string, scopes []string, all bool) (problem, failure string) {
	ctx := r.Context()
	tokens, err := h.db.ListMCPTokens(ctx, userID)
	if err != nil {
		log.Printf("mcp settings: change token: %v", err)
		return "", i18n.T(ctx, "settings.mcp.edit_failed")
	}
	var current []string
	for _, t := range tokens {
		if t.ID == id {
			current = t.Mailboxes
		}
	}
	mailboxes, err := h.mcpChosenMailboxes(ctx, userID, all, r.Form["mailbox"], current)
	if err != nil {
		return i18n.T(ctx, "settings.mcp.mailbox_required"), ""
	}
	err = h.db.UpdateMCPToken(ctx, userID, id, storage.MCPTokenChange{
		Name: name, Scopes: scopes, Mailboxes: mailboxes, Audit: h.mcpAccessAudit(r, auth.AuthEventAITokenChanged),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", i18n.T(ctx, "settings.mcp.edit_ended")
	}
	if err != nil {
		log.Printf("mcp settings: change token: %v", err)
		return "", i18n.T(ctx, "settings.mcp.edit_failed")
	}
	return "", ""
}

// handleRemoveMCPToken takes a token that no longer works off the list. One
// that is already gone, or that still works, leaves the list as it is.
func (h *Handler) handleRemoveMCPToken(w http.ResponseWriter, r *http.Request) {
	if !h.mcpEnabled() {
		http.NotFound(w, r)
		return
	}
	err := h.db.RemoveEndedMCPToken(r.Context(), h.userID(r.Context()), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	data, loadErr := h.mcpSettingsData(r)
	if err != nil || loadErr != nil {
		log.Printf("mcp settings: remove: %v %v", err, loadErr)
		data.Error = i18n.T(r.Context(), "settings.mcp.remove_failed")
	}
	h.renderMCPSettings(w, r, data)
}
