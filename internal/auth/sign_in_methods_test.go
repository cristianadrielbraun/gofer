package auth

import (
	"context"
	"database/sql"
	"errors"
	"math/bits"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// limitSignInMethods gives people a policy that allows only methods, or
// changes what it allows when they already have it.
func limitSignInMethods(t *testing.T, manager *Manager, methods []string, userIDs ...string) {
	t.Helper()
	raw, err := policy.SignInMethods.Encode(methods)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.db.Write().ExecContext(t.Context(), `
		INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at)
		VALUES ('p-methods', 'Methods', 'methods', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.db.Write().ExecContext(t.Context(), `
		INSERT OR REPLACE INTO policy_values (policy_id, setting_key, value_json, updated_at)
		VALUES ('p-methods', ?, ?, CURRENT_TIMESTAMP)`, policy.SignInMethods.Key, string(raw)); err != nil {
		t.Fatal(err)
	}
	for _, userID := range userIDs {
		if _, err := manager.db.Write().ExecContext(t.Context(), `
			INSERT OR IGNORE INTO policy_assignments (policy_id, target_kind, target_id, created_at)
			VALUES ('p-methods', 'user', ?, CURRENT_TIMESTAMP)`, userID); err != nil {
			t.Fatal(err)
		}
	}
}

// refusedMethodEvents counts the events recording a refused method.
func refusedMethodEvents(t *testing.T, manager *Manager, kind AuthEventType, method AuthenticationMethod) int {
	t.Helper()
	var count int
	if err := manager.db.Read().QueryRowContext(t.Context(), `
		SELECT COUNT(*) FROM auth_events
		WHERE event_type = ? AND success = 0 AND reason = ? AND json_extract(metadata_json, '$.method') = ?`,
		kind, AuthEventReasonMethodNotAllowed, method,
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func countRows(t *testing.T, manager *Manager, query string, args ...any) int {
	t.Helper()
	var count int
	if err := manager.db.Read().QueryRowContext(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestSignInMethodSetLimitsStartingAndVerifyingOnly(t *testing.T) {
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	everything := resolveAuthenticationPolicy(1, false, false, false)
	limited := everything
	limited.SignInMethods = signInWithPassword
	for _, method := range []AuthenticationMethod{
		AuthenticationMethodPassword, AuthenticationMethodPasskey, AuthenticationMethodFederatedGoogle,
		AuthenticationMethodFederatedMicrosoft, AuthenticationMethodFederatedOIDC,
		AuthenticationMethodTOTP, AuthenticationMethodRecoveryCode,
	} {
		if !everything.allowsSignInMethod(method) || !everything.allowsStepUpMethod(method) {
			t.Fatalf("with nothing set, %q isn't allowed", method)
		}
		// The second steps aren't in the list, so they're always allowed.
		want := method == AuthenticationMethodPassword || method == AuthenticationMethodTOTP || method == AuthenticationMethodRecoveryCode
		if limited.allowsSignInMethod(method) != want || limited.allowsStepUpMethod(method) != want {
			t.Fatalf("limited to the password, %q allowed = %t, %t", method, limited.allowsSignInMethod(method), limited.allowsStepUpMethod(method))
		}
	}
	session := &Session{AssuranceLevel: AssuranceLevelSingleFactor, StepUpAt: &now, StepUpMethod: AuthenticationMethodFederatedGoogle}
	if !hasRecentSecurityStepUp(session, everything, now) || hasRecentSecurityStepUp(session, limited, now) {
		t.Fatal("verifying with Google counted where the policies leave it out, or didn't where they don't")
	}

	// Every value the setting can be stored as reads as exactly its methods.
	for _, raw := range policy.SignInMethods.Subsets() {
		set, err := parseSignInMethodSet(raw)
		methods, decodeErr := policy.ParseSignInMethods(raw)
		if err != nil || decodeErr != nil || set == 0 || set&^everySignInMethod != 0 || bits.OnesCount8(uint8(set)) != len(methods) {
			t.Fatalf("parseSignInMethodSet(%s) = %b, %v", raw, set, err)
		}
	}
}

func TestSignInMethodsWithNothingSetChangeNothing(t *testing.T) {
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{
		ids: []string{"plain-session"}, tokens: []string{"plain-session-token"},
	})
	insertPasswordLoginUser(t, manager, "person", "person", UserStatusActive, false, false, false, currentPasswordLoginHash(t), now)
	// A policy that sets something else leaves every method.
	for _, statement := range []string{
		`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-other', 'Other', 'other', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-other', 'auth.mfa_required', 'false', CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-other', 'user', 'person', CURRENT_TIMESTAMP)`,
	} {
		if _, err := manager.db.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := manager.loadAuthenticationPolicy(t.Context(), manager.db.Read(), "person", 0)
	if err != nil || loaded.SignInMethods != everySignInMethod {
		t.Fatalf("policy with nothing set = %b, %v", loaded.SignInMethods, err)
	}
	if methods, err := userSignInMethods(t.Context(), manager.db.Read(), "person"); err != nil || methods != everySignInMethod {
		t.Fatalf("userSignInMethods(nothing set) = %b, %v", methods, err)
	}
	result, err := manager.AuthenticatePassword(t.Context(), PasswordLoginOptions{
		Identifier: "person", Password: passwordLoginTestPassword, Source: "198.51.100.7",
	})
	if err != nil || result == nil || result.Session == nil {
		t.Fatalf("AuthenticatePassword(nothing set) = %#v, %v", result, err)
	}
}

func TestPasswordSignInRefusesALeftOutPasswordOnlyOnceItMatches(t *testing.T) {
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{})
	insertPasswordLoginUser(t, manager, "person", "person", UserStatusActive, false, false, false, currentPasswordLoginHash(t), now)
	limitSignInMethods(t, manager, []string{policy.SignInGoogle}, "person")

	// A wrong password says nothing about the policies.
	if _, err := manager.AuthenticatePassword(t.Context(), PasswordLoginOptions{
		Identifier: "person", Password: "not the right passphrase", Source: "198.51.100.7",
	}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password error = %v", err)
	}
	result, err := manager.AuthenticatePassword(t.Context(), PasswordLoginOptions{
		Identifier: "person", Password: passwordLoginTestPassword, Source: "198.51.100.7",
	})
	if !errors.Is(err, ErrSignInMethodNotAllowed) || result != nil {
		t.Fatalf("AuthenticatePassword(left out) = %#v, %v", result, err)
	}
	if sessions := countRows(t, manager, `SELECT COUNT(*) FROM sessions`); sessions != 0 {
		t.Fatalf("a refused password made %d sessions", sessions)
	}
	if refused := refusedMethodEvents(t, manager, AuthEventLoginFailed, AuthenticationMethodPassword); refused != 1 {
		t.Fatalf("refused password events = %d", refused)
	}
}

func TestAdministratorsAreNotLimitedBySignInMethods(t *testing.T) {
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{
		ids: []string{"admin-challenge"}, tokens: []string{"admin-challenge-token"},
	})
	insertPasswordLoginUser(t, manager, "admin", "admin", UserStatusActive, true, false, false, currentPasswordLoginHash(t), now)
	insertPolicyTestTOTP(t, manager, "admin", now)
	limitSignInMethods(t, manager, []string{policy.SignInGoogle}, "admin")
	result, err := manager.AuthenticatePassword(t.Context(), PasswordLoginOptions{
		Identifier: "admin", Password: passwordLoginTestPassword, Source: "198.51.100.7",
	})
	if err != nil || result == nil || result.PreAuthChallenge == nil {
		t.Fatalf("AuthenticatePassword(administrator) = %#v, %v", result, err)
	}
	if methods, err := userSignInMethods(t.Context(), manager.db.Read(), "admin"); err != nil || methods != everySignInMethod {
		t.Fatalf("userSignInMethods(administrator) = %b, %v", methods, err)
	}
}

