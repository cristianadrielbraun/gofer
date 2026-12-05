package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
	"golang.org/x/oauth2"
)

// startGoogleReset posts form to the reset page's Google button, and
// returns the state Google is sent and the cookie that goes with it.
func startGoogleReset(t *testing.T, stack http.Handler, verifier *enrollmentGoogleVerifier, form url.Values) (string, *http.Cookie) {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, googleResetProvider.path(), strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://gofer.example")
	recorder := httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("Google reset start = %d %q", recorder.Code, recorder.Body.String())
	}
	authorization, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := authorization.Query().Get("state")
	verifier.nonce = authorization.Query().Get("nonce")
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == "gofer_pre_auth" && cookie.MaxAge > 0 && cookie.Value == state && state != "" {
			return state, cookie
		}
	}
	t.Fatalf("Google reset start = %q without its cookie", authorization)
	return "", nil
}

// googleCallback is Google coming back with query.
func googleCallback(stack http.Handler, cookie *http.Cookie, query string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/auth/google/login/callback?"+query, nil)
	request.Host = "gofer.example"
	request.Header.Set("User-Agent", "Reset Browser/1.0")
	request.AddCookie(cookie)
	recorder := httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	return recorder
}

func TestAResetTokenCanLinkGoogleFromTheResetPage(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"application-access-token","token_type":"Bearer","id_token":"signed-id-token"}`)
	}))
	defer provider.Close()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	verifier := &enrollmentGoogleVerifier{}
	manager := auth.NewManager(&auth.Config{
		Enabled: true, BaseURL: "https://gofer.example", SecureCookies: true,
		GoogleLoginClient: &oauth2.Config{
			ClientID: "application-login-client", ClientSecret: "application-login-secret",
			RedirectURL: "https://gofer.example/auth/google/login/callback",
			Scopes:      []string{"openid", "email", "profile"},
			Endpoint:    oauth2.Endpoint{AuthURL: "https://accounts.example/authorize", TokenURL: provider.URL},
		},
	}, db, auth.Dependencies{
		BucketHashKey: []byte("redemption-handler-key-32-bytes!"), GoogleIDTokenVerifier: verifier,
	})
	now := time.Now().UTC().Add(-time.Minute)
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name,
			status, auth_version, user_type, is_admin, created_at, updated_at
		) VALUES
			('admin', 'admin', 'admin', 'Admin', 'active', 1, 'management', 1, ?, ?),
			('ines', 'ines', 'ines', 'Ines Moreau', 'active', 1, 'webmail', 0, ?, ?)`,
		now, now, now, now,
	); err != nil {
		t.Fatal(err)
	}
	giveAdministratorsRoles(t, db.Write())
	adminSession, err := manager.CreateAuthenticatedSession(t.Context(), "admin", "admin browser", auth.AuthenticationMethodPassword, auth.AssuranceLevelMultiFactor)
	if err != nil {
		t.Fatal(err)
	}
	if steppedUp, err := manager.RecordSessionStepUp(t.Context(), "admin", adminSession.ID, auth.AuthenticationMethodTOTP); err != nil || !steppedUp {
		t.Fatalf("administrator step-up = %t, %v", steppedUp, err)
	}
	inesSession, err := manager.CreateAuthenticatedSession(t.Context(), "ines", "old browser", auth.AuthenticationMethodPassword, auth.AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	reset, err := manager.IssueEnrollmentToken(t.Context(), auth.IssueEnrollmentTokenOptions{
		UserID: "ines", CreatedBy: "admin", ActorSessionID: adminSession.ID,
		Purpose: auth.EnrollmentTokenPurposeCredentialReset,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := &Handler{db: db, auth: manager}
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	stack := manager.Middleware(mux)
	tokenUsed := func() bool {
		t.Helper()
		var used bool
		if err := db.Read().QueryRowContext(t.Context(), `SELECT used_at IS NOT NULL FROM user_enrollment_tokens WHERE id = ?`, reset.ID).Scan(&used); err != nil {
			t.Fatal(err)
		}
		return used
	}

	page := httptest.NewRecorder()
	stack.ServeHTTP(page, httptest.NewRequest(http.MethodGet, credentialRedemptionPath, nil))
	if body := page.Body.String(); page.Code != http.StatusOK || !strings.Contains(body, "Reset how you sign in to Gofer") ||
		!strings.Contains(body, `formaction="/account/redeem/google"`) || !strings.Contains(body, "Use Google instead") {
		t.Fatalf("the reset page = %d %q", page.Code, body)
	}

	// Turning Google down comes back to the reset page, with the token unused.
	form := url.Values{"token": {reset.Token}}
	state, cookie := startGoogleReset(t, stack, verifier, form)
	denied := googleCallback(stack, cookie, "state="+url.QueryEscape(state)+"&error=access_denied")
	if denied.Code != http.StatusSeeOther || denied.Header().Get("Location") != credentialRedemptionPath+"?failed=google" || tokenUsed() {
		t.Fatalf("turned down = %d %q, token used %v", denied.Code, denied.Header().Get("Location"), tokenUsed())
	}
	again := httptest.NewRecorder()
	stack.ServeHTTP(again, httptest.NewRequest(http.MethodGet, denied.Header().Get("Location"), nil))
	if !strings.Contains(again.Body.String(), "The token wasn&#39;t used, so you can try again.") {
		t.Fatalf("the reset page after turning Google down = %q", again.Body.String())
	}

	state, cookie = startGoogleReset(t, stack, verifier, form)
	done := googleCallback(stack, cookie, "state="+url.QueryEscape(state)+"&code=authorization-code")
	if done.Code != http.StatusSeeOther || done.Header().Get("Location") != credentialRedemptionCompletePath+"?with=google" {
		t.Fatalf("Google reset callback = %d %q %q", done.Code, done.Header().Get("Location"), done.Body.String())
	}
	signedOut := false
	for _, set := range done.Result().Cookies() {
		if set.Name == "gofer_session" && set.MaxAge > 0 {
			t.Fatal("a Google reset signed someone in")
		}
		signedOut = signedOut || set.Name == "gofer_session" && set.MaxAge < 0
	}
	if !signedOut {
		t.Fatal("a Google reset didn't sign this browser out")
	}
	var linked int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM auth_identities WHERE user_id = 'ines' AND provider = 'google'`).Scan(&linked); err != nil || linked != 1 || !tokenUsed() {
		t.Fatalf("after the reset: linked %d (%v), token used %v", linked, err, tokenUsed())
	}
	if session, err := manager.GetSessionByToken(t.Context(), inesSession.Token); err == nil && session != nil {
		t.Fatal("her old session still works")
	}
	donePage := httptest.NewRecorder()
	stack.ServeHTTP(donePage, httptest.NewRequest(http.MethodGet, credentialRedemptionCompletePath+"?with=google", nil))
	if body := donePage.Body.String(); !strings.Contains(body, "Google linked") || !strings.Contains(body, "Sign in with Google.") {
		t.Fatalf("the done page = %q", body)
	}

	// A used token can't start again.
	used := httptest.NewRequest(http.MethodPost, googleResetProvider.path(), strings.NewReader(form.Encode()))
	used.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	used.Header.Set("Origin", "https://gofer.example")
	refused := httptest.NewRecorder()
	stack.ServeHTTP(refused, used)
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "That reset token is invalid or no longer active.") {
		t.Fatalf("a used token = %d %q", refused.Code, refused.Body.String())
	}
}

func TestResetTokensSayWhatTheyCanSetUp(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines-moreau")
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO password_credentials (user_id, password_hash, created_at, changed_at) VALUES ('ines-moreau', 'password-hash', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	allow := func(methods ...string) {
		t.Helper()
		raw, err := policy.SignInMethods.Encode(methods)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().ExecContext(t.Context(), `INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at, version)
			VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 1)`, policy.DefaultID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().ExecContext(t.Context(), `INSERT OR REPLACE INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP)`,
			policy.DefaultID, policy.SignInMethods.Key, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	dialogPath := "/admin/users/ines-moreau/credential-reset"
	personPage := views.AdminUserPagePath("ines-moreau", "", "")
	dialog := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, dialogPath, sessionCookie).Body.String()
	}
	// hasSubmit says whether the dialog's form has its button: the page
	// behind it has a menu item with the same words.
	hasSubmit := func(body string) bool {
		t.Helper()
		start := strings.Index(body, `action="`+dialogPath+`"`)
		if start < 0 {
			t.Fatalf("no reset form in %q", body)
		}
		form, _, _ := strings.Cut(body[start:], "</form>")
		return strings.Contains(form, `type="submit"`) && strings.Contains(form, "Generate reset token")
	}

	// By default a token can set up a password or a passkey.
	if body := dialog(); !strings.Contains(body, "The token can set up any of these ways for them to sign in: Password, Passkey.") || !hasSubmit(body) {
		t.Fatalf("the dialog without providers = %q", body)
	}

	manager.Config().GoogleLoginClient = &oauth2.Config{ClientID: "client-id"}
	if body := dialog(); !strings.Contains(body, "any of these ways for them to sign in: Password, Passkey, Google.") || !hasSubmit(body) {
		t.Fatalf("the dialog with Google = %q", body)
	}
	manager.Config().MicrosoftLoginTenant = "common"
	manager.Config().MicrosoftLoginClient = &oauth2.Config{ClientID: "microsoft-client-id"}
	if body := dialog(); !strings.Contains(body, "any of these ways for them to sign in: Password, Passkey, Google, Microsoft.") {
		t.Fatalf("the dialog with Google and Microsoft = %q", body)
	}

	// Leaving passwords out, she can't sign in, and a token can link Google.
	allow(policy.SignInGoogle)
	if body := getSecuritySettingsPath(t, stack, personPage, sessionCookie).Body.String(); !strings.Contains(body, "data-admin-user-cant-sign-in-reset") {
		t.Fatalf("her page doesn't offer a reset token: %q", body)
	}
	body := dialog()
	if !strings.Contains(body, "The token can set up one way for them to sign in: Google.") || !hasSubmit(body) {
		t.Fatalf("the dialog with only Google = %q", body)
	}
	issued := postSecuritySettings(t, stack, dialogPath, formFields(t, body, `action="`+dialogPath+`"`), sessionCookie)
	if issued.Code != http.StatusCreated || !strings.Contains(issued.Body.String(), "Use it to set up this way to sign in: Google.") {
		t.Fatalf("issued = %d %q", issued.Code, issued.Body.String())
	}

	// A token can add a passkey for someone whose policies allow only that.
	allow(policy.SignInPasskey)
	if body := getSecuritySettingsPath(t, stack, personPage, sessionCookie).Body.String(); !strings.Contains(body, "data-admin-user-cant-sign-in-reset") {
		t.Fatalf("her page doesn't offer a reset token for a passkey: %q", body)
	}
	if body := dialog(); !strings.Contains(body, "The token can set up one way for them to sign in: Passkey.") || !hasSubmit(body) {
		t.Fatalf("the dialog with only passkeys = %q", body)
	}

	// Allowing only a provider this server doesn't offer, there's nothing
	// for a token to set up.
	allow(policy.SignInOIDC)
	if body := getSecuritySettingsPath(t, stack, personPage, sessionCookie).Body.String(); !strings.Contains(body, "data-admin-user-cant-sign-in-notice") || strings.Contains(body, "data-admin-user-cant-sign-in-reset") {
		t.Fatalf("her page offers a reset token that can't help: %q", body)
	}
	if body := dialog(); !strings.Contains(body, "their policies allow none of these") || hasSubmit(body) {
		t.Fatalf("the dialog with nothing to set up = %q", body)
	}

	// Allowing only passwords, the dialog says nothing more than it did.
	allow(policy.SignInPassword)
	if body := dialog(); strings.Contains(body, "data-admin-reset-ways") || !hasSubmit(body) {
		t.Fatalf("the dialog with only passwords = %q", body)
	}
}

// issueResetToken is a reset token for userID, from an administrator.
func issueResetToken(t *testing.T, manager *auth.Manager, db *storage.DB, userID string) *auth.EnrollmentToken {
	t.Helper()
	now := time.Now().UTC().Add(-time.Minute)
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name,
			status, auth_version, user_type, is_admin, created_at, updated_at
		) VALUES ('admin', 'admin', 'admin', 'Admin', 'active', 1, 'management', 1, ?, ?)`,
		now, now,
	); err != nil {
		t.Fatal(err)
	}
	giveAdministratorsRoles(t, db.Write())
	session, err := manager.CreateAuthenticatedSession(t.Context(), "admin", "admin browser", auth.AuthenticationMethodPassword, auth.AssuranceLevelMultiFactor)
	if err != nil {
		t.Fatal(err)
	}
	if steppedUp, err := manager.RecordSessionStepUp(t.Context(), "admin", session.ID, auth.AuthenticationMethodTOTP); err != nil || !steppedUp {
		t.Fatalf("administrator step-up = %t, %v", steppedUp, err)
	}
	reset, err := manager.IssueEnrollmentToken(t.Context(), auth.IssueEnrollmentTokenOptions{
		UserID: userID, CreatedBy: "admin", ActorSessionID: session.ID,
		Purpose: auth.EnrollmentTokenPurposeCredentialReset,
	})
	if err != nil {
		t.Fatal(err)
	}
	return reset
}

