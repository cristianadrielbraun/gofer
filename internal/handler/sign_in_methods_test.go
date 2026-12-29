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
	"github.com/cristianadrielbraun/gofer/internal/views"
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

// A change that takes a way to sign in from someone who uses it is
// refused, saying how many people, until the form confirms it. From the
// Users list, which doesn't ask, it's refused.
func TestAdminPagesRefuseTakingAWayToSignInUntilConfirmed(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines-moreau")
	raw, err := policy.SignInMethods.Encode([]string{policy.SignInPasskey})
	if err != nil {
		t.Fatal(err)
	}
	// Field team's policy allows passkeys only, and Ines signs in with a
	// password.
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO password_credentials (user_id, password_hash, created_at, changed_at) VALUES ('ines-moreau', 'password-hash', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-field', 'Field team', 'field team', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-passkeys', 'Passkeys only', 'passkeys only', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-passkeys', ?, ?, CURRENT_TIMESTAMP)`, []any{policy.SignInMethods.Key, string(raw)}},
		{`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-passkeys', 'group', 'g-field', CURRENT_TIMESTAMP)`, nil},
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	members := func() int {
		t.Helper()
		var count int
		if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM directory_group_members WHERE group_id = 'g-field'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	const refusal = "This change would stop 1 person from signing in the way they do now, so it wasn't made."

	bulk := "/admin/users/bulk/add-to-group"
	dialog := bulkDialog(t, stack, sessionCookie, bulk+"?user=ines-moreau")
	fromList := postSecuritySettings(t, stack, bulk, url.Values{"user": {"ines-moreau"}, "group": {"g-field"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, dialog, bulk)}}, sessionCookie)
	if fromList.Code != http.StatusConflict || !strings.Contains(fromList.Body.String(), html.EscapeString(refusal)) || members() != 0 {
		t.Fatalf("add from the Users list = %d %q, %d members", fromList.Code, fromList.Body.String(), members())
	}

	addAction := views.AdminGroupPath("g-field", "members")
	addDialog := getSecuritySettingsPath(t, stack, views.AdminGroupAddPath("g-field", ""), sessionCookie).Body.String()
	add := url.Values{"user_id": {"ines-moreau"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, addDialog, addAction)}}
	asks := postSecuritySettings(t, stack, addAction, add, sessionCookie)
	if body := asks.Body.String(); asks.Code != http.StatusOK || !strings.Contains(body, "data-admin-sign-in-methods-confirm") ||
		!strings.Contains(body, "Take a way to sign in from 1 person?") || !strings.Contains(body, ">ines-moreau</a>") || members() != 0 {
		t.Fatalf("add from the group's page = %d %q, %d members", asks.Code, body, members())
	}
	confirmed := formFields(t, asks.Body.String(), "data-admin-sign-in-methods-confirm")
	if confirmed.Get("user_id") != "ines-moreau" || confirmed.Get("confirm_sign_in_methods") != "1" {
		t.Fatalf("the confirmation sends %v", confirmed)
	}
	if added := postSecuritySettings(t, stack, addAction, confirmed, sessionCookie); added.Code != http.StatusSeeOther || members() != 1 {
		t.Fatalf("confirmed add = %d %q, %d members", added.Code, added.Body.String(), members())
	}
}

// A change that both takes a way to sign in from someone and newly
// requires two-factor sign-in of them asks both, one after the other, each
// carrying the earlier answer.
func TestAdminPagesAskAboutSignInMethodsThenTwoFactor(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "ines-moreau")
	raw, err := policy.SignInMethods.Encode([]string{policy.SignInPasskey})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO password_credentials (user_id, password_hash, created_at, changed_at) VALUES ('ines-moreau', 'password-hash', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-strict', 'Strict', 'strict', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-strict', ?, ?, CURRENT_TIMESTAMP)`, []any{policy.SignInMethods.Key, string(raw)}},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-strict', ?, 'true', CURRENT_TIMESTAMP)`, []any{policy.MFARequired.Key}},
	} {
		if _, err := db.Write().ExecContext(t.Context(), statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	assigned := func() int {
		t.Helper()
		var count int
		if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM policy_assignments WHERE policy_id = 'p-strict'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	assignPath := "/admin/users/ines-moreau/" + views.AdminUserPolicyAssign
	assignDialog := getSecuritySettingsPath(t, stack, views.AdminUserPagePath("ines-moreau", views.AdminUserPolicyAssign, ""), sessionCookie).Body.String()
	first := postSecuritySettings(t, stack, assignPath, url.Values{"policy_id": {"p-strict"}, auth.CSRFFormFieldName: {csrfProofFromForm(t, assignDialog, assignPath)}}, sessionCookie)
	if first.Code != http.StatusOK || !strings.Contains(first.Body.String(), "data-admin-sign-in-methods-confirm") || assigned() != 0 {
		t.Fatalf("assign asks about sign-in methods = %d %q", first.Code, first.Body.String())
	}
	second := postSecuritySettings(t, stack, assignPath, formFields(t, first.Body.String(), "data-admin-sign-in-methods-confirm"), sessionCookie)
	if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), "data-admin-two-factor-confirm") || assigned() != 0 {
		t.Fatalf("then about two-factor sign-in = %d %q", second.Code, second.Body.String())
	}
	answers := formFields(t, second.Body.String(), "data-admin-two-factor-confirm")
	if answers.Get("confirm_sign_in_methods") != "1" || answers.Get("policy_id") != "p-strict" {
		t.Fatalf("the second question forgot the first answer: %v", answers)
	}
	if done := postSecuritySettings(t, stack, assignPath, answers, sessionCookie); done.Code != http.StatusSeeOther || assigned() != 1 {
		t.Fatalf("assigned = %d %q", done.Code, done.Body.String())
	}
}

// Someone who needs a second step and has a passkey but no authenticator
// app is sent to the passkey, with its button on the page, instead of
// being offered an app to set up.
func TestSignInPageAsksForThePasskey(t *testing.T) {
	const message = "Sign in with your passkey instead."
	handler, _, _ := newLocalLoginHandler(t, auth.UserStatusActive, false, true, true, true)
	insertLoginMethodsPasskey(t, handler)
	refused := postLocalLogin(t, handler, "person", localLoginPassword)
	body := refused.Body.String()
	if refused.Code != http.StatusForbidden || !strings.Contains(body, message) ||
		!strings.Contains(body, `data-login-reveal="passkey" data-open="true"`) || len(refused.Result().Cookies()) != 0 {
		t.Fatalf("password with a passkey = %d, cookies %v, %q", refused.Code, refused.Result().Cookies(), body)
	}

	path := federatedLoginFailedPath(&auth.FederatedLoginError{Reason: auth.FederatedLoginFailurePasskeyRequired})
	recorder := httptest.NewRecorder()
	handler.handleLogin(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), message) {
		t.Fatalf("%s = %d %q", path, recorder.Code, recorder.Body.String())
	}
}
