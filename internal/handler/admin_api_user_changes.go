package handler

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// Changes to people through the admin API. Each first finds the person
// among those the service account can see, so someone out of its reach is
// a 404 like someone who doesn't exist, then makes the change through the
// same admin service as the console, and answers with the person as they
// are now.

// adminAPILink is a one-time link for someone to join or get back in: the
// page to open and the token to give it. It's shown once and never again.
type adminAPILink struct {
	URL       string    `json:"url"`
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// adminAPIChanged is a changed person, and whether anything changed: a
// change they already had answers with changed false.
type adminAPIChanged struct {
	Data    adminAPIUserDetail `json:"data"`
	Changed bool               `json:"changed"`
	// SessionsEnded is how many of their sessions the change ended.
	SessionsEnded *int64 `json:"sessions_ended,omitempty"`
}

var (
	adminAPIStatusChange = adminAPIChange{doing: "change a person's access", messages: map[admin.Code]string{
		admin.CodeInvalid: "admin.api.error.unavailable",
	}}
	adminAPIDeleteChange = adminAPIChange{doing: "delete a person", messages: map[admin.Code]string{
		admin.CodeUnavailable: "admin.api.refused.delete_only_disabled",
	}}
	adminAPIResetChange = adminAPIChange{doing: "issue a reset token", messages: map[admin.Code]string{
		admin.CodeUnavailable: "admin.api.refused.reset",
	}}
	adminAPIRequirePasswordChange = adminAPIChange{doing: "require a password change", messages: map[admin.Code]string{
		admin.CodeUnavailable: "admin.api.refused.require_password",
	}}
	adminAPISignOutChange = adminAPIChange{doing: "sign a person out"}
	adminAPITwoStepChange = adminAPIChange{doing: "change two-step sign-in"}
	adminAPIInviteChange  = adminAPIChange{doing: "invite a person"}
)

// adminAPIPerson is the person the request's {id} names, as the service
// account sees them, or false once the request has been answered.
func (h *Handler) adminAPIPerson(w http.ResponseWriter, r *http.Request, actor admin.Actor, change adminAPIChange) (*auth.AdministratorUserDetail, bool) {
	person, err := h.adminService().Person(r.Context(), actor, r.PathValue("id"))
	if err != nil {
		writeAdminAPIRefusal(w, r, change, err)
		return nil, false
	}
	return person, true
}

// writeAdminAPIChanged answers a change to userID with how they are now.
func (h *Handler) writeAdminAPIChanged(w http.ResponseWriter, r *http.Request, actor admin.Actor, change adminAPIChange, userID string, answer adminAPIChanged) {
	person, err := h.adminService().Person(r.Context(), actor, userID)
	if err != nil {
		adminAPIInternal(w, r, change.doing+": read the person back", err)
		return
	}
	answer.Data = adminAPIUserDetailFrom(person)
	writeAdminAPIJSON(w, http.StatusOK, answer)
}

// adminAPIInviteBody is what inviting someone takes.
type adminAPIInviteBody struct {
	Username string `json:"username"`
	Name     string `json:"name"`
	// Group is the ID of a group to put them in. A service account
	// limited to some groups must name one of them.
	Group string `json:"group"`
}

func (h *Handler) handleAPIInviteUser(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	var body adminAPIInviteBody
	if !readAdminAPIBody(w, r, &body, false) {
		return
	}
	invitation, err := h.adminService().InviteUser(r.Context(), actor, body.Name, body.Username, body.Group)
	var validation *auth.AdministratorUserInvitationValidationError
	switch {
	case errors.Is(err, auth.ErrInvitationGroupRequired), errors.Is(err, directory.ErrNotFound):
		// A group out of the service account's reach is one it can't
		// choose, the same as none.
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), map[string]string{
			"group": i18n.Translate(i18n.FromRequest(r), "admin.api.field.group"),
		})
		return
	case errors.As(err, &validation):
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), authFields(r.Context(), validation.Fields))
		return
	case err != nil:
		writeAdminAPIRefusal(w, r, adminAPIInviteChange, err)
		return
	}
	person, err := h.adminService().Person(r.Context(), actor, invitation.User.ID)
	if err != nil {
		adminAPIInternal(w, r, "invite a person: read them back", err)
		return
	}
	w.Header().Set("Location", auth.AdminAPIPath+"/users/"+invitation.User.ID)
	writeAdminAPIJSON(w, http.StatusCreated, map[string]any{
		"data": adminAPIUserDetailFrom(person),
		"invitation": adminAPILink{
			URL: h.adminAPIBaseURL() + invitationEnrollmentPath, Token: invitation.Token.Token, ExpiresAt: invitation.Token.ExpiresAt,
		},
	})
}

func (h *Handler) handleAPIDisableUser(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	h.setAPIUserStatus(w, r, actor, auth.UserStatusDisabled)
}

func (h *Handler) handleAPIEnableUser(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	h.setAPIUserStatus(w, r, actor, auth.UserStatusActive)
}

func (h *Handler) setAPIUserStatus(w http.ResponseWriter, r *http.Request, actor admin.Actor, status auth.UserStatus) {
	if !readAdminAPIBody(w, r, &struct{}{}, true) {
		return
	}
	person, ok := h.adminAPIPerson(w, r, actor, adminAPIStatusChange)
	if !ok {
		return
	}
	ctx := r.Context()
	if h.ownedMailbox != nil {
		var cancel func()
		ctx, cancel = h.ownedAdminDiagnosticContext(ctx)
		defer cancel()
	}
	result, err := h.adminService().SetStatus(ctx, actor, person.ID, status)
	var hookErr *admin.HookError
	if errors.As(err, &hookErr) {
		// The change is saved; asking again repairs what didn't follow.
		log.Printf("admin API: refresh user status services: %v", hookErr.Err)
		writeAdminAPIError(w, r, http.StatusServiceUnavailable, "follow_up_failed", nil)
		return
	}
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPIStatusChange, err)
		return
	}
	ended := result.RevokedSessions
	h.writeAdminAPIChanged(w, r, actor, adminAPIStatusChange, person.ID, adminAPIChanged{Changed: result.Changed, SessionsEnded: &ended})
}

