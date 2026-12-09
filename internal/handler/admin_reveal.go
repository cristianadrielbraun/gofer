package handler

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// A reveal is a secret a change made, such as a new API token, waiting to be
// shown once on the page the change redirects to. Answering the change with
// a redirect, not with the page, keeps a reload from sending the change
// again. The secret stays in memory, never in a cookie or the address: the
// cookie only names it, and it belongs to the session that made it. It's
// gone once shown, after a minute, or when Gofer restarts.
const (
	adminRevealCookie   = "gofer_admin_reveal"
	adminRevealLifetime = time.Minute
)

type adminReveal struct {
	sessionID string
	value     any
	expires   time.Time
}

var adminReveals = struct {
	sync.Mutex
	byID map[string]adminReveal
}{byID: map[string]adminReveal{}}

// setAdminReveal keeps value for the next admin page the session sessionID
// opens. Call it before writing the response.
func (h *Handler) setAdminReveal(w http.ResponseWriter, sessionID string, value any) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return
	}
	id := hex.EncodeToString(raw)
	now := time.Now()
	adminReveals.Lock()
	for key, reveal := range adminReveals.byID {
		if now.After(reveal.expires) {
			delete(adminReveals.byID, key)
		}
	}
	adminReveals.byID[id] = adminReveal{sessionID: sessionID, value: value, expires: now.Add(adminRevealLifetime)}
	adminReveals.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: adminRevealCookie, Value: id, Path: adminFlashPath, MaxAge: int(adminRevealLifetime / time.Second),
		HttpOnly: true, Secure: h.secureCookies(), SameSite: http.SameSiteStrictMode,
	})
}

// takeAdminReveal returns the value kept for sessionID, if there is one, and
// forgets it, so a reload doesn't show it again.
func (h *Handler) takeAdminReveal(w http.ResponseWriter, r *http.Request, sessionID string) (any, bool) {
	cookie, err := r.Cookie(adminRevealCookie)
	if err != nil {
		return nil, false
	}
	http.SetCookie(w, &http.Cookie{
		Name: adminRevealCookie, Value: "", Path: adminFlashPath, MaxAge: -1,
		HttpOnly: true, Secure: h.secureCookies(), SameSite: http.SameSiteStrictMode,
	})
	adminReveals.Lock()
	defer adminReveals.Unlock()
	reveal, ok := adminReveals.byID[cookie.Value]
	if !ok {
		return nil, false
	}
	delete(adminReveals.byID, cookie.Value)
	if reveal.sessionID == "" || reveal.sessionID != sessionID || time.Now().After(reveal.expires) {
		return nil, false
	}
	return reveal.value, true
}

// adminResultReveal is a new invitation or reset token waiting to open on
// the page its change came from, and only there.
type adminResultReveal struct {
	path       string
	invitation *views.AdminUserInvitationData
	reset      *views.AdminUserCredentialResetData
}

// revealAdminResult sends the browser to target, where the invitation or
// reset token opens once.
func (h *Handler) revealAdminResult(w http.ResponseWriter, r *http.Request, sessionID, target string, invitation *views.AdminUserInvitationData, reset *views.AdminUserCredentialResetData) {
	path, _, _ := strings.Cut(target, "?")
	h.setAdminReveal(w, sessionID, adminResultReveal{path: path, invitation: invitation, reset: reset})
	redirectAdmin(w, r, target)
}

// takeAdminResult returns the invitation or reset token waiting for this
// page, if there is one.
func (h *Handler) takeAdminResult(w http.ResponseWriter, r *http.Request) (adminResultReveal, bool) {
	if r.Method != http.MethodGet || r.Header.Get("HX-Request") == "true" {
		return adminResultReveal{}, false
	}
	actor, ok := admin.ActorFromContext(r.Context())
	if !ok {
		return adminResultReveal{}, false
	}
	value, ok := h.takeAdminReveal(w, r, actor.SessionID)
	if !ok {
		return adminResultReveal{}, false
	}
	result, ok := value.(adminResultReveal)
	if !ok || result.path != r.URL.Path {
		return adminResultReveal{}, false
	}
	return result, true
}
