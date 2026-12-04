package auth

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// googleResetState is what a reset through Google leaves behind for userID.
type googleResetState struct {
	tokenUsed, challengeConsumed bool
	identities, liveSessions     int
	authVersion                  int
}

func readGoogleResetState(t *testing.T, manager *Manager, userID, tokenID, challengeID string) googleResetState {
	t.Helper()
	var state googleResetState
	read := manager.db.Read()
	for _, query := range []struct {
		sql  string
		args []any
		into any
	}{
		{`SELECT used_at IS NOT NULL FROM user_enrollment_tokens WHERE id = ?`, []any{tokenID}, &state.tokenUsed},
		{`SELECT COUNT(*) FROM auth_challenges WHERE id = ? AND consumed_at IS NOT NULL`, []any{challengeID}, &state.challengeConsumed},
		{`SELECT COUNT(*) FROM auth_identities WHERE user_id = ?`, []any{userID}, &state.identities},
		{`SELECT COUNT(*) FROM sessions WHERE user_id = ? AND revoked_at IS NULL`, []any{userID}, &state.liveSessions},
		{`SELECT auth_version FROM users WHERE id = ?`, []any{userID}, &state.authVersion},
	} {
		if err := read.QueryRowContext(t.Context(), query.sql, query.args...).Scan(query.into); err != nil {
			t.Fatalf("%s: %v", query.sql, err)
		}
	}
	return state
}

// lastResetEvent is the newest reset event about userID: whether it
// succeeded, and its metadata.
func lastResetEvent(t *testing.T, manager *Manager, userID string) (bool, string) {
	t.Helper()
	var success bool
	var metadata string
	if err := manager.db.Read().QueryRowContext(t.Context(), `
		SELECT success, metadata_json FROM auth_events
		WHERE subject_user_id = ? AND event_type = ? ORDER BY rowid DESC LIMIT 1`,
		userID, AuthEventCredentialResetCompleted).Scan(&success, &metadata); err != nil {
		t.Fatal(err)
	}
	return success, metadata
}

