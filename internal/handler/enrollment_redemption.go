package handler

import (
	"bytes"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

const (
	invitationEnrollmentPath         = "/account/enroll"
	invitationGoogleEnrollmentPath   = "/account/enroll/google"
	invitationEnrollmentCompletePath = "/account/enroll/complete"
	credentialRedemptionPath         = "/account/redeem"
	credentialRedemptionGooglePath   = "/account/redeem/google"
	credentialRedemptionCompletePath = "/account/redeem/complete"
	// credentialRedemptionGoogleDonePath is the done page after a reset
	// that linked Google instead of setting a password.
	credentialRedemptionGoogleDonePath   = credentialRedemptionCompletePath + "?with=google"
	enrollmentRedemptionFormMaximumBytes = 12 << 10
)

func (h *Handler) handleInvitationEnrollment(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	message := ""
	switch {
	case r.URL.Query().Get("google_failed") == "1":
		message = i18n.T(r.Context(), "auth.invitation.google_failed")
	case r.URL.Query().Get("error") == loginErrorMethodNotAllowed:
		message = i18n.T(r.Context(), "auth.setup.method_not_allowed")
	}
	h.renderInvitationEnrollmentPage(w, r, http.StatusOK, message)
}

func (h *Handler) handleInvitationGoogleEnrollment(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() || !h.auth.HasGoogleLogin() {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, enrollmentRedemptionFormMaximumBytes)
	if err := r.ParseForm(); err != nil {
		h.renderInvitationEnrollmentPage(w, r, http.StatusBadRequest, i18n.T(r.Context(), "auth.invitation.invalid"))
		return
	}
	clearLegacyOAuthStateCookie(w, h.auth.Config().SecureCookies)
	if previousToken := auth.GetPreAuthToken(r); previousToken != "" {
		err := h.auth.TerminateGoogleAuthorizationChallenge(r.Context(), previousToken)
		auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
		if err != nil && !errors.Is(err, auth.ErrPreAuthChallengeInvalid) {
			log.Printf("replace Google enrollment challenge: %v", err)
			h.renderInvitationEnrollmentPage(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.enrollment.unavailable"))
			return
		}
	}

	start, err := h.auth.BeginGoogleEnrollment(r.Context(), r.PostFormValue("token"))
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrEnrollmentTokenInvalid):
			h.renderInvitationEnrollmentPage(w, r, http.StatusBadRequest, i18n.T(r.Context(), "auth.invitation.invalid"))
		case errors.Is(err, auth.ErrInstanceMFAEnrollmentNeeded):
			h.renderInvitationEnrollmentPage(w, r, http.StatusConflict, i18n.T(r.Context(), "auth.enrollment.mfa_required"))
		case errors.Is(err, auth.ErrSignInMethodNotAllowed):
			h.renderInvitationEnrollmentPage(w, r, http.StatusForbidden, i18n.T(r.Context(), "auth.setup.method_not_allowed"))
		default:
			log.Printf("start Google invitation enrollment: %v", err)
			h.renderInvitationEnrollmentPage(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.enrollment.unavailable"))
		}
		return
	}
	if start == nil || start.Challenge == nil || start.Challenge.Token == "" {
		log.Printf("start Google invitation enrollment returned incomplete authorization")
		h.renderInvitationEnrollmentPage(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.enrollment.unavailable"))
		return
	}
	auth.SetPreAuthCookie(
		w, start.Challenge.Token, h.auth.Config().SecureCookies,
		start.Challenge.ExpiresAt.Sub(start.Challenge.CreatedAt),
	)
	http.Redirect(w, r, start.AuthorizationURL, http.StatusSeeOther)
}

func (h *Handler) handleInvitationEnrollmentSubmit(w http.ResponseWriter, r *http.Request) {
	h.handlePasswordTokenSubmit(
		w, r,
		auth.EnrollmentTokenPurposeEnrollment, false,
		invitationEnrollmentCompletePath,
		i18n.T(r.Context(), "auth.invitation.invalid"),
		h.renderInvitationEnrollmentPage,
	)
}

// handleAdministratorEnrollment is the page an invited administrator
// accepts their invitation on.
func (h *Handler) handleAdministratorEnrollment(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	h.renderAdministratorEnrollmentPage(w, r, http.StatusOK, "")
}

func (h *Handler) handleAdministratorEnrollmentSubmit(w http.ResponseWriter, r *http.Request) {
	h.handlePasswordTokenSubmit(
		w, r,
		auth.EnrollmentTokenPurposeEnrollment, true,
		auth.AdminEnrollmentPath+"/complete",
		i18n.T(r.Context(), "auth.invitation.invalid"),
		h.renderAdministratorEnrollmentPage,
	)
}

func (h *Handler) handleAdministratorEnrollmentComplete(w http.ResponseWriter, r *http.Request) {
	h.renderPasswordTokenCompletion(w, r, views.AdministratorEnrollmentCompletePage())
}

func (h *Handler) renderAdministratorEnrollmentPage(w http.ResponseWriter, r *http.Request, status int, message string) {
	var page bytes.Buffer
	if err := views.InvitationEnrollmentPage(views.InvitationEnrollmentData{Message: message, Administrator: true}).Render(r.Context(), &page); err != nil {
		log.Printf("render administrator enrollment page: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_invitation_form"), http.StatusInternalServerError)
		return
	}
	writeEnrollmentRedemptionPage(w, status, &page)
}