func TestPasskeySignInRefusesALeftOutPasskey(t *testing.T) {
	fixture := newPasskeyAuthenticationFixture(t, 7)
	manager := fixture.manager
	if offered, err := manager.HasPasskeyLogin(t.Context(), fixture.userID, "https://gofer.example", "198.51.100.20"); err != nil || !offered {
		t.Fatalf("HasPasskeyLogin(allowed) = %t, %v", offered, err)
	}
	started, err := manager.StartPasskeyLogin(t.Context(), fixture.userID, "https://gofer.example", "198.51.100.20")
	if err != nil {
		t.Fatal(err)
	}
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, fixture.userID)
	if offered, err := manager.HasPasskeyLogin(t.Context(), fixture.userID, "https://gofer.example", "198.51.100.20"); err != nil || offered {
		t.Fatalf("HasPasskeyLogin(left out) = %t, %v", offered, err)
	}
	result, err := manager.FinishPasskeyLogin(
		t.Context(), started.Challenge.Token, "https://gofer.example", []byte(`{"assertion":true}`), "198.51.100.20", "Browser",
	)
	if !errors.Is(err, ErrSignInMethodNotAllowed) || result != nil {
		t.Fatalf("FinishPasskeyLogin(left out) = %#v, %v", result, err)
	}
	if sessions := countRows(t, manager, `SELECT COUNT(*) FROM sessions`); sessions != 0 {
		t.Fatalf("a refused passkey made %d sessions", sessions)
	}
	if open := countRows(t, manager, `SELECT COUNT(*) FROM auth_challenges WHERE id = ? AND consumed_at IS NULL`, started.Challenge.ID); open != 0 {
		t.Fatal("a refused passkey request can be tried again")
	}
	if refused := refusedMethodEvents(t, manager, AuthEventLoginFailed, AuthenticationMethodPasskey); refused != 1 {
		t.Fatalf("refused passkey events = %d", refused)
	}
}