// startProviderReset posts the reset token to provider's button on the reset
// page, and returns the state and nonce it sends the provider, and the
// cookie that goes with them.
func startProviderReset(t *testing.T, stack http.Handler, provider resetProvider, token string) (string, string, *http.Cookie) {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, provider.path(), strings.NewReader(url.Values{"token": {token}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://gofer.example")
	recorder := httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("%s reset start = %d %q", provider.name, recorder.Code, recorder.Body.String())
	}
	authorization, err := url.Parse(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state, nonce := authorization.Query().Get("state"), authorization.Query().Get("nonce")
	for _, cookie := range recorder.Result().Cookies() {
		if cookie.Name == "gofer_pre_auth" && cookie.MaxAge > 0 && cookie.Value == state && state != "" {
			return state, nonce, cookie
		}
	}
	t.Fatalf("%s reset start = %q without its cookie", provider.name, authorization)
	return "", "", nil
}

// A reset token links a Microsoft or organization account the same way it
// links Google, in place of the account the person had there.
func TestResetTokensLinkMicrosoftAndOrganizationAccounts(t *testing.T) {
	tokenServer := func(t *testing.T) *httptest.Server {
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"identity-only-access","token_type":"Bearer","id_token":"signed-id-token"}`)
		}))
		t.Cleanup(server.Close)
		return server
	}
	for _, test := range []struct {
		provider resetProvider
		label    string
		callback string
		stack    func(*testing.T) (*auth.Manager, *storage.DB, http.Handler, func(subject, nonce string))
	}{
		{
			provider: microsoftResetProvider, label: "Microsoft", callback: "/auth/microsoft/login/callback",
			stack: func(t *testing.T) (*auth.Manager, *storage.DB, http.Handler, func(subject, nonce string)) {
				server := tokenServer(t)
				manager, db, stack, verifier := microsoftLoginHandlerStack(t, server.URL)
				withClient := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					stack.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), oauth2.HTTPClient, server.Client())))
				})
				return manager, db, withClient, func(subject, nonce string) {
					verifier.claims.Subject, verifier.claims.Nonce = subject, nonce
				}
			},
		},
		{
			provider: oidcResetProvider, label: "Company SSO", callback: "/auth/oidc/callback",
			stack: func(t *testing.T) (*auth.Manager, *storage.DB, http.Handler, func(subject, nonce string)) {
				server := tokenServer(t)
				manager, db, stack, verifier := oidcLoginHandlerStack(t, server.URL, server.Client())
				return manager, db, stack, func(subject, nonce string) {
					verifier.claims.Subject, verifier.claims.Nonce = subject, nonce
				}
			},
		},
	} {
		t.Run(test.label, func(t *testing.T) {
			manager, db, stack, answer := test.stack(t)
			reset := issueResetToken(t, manager, db, "person")
			tokenUsed := func() bool {
				t.Helper()
				var used bool
				if err := db.Read().QueryRowContext(t.Context(), `SELECT used_at IS NOT NULL FROM user_enrollment_tokens WHERE id = ?`, reset.ID).Scan(&used); err != nil {
					t.Fatal(err)
				}
				return used
			}
			callback := func(cookie *http.Cookie, query string) *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodGet, test.callback+"?"+query, nil)
				request.Host = "gofer.example"
				request.AddCookie(cookie)
				recorder := httptest.NewRecorder()
				stack.ServeHTTP(recorder, request)
				return recorder
			}

			page := httptest.NewRecorder()
			stack.ServeHTTP(page, httptest.NewRequest(http.MethodGet, credentialRedemptionPath, nil))
			if body := page.Body.String(); !strings.Contains(body, `formaction="`+test.provider.path()+`"`) ||
				!strings.Contains(body, "Use "+test.label+" instead") || strings.Contains(body, googleResetProvider.path()) {
				t.Fatalf("the reset page = %q", body)
			}

			// Turning the provider down comes back to the reset page.
			state, _, cookie := startProviderReset(t, stack, test.provider, reset.Token)
			denied := callback(cookie, "state="+url.QueryEscape(state)+"&error=access_denied")
			if location := denied.Header().Get("Location"); location != credentialRedemptionPath+"?failed="+test.provider.name || tokenUsed() {
				t.Fatalf("turned down = %d %q, token used %v", denied.Code, location, tokenUsed())
			}
			again := httptest.NewRecorder()
			stack.ServeHTTP(again, httptest.NewRequest(http.MethodGet, denied.Header().Get("Location"), nil))
			if !strings.Contains(again.Body.String(), "Couldn&#39;t finish with "+test.label+" using that reset token.") {
				t.Fatalf("the reset page after turning it down = %q", again.Body.String())
			}

			// A provider this server doesn't offer has no button to post to.
			unoffered := httptest.NewRequest(http.MethodPost, googleResetProvider.path(), strings.NewReader(url.Values{"token": {reset.Token}}.Encode()))
			unoffered.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			unoffered.Header.Set("Origin", "https://gofer.example")
			refused := httptest.NewRecorder()
			stack.ServeHTTP(refused, unoffered)
			if refused.Code != http.StatusNotFound {
				t.Fatalf("a reset through Google, which isn't offered = %d", refused.Code)
			}

			// Someone else's account is turned away, and the token kept.
			var issuer string
			if err := db.Read().QueryRowContext(t.Context(), `SELECT issuer FROM auth_identities WHERE user_id = 'person'`).Scan(&issuer); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Write().ExecContext(t.Context(), `
				INSERT INTO users (id, username, username_normalized, name, status, auth_version, created_at, updated_at)
				VALUES ('pavel', 'pavel', 'pavel', 'Pavel', 'active', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Write().ExecContext(t.Context(), `
				INSERT INTO auth_identities (id, user_id, provider, issuer, subject, email, email_verified, created_at, linked_at)
				VALUES ('pavel-identity', 'pavel', ?, ?, 'pavel-subject', 'pavel@example.com', 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
				test.provider.name, issuer); err != nil {
				t.Fatal(err)
			}
			state, nonce, cookie := startProviderReset(t, stack, test.provider, reset.Token)
			answer("pavel-subject", nonce)
			taken := callback(cookie, "state="+url.QueryEscape(state)+"&code=authorization-code")
			if location := taken.Header().Get("Location"); location != credentialRedemptionPath+"?taken="+test.provider.name || tokenUsed() {
				t.Fatalf("someone else's account = %d %q, token used %v", taken.Code, location, tokenUsed())
			}
			again = httptest.NewRecorder()
			stack.ServeHTTP(again, httptest.NewRequest(http.MethodGet, taken.Header().Get("Location"), nil))
			if !strings.Contains(again.Body.String(), "That "+test.label+" account is linked to someone else in Gofer.") {
				t.Fatalf("the reset page after someone else's account = %q", again.Body.String())
			}

			state, nonce, cookie = startProviderReset(t, stack, test.provider, reset.Token)
			answer("new-subject", nonce)
			done := callback(cookie, "state="+url.QueryEscape(state)+"&code=authorization-code")
			if location := done.Header().Get("Location"); done.Code != http.StatusSeeOther || location != credentialRedemptionCompletePath+"?with="+test.provider.name {
				t.Fatalf("reset callback = %d %q %q", done.Code, location, done.Body.String())
			}
			for _, set := range done.Result().Cookies() {
				if set.Name == "gofer_session" && set.MaxAge > 0 {
					t.Fatal("a reset signed someone in")
				}
			}
			var subjects string
			if err := db.Read().QueryRowContext(t.Context(), `SELECT group_concat(subject) FROM auth_identities WHERE user_id = 'person'`).Scan(&subjects); err != nil || subjects != "new-subject" || !tokenUsed() {
				t.Fatalf("after the reset: accounts %q (%v), token used %v", subjects, err, tokenUsed())
			}
			donePage := httptest.NewRecorder()
			stack.ServeHTTP(donePage, httptest.NewRequest(http.MethodGet, done.Header().Get("Location"), nil))
			if body := donePage.Body.String(); !strings.Contains(body, test.label+" linked") || !strings.Contains(body, "Sign in with "+test.label+".") {
				t.Fatalf("the done page = %q", body)
			}
		})
	}
}