// handleAdministratorReset is the page an administrator uses the reset
// another administrator gave them on.
func (h *Handler) handleAdministratorReset(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	h.renderAdministratorResetPage(w, r, http.StatusOK, "")
}

func (h *Handler) handleAdministratorResetSubmit(w http.ResponseWriter, r *http.Request) {
	h.handlePasswordTokenSubmit(
		w, r,
		auth.EnrollmentTokenPurposeCredentialReset, true,
		auth.AdminResetPath+"/complete",
		i18n.T(r.Context(), "auth.reset.token_invalid"),
		h.renderAdministratorResetPage,
	)
}

func (h *Handler) handleAdministratorResetComplete(w http.ResponseWriter, r *http.Request) {
	h.renderPasswordTokenCompletion(w, r, views.AdministratorResetCompletePage())
}

func (h *Handler) renderAdministratorResetPage(w http.ResponseWriter, r *http.Request, status int, message string) {
	h.renderCredentialRedemption(w, r, status, views.CredentialRedemptionData{Message: message, Administrator: true})
}

func (h *Handler) handleCredentialRedemption(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	message := ""
	switch {
	case r.URL.Query().Get("google_failed") == "taken":
		message = i18n.T(r.Context(), "auth.reset.google_taken")
	case r.URL.Query().Get("google_failed") == "1":
		message = i18n.T(r.Context(), "auth.reset.google_failed")
	case r.URL.Query().Get("error") == loginErrorMethodNotAllowed:
		message = i18n.T(r.Context(), "auth.setup.method_not_allowed")
	}
	h.renderCredentialRedemptionPage(w, r, http.StatusOK, message)
}

// handleCredentialRedemptionGoogle sends a webmail user with a reset token
// to Google, to link their Google account instead of setting a password.
func (h *Handler) handleCredentialRedemptionGoogle(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() || !h.auth.HasGoogleLogin() {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, enrollmentRedemptionFormMaximumBytes)
	if err := r.ParseForm(); err != nil {
		h.renderCredentialRedemptionPage(w, r, http.StatusBadRequest, i18n.T(r.Context(), "auth.reset.token_invalid"))
		return
	}
	clearLegacyOAuthStateCookie(w, h.auth.Config().SecureCookies)
	if previousToken := auth.GetPreAuthToken(r); previousToken != "" {
		err := h.auth.TerminateGoogleAuthorizationChallenge(r.Context(), previousToken)
		auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
		if err != nil && !errors.Is(err, auth.ErrPreAuthChallengeInvalid) {
			log.Printf("replace Google reset challenge: %v", err)
			h.renderCredentialRedemptionPage(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.enrollment.unavailable"))
			return
		}
	}

	start, err := h.auth.BeginGoogleCredentialReset(r.Context(), r.PostFormValue("token"))
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrEnrollmentTokenInvalid):
			h.renderCredentialRedemptionPage(w, r, http.StatusBadRequest, i18n.T(r.Context(), "auth.reset.token_invalid"))
		case errors.Is(err, auth.ErrSignInMethodNotAllowed):
			h.renderCredentialRedemptionPage(w, r, http.StatusForbidden, i18n.T(r.Context(), "auth.setup.method_not_allowed"))
		default:
			log.Printf("start a reset with Google: %v", err)
			h.renderCredentialRedemptionPage(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.enrollment.unavailable"))
		}
		return
	}
	auth.SetPreAuthCookie(
		w, start.Challenge.Token, h.auth.Config().SecureCookies,
		start.Challenge.ExpiresAt.Sub(start.Challenge.CreatedAt),
	)
	http.Redirect(w, r, start.AuthorizationURL, http.StatusSeeOther)
}

// completeGoogleCredentialReset finishes a reset that went to Google: the
// done page when Google is linked, or back to the reset page saying why
// not. It signs nobody in, and signs this browser out, as a password reset
// does.
func (h *Handler) completeGoogleCredentialReset(w http.ResponseWriter, r *http.Request, challengeToken, code string) {
	_, err := h.auth.CompleteGoogleCredentialReset(r.Context(), challengeToken, code, r.UserAgent())
	auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
	if err != nil {
		reason := auth.FederatedLoginReason(err)
		target := credentialRedemptionPath + "?google_failed=1"
		switch {
		case errors.Is(err, auth.ErrFederatedIdentityConflict):
			reason = auth.FederatedLoginFailureIdentityConflict
			target = credentialRedemptionPath + "?google_failed=taken"
		case reason == auth.FederatedLoginFailureMethodNotAllowed:
			target = credentialRedemptionPath + "?error=" + loginErrorMethodNotAllowed
		}
		log.Printf("Google reset rejected: reason=%s", reason)
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, credentialRedemptionGoogleDonePath, http.StatusSeeOther)
}

