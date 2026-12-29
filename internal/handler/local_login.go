package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

const (
	loginFormMaximumBytes    = 8 << 10
	loginMFAFormMaximumBytes = 4 << 10
)

func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	message := ""
	switch r.URL.Query().Get("error") {
	case "":
	case loginErrorMethodNotAllowed:
		message = i18n.T(r.Context(), "auth.login.method_not_allowed")
	case loginErrorPasskeyRequired:
		message = i18n.T(r.Context(), "auth.login.passkey_required")
	default:
		message = i18n.T(r.Context(), "auth.login.incomplete")
	}
	h.renderLoginPage(w, r, http.StatusOK, message, "")
}

// loginErrorMethodNotAllowed is the sign-in page's error for a way to sign
// in the person's policies leave out.
const loginErrorMethodNotAllowed = "method_not_allowed"

// loginErrorPasskeyRequired is the sign-in page's error for someone who has
// to sign in with their passkey instead.
const loginErrorPasskeyRequired = "passkey_required"

// securityMethodNotAllowedPath is where setting up a way to sign in the
// person's policies leave out ends: the security page, saying so.
const securityMethodNotAllowedPath = "/settings/security?method_not_allowed=1"

// federatedLoginFailedPath is where a refused Google, Microsoft or
// organization sign-in goes: the sign-in page, saying why when the person's
// policies leave that way out or they have to use their passkey.
func federatedLoginFailedPath(err error) string {
	switch auth.FederatedLoginReason(err) {
	case auth.FederatedLoginFailureMethodNotAllowed:
		return "/login?error=" + loginErrorMethodNotAllowed
	case auth.FederatedLoginFailurePasskeyRequired:
		return "/login?error=" + loginErrorPasskeyRequired
	}
	return "/login?error=auth_failed"
}

func (h *Handler) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	h.handlePasswordLoginSubmit(w, r, auth.UserTypeWebmail)
}

func (h *Handler) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	message := ""
	if r.URL.Query().Get("error") != "" {
		message = i18n.T(r.Context(), "auth.login.admin_incomplete")
	}
	h.renderAdminLoginPage(w, r, http.StatusOK, message, "")
}

func (h *Handler) handleAdminLoginSubmit(w http.ResponseWriter, r *http.Request) {
	h.handlePasswordLoginSubmit(w, r, auth.UserTypeManagement)
}