func (h *Handler) handleAPISignOutUser(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	if !readAdminAPIBody(w, r, &struct{}{}, true) {
		return
	}
	person, ok := h.adminAPIPerson(w, r, actor, adminAPISignOutChange)
	if !ok {
		return
	}
	result, err := h.adminService().SignOut(r.Context(), actor, person.ID)
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPISignOutChange, err)
		return
	}
	ended := result.RevokedSessions
	h.writeAdminAPIChanged(w, r, actor, adminAPISignOutChange, person.ID, adminAPIChanged{Changed: ended > 0 || result.RevokedAIAccess > 0 || result.EndedPushDevices > 0, SessionsEnded: &ended})
}

func (h *Handler) handleAPIResetToken(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	if !readAdminAPIBody(w, r, &struct{}{}, true) {
		return
	}
	person, ok := h.adminAPIPerson(w, r, actor, adminAPIResetChange)
	if !ok {
		return
	}
	// The API resets people who use Gofer for mail; an administrator's
	// sign-in is reset from the console, by someone who manages
	// administrators.
	if person.UserType != auth.UserTypeWebmail {
		writeAdminAPIErrorSaying(w, r, http.StatusConflict, string(admin.CodeUnavailable), "admin.api.refused.reset", nil)
		return
	}
	token, _, err := h.adminService().IssueCredentialReset(r.Context(), actor, person.ID)
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPIResetChange, err)
		return
	}
	writeAdminAPIJSON(w, http.StatusCreated, map[string]any{"reset": adminAPILink{
		URL: h.adminAPIBaseURL() + credentialRedemptionPath, Token: token.Token, ExpiresAt: token.ExpiresAt,
	}})
}

func (h *Handler) handleAPIRequirePasswordChange(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	if !readAdminAPIBody(w, r, &struct{}{}, true) {
		return
	}
	person, ok := h.adminAPIPerson(w, r, actor, adminAPIRequirePasswordChange)
	if !ok {
		return
	}
	already := person.PasswordChangeRequired
	if err := h.adminService().RequirePasswordChange(r.Context(), actor, person.ID); err != nil {
		writeAdminAPIRefusal(w, r, adminAPIRequirePasswordChange, err)
		return
	}
	h.writeAdminAPIChanged(w, r, actor, adminAPIRequirePasswordChange, person.ID, adminAPIChanged{Changed: !already})
}

// adminAPITwoStepChangeBody is what changing someone's two-step sign-in
// takes.
type adminAPITwoStepChangeBody struct {
	Required *bool `json:"required"`
	// PasskeyCounts lets a passkey meet the requirement on its own;
	// otherwise it takes an authenticator app.
	PasskeyCounts bool `json:"passkey_counts"`
}

func (h *Handler) handleAPISetTwoStep(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	var body adminAPITwoStepChangeBody
	if !readAdminAPIBody(w, r, &body, false) {
		return
	}
	if body.Required == nil {
		writeAdminAPIError(w, r, http.StatusBadRequest, string(admin.CodeInvalid), map[string]string{
			"required": i18n.Translate(i18n.FromRequest(r), "admin.api.field.required"),
		})
		return
	}
	person, ok := h.adminAPIPerson(w, r, actor, adminAPITwoStepChange)
	if !ok {
		return
	}
	result, err := h.adminService().SetMFARequirement(r.Context(), actor, person.ID, *body.Required, *body.Required && body.PasskeyCounts)
	if err != nil {
		writeAdminAPIRefusal(w, r, adminAPITwoStepChange, err)
		return
	}
	h.writeAdminAPIChanged(w, r, actor, adminAPITwoStepChange, person.ID, adminAPIChanged{Changed: result.Changed})
}

// handleAPIDeleteUser deletes a disabled person, with ?confirm= their
// username, the way the console asks for it to be typed. Removing their
// data carries on after the answer.
func (h *Handler) handleAPIDeleteUser(w http.ResponseWriter, r *http.Request, actor admin.Actor) {
	person, ok := h.adminAPIPerson(w, r, actor, adminAPIDeleteChange)
	if !ok {
		return
	}
	started, err := h.startUserDeletion(r.Context(), actor, person.ID, r.URL.Query().Get("confirm"))
	switch {
	case errors.Is(err, errUserDeletionUnavailable), errors.Is(err, errUserDeletionStopped):
		log.Printf("admin API: delete %s: %v", person.ID, err)
		w.Header().Set("Retry-After", "60")
		writeAdminAPIError(w, r, http.StatusServiceUnavailable, "try_later", nil)
		return
	case err != nil:
		writeAdminAPIRefusal(w, r, adminAPIDeleteChange, err)
		return
	}
	state := "started"
	switch started {
	case userDeletionResumed:
		state = "resumed"
	case userDeletionQueued:
		state = "queued"
	}
	writeAdminAPIJSON(w, http.StatusAccepted, map[string]any{"deletion": state})
}

// adminAPIBaseURL is Gofer's address, for the links the API hands out.
func (h *Handler) adminAPIBaseURL() string {
	return strings.TrimRight(h.auth.Config().BaseURL, "/")
}
