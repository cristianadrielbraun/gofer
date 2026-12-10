package handler

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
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

func (h *Handler) registerMCPSettingsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/settings/mcp", h.handleMCPSettingsPanel)
	mux.HandleFunc("POST "+mcpTokensPath, h.handleCreateMCPToken)
	mux.HandleFunc("POST /api/settings/mcp/tokens/{id}/revoke", h.handleRevokeMCPToken)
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

// mcpTokenExpiry is when a token asked for with the expires_days value
// ends: "0" never, a number of days up to ten years after that many, and
// anything else after 90 days.
func mcpTokenExpiry(value string, now time.Time) *time.Time {
	if value == "0" {
		return nil
	}
	days, err := strconv.Atoi(value)
	if err != nil || days <= 0 || days > 3650 {
		days = 90
	}
	at := now.UTC().AddDate(0, 0, days)
	return &at
}

func (h *Handler) mcpSettingsData(r *http.Request) (views.MCPSettingsData, error) {
	data := views.MCPSettingsData{Enabled: h.mcpEnabled(), Scopes: MCPScopes}
	if !data.Enabled {
		return data, nil
	}
	if h.mcpNeedsVerification(r) {
		data.VerifyURL = mcpVerifyURL(mcpSettingsPath)
	}
	data.CreateCSRF = auth.CSRFToken(r.Context(), http.MethodPost, mcpTokensPath)
	data.Endpoint = strings.TrimRight(h.auth.Config().BaseURL, "/") + httpguard.MCPPath
	userID := h.userID(r.Context())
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
		data.Tokens = append(data.Tokens, views.MCPTokenRow{
			ID: t.ID, Name: t.Name, Scopes: t.Scopes, Mailboxes: h.mcpMailboxLabels(r.Context(), userID, t.Mailboxes), Kind: t.Kind,
			CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, LastUsedAt: t.LastUsedAt,
			Revoked: t.RevokedAt != nil || t.SignedOut, Expired: t.RevokedAt == nil && !t.SignedOut && !t.Active(now),
		})
	}
	grants, err := h.db.ListOAuthGrants(r.Context(), h.userID(r.Context()))
	if err != nil {
		return data, err
	}
	for _, g := range grants {
		data.Grants = append(data.Grants, views.MCPGrantRow{ID: g.ID, ClientName: g.ClientName, Scopes: g.Scopes, Mailboxes: h.mcpMailboxLabels(r.Context(), userID, g.Mailboxes), CreatedAt: g.CreatedAt, LastUsedAt: g.LastUsedAt})
	}
	return data, nil
}

func (h *Handler) handleRevokeMCPGrant(w http.ResponseWriter, r *http.Request) {
	if !h.mcpEnabled() {
		http.NotFound(w, r)
		return
	}
	err := h.db.RevokeOAuthGrant(r.Context(), h.userID(r.Context()), r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	data, loadErr := h.mcpSettingsData(r)
	if err != nil || loadErr != nil {
		log.Printf("mcp settings: revoke app: %v %v", err, loadErr)
		data.Error = i18n.T(r.Context(), "settings.mcp.revoke_failed")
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

func (h *Handler) handleCreateMCPToken(w http.ResponseWriter, r *http.Request) {
	if !h.mcpEnabled() {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}
	scopes := validMCPScopes(r.Form["scope"])
	name := strings.TrimSpace(r.FormValue("name"))
	var created, failure string
	switch {
	case h.mcpNeedsVerification(r):
		// The panel rendered below asks to verify first.
	case name == "":
		failure = i18n.T(r.Context(), "settings.mcp.name_required")
	case len(name) > 80:
		failure = i18n.T(r.Context(), "settings.mcp.name_too_long")
	case len(scopes) == 0:
		failure = i18n.T(r.Context(), "settings.mcp.scope_required")
	default:
		expires := mcpTokenExpiry(r.FormValue("expires_days"), time.Now())
		mailboxes, mailboxErr := h.mcpChosenMailboxes(r.Context(), h.userID(r.Context()), mcpFormAllMailboxes(r.Form), r.Form["mailbox"])
		if mailboxErr != nil {
			failure = i18n.T(r.Context(), "settings.mcp.mailbox_required")
			break
		}
		_, secret, err := h.db.CreateMCPToken(r.Context(), storage.MCPTokenInput{UserID: h.userID(r.Context()), Name: name, Scopes: scopes, Mailboxes: mailboxes, ExpiresAt: expires})
		if err != nil {
			log.Printf("mcp settings: create token: %v", err)
			failure = i18n.T(r.Context(), "settings.mcp.create_failed")
		} else {
			created = secret
		}
	}
	data, err := h.mcpSettingsData(r)
	if err != nil {
		log.Printf("mcp settings: %v", err)
	}
	data.NewToken, data.Error = created, failure
	h.renderMCPSettings(w, r, data)
}

func (h *Handler) handleRevokeMCPToken(w http.ResponseWriter, r *http.Request) {
	if !h.mcpEnabled() {
		http.NotFound(w, r)
		return
	}
	err := h.db.RevokeMCPToken(r.Context(), h.userID(r.Context()), r.PathValue("id"))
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
