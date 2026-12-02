package handler

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const (
	signInMethodNotAllowedMessage = "Your account can't sign in this way. Use another way to sign in, or ask your administrator."
	setUpMethodNotAllowedMessage  = "Your account can't use this way to sign in."
)

// limitPersonSignInMethods gives userID a policy that allows only methods.
func limitPersonSignInMethods(t *testing.T, db *storage.DB, userID string, methods ...string) {
	t.Helper()
	raw, err := policy.SignInMethods.Encode(methods)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-methods', 'Methods', 'methods', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-methods', ?, ?, CURRENT_TIMESTAMP)`, []any{policy.SignInMethods.Key, string(raw)}},
		{`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-methods', 'user', ?, CURRENT_TIMESTAMP)`, []any{userID}},
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLocalLoginSaysALeftOutPasswordIsNotAllowed(t *testing.T) {
	handler, _, db := newLocalLoginHandler(t, auth.UserStatusActive, false, false, true, false)
	limitPersonSignInMethods(t, db, "person", policy.SignInGoogle)

	// A wrong password still gets the usual answer.
	wrong := postLocalLogin(t, handler, "person", "incorrect passphrase")
	if wrong.Code != http.StatusUnauthorized || !strings.Contains(wrong.Body.String(), loginFailureMessage) {
		t.Fatalf("wrong password = %d %q", wrong.Code, wrong.Body.String())
	}
	refused := postLocalLogin(t, handler, "person", localLoginPassword)
	if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), html.EscapeString(signInMethodNotAllowedMessage)) ||
		responseCookie(refused, "gofer_session", true) != nil {
		t.Fatalf("left-out password = %d %q", refused.Code, refused.Body.String())
	}
}

func TestSignInPageSaysARefusedProviderIsNotAllowed(t *testing.T) {
	if got := federatedLoginFailedPath(&auth.FederatedLoginError{Reason: auth.FederatedLoginFailureMethodNotAllowed}); got != "/login?error=method_not_allowed" {
		t.Fatalf("refused provider goes to %q", got)
	}
	if got := federatedLoginFailedPath(&auth.FederatedLoginError{Reason: auth.FederatedLoginFailureIdentityUnknown}); got != "/login?error=auth_failed" {
		t.Fatalf("unknown identity goes to %q", got)
	}
	handler, _, _ := newLocalLoginHandler(t, auth.UserStatusActive, false, false, true, true)
	for path, want := range map[string]string{
		"/login?error=method_not_allowed": signInMethodNotAllowedMessage,
		"/login?error=auth_failed":        "Sign-in could not be completed. Please try again.",
	} {
		recorder := httptest.NewRecorder()
		handler.handleLogin(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), html.EscapeString(want)) {
			t.Fatalf("%s = %d %q", path, recorder.Code, recorder.Body.String())
		}
	}
}

func TestGoogleIdentityLinkSaysALeftOutGoogleIsNotAllowed(t *testing.T) {
	manager, db, stack, sessionCookie, verifier := googleIdentityLinkHandlerStack(t)
	preAuthCookie, state := startGoogleIdentityLinkHandlerFlow(t, manager, stack, sessionCookie, verifier)
	// Left out while the person is at Google.
	limitPersonSignInMethods(t, db, "person", policy.SignInPassword)
	callback := googleCallbackRequest("/auth/google/login/callback?state=" + url.QueryEscape(state) + "&code=authorization-code")
	callback.AddCookie(sessionCookie)
	callback.AddCookie(preAuthCookie)
	completed := httptest.NewRecorder()
	stack.ServeHTTP(completed, callback)
	if completed.Code != http.StatusSeeOther || completed.Header().Get("Location") != securityMethodNotAllowedPath {
		t.Fatalf("left-out Google link = %d %q", completed.Code, completed.Header().Get("Location"))
	}
	page := getSecuritySettingsPath(t, stack, securityMethodNotAllowedPath, sessionCookie)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), html.EscapeString(setUpMethodNotAllowedMessage)) {
		t.Fatalf("security page after a left-out link = %d %q", page.Code, page.Body.String())
	}
	// Asking again is refused before going to Google.
	started := postSecuritySettings(t, stack, securityGoogleIdentityLinkPath, url.Values{
		auth.CSRFFormFieldName: {csrfProofForSession(t, manager, sessionCookie.Value, securityGoogleIdentityLinkPath)},
	}, sessionCookie)
	if started.Code != http.StatusSeeOther || started.Header().Get("Location") != securityMethodNotAllowedPath {
		t.Fatalf("start a left-out Google link = %d %q", started.Code, started.Header().Get("Location"))
	}
	var linked int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM auth_identities`).Scan(&linked); err != nil || linked != 0 {
		t.Fatalf("linked identities = %d, %v", linked, err)
	}
}

func TestInvitationSaysALeftOutPasswordIsNotAllowed(t *testing.T) {
	_, db, stack, token := enrollmentRedemptionStack(t, auth.UserStatusPending, auth.EnrollmentTokenPurposeEnrollment)
	limitPersonSignInMethods(t, db, "person", policy.SignInGoogle)
	recorder := postPasswordToken(stack, invitationEnrollmentPath, token.Token, enrollmentRedemptionTestPassword, enrollmentRedemptionTestPassword)
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), html.EscapeString(setUpMethodNotAllowedMessage)) {
		t.Fatalf("left-out invitation password = %d %q", recorder.Code, recorder.Body.String())
	}
	var status auth.UserStatus
	var passwords int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT status FROM users WHERE id = 'person'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM password_credentials WHERE user_id = 'person'`).Scan(&passwords); err != nil {
		t.Fatal(err)
	}
	if status != auth.UserStatusPending || passwords != 0 {
		t.Fatalf("after a refused invitation password: status %q, passwords %d", status, passwords)
	}
}