func TestPasskeyVerificationRefusesALeftOutPasskey(t *testing.T) {
	fixture := newPasskeyAuthenticationFixture(t, 11)
	manager := fixture.manager
	staleAt := fixture.clock.now.Add(-securityStepUpMaximumAge - time.Second)
	insertGoogleLinkSession(t, manager, fixture.userID, "verify-session", "verify-session-token", staleAt, fixture.clock.now)

	// Asked when it starts...
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, fixture.userID)
	if started, err := manager.StartPasskeyStepUp(t.Context(), "verify-session-token", "https://gofer.example", "198.51.100.30"); !errors.Is(err, ErrSignInMethodNotAllowed) || started != nil {
		t.Fatalf("StartPasskeyStepUp(left out) = %#v, %v", started, err)
	}
	// ...and again when the passkey answers.
	limitSignInMethods(t, manager, []string{policy.SignInPassword, policy.SignInPasskey})
	started, err := manager.StartPasskeyStepUp(t.Context(), "verify-session-token", "https://gofer.example", "198.51.100.30")
	if err != nil {
		t.Fatal(err)
	}
	limitSignInMethods(t, manager, []string{policy.SignInPassword})
	if err := manager.FinishPasskeyStepUp(
		t.Context(), started.Challenge.Token, "verify-session-token", "https://gofer.example",
		[]byte(`{"assertion":true}`), "198.51.100.30", "Browser",
	); !errors.Is(err, ErrSignInMethodNotAllowed) {
		t.Fatalf("FinishPasskeyStepUp(left out) error = %v", err)
	}
	session, err := manager.GetSessionByToken(t.Context(), "verify-session-token")
	if err != nil || session == nil || session.StepUpAt == nil || !session.StepUpAt.Equal(staleAt) {
		t.Fatalf("a refused passkey verified the session: %#v, %v", session, err)
	}
	if open := countRows(t, manager, `SELECT COUNT(*) FROM auth_challenges WHERE id = ? AND consumed_at IS NULL`, started.Challenge.ID); open != 0 {
		t.Fatal("a refused passkey verification can be tried again")
	}
	if refused := refusedMethodEvents(t, manager, AuthEventStepUpFailed, AuthenticationMethodPasskey); refused != 1 {
		t.Fatalf("refused passkey verification events = %d", refused)
	}
}