func (h *Handler) handleCredentialRedemptionSubmit(w http.ResponseWriter, r *http.Request) {
	h.handlePasswordTokenSubmit(
		w, r,
		auth.EnrollmentTokenPurposeCredentialReset, false,
		credentialRedemptionCompletePath,
		i18n.T(r.Context(), "auth.reset.token_invalid"),
		h.renderCredentialRedemptionPage,
	)
}

type passwordTokenPageRenderer func(http.ResponseWriter, *http.Request, int, string)

func (h *Handler) handlePasswordTokenSubmit(
	w http.ResponseWriter,
	r *http.Request,
	purpose auth.EnrollmentTokenPurpose,
	administrator bool,
	completePath string,
	failureMessage string,
	render passwordTokenPageRenderer,
) {
	if !h.auth.IsEnabled() {
		http.Error(w, i18n.T(r.Context(), "server.error.not_found"), http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, enrollmentRedemptionFormMaximumBytes)
	if err := r.ParseForm(); err != nil {
		render(w, r, http.StatusBadRequest, failureMessage)
		return
	}
	newPassword := r.PostFormValue("new_password")
	if newPassword != r.PostFormValue("confirm_password") {
		render(w, r, http.StatusBadRequest, i18n.T(r.Context(), "auth.password.mismatch"))
		return
	}

	_, err := h.auth.RedeemEnrollmentToken(r.Context(), auth.RedeemEnrollmentTokenOptions{
		Token:         r.PostFormValue("token"),
		NewPassword:   newPassword,
		UserAgent:     r.UserAgent(),
		Purpose:       purpose,
		Administrator: administrator,
	})
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrEnrollmentTokenInvalid):
			render(w, r, http.StatusBadRequest, failureMessage)
		case errors.Is(err, auth.ErrPasswordInvalid),
			errors.Is(err, auth.ErrPasswordTooShort),
			errors.Is(err, auth.ErrPasswordTooLong),
			errors.Is(err, auth.ErrPasswordCommon):
			render(w, r, http.StatusBadRequest, authText(r.Context(), err.Error()))
		case errors.Is(err, auth.ErrInstanceMFAEnrollmentNeeded):
			render(w, r, http.StatusConflict, i18n.T(r.Context(), "auth.enrollment.mfa_required"))
		case errors.Is(err, auth.ErrSignInMethodNotAllowed):
			render(w, r, http.StatusForbidden, i18n.T(r.Context(), "auth.setup.method_not_allowed"))
		default:
			log.Printf("redeem %s token: %v", purpose, err)
			render(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.enrollment.unavailable"))
		}
		return
	}

	auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
	auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, completePath, http.StatusSeeOther)
}

func (h *Handler) handleInvitationEnrollmentComplete(w http.ResponseWriter, r *http.Request) {
	h.renderPasswordTokenCompletion(w, r, views.InvitationEnrollmentCompletePage())
}

func (h *Handler) handleCredentialRedemptionComplete(w http.ResponseWriter, r *http.Request) {
	h.renderPasswordTokenCompletion(w, r, views.CredentialRedemptionCompletePage(r.URL.Query().Get("with") == "google"))
}

func (h *Handler) renderPasswordTokenCompletion(w http.ResponseWriter, r *http.Request, component templ.Component) {
	if !h.auth.IsEnabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	var page bytes.Buffer
	if err := component.Render(r.Context(), &page); err != nil {
		log.Printf("render password token completion: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_password_confirmation"), http.StatusInternalServerError)
		return
	}
	writeEnrollmentRedemptionPage(w, http.StatusOK, &page)
}

func (h *Handler) renderInvitationEnrollmentPage(w http.ResponseWriter, r *http.Request, status int, message string) {
	var page bytes.Buffer
	if err := views.InvitationEnrollmentPage(views.InvitationEnrollmentData{
		Message: message, GoogleLoginAvailable: h.auth.HasGoogleLogin(),
	}).Render(r.Context(), &page); err != nil {
		log.Printf("render invitation enrollment page: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_invitation_form"), http.StatusInternalServerError)
		return
	}
	writeEnrollmentRedemptionPage(w, status, &page)
}

func (h *Handler) renderCredentialRedemptionPage(w http.ResponseWriter, r *http.Request, status int, message string) {
	h.renderCredentialRedemption(w, r, status, views.CredentialRedemptionData{Message: message, GoogleLoginAvailable: h.auth.HasGoogleLogin()})
}

func (h *Handler) renderCredentialRedemption(w http.ResponseWriter, r *http.Request, status int, data views.CredentialRedemptionData) {
	var page bytes.Buffer
	if err := views.CredentialRedemptionPage(data).Render(r.Context(), &page); err != nil {
		log.Printf("render credential redemption page: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_password_reset_form"), http.StatusInternalServerError)
		return
	}
	writeEnrollmentRedemptionPage(w, status, &page)
}

func writeEnrollmentRedemptionPage(w http.ResponseWriter, status int, page *bytes.Buffer) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.WriteHeader(status)
	_, _ = page.WriteTo(w)
}
