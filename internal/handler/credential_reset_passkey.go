package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// A reset token can add a passkey instead of setting a password
// (auth.StartPasskeyCredentialReset). The reset page's "Add a passkey
// instead" button does it in the browser the way the security page adds
// one (passkey-registration.js): it posts the token to start, makes the
// passkey, and posts it to finish, which uses the token up and sends the
// browser to the done page.

const (
	credentialRedemptionPasskeyStartPath  = credentialRedemptionPath + "/passkey/start"
	credentialRedemptionPasskeyFinishPath = credentialRedemptionPath + "/passkey/finish"
)

// handleCredentialRedemptionPasskeyStart checks the reset token for adding
// a passkey, and answers with what the browser needs to make one.
func (h *Handler) handleCredentialRedemptionPasskeyStart(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, enrollmentRedemptionFormMaximumBytes)
	if err := r.ParseForm(); err != nil {
		writePasskeyJSONError(w, http.StatusBadRequest, i18n.T(ctx, "auth.reset.token_invalid"))
		return
	}
	options, err := h.auth.StartPasskeyCredentialReset(
		ctx, r.PostFormValue("token"), h.auth.Config().BaseURL, i18n.T(ctx, "signin.redeem.passkey_name"),
	)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrEnrollmentTokenInvalid):
			writePasskeyJSONError(w, http.StatusBadRequest, i18n.T(ctx, "auth.reset.token_invalid"))
		case errors.Is(err, auth.ErrSignInMethodNotAllowed):
			writePasskeyJSONError(w, http.StatusForbidden, i18n.T(ctx, "auth.setup.method_not_allowed"))
		default:
			log.Printf("start a passkey reset: %v", err)
			writePasskeyJSONError(w, http.StatusInternalServerError, i18n.T(ctx, "auth.enrollment.unavailable"))
		}
		return
	}
	auth.SetPreAuthCookie(w, options.Challenge.Token, h.auth.Config().SecureCookies, options.Challenge.ExpiresAt.Sub(options.Challenge.CreatedAt))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(options.CreationJSON)
}

// handleCredentialRedemptionPasskeyFinish saves the passkey the browser
// made, and answers with the done page. It signs nobody in, and signs this
// browser out, as a password reset does.
func (h *Handler) handleCredentialRedemptionPasskeyFinish(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	responseJSON, err := io.ReadAll(r.Body)
	if err != nil {
		writePasskeyJSONErrorFor(w, r, http.StatusBadRequest, "Unable to read the passkey response. Start again.")
		return
	}
	_, err = h.auth.FinishPasskeyCredentialReset(ctx, auth.GetPreAuthToken(r), h.auth.Config().BaseURL, responseJSON, r.UserAgent())
	auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
	if err != nil {
		var validationError *auth.PasskeyRegistrationValidationError
		switch {
		case errors.As(err, &validationError):
			writePasskeyJSONErrorFor(w, r, http.StatusUnprocessableEntity, "The passkey response was not accepted. Start again.")
		case errors.Is(err, auth.ErrPasskeyDuplicate):
			writePasskeyJSONErrorFor(w, r, http.StatusConflict, "That passkey is already registered.")
		case errors.Is(err, auth.ErrSignInMethodNotAllowed):
			writePasskeyJSONError(w, http.StatusForbidden, i18n.T(ctx, "auth.setup.method_not_allowed"))
		case errors.Is(err, auth.ErrEnrollmentTokenInvalid):
			writePasskeyJSONError(w, http.StatusBadRequest, i18n.T(ctx, "auth.reset.token_invalid"))
		case errors.Is(err, auth.ErrPasskeyRegistrationInvalid):
			writePasskeyJSONErrorFor(w, r, http.StatusGone, "That passkey request expired or was already used. Start again.")
		default:
			log.Printf("finish a passkey reset: %v", err)
			writePasskeyJSONErrorFor(w, r, http.StatusInternalServerError, "Unable to save this passkey right now.")
		}
		return
	}
	auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"redirect": credentialRedemptionCompletePath + "?with=passkey"})
}