func TestFederatedSignInRefusesALeftOutProvider(t *testing.T) {
	for _, test := range []struct {
		method  AuthenticationMethod
		allowed string
	}{
		{AuthenticationMethodFederatedGoogle, policy.SignInGoogle},
		{AuthenticationMethodFederatedMicrosoft, policy.SignInMicrosoft},
		{AuthenticationMethodFederatedOIDC, policy.SignInOIDC},
	} {
		t.Run(string(test.method), func(t *testing.T) {
			now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
			manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{
				ids: []string{"federated-session"}, tokens: []string{"federated-session-token"},
			})
			insertActiveUser(t, manager, "person", false, now)
			limitSignInMethods(t, manager, []string{policy.SignInPassword}, "person")
			used := false
			useAnswer := func(*sql.Tx, time.Time) error {
				used = true
				return nil
			}
			result, err := manager.completeFederatedPrimaryAuthenticationWithTransition(t.Context(), "person", "Browser", test.method, useAnswer)
			if !errors.Is(err, ErrSignInMethodNotAllowed) || result != nil {
				t.Fatalf("federated sign-in (left out) = %#v, %v", result, err)
			}
			if !used {
				t.Fatal("the provider's answer to a refused sign-in wasn't used up")
			}
			if sessions := countRows(t, manager, `SELECT COUNT(*) FROM sessions`); sessions != 0 {
				t.Fatalf("a refused provider made %d sessions", sessions)
			}
			if refused := refusedMethodEvents(t, manager, AuthEventLoginFailed, test.method); refused != 1 {
				t.Fatalf("refused provider events = %d", refused)
			}

			limitSignInMethods(t, manager, []string{policy.SignInPassword, test.allowed})
			result, err = manager.completeFederatedPrimaryAuthenticationWithTransition(t.Context(), "person", "Browser", test.method, useAnswer)
			if err != nil || result == nil || result.Session == nil {
				t.Fatalf("federated sign-in (allowed) = %#v, %v", result, err)
			}
		})
	}
}

func TestGoogleSignInSaysTheMethodIsNotAllowed(t *testing.T) {
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{})
	insertActiveUser(t, manager, "person", false, now)
	insertLinkedGoogleIdentity(t, manager, "google-identity", "person", "google-subject", "alex@example.com", now)
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, "person")
	claims := &GoogleIDTokenClaims{Subject: "google-subject", Email: "alex@example.com", EmailVerified: true}
	if _, result, err := manager.authenticateGoogleIdentity(t.Context(), claims, "Browser"); result != nil ||
		FederatedLoginReason(err) != FederatedLoginFailureMethodNotAllowed {
		t.Fatalf("authenticateGoogleIdentity(left out) = %#v, %v", result, err)
	}
}

func TestSecondStepRefusesAFirstStepLeftOutMeanwhile(t *testing.T) {
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	manager, secret, _ := prepareTOTPLoginManager(t, now, secureTokenGenerator{})
	if _, err := manager.db.Write().ExecContext(t.Context(), `UPDATE users SET user_type = 'webmail', is_admin = 0 WHERE id = ?`, totpLoginTestUserID); err != nil {
		t.Fatal(err)
	}
	insertTOTPLoginChallenge(t, manager, "totp-challenge", "totp-challenge-token", now, 3)
	// The password was the first step; the policy leaves it out before the
	// code comes.
	limitSignInMethods(t, manager, []string{policy.SignInGoogle}, totpLoginTestUserID)
	if factors, err := manager.GetMFAContinuationFactors(t.Context(), "totp-challenge-token", totpLoginTestOrigin); !errors.Is(err, ErrMFAContinuationInvalid) {
		t.Fatalf("GetMFAContinuationFactors(left out) = %#v, %v", factors, err)
	}
	if challenge, err := manager.GetActiveMFAChallenge(t.Context(), "totp-challenge-token", totpLoginTestOrigin); err != nil || challenge != nil {
		t.Fatalf("GetActiveMFAChallenge(left out) = %#v, %v", challenge, err)
	}
	if session, err := completeTOTPLogin(t, manager, "totp-challenge-token", setupTOTPCode(t, secret, now)); !errors.Is(err, ErrTOTPLoginChallengeInvalid) || session != nil {
		t.Fatalf("CompleteTOTPLogin(left out) = %#v, %v", session, err)
	}
	limitSignInMethods(t, manager, []string{policy.SignInGoogle, policy.SignInPassword})
	if session, err := completeTOTPLogin(t, manager, "totp-challenge-token", setupTOTPCode(t, secret, now)); err != nil || session == nil {
		t.Fatalf("CompleteTOTPLogin(allowed) = %#v, %v", session, err)
	}
}

