package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"golang.org/x/oauth2"
)

func newAccountOAuthFlowTestHandler(t *testing.T) (*Handler, *mailauth.Service, *storage.DB) {
	t.Helper()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	manager := auth.NewManager(&auth.Config{Enabled: true, BaseURL: "https://gofer.example"}, db)
	mailCredentials := mailauth.New(&mailauth.Config{
		Enabled: true, BaseURL: "https://gofer.example",
		GoogleClient: &oauth2.Config{
			ClientID: "client-id",
			Endpoint: oauth2.Endpoint{AuthURL: "https://accounts.example/authorize"},
		},
	}, db, testMailboxCredentialKey)
	return &Handler{db: db, auth: manager, mailboxAuth: mailCredentials}, mailCredentials, db
}

func accountOAuthUserRequest(req *http.Request, userID, sessionToken string) *http.Request {
	req.AddCookie(&http.Cookie{Name: "gofer_session", Value: sessionToken})
	return req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: userID, Username: userID}))
}

func TestPasswordAuthenticatedUserCanStartMailboxAuthorization(t *testing.T) {
	h, manager, db := newAccountOAuthFlowTestHandler(t)
	if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized, name) VALUES ('user', 'user', 'user', 'User')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	session, err := h.auth.CreateAuthenticatedSession(
		t.Context(), "user", "Password Browser", auth.AuthenticationMethodPassword, auth.AssuranceLevelSingleFactor,
	)
	if err != nil {
		t.Fatalf("create password-authenticated session: %v", err)
	}
	const authorizePath = "/api/accounts/oauth2/authorize"
	form := url.Values{
		"provider":      {providers.ProviderGmail},
		"email_address": {"user@gmail.com"},
		"display_name":  {"User Gmail"},
		"flow_action":   {"add"},
		auth.CSRFFormFieldName: {
			csrfProofForSession(t, h.auth, session.Token, authorizePath),
		},
	}
	req := httptest.NewRequest(http.MethodPost, authorizePath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
	rec := httptest.NewRecorder()

	h.auth.Middleware(http.HandlerFunc(h.handleAccountOAuthAuthorize)).ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d body = %q, want redirect", rec.Code, rec.Body.String())
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse redirect: %v", err)
	}
	state := location.Query().Get("state")
	if state == "" {
		t.Fatal("OAuth redirect is missing state")
	}
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "oauth_account_state" || cookie.Name == "oauth_account_form" {
			t.Fatalf("legacy OAuth account cookie %q was set", cookie.Name)
		}
	}
	flow, err := manager.ConsumeAccountOAuthFlow(req.Context(), state, "user", session.Token, providers.ProviderGmail)
	if err != nil {
		t.Fatalf("ConsumeAccountOAuthFlow() error = %v", err)
	}
	if flow.FormData["email_address"] != "user@gmail.com" || flow.FormData["display_name"] != "User Gmail" || flow.FormData["flow_action"] != "add" {
		t.Fatalf("stored form data = %#v", flow.FormData)
	}
}

func TestAccountOAuthSuccessRedirectMatchesFlowAction(t *testing.T) {
	if got := accountOAuthSuccessRedirect(map[string]string{"flow_action": "add"}); got != "/settings/accounts?account_added=1" {
		t.Fatalf("add redirect = %q", got)
	}
	if got := accountOAuthSuccessRedirect(map[string]string{"flow_action": "reconnect"}); got != "/settings/accounts?account_reconnected=1" {
		t.Fatalf("reconnect redirect = %q", got)
	}
	if got := accountOAuthSuccessRedirect(nil); got != "/settings/accounts?account_added=1" {
		t.Fatalf("default redirect = %q", got)
	}
}

func TestReadAccountOAuthCallbackUsesBoundFlowUser(t *testing.T) {
	h, manager, db := newAccountOAuthFlowTestHandler(t)
	if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized, name) VALUES ('user', 'user', 'user', 'User')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	state, err := manager.CreateAccountOAuthFlow(t.Context(), "user", "session-token", providers.ProviderGmail, map[string]string{"email_address": "user@gmail.com"})
	if err != nil {
		t.Fatalf("CreateAccountOAuthFlow() error = %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/auth/google/mailbox/callback?state="+url.QueryEscape(state)+"&code=auth-code", nil)
	req = accountOAuthUserRequest(req, "user", "session-token")
	rec := httptest.NewRecorder()

	flow, code, ok := h.readAccountOAuthCallback(rec, req, "test callback", providers.ProviderGmail)

	if !ok || code != "auth-code" {
		t.Fatalf("readAccountOAuthCallback() ok = %v code = %q response = %q", ok, code, rec.Body.String())
	}
	if flow.UserID != "user" || flow.FormData["email_address"] != "user@gmail.com" {
		t.Fatalf("callback flow = %#v", flow)
	}
}