func TestGoogleResetLinksGoogleEndsSessionsAndUsesTheToken(t *testing.T) {
	now := time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)
	manager := newGoogleEnrollmentTestManager(t, now, &deterministicTokenGenerator{
		ids:    []string{"google-challenge", "google-identity", "reset-event"},
		tokens: []string{"state-token", "nonce-token"},
	})
	// Ines signs in with a password, which her policies now leave out.
	insertRedemptionUser(t, manager, "ines", UserStatusActive, now)
	insertRedemptionSession(t, manager, "ines-laptop", "ines", now)
	limitSignInMethods(t, manager, []string{policy.SignInGoogle}, "ines")
	insertRedemptionToken(t, manager, "reset-id", "ines", "reset-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	if _, err := manager.db.Write().Exec(`UPDATE users SET password_reset_requested_at = ? WHERE id = 'ines'`, now); err != nil {
		t.Fatal(err)
	}

	start, err := manager.BeginGoogleCredentialReset(t.Context(), " reset-secret ")
	if err != nil {
		t.Fatalf("BeginGoogleCredentialReset() = %v", err)
	}
	if start.Challenge.Purpose != ChallengePurposeFederatedEnrollment || start.Challenge.UserID != "ines" || !strings.Contains(start.AuthorizationURL, "scope=openid+email+profile") {
		t.Fatalf("challenge = %#v, %s", start.Challenge, start.AuthorizationURL)
	}
	if !manager.EnrollmentChallengeIsReset(t.Context(), start.Challenge.Token) {
		t.Fatal("the challenge isn't known to come from a reset")
	}
	if before := readGoogleResetState(t, manager, "ines", "reset-id", "google-challenge"); before.tokenUsed || before.challengeConsumed || before.liveSessions != 1 {
		t.Fatalf("looking at the challenge changed it: %+v", before)
	}

	verifyGoogleEnrollmentClaims(manager, start.Challenge, "ines-google-subject", "ines.moreau@example.com")
	result, err := manager.CompleteGoogleCredentialReset(googleOAuthTestContext(t), start.Challenge.Token, "authorization-code", "Reset Browser/1.0")
	if err != nil || result == nil || result.UserID != "ines" || result.RevokedSessions != 1 {
		t.Fatalf("CompleteGoogleCredentialReset() = %#v, %v", result, err)
	}
	after := readGoogleResetState(t, manager, "ines", "reset-id", "google-challenge")
	if !after.tokenUsed || !after.challengeConsumed || after.identities != 1 || after.liveSessions != 0 || after.authVersion != 2 {
		t.Fatalf("after the reset: %+v", after)
	}
	var requested, sessions int
	if err := manager.db.Read().QueryRow(`SELECT password_reset_requested_at IS NOT NULL FROM users WHERE id = 'ines'`).Scan(&requested); err != nil || requested != 0 {
		t.Fatalf("the reset request stayed: %d, %v", requested, err)
	}
	if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = 'ines' AND revocation_reason = ?`, SessionRevocationCredentialReset).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("sessions ended by the reset = %d, %v", sessions, err)
	}
	success, metadata := lastResetEvent(t, manager, "ines")
	if !success || !strings.Contains(metadata, `"method":"federated_google"`) || !strings.Contains(metadata, `"result":"linked"`) ||
		strings.Contains(metadata, "reset-secret") || strings.Contains(metadata, "ines-google-subject") || strings.Contains(metadata, "ines.moreau@example.com") {
		t.Fatalf("event = %v %s", success, metadata)
	}
}

func TestGoogleResetRefusesWhatItCantReset(t *testing.T) {
	now := time.Date(2026, time.December, 2, 11, 0, 0, 0, time.UTC)
	manager := newGoogleEnrollmentTestManager(t, now, &deterministicTokenGenerator{})
	insertRedemptionUser(t, manager, "quinn", UserStatusPending, now)
	insertRedemptionToken(t, manager, "invite-id", "quinn", "invite-secret", EnrollmentTokenPurposeEnrollment, now.Add(time.Hour))
	insertRedemptionUser(t, manager, "noor", UserStatusActive, now)
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, "noor")
	insertRedemptionToken(t, manager, "noor-reset", "noor", "noor-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	// Pavel was invited, and is active by now; his invitation still works.
	insertRedemptionUser(t, manager, "pavel", UserStatusActive, now)
	insertRedemptionToken(t, manager, "pavel-invite", "pavel", "pavel-invite-secret", EnrollmentTokenPurposeEnrollment, now.Add(time.Hour))
	insertRedemptionUser(t, manager, "head-admin", UserStatusActive, now)
	if _, err := manager.db.Write().Exec(`UPDATE users SET user_type = 'management', is_admin = 1 WHERE id = 'head-admin'`); err != nil {
		t.Fatal(err)
	}
	giveAdministratorsRoles(t, manager)
	insertRedemptionToken(t, manager, "admin-reset", "head-admin", "admin-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))

	for _, test := range []struct {
		name, token string
		want        error
	}{
		{"an invitation", "invite-secret", ErrEnrollmentTokenInvalid},
		{"an invitation for someone active", "pavel-invite-secret", ErrEnrollmentTokenInvalid},
		{"a policy without Google", "noor-secret", ErrSignInMethodNotAllowed},
		{"an administrator", "admin-secret", ErrEnrollmentTokenInvalid},
		{"an unknown token", "nobody-secret", ErrEnrollmentTokenInvalid},
	} {
		if start, err := manager.BeginGoogleCredentialReset(t.Context(), test.token); start != nil || !errors.Is(err, test.want) {
			t.Errorf("%s = %#v, %v", test.name, start, err)
		}
	}
	var challenges int
	if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM auth_challenges`).Scan(&challenges); err != nil || challenges != 0 {
		t.Fatalf("challenges = %d, %v", challenges, err)
	}
}