func TestALeftOutPasskeyIsNotTheSecondStep(t *testing.T) {
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{})
	insertActiveUser(t, manager, "person", false, now)
	if _, err := manager.db.Write().ExecContext(t.Context(), `UPDATE users SET mfa_required = 1, mfa_passkey_counts = 1 WHERE id = 'person'`); err != nil {
		t.Fatal(err)
	}
	loaded, err := manager.loadAuthenticationPolicy(t.Context(), manager.db.Read(), "person", 0)
	if err != nil || !loaded.PasskeyCountsAsSecondFactor {
		t.Fatalf("passkey second step (allowed) = %#v, %v", loaded, err)
	}
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, "person")
	loaded, err = manager.loadAuthenticationPolicy(t.Context(), manager.db.Read(), "person", 0)
	if err != nil || loaded.PasskeyCountsAsSecondFactor || !loaded.PasskeyTOTPRequired {
		t.Fatalf("passkey second step (left out) = %#v, %v", loaded, err)
	}
}

func TestALeftOutPasskeyCanNotBeAdded(t *testing.T) {
	fixture := newPasskeyTestFixture(t, false)
	manager := fixture.manager
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, "passkey-user")
	if options, err := manager.StartPasskeyRegistration(t.Context(), fixture.session.Token, "https://gofer.example", "Laptop"); !errors.Is(err, ErrSignInMethodNotAllowed) || options != nil {
		t.Fatalf("StartPasskeyRegistration(left out) = %#v, %v", options, err)
	}
	// Left out between asking the browser and its answer.
	limitSignInMethods(t, manager, []string{policy.SignInPassword, policy.SignInPasskey})
	options, err := manager.StartPasskeyRegistration(t.Context(), fixture.session.Token, "https://gofer.example", "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	limitSignInMethods(t, manager, []string{policy.SignInPassword})
	if summary, err := manager.FinishPasskeyRegistration(
		t.Context(), options.Challenge.Token, fixture.session.Token, "https://gofer.example", []byte(`{"attestation":true}`), "Browser",
	); !errors.Is(err, ErrSignInMethodNotAllowed) || summary != nil {
		t.Fatalf("FinishPasskeyRegistration(left out) = %#v, %v", summary, err)
	}
	if saved := countRows(t, manager, `SELECT COUNT(*) FROM webauthn_credentials`); saved != 0 {
		t.Fatalf("a left-out passkey was saved: %d", saved)
	}
}

func TestALeftOutProviderCanNotBeLinked(t *testing.T) {
	now := time.Date(2026, time.August, 15, 10, 0, 0, 0, time.UTC)
	manager, _, sessionToken := prepareGoogleIdentityLink(t, []string{"challenge-id", "identity-id", "event-id"}, now)
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, "person")
	if start, err := manager.BeginGoogleIdentityLink(t.Context(), sessionToken); !errors.Is(err, ErrSignInMethodNotAllowed) || start != nil {
		t.Fatalf("BeginGoogleIdentityLink(left out) = %#v, %v", start, err)
	}
	// Left out while the person is at Google.
	limitSignInMethods(t, manager, []string{policy.SignInPassword, policy.SignInGoogle})
	start, err := manager.BeginGoogleIdentityLink(t.Context(), sessionToken)
	if err != nil {
		t.Fatal(err)
	}
	limitSignInMethods(t, manager, []string{policy.SignInPassword})
	manager.googleIDTokenVerifier = googleIDTokenVerifierFunc(func(context.Context, string) (*GoogleIDTokenClaims, error) {
		return &GoogleIDTokenClaims{Subject: "google-subject", Nonce: start.Challenge.Nonce, Email: "alex@example.com", EmailVerified: true}, nil
	})
	if identity, err := manager.CompleteGoogleIdentityLink(
		googleOAuthTestContext(t), start.Challenge.Token, sessionToken, "authorization-code", "Browser",
	); !errors.Is(err, ErrSignInMethodNotAllowed) || identity != nil {
		t.Fatalf("CompleteGoogleIdentityLink(left out) = %#v, %v", identity, err)
	}
	if linked := countRows(t, manager, `SELECT COUNT(*) FROM auth_identities`); linked != 0 {
		t.Fatalf("a left-out provider was linked: %d", linked)
	}
}