// A reconnect started from a page goes back to it, but only within Gofer.
func TestAccountOAuthReturnPath(t *testing.T) {
	for path, want := range map[string]string{
		"/calendar?view=week":     "/calendar?view=week",
		"//evil.example/x":        "",
		"https://evil.example/":   "",
		"/\\evil.example":         "",
		"calendar":                "",
		"/calendar\r\nX-Bad: yes": "",
	} {
		if got := accountOAuthReturnPath(path); got != want {
			t.Fatalf("%q = %q, want %q", path, got, want)
		}
	}
	if got := accountOAuthSuccessRedirect(map[string]string{"flow_action": "reconnect", "return_to": "/calendar"}); got != "/calendar" {
		t.Fatalf("reconnect back to Calendar = %q", got)
	}
	if got := accountOAuthSuccessRedirect(map[string]string{"flow_action": "add", "return_to": "/calendar"}); got != "/settings/accounts?account_added=1" {
		t.Fatalf("an added account went to %q", got)
	}
}

// Signing an account in again is bound to its Google or Microsoft account.
// When that matches, a new address is the account's new address, as after its
// primary alias changed. Another Google or Microsoft account is refused, and
// adding an account, or signing in one saved before Gofer kept that account
// ID, needs the address asked for.
func TestOAuthSignInFollowsTheAccountsNewAddress(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address, display_name, auth_method) VALUES
		('lena-outlook', 'owner', 'outlook', 'ms-lena', 'lena@example.com', 'Lena', 'oauth2'),
		('robin-outlook', 'owner', 'outlook', '', 'robin@example.com', 'Robin', 'oauth2'),
		('other-outlook', 'attacker', 'outlook', 'ms-other', 'other@example.com', 'Other', 'oauth2')`); err != nil {
		t.Fatal(err)
	}
	reconnect := func(id, asked string) map[string]string {
		return map[string]string{"flow_action": "reconnect", "account_id": id, "email_address": asked}
	}
	for _, tc := range []struct {
		name           string
		flow           map[string]string
		subject, email string
		want           string
	}{
		{"same Microsoft account, new address", reconnect("lena-outlook", "lena@example.com"), "ms-lena", "lena.vale@example.com", ""},
		{"another Microsoft account", reconnect("lena-outlook", "lena@example.com"), "ms-other", "lena@example.com", "oauth_identity_mismatch"},
		{"someone else's account", reconnect("other-outlook", "other@example.com"), "ms-other", "other@example.com", "oauth_identity_mismatch"},
		{"older account, new address", reconnect("robin-outlook", "robin@example.com"), "ms-robin", "robin.ash@example.com", "oauth_email_mismatch"},
		{"older account, same address", reconnect("robin-outlook", "robin@example.com"), "ms-robin", "Robin@example.com", ""},
		{"adding, another address", map[string]string{"flow_action": "add", "email_address": "lena@example.com"}, "ms-lena", "lena.vale@example.com", "oauth_email_mismatch"},
		{"adding, no address asked", map[string]string{"flow_action": "add"}, "ms-lena", "lena.vale@example.com", ""},
	} {
		got, err := h.oauthSignInMismatch(ctx, "owner", tc.flow, providers.ProviderOutlook, tc.subject, tc.email)
		if err != nil || got != tc.want {
			t.Errorf("%s: oauthSignInMismatch() = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}

	id, err := h.createOrUpdateOAuthMailAccount(ctx, "owner", providers.OutlookAccountRequest("lena.vale@example.com", "Lena", "ms-lena"))
	if err != nil || id != "lena-outlook" {
		t.Fatalf("createOrUpdateOAuthMailAccount() = %q, %v; want lena-outlook", id, err)
	}
	var address string
	if err := db.Read().QueryRowContext(ctx, `SELECT email_address FROM accounts WHERE id = 'lena-outlook'`).Scan(&address); err != nil || address != "lena.vale@example.com" {
		t.Fatalf("address after signing in again = %q, %v", address, err)
	}
}