func (h *Handler) handlePasswordLoginSubmit(w http.ResponseWriter, r *http.Request, requiredType auth.UserType) {
	if !h.auth.IsEnabled() {
		http.Error(w, i18n.T(r.Context(), "server.error.not_found"), http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, loginFormMaximumBytes)
	if err := r.ParseForm(); err != nil {
		h.renderTypedLoginPage(w, r, requiredType, http.StatusBadRequest, i18n.T(r.Context(), "auth.login.failed"), "")
		return
	}
	identifier := boundedLoginIdentifier(r.FormValue("identifier"))
	// Without JavaScript, Continue sends only the username; show the ways it
	// can sign in.
	if _, hasPassword := r.PostForm["password"]; !hasPassword && requiredType == auth.UserTypeWebmail {
		h.renderLoginPage(w, r, http.StatusOK, "", identifier)
		return
	}
	var result *auth.PrimaryAuthenticationResult
	var err error
	if requiredType == auth.UserTypeWebmail && h.auth.HasMailLogin() && auth.IsMailAddress(identifier) {
		result, err = h.auth.AuthenticateMailLogin(r.Context(), auth.MailLoginOptions{
			Address:   identifier,
			Password:  r.FormValue("password"),
			Source:    loginSource(r),
			UserAgent: r.UserAgent(),
		})
	} else {
		result, err = h.auth.AuthenticatePassword(r.Context(), auth.PasswordLoginOptions{
			Identifier:       identifier,
			Password:         r.FormValue("password"),
			RequiredUserType: requiredType,
			Source:           loginSource(r),
			UserAgent:        r.UserAgent(),
		})
	}
	if err != nil {
		var throttleError *auth.LoginThrottleError
		switch {
		case errors.As(err, &throttleError):
			retrySeconds := int64((throttleError.RetryAfter + time.Second - 1) / time.Second)
			if retrySeconds < 1 {
				retrySeconds = 1
			}
			w.Header().Set("Retry-After", strconv.FormatInt(retrySeconds, 10))
			h.renderTypedLoginPage(w, r, requiredType, http.StatusTooManyRequests, i18n.T(r.Context(), "auth.login.failed"), identifier)
		case errors.Is(err, auth.ErrInvalidCredentials):
			h.renderTypedLoginPage(w, r, requiredType, http.StatusUnauthorized, i18n.T(r.Context(), "auth.login.failed"), identifier)
		case errors.Is(err, auth.ErrSignInMethodNotAllowed):
			h.renderTypedLoginPage(w, r, requiredType, http.StatusForbidden, i18n.T(r.Context(), "auth.login.method_not_allowed"), identifier)
		case errors.Is(err, auth.ErrPasskeySignInRequired):
			h.renderTypedLoginPage(w, r, requiredType, http.StatusForbidden, i18n.T(r.Context(), "auth.login.passkey_required"), identifier)
		default:
			log.Printf("password login failed: %v", err)
			h.renderTypedLoginPage(w, r, requiredType, http.StatusInternalServerError, i18n.T(r.Context(), "auth.login.unavailable"), identifier)
		}
		return
	}

	if result == nil || (result.Session == nil && result.PreAuthChallenge == nil) || (result.Session != nil && result.PreAuthChallenge != nil) {
		log.Printf("password login returned an invalid completion result")
		h.renderTypedLoginPage(w, r, requiredType, http.StatusInternalServerError, i18n.T(r.Context(), "auth.login.unavailable"), identifier)
		return
	}
	if result.PreAuthChallenge != nil {
		challenge := result.PreAuthChallenge
		auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
		auth.ClearPasskeyLoginChallengeCookie(w, h.auth.Config().SecureCookies)
		if requiredType == auth.UserTypeManagement && !isManagementReturnTarget(auth.GetReturnTo(r)) {
			auth.SetReturnToCookie(w, "/admin", h.auth.Config().SecureCookies)
		}
		auth.SetPreAuthCookie(
			w, challenge.Token, h.auth.Config().SecureCookies,
			challenge.ExpiresAt.Sub(challenge.CreatedAt),
		)
		http.Redirect(w, r, primaryAuthenticationContinuationPath(result), http.StatusSeeOther)
		return
	}

	auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
	auth.ClearPasskeyLoginChallengeCookie(w, h.auth.Config().SecureCookies)
	auth.SetSessionCookie(w, result.Session.Token, h.auth.Config().SecureCookies)
	returnTo := h.loginReturnTo(r, requiredType)
	auth.ClearReturnToCookie(w, h.auth.Config().SecureCookies)
	http.Redirect(w, r, returnTo, http.StatusSeeOther)
}

func (h *Handler) handleLoginMFA(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if r.URL.RawQuery != "" {
		http.Redirect(w, r, "/login/mfa", http.StatusSeeOther)
		return
	}
	token := auth.GetPreAuthToken(r)
	if _, enrollmentErr := h.auth.GetMFAEnrollmentState(r.Context(), token, h.auth.Config().BaseURL); enrollmentErr == nil {
		http.Redirect(w, r, "/login/mfa/enroll", http.StatusSeeOther)
		return
	} else if !errors.Is(enrollmentErr, auth.ErrMFAEnrollmentInvalid) {
		log.Printf("read required MFA enrollment continuation: %v", enrollmentErr)
		auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_mfa_enrollment"), http.StatusInternalServerError)
		return
	}
	challenge, err := h.auth.GetActiveMFAChallenge(r.Context(), token, h.auth.Config().BaseURL)
	if err != nil {
		log.Printf("read MFA continuation: %v", err)
		auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_additional_verification"), http.StatusInternalServerError)
		return
	}
	if challenge == nil {
		auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
		loginPath := "/login"
		if isManagementReturnTarget(auth.GetReturnTo(r)) {
			loginPath = "/admin/login"
		}
		http.Redirect(w, r, loginPath, http.StatusSeeOther)
		return
	}
	h.renderLoginMFAContinuationPage(w, r, http.StatusOK, "", h.challengeIsManagement(r, challenge))
}

func (h *Handler) handleLoginMFASubmit(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() {
		http.Error(w, i18n.T(r.Context(), "server.error.not_found"), http.StatusNotFound)
		return
	}
	if r.URL.RawQuery != "" {
		http.Redirect(w, r, "/login/mfa", http.StatusSeeOther)
		return
	}
	management := false
	if challenge, challengeErr := h.auth.GetActiveMFAChallenge(r.Context(), auth.GetPreAuthToken(r), h.auth.Config().BaseURL); challengeErr == nil && challenge != nil {
		management = h.challengeIsManagement(r, challenge)
	}
	r.Body = http.MaxBytesReader(w, r.Body, loginMFAFormMaximumBytes)
	if err := r.ParseForm(); err != nil {
		h.renderLoginMFAContinuationPage(w, r, http.StatusBadRequest, i18n.T(r.Context(), "auth.mfa.code_invalid_used"), management)
		return
	}
	session, err := h.auth.CompleteTOTPLogin(r.Context(), auth.TOTPLoginOptions{
		Token:     auth.GetPreAuthToken(r),
		Code:      r.PostFormValue("code"),
		Origin:    h.auth.Config().BaseURL,
		Source:    loginSource(r),
		UserAgent: r.UserAgent(),
	})
	if err != nil {
		var throttleError *auth.LoginThrottleError
		var validationError *auth.TOTPLoginValidationError
		switch {
		case errors.As(err, &throttleError):
			retrySeconds := int64((throttleError.RetryAfter + time.Second - 1) / time.Second)
			if retrySeconds < 1 {
				retrySeconds = 1
			}
			w.Header().Set("Retry-After", strconv.FormatInt(retrySeconds, 10))
			h.renderLoginMFAContinuationPage(w, r, http.StatusTooManyRequests, i18n.T(r.Context(), "auth.mfa.code_invalid_used"), management)
		case errors.As(err, &validationError) && !validationError.Terminal:
			h.renderLoginMFAContinuationPage(w, r, http.StatusUnauthorized, i18n.T(r.Context(), "auth.mfa.code_invalid_used"), management)
		case errors.Is(err, auth.ErrTOTPLoginChallengeInvalid), errors.As(err, &validationError):
			auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
			loginPath := "/login?error=mfa"
			if management || isManagementReturnTarget(auth.GetReturnTo(r)) {
				loginPath = "/admin/login?error=mfa"
			}
			http.Redirect(w, r, loginPath, http.StatusSeeOther)
		default:
			log.Printf("complete TOTP login: %v", err)
			h.renderLoginMFAContinuationPage(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.login.unavailable"), management)
		}
		return
	}
	if session == nil {
		log.Printf("TOTP login returned no session")
		h.renderLoginMFAContinuationPage(w, r, http.StatusInternalServerError, i18n.T(r.Context(), "auth.login.unavailable"), management)
		return
	}

	auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
	auth.SetSessionCookie(w, session.Token, h.auth.Config().SecureCookies)
	userType := auth.UserTypeWebmail
	if user, userErr := h.auth.GetUserByID(r.Context(), session.UserID); userErr == nil && user != nil {
		userType = user.UserType
	}
	returnTo := h.loginReturnTo(r, userType)
	auth.ClearReturnToCookie(w, h.auth.Config().SecureCookies)
	http.Redirect(w, r, returnTo, http.StatusSeeOther)
}

func (h *Handler) renderTypedLoginPage(w http.ResponseWriter, r *http.Request, userType auth.UserType, status int, message, identifier string) {
	if userType == auth.UserTypeManagement {
		h.renderAdminLoginPage(w, r, status, message, identifier)
		return
	}
	h.renderLoginPage(w, r, status, message, identifier)
}

// renderLoginPage shows the username step, or, with a username, the ways it
// can sign in.
func (h *Handler) renderLoginPage(w http.ResponseWriter, r *http.Request, status int, message, identifier string) {
	data := views.LoginPageData{
		ShowGoogle: h.auth.HasGoogleLogin(), ShowMicrosoft: h.auth.HasMicrosoftLogin(), OIDCName: h.auth.OIDCLoginName(),
		ErrorMessage: message, Identifier: identifier, Personal: h.auth.IsPersonal(),
		MethodsShown: identifier != "", MailAccounts: h.anyMailLogin(r.Context()),
	}
	if data.MethodsShown {
		hasPasskey, err := h.auth.HasPasskeyLogin(r.Context(), identifier, h.auth.Config().BaseURL, loginSource(r))
		if err != nil {
			log.Printf("look up sign-in methods: %v", err)
		}
		data.HasPasskey = hasPasskey
	}
	var page bytes.Buffer
	if err := views.LoginPage(data).Render(r.Context(), &page); err != nil {
		log.Printf("render login page: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_sign_in_page"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = page.WriteTo(w)
}

// handleLoginMethods tells the sign-in page whether a username has a passkey.
// A failed lookup offers only the password.
func (h *Handler) handleLoginMethods(w http.ResponseWriter, r *http.Request) {
	if !h.auth.IsEnabled() {
		http.Error(w, i18n.T(r.Context(), "server.error.not_found"), http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, loginFormMaximumBytes)
	hasPasskey := false
	if err := r.ParseForm(); err == nil {
		hasPasskey, err = h.auth.HasPasskeyLogin(
			r.Context(), boundedLoginIdentifier(r.PostFormValue("identifier")), h.auth.Config().BaseURL, loginSource(r),
		)
		if err != nil {
			log.Printf("look up sign-in methods: %v", err)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"passkey": hasPasskey})
}

func (h *Handler) renderAdminLoginPage(w http.ResponseWriter, r *http.Request, status int, message, identifier string) {
	var page bytes.Buffer
	if err := views.ManagementLoginPage(message, identifier).Render(r.Context(), &page); err != nil {
		log.Printf("render admin sign-in page: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_admin_sign_in_page"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = page.WriteTo(w)
}

func (h *Handler) renderLoginMFAContinuationPage(w http.ResponseWriter, r *http.Request, status int, message string, management bool) {
	var page bytes.Buffer
	factors, err := h.auth.GetMFAContinuationFactors(r.Context(), auth.GetPreAuthToken(r), h.auth.Config().BaseURL)
	if err != nil {
		auth.ClearPreAuthCookie(w, h.auth.Config().SecureCookies)
		loginPath := "/login"
		if management {
			loginPath = "/admin/login"
		}
		http.Redirect(w, r, loginPath, http.StatusSeeOther)
		return
	}
	primarySignIn := i18n.T(r.Context(), "auth.primary.password")
	switch factors.PrimaryMethod {
	case auth.AuthenticationMethodPasskey:
		primarySignIn = i18n.T(r.Context(), "auth.primary.passkey")
	case auth.AuthenticationMethodFederatedGoogle:
		primarySignIn = i18n.T(r.Context(), "auth.primary.google")
		if factors.VerifiedEmail != "" {
			primarySignIn = i18n.T(r.Context(), "auth.primary.google_as", "email", factors.VerifiedEmail)
		}
	case auth.AuthenticationMethodFederatedMicrosoft:
		primarySignIn = i18n.T(r.Context(), "auth.primary.microsoft")
	case auth.AuthenticationMethodFederatedOIDC:
		primarySignIn = i18n.T(r.Context(), "auth.primary.oidc", "provider", h.auth.OIDCLoginName())
	case auth.AuthenticationMethodMailPassword:
		primarySignIn = i18n.T(r.Context(), "auth.primary.mail")
	}
	component := views.LoginMFAContinuationPage(message, views.LoginMFAFactors{Username: factors.Username, HasTOTP: factors.HasTOTP, PrimarySignIn: primarySignIn})
	if management {
		component = views.ManagementMFAContinuationPage(message)
	}
	if err := component.Render(r.Context(), &page); err != nil {
		log.Printf("render password MFA continuation page: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.failed_to_render_additional_verification_page"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = page.WriteTo(w)
}

func (h *Handler) challengeIsManagement(r *http.Request, challenge *auth.PreAuthChallenge) bool {
	if challenge == nil {
		return false
	}
	user, err := h.auth.GetUserByID(r.Context(), challenge.UserID)
	return err == nil && user != nil && user.IsManagement()
}

func (h *Handler) loginReturnTo(r *http.Request, userType auth.UserType) string {
	returnTo := auth.GetReturnTo(r)
	if userType == auth.UserTypeManagement {
		if isManagementReturnTarget(returnTo) {
			return returnTo
		}
		return "/admin"
	}
	if isManagementReturnTarget(returnTo) {
		returnTo = ""
	}
	if returnTo == "" {
		return "/"
	}
	return returnTo
}

func primaryAuthenticationContinuationPath(result *auth.PrimaryAuthenticationResult) string {
	if result != nil && result.MFAEnrollmentRequired {
		return "/login/mfa/enroll"
	}
	return "/login/mfa"
}

func isManagementReturnTarget(target string) bool {
	return target == "/admin" || strings.HasPrefix(target, "/admin/")
}

// loginSource is the client address login throttling and audit record, resolved
// through trusted proxies by httpguard.
func loginSource(r *http.Request) string {
	if address, ok := httpguard.ClientAddressFromContext(r.Context()); ok {
		return address
	}
	return directLoginSource(r.RemoteAddr)
}

func directLoginSource(remoteAddress string) string {
	remoteAddress = strings.TrimSpace(remoteAddress)
	if host, _, err := net.SplitHostPort(remoteAddress); err == nil {
		return strings.Trim(host, "[]")
	}
	return remoteAddress
}

func boundedLoginIdentifier(value string) string {
	value = strings.TrimSpace(strings.ToValidUTF8(value, ""))
	for len(value) > 254 {
		_, size := utf8.DecodeLastRuneInString(value)
		value = value[:len(value)-size]
	}
	return value
}