func TestInvitationsCanNotSetALeftOutPassword(t *testing.T) {
	for _, purpose := range []EnrollmentTokenPurpose{EnrollmentTokenPurposeEnrollment, EnrollmentTokenPurposeCredentialReset} {
		t.Run(string(purpose), func(t *testing.T) {
			now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
			manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{ids: []string{"refused-event", "redemption-event"}})
			status := UserStatusPending
			if purpose == EnrollmentTokenPurposeCredentialReset {
				status = UserStatusActive
			}
			insertRedemptionUser(t, manager, "invitee", status, now)
			insertRedemptionToken(t, manager, "invitation", "invitee", "invitation-secret", purpose, now.Add(time.Hour))
			limitSignInMethods(t, manager, []string{policy.SignInGoogle}, "invitee")
			if result, err := manager.RedeemEnrollmentToken(t.Context(), RedeemEnrollmentTokenOptions{
				Token: "invitation-secret", NewPassword: redemptionTestPassword, Purpose: purpose,
			}); !errors.Is(err, ErrSignInMethodNotAllowed) || result != nil {
				t.Fatalf("RedeemEnrollmentToken(left out) = %#v, %v", result, err)
			}
			if passwords := countRows(t, manager, `SELECT COUNT(*) FROM password_credentials`); passwords != 0 {
				t.Fatalf("a left-out password was set: %d", passwords)
			}
			if unused := countRows(t, manager, `SELECT COUNT(*) FROM user_enrollment_tokens WHERE used_at IS NULL`); unused != 1 {
				t.Fatal("a refused invitation was used up")
			}
			limitSignInMethods(t, manager, []string{policy.SignInGoogle, policy.SignInPassword})
			if _, err := manager.RedeemEnrollmentToken(t.Context(), RedeemEnrollmentTokenOptions{
				Token: "invitation-secret", NewPassword: redemptionTestPassword, Purpose: purpose,
			}); err != nil {
				t.Fatalf("RedeemEnrollmentToken(allowed) error = %v", err)
			}
		})
	}
}

func TestInvitationsCanNotEnrollWithALeftOutGoogle(t *testing.T) {
	now := time.Date(2026, time.August, 15, 10, 0, 0, 0, time.UTC)
	manager := newGoogleEnrollmentTestManager(t, now, &deterministicTokenGenerator{
		ids:    []string{"google-challenge", "google-identity", "enrollment-event", "session-id"},
		tokens: []string{"state-token", "nonce-token", "session-token"},
	})
	insertRedemptionUser(t, manager, "invitee", UserStatusPending, now)
	insertRedemptionToken(t, manager, "invitation-id", "invitee", "private-invitation", EnrollmentTokenPurposeEnrollment, now.Add(time.Hour))
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, "invitee")
	if start, err := manager.BeginGoogleEnrollment(t.Context(), "private-invitation"); !errors.Is(err, ErrSignInMethodNotAllowed) || start != nil {
		t.Fatalf("BeginGoogleEnrollment(left out) = %#v, %v", start, err)
	}
	// Left out while the person is at Google.
	limitSignInMethods(t, manager, []string{policy.SignInPassword, policy.SignInGoogle})
	start, err := manager.BeginGoogleEnrollment(t.Context(), "private-invitation")
	if err != nil {
		t.Fatal(err)
	}
	limitSignInMethods(t, manager, []string{policy.SignInPassword})
	verifyGoogleEnrollmentClaims(manager, start.Challenge, "google-subject", "alex@example.com")
	if result, err := manager.CompleteGoogleEnrollment(
		googleOAuthTestContext(t), start.Challenge.Token, "authorization-code", "Browser",
	); result != nil || FederatedLoginReason(err) != FederatedLoginFailureMethodNotAllowed {
		t.Fatalf("CompleteGoogleEnrollment(left out) = %#v, %v", result, err)
	}
	if pending := countRows(t, manager, `SELECT COUNT(*) FROM users WHERE id = 'invitee' AND status = 'pending'`); pending != 1 {
		t.Fatal("a refused Google enrollment activated the invitee")
	}
	if linked := countRows(t, manager, `SELECT COUNT(*) FROM auth_identities`); linked != 0 {
		t.Fatalf("a refused Google enrollment linked Google: %d", linked)
	}
}