func TestGoogleResetRechecksPoliciesAndWhoseGoogleAccountItIs(t *testing.T) {
	now := time.Date(2026, time.December, 2, 12, 0, 0, 0, time.UTC)
	manager := newGoogleEnrollmentTestManager(t, now, &deterministicTokenGenerator{
		ids: []string{
			"left-out-challenge",
			"taken-challenge", "taken-identity", "taken-event",
			"own-challenge", "own-identity", "own-event",
		},
		tokens: []string{"left-out-state", "left-out-nonce", "taken-state", "taken-nonce", "own-state", "own-nonce"},
	})
	insertRedemptionUser(t, manager, "ines", UserStatusActive, now)
	insertRedemptionUser(t, manager, "pavel", UserStatusActive, now)
	insertRedemptionSession(t, manager, "ines-laptop", "ines", now)
	limitSignInMethods(t, manager, []string{policy.SignInGoogle}, "ines")
	insertRedemptionToken(t, manager, "reset-id", "ines", "reset-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	if _, err := manager.db.Write().Exec(`
		INSERT INTO auth_identities (id, user_id, provider, issuer, subject, email, email_verified)
		VALUES ('pavel-google', 'pavel', 'google', ?, 'pavel-subject', 'pavel@example.com', 1)`, googleLoginIssuer); err != nil {
		t.Fatal(err)
	}

	// Google is left out between starting and coming back.
	start, err := manager.BeginGoogleCredentialReset(t.Context(), "reset-secret")
	if err != nil {
		t.Fatal(err)
	}
	limitSignInMethods(t, manager, []string{policy.SignInPassword})
	verifyGoogleEnrollmentClaims(manager, start.Challenge, "ines-subject", "ines@example.com")
	if _, err := manager.CompleteGoogleCredentialReset(googleOAuthTestContext(t), start.Challenge.Token, "code", "Reset Browser/1.0"); FederatedLoginReason(err) != FederatedLoginFailureMethodNotAllowed {
		t.Fatalf("Google left out meanwhile = %v", err)
	}
	if state := readGoogleResetState(t, manager, "ines", "reset-id", "left-out-challenge"); state.tokenUsed || !state.challengeConsumed || state.identities != 0 || state.liveSessions != 1 {
		t.Fatalf("after a refusal: %+v", state)
	}
	if success, metadata := lastResetEvent(t, manager, "ines"); success || !strings.Contains(metadata, `"method":"federated_google"`) {
		t.Fatalf("the refusal was recorded as %v %s", success, metadata)
	}

	// Pavel's Google account isn't hers.
	limitSignInMethods(t, manager, []string{policy.SignInGoogle})
	start, err = manager.BeginGoogleCredentialReset(t.Context(), "reset-secret")
	if err != nil {
		t.Fatal(err)
	}
	verifyGoogleEnrollmentClaims(manager, start.Challenge, "pavel-subject", "pavel@example.com")
	if _, err := manager.CompleteGoogleCredentialReset(googleOAuthTestContext(t), start.Challenge.Token, "code", "Reset Browser/1.0"); !errors.Is(err, ErrFederatedIdentityConflict) {
		t.Fatalf("someone else's Google account = %v", err)
	}
	if state := readGoogleResetState(t, manager, "ines", "reset-id", "taken-challenge"); state.tokenUsed || !state.challengeConsumed || state.identities != 0 || state.liveSessions != 1 || state.authVersion != 1 {
		t.Fatalf("after a conflict: %+v", state)
	}
	if success, metadata := lastResetEvent(t, manager, "ines"); success || !strings.Contains(metadata, `"result":"identity_conflict"`) {
		t.Fatalf("conflict event = %v %s", success, metadata)
	}

	// Her own Google account, already linked, is fine.
	if _, err := manager.db.Write().Exec(`
		INSERT INTO auth_identities (id, user_id, provider, issuer, subject, email, email_verified)
		VALUES ('ines-google', 'ines', 'google', ?, 'ines-subject', 'ines@example.com', 1)`, googleLoginIssuer); err != nil {
		t.Fatal(err)
	}
	start, err = manager.BeginGoogleCredentialReset(t.Context(), "reset-secret")
	if err != nil {
		t.Fatal(err)
	}
	verifyGoogleEnrollmentClaims(manager, start.Challenge, "ines-subject", "ines@example.com")
	if result, err := manager.CompleteGoogleCredentialReset(googleOAuthTestContext(t), start.Challenge.Token, "code", "Reset Browser/1.0"); err != nil || result.RevokedSessions != 1 {
		t.Fatalf("her own Google account = %#v, %v", result, err)
	}
	if state := readGoogleResetState(t, manager, "ines", "reset-id", "own-challenge"); !state.tokenUsed || state.identities != 1 || state.liveSessions != 0 {
		t.Fatalf("after her own account: %+v", state)
	}
}

// A reset abandoned at Google is recorded as a reset, not as an invitation.
func TestAnAbandonedGoogleResetIsRecordedAsAReset(t *testing.T) {
	now := time.Date(2026, time.December, 2, 13, 0, 0, 0, time.UTC)
	manager := newGoogleEnrollmentTestManager(t, now, &deterministicTokenGenerator{
		ids:    []string{"google-challenge"},
		tokens: []string{"state-token", "nonce-token"},
	})
	insertRedemptionUser(t, manager, "ines", UserStatusActive, now)
	limitSignInMethods(t, manager, []string{policy.SignInGoogle}, "ines")
	insertRedemptionToken(t, manager, "reset-id", "ines", "reset-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	start, err := manager.BeginGoogleCredentialReset(t.Context(), "reset-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.TerminateGoogleAuthorizationChallenge(t.Context(), start.Challenge.Token); err != nil {
		t.Fatal(err)
	}
	var kind AuthEventType
	if err := manager.db.Read().QueryRow(`SELECT event_type FROM auth_events WHERE subject_user_id = 'ines'`).Scan(&kind); err != nil || kind != AuthEventCredentialResetCompleted {
		t.Fatalf("abandoned reset recorded as %q, %v", kind, err)
	}
	// The callback still knows where to send her back.
	if !manager.EnrollmentChallengeIsReset(t.Context(), start.Challenge.Token) {
		t.Fatal("an ended challenge isn't known to come from a reset")
	}
}

// The person a reset finishes for is still a mail user, and the token is
// still a reset, when Google comes back.
func TestGoogleResetFinishesOnlyResetsOfMailUsers(t *testing.T) {
	now := time.Date(2026, time.December, 2, 14, 0, 0, 0, time.UTC)
	manager := newGoogleEnrollmentTestManager(t, now, &deterministicTokenGenerator{
		ids:    []string{"promoted-challenge", "promoted-identity", "promoted-event", "invite-challenge", "invite-identity", "invite-event"},
		tokens: []string{"promoted-state", "promoted-nonce", "invite-state", "invite-nonce"},
	})
	insertRedemptionUser(t, manager, "ines", UserStatusActive, now)
	insertRedemptionToken(t, manager, "reset-id", "ines", "reset-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	start, err := manager.BeginGoogleCredentialReset(t.Context(), "reset-secret")
	if err != nil {
		t.Fatal(err)
	}
	// She's made an administrator meanwhile.
	if _, err := manager.db.Write().Exec(`UPDATE users SET user_type = 'management', is_admin = 1 WHERE id = 'ines'`); err != nil {
		t.Fatal(err)
	}
	giveAdministratorsRoles(t, manager)
	verifyGoogleEnrollmentClaims(manager, start.Challenge, "ines-subject", "ines@example.com")
	if _, err := manager.CompleteGoogleCredentialReset(googleOAuthTestContext(t), start.Challenge.Token, "code", "Reset Browser/1.0"); FederatedLoginReason(err) != FederatedLoginFailureChallengeInvalid {
		t.Fatalf("an administrator's reset with Google = %v", err)
	}
	if state := readGoogleResetState(t, manager, "ines", "reset-id", "promoted-challenge"); state.tokenUsed || state.identities != 0 {
		t.Fatalf("after an administrator's reset: %+v", state)
	}

	// Quinn's invitation, started before he was made active elsewhere,
	// can't finish as a reset.
	insertRedemptionUser(t, manager, "quinn", UserStatusPending, now)
	insertRedemptionToken(t, manager, "invite-id", "quinn", "invite-secret", EnrollmentTokenPurposeEnrollment, now.Add(time.Hour))
	start, err = manager.BeginGoogleEnrollment(t.Context(), "invite-secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.db.Write().Exec(`UPDATE users SET status = 'active' WHERE id = 'quinn'`); err != nil {
		t.Fatal(err)
	}
	verifyGoogleEnrollmentClaims(manager, start.Challenge, "quinn-subject", "quinn@example.com")
	if _, err := manager.CompleteGoogleCredentialReset(googleOAuthTestContext(t), start.Challenge.Token, "code", "Reset Browser/1.0"); FederatedLoginReason(err) != FederatedLoginFailureChallengeInvalid {
		t.Fatalf("an invitation finished as a reset = %v", err)
	}
	if state := readGoogleResetState(t, manager, "quinn", "invite-id", "invite-challenge"); state.tokenUsed || state.identities != 0 {
		t.Fatalf("after an invitation finished as a reset: %+v", state)
	}
}

// identitiesOf are userID's linked accounts from provider, by subject.
func identitiesOf(t *testing.T, manager *Manager, userID, provider string) []string {
	t.Helper()
	rows, err := manager.db.Read().Query(`SELECT subject FROM auth_identities WHERE user_id = ? AND provider = ? ORDER BY subject`, userID, provider)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var subjects []string
	for rows.Next() {
		var subject string
		if err := rows.Scan(&subject); err != nil {
			t.Fatal(err)
		}
		subjects = append(subjects, subject)
	}
	return subjects
}

// A reset is how someone who lost the account they signed in with gets
// back in, so the account it links replaces their old one from the same
// provider; their accounts from other providers stay.
func TestAResetReplacesTheAccountFromTheSameProvider(t *testing.T) {
	now := time.Date(2026, time.December, 2, 15, 0, 0, 0, time.UTC)
	manager := newGoogleEnrollmentTestManager(t, now, &deterministicTokenGenerator{
		ids:    []string{"google-challenge", "google-identity", "reset-event"},
		tokens: []string{"state-token", "nonce-token"},
	})
	insertRedemptionUser(t, manager, "ines", UserStatusActive, now)
	insertRedemptionToken(t, manager, "reset-id", "ines", "reset-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	for _, identity := range []struct{ id, provider, issuer, subject string }{
		{"lost-google", googleIdentityProvider, googleLoginIssuer, "lost-subject"},
		{"work-microsoft", microsoftIdentityProvider, "https://login.microsoftonline.com/tenant/v2.0", "work-subject"},
	} {
		if _, err := manager.db.Write().Exec(`
			INSERT INTO auth_identities (id, user_id, provider, issuer, subject, email, email_verified)
			VALUES (?, 'ines', ?, ?, ?, 'ines@example.com', 1)`, identity.id, identity.provider, identity.issuer, identity.subject); err != nil {
			t.Fatal(err)
		}
	}
	start, err := manager.BeginGoogleCredentialReset(t.Context(), "reset-secret")
	if err != nil {
		t.Fatal(err)
	}
	verifyGoogleEnrollmentClaims(manager, start.Challenge, "new-subject", "ines.new@example.com")
	if _, err := manager.CompleteGoogleCredentialReset(googleOAuthTestContext(t), start.Challenge.Token, "code", "Reset Browser/1.0"); err != nil {
		t.Fatal(err)
	}
	if google := identitiesOf(t, manager, "ines", googleIdentityProvider); strings.Join(google, ",") != "new-subject" {
		t.Fatalf("her Google accounts = %v", google)
	}
	if microsoft := identitiesOf(t, manager, "ines", microsoftIdentityProvider); strings.Join(microsoft, ",") != "work-subject" {
		t.Fatalf("her Microsoft accounts = %v", microsoft)
	}
	if _, metadata := lastResetEvent(t, manager, "ines"); !strings.Contains(metadata, `"replaced_accounts":1`) {
		t.Fatalf("event = %s", metadata)
	}
}

func TestMicrosoftAndOrganizationResetsLinkTheirAccounts(t *testing.T) {
	const microsoftIssuer = "https://login.microsoftonline.com/" + microsoftTestTenantID + "/v2.0"
	for _, provider := range []struct {
		name, identityProvider, issuer string
		begin                          func(*Manager, string) (*PreAuthChallenge, string, error)
		verify                         func(*Manager, *PreAuthChallenge)
		complete                       func(*Manager, *testing.T, string) (*EnrollmentRedemptionResult, error)
		method                         string
	}{
		{
			name: "Microsoft", identityProvider: microsoftIdentityProvider, issuer: microsoftIssuer, method: policy.SignInMicrosoft,
			begin: func(manager *Manager, token string) (*PreAuthChallenge, string, error) {
				start, err := manager.BeginMicrosoftCredentialReset(context.Background(), token)
				if err != nil {
					return nil, "", err
				}
				return start.Challenge, start.AuthorizationURL, nil
			},
			verify: func(manager *Manager, challenge *PreAuthChallenge) {
				manager.microsoftIDTokenVerifier = microsoftIDTokenVerifierFunc(func(context.Context, string) (*MicrosoftIDTokenClaims, error) {
					return &MicrosoftIDTokenClaims{
						Issuer: microsoftIssuer, Subject: "ines-work", TenantID: microsoftTestTenantID,
						Nonce: challenge.Nonce, Email: "ines@work.example",
					}, nil
				})
			},
			complete: func(manager *Manager, t *testing.T, token string) (*EnrollmentRedemptionResult, error) {
				return manager.CompleteMicrosoftCredentialReset(microsoftOAuthTestContext(t), token, "code", "Reset Browser/1.0")
			},
		},
		{
			name: "organization", identityProvider: oidcIdentityProvider, issuer: oidcTestIssuer, method: policy.SignInOIDC,
			begin: func(manager *Manager, token string) (*PreAuthChallenge, string, error) {
				start, err := manager.BeginOIDCCredentialReset(context.Background(), token)
				if err != nil {
					return nil, "", err
				}
				return start.Challenge, start.AuthorizationURL, nil
			},
			verify: func(manager *Manager, challenge *PreAuthChallenge) {
				manager.oidcIDTokenVerifier = oidcIDTokenVerifierFunc(func(context.Context, string) (*OIDCIDTokenClaims, error) {
					return &OIDCIDTokenClaims{
						Issuer: oidcTestIssuer, Subject: "ines-work", Nonce: challenge.Nonce,
						Email: "ines@work.example", EmailVerified: true,
					}, nil
				})
			},
			complete: func(manager *Manager, t *testing.T, token string) (*EnrollmentRedemptionResult, error) {
				return manager.CompleteOIDCCredentialReset(oidcOAuthTestContext(t), token, "code", "Reset Browser/1.0")
			},
		},
	} {
		t.Run(provider.name, func(t *testing.T) {
			now := time.Date(2026, time.December, 2, 16, 0, 0, 0, time.UTC)
			manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{
				ids:    []string{"reset-challenge", "reset-identity", "reset-event"},
				tokens: []string{"reset-state", "reset-nonce"},
			})
			configureMicrosoftOAuthTest(manager)
			configureOIDCTest(manager)
			insertRedemptionUser(t, manager, "ines", UserStatusActive, now)
			insertRedemptionSession(t, manager, "ines-laptop", "ines", now)
			insertRedemptionToken(t, manager, "reset-id", "ines", "reset-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))

			limitSignInMethods(t, manager, []string{policy.SignInPassword}, "ines")
			if challenge, _, err := provider.begin(manager, "reset-secret"); challenge != nil || !errors.Is(err, ErrSignInMethodNotAllowed) {
				t.Fatalf("a provider her policies leave out = %#v, %v", challenge, err)
			}
			limitSignInMethods(t, manager, []string{provider.method})
			challenge, authorization, err := provider.begin(manager, "reset-secret")
			if err != nil {
				t.Fatal(err)
			}
			if challenge.Purpose != ChallengePurposeFederatedEnrollment || challenge.UserID != "ines" || !manager.EnrollmentChallengeIsReset(t.Context(), challenge.Token) {
				t.Fatalf("challenge = %#v", challenge)
			}
			if parsed, err := url.Parse(authorization); err != nil || parsed.Query().Get("state") != challenge.Token || parsed.Query().Get("nonce") != challenge.Nonce {
				t.Fatalf("authorization = %q, %v", authorization, err)
			}

			provider.verify(manager, challenge)
			result, err := provider.complete(manager, t, challenge.Token)
			if err != nil || result.RevokedSessions != 1 {
				t.Fatalf("finished = %#v, %v", result, err)
			}
			state := readGoogleResetState(t, manager, "ines", "reset-id", "reset-challenge")
			if !state.tokenUsed || !state.challengeConsumed || state.liveSessions != 0 || state.authVersion != 2 {
				t.Fatalf("after the reset: %+v", state)
			}
			if linked := identitiesOf(t, manager, "ines", provider.identityProvider); strings.Join(linked, ",") != "ines-work" {
				t.Fatalf("her accounts = %v", linked)
			}
			var issuer string
			if err := manager.db.Read().QueryRow(`SELECT issuer FROM auth_identities WHERE id = 'reset-identity'`).Scan(&issuer); err != nil || issuer != provider.issuer {
				t.Fatalf("issuer = %q, %v", issuer, err)
			}
			if success, metadata := lastResetEvent(t, manager, "ines"); !success || !strings.Contains(metadata, `"method":"`+string(map[string]AuthenticationMethod{
				"Microsoft": AuthenticationMethodFederatedMicrosoft, "organization": AuthenticationMethodFederatedOIDC,
			}[provider.name])+`"`) {
				t.Fatalf("event = %v %s", success, metadata)
			}
		})
	}
}
