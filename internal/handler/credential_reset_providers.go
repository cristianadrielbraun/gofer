package handler

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// A reset token can link an account from a sign-in provider instead of
// setting a password (auth.Begin*CredentialReset). The reset page has a
// button for each provider this server offers; it sends the person to the
// provider, and the provider's callback finishes the reset. The page
// doesn't know whose token it is until it's sent, so it offers every
// provider, and one the person's policies leave out is refused then.

// resetProvider is a sign-in provider a reset token can link: its name in
// addresses, and how to start and finish a reset through it.
type resetProvider struct {
	name      string
	method    auth.AuthenticationMethod
	offered   func(*auth.Manager) bool
	terminate func(*auth.Manager, context.Context, string) error
	begin     func(*auth.Manager, context.Context, string) (*auth.PreAuthChallenge, string, error)
	complete  func(*auth.Manager, context.Context, string, string, string) (*auth.EnrollmentRedemptionResult, error)
}

var (
	googleResetProvider = resetProvider{
		name: "google", method: auth.AuthenticationMethodFederatedGoogle,
		offered:   (*auth.Manager).HasGoogleLogin,
		terminate: (*auth.Manager).TerminateGoogleAuthorizationChallenge,
		begin: func(m *auth.Manager, ctx context.Context, token string) (*auth.PreAuthChallenge, string, error) {
			start, err := m.BeginGoogleCredentialReset(ctx, token)
			if err != nil {
				return nil, "", err
			}
			return start.Challenge, start.AuthorizationURL, nil
		},
		complete: (*auth.Manager).CompleteGoogleCredentialReset,
	}
	microsoftResetProvider = resetProvider{
		name: "microsoft", method: auth.AuthenticationMethodFederatedMicrosoft,
		offered:   (*auth.Manager).HasMicrosoftLogin,
		terminate: (*auth.Manager).TerminateMicrosoftAuthorizationChallenge,
		begin: func(m *auth.Manager, ctx context.Context, token string) (*auth.PreAuthChallenge, string, error) {
			start, err := m.BeginMicrosoftCredentialReset(ctx, token)
			if err != nil {
				return nil, "", err
			}
			return start.Challenge, start.AuthorizationURL, nil
		},
		complete: (*auth.Manager).CompleteMicrosoftCredentialReset,
	}
	oidcResetProvider = resetProvider{
		name: "oidc", method: auth.AuthenticationMethodFederatedOIDC,
		offered:   (*auth.Manager).HasOIDCLogin,
		terminate: (*auth.Manager).TerminateOIDCAuthorizationChallenge,
		begin: func(m *auth.Manager, ctx context.Context, token string) (*auth.PreAuthChallenge, string, error) {
			start, err := m.BeginOIDCCredentialReset(ctx, token)
			if err != nil {
				return nil, "", err
			}
			return start.Challenge, start.AuthorizationURL, nil
		},
		complete: (*auth.Manager).CompleteOIDCCredentialReset,
	}
	// resetProviders are in the order the reset page lists them.
	resetProviders = []resetProvider{googleResetProvider, microsoftResetProvider, oidcResetProvider}
)

// path is where the reset page's button for the provider posts.
func (provider resetProvider) path() string {
	return credentialRedemptionPath + "/" + provider.name
}

// resetProviderNamed is the provider called name in addresses.
func resetProviderNamed(name string) (resetProvider, bool) {
	for _, provider := range resetProviders {
		if provider.name == name {
			return provider, true
		}
	}
	return resetProvider{}, false
}

// resetProviderLabel is what people call provider.
func (h *Handler) resetProviderLabel(ctx context.Context, provider resetProvider) string {
	return securitySessionAuthenticationLabel(ctx, provider.method, h.auth.OIDCLoginName())
}

// resetProviderButtons are the reset page's buttons, one for each provider
// this server offers.
func (h *Handler) resetProviderButtons(ctx context.Context) []views.CredentialRedemptionProvider {
	var buttons []views.CredentialRedemptionProvider
	for _, provider := range resetProviders {
		if provider.offered(h.auth) {
			buttons = append(buttons, views.CredentialRedemptionProvider{Path: provider.path(), Label: h.resetProviderLabel(ctx, provider)})
		}
	}
	return buttons
}

// resetProviderMessage is what the reset page says when a provider sent
// the person back to it without finishing.
func (h *Handler) resetProviderMessage(r *http.Request) string {
	ctx, query := r.Context(), r.URL.Query()
	if provider, ok := resetProviderNamed(query.Get("taken")); ok {
		return i18n.T(ctx, "auth.reset.provider_taken", "provider", h.resetProviderLabel(ctx, provider))
	}
	if provider, ok := resetProviderNamed(query.Get("failed")); ok {
		return i18n.T(ctx, "auth.reset.provider_failed", "provider", h.resetProviderLabel(ctx, provider))
	}
	if query.Get("error") == loginErrorMethodNotAllowed {
		return i18n.T(ctx, "auth.setup.method_not_allowed")
	}
	return ""
}

// handleCredentialRedemptionProvider sends a webmail user with a reset
// token to provider, to link their account there instead of setting a
// password.
func (h *Handler) handleCredentialRedemptionProvider(provider resetProvider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.auth.IsEnabled() || !provider.offered(h.auth) {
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
			err := provider.terminate(h.auth, r.Context(), previousToken)
			auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
			if err != nil && !errors.Is(err, auth.ErrPreAuthChallengeInvalid) {
				log.Printf("replace a reset's %s challenge: %v", provider.name, err)
				h.renderCredentialRedemptionPage(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.enrollment.unavailable"))
				return
			}
		}

		challenge, authorizationURL, err := provider.begin(h.auth, r.Context(), r.PostFormValue("token"))
		if err != nil {
			switch {
			case errors.Is(err, auth.ErrEnrollmentTokenInvalid):
				h.renderCredentialRedemptionPage(w, r, http.StatusBadRequest, i18n.T(r.Context(), "auth.reset.token_invalid"))
			case errors.Is(err, auth.ErrSignInMethodNotAllowed):
				h.renderCredentialRedemptionPage(w, r, http.StatusForbidden, i18n.T(r.Context(), "auth.setup.method_not_allowed"))
			default:
				log.Printf("start a reset with %s: %v", provider.name, err)
				h.renderCredentialRedemptionPage(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.enrollment.unavailable"))
			}
			return
		}
		auth.SetPreAuthCookie(w, challenge.Token, h.auth.Config().SecureCookies, challenge.ExpiresAt.Sub(challenge.CreatedAt))
		redirectFormOutside(w, r, authorizationURL, http.StatusSeeOther)
	}
}

// completeProviderCredentialReset finishes a reset that went to provider:
// the done page when the account is linked, or back to the reset page
// saying why not. It signs nobody in, and signs this browser out, as a
// password reset does.
func (h *Handler) completeProviderCredentialReset(w http.ResponseWriter, r *http.Request, provider resetProvider, challengeToken, code string) {
	_, err := provider.complete(h.auth, r.Context(), challengeToken, code, r.UserAgent())
	auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
	if err != nil {
		reason := auth.FederatedLoginReason(err)
		target := credentialRedemptionPath + "?failed=" + provider.name
		switch {
		case errors.Is(err, auth.ErrFederatedIdentityConflict):
			reason = auth.FederatedLoginFailureIdentityConflict
			target = credentialRedemptionPath + "?taken=" + provider.name
		case reason == auth.FederatedLoginFailureMethodNotAllowed:
			target = credentialRedemptionPath + "?error=" + loginErrorMethodNotAllowed
		}
		log.Printf("%s reset rejected: reason=%s", provider.name, reason)
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, credentialRedemptionCompletePath+"?with="+provider.name, http.StatusSeeOther)
}

// rejectProviderCredentialReset sends someone whose reset failed at
// provider's callback back to the reset page; the caller has ended the
// challenge.
func rejectProviderCredentialReset(w http.ResponseWriter, r *http.Request, provider resetProvider, reason string) {
	log.Printf("%s reset rejected: reason=%s", provider.name, reason)
	http.Redirect(w, r, credentialRedemptionPath+"?failed="+provider.name, http.StatusSeeOther)
}
