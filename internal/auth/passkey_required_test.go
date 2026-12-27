package auth

import (
	"bytes"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// insertPasskeyUserHandle gives userID the handle a real passkey is saved
// with, which insertPolicyTestPasskey leaves out.
func insertPasskeyUserHandle(t *testing.T, manager *Manager, userID string, now time.Time) {
	t.Helper()
	if _, err := manager.db.Write().ExecContext(t.Context(), `
		INSERT INTO webauthn_users (user_id, rp_id, user_handle, created_at) VALUES (?, 'gofer.example', ?, ?)`,
		userID, bytes.Repeat([]byte{0x42}, 32), now); err != nil {
		t.Fatal(err)
	}
}

// signInFirstStep signs userID in with method and nothing else, and returns
// whether that offers setting up an authenticator app, with the challenge.
func signInFirstStep(t *testing.T, manager *Manager, userID string, method AuthenticationMethod) (bool, *PreAuthChallenge, error) {
	t.Helper()
	if method == AuthenticationMethodPassword {
		result, err := manager.AuthenticatePassword(t.Context(), PasswordLoginOptions{
			Identifier: userID, Password: passwordLoginTestPassword, Source: "198.51.100.60",
		})
		if err != nil {
			return false, nil, err
		}
		return result.MFAEnrollmentRequired, result.PreAuthChallenge, nil
	}
	result, err := manager.completeFederatedPrimaryAuthentication(t.Context(), userID, "Browser", method)
	if err != nil {
		return false, nil, err
	}
	return result.MFAEnrollmentRequired, result.PreAuthChallenge, nil
}

// requirePasskeyRefusal checks that signing userID in with method is
// refused in favor of their passkey, leaves nothing to go on with, and is
// recorded once.
func requirePasskeyRefusal(t *testing.T, manager *Manager, userID string, method AuthenticationMethod) {
	t.Helper()
	if _, challenge, err := signInFirstStep(t, manager, userID, method); !errors.Is(err, ErrPasskeySignInRequired) || challenge != nil {
		t.Fatalf("%s sign-in with a passkey and no app = %#v, %v", method, challenge, err)
	}
	if left := countRows(t, manager, `SELECT (SELECT COUNT(*) FROM sessions) + (SELECT COUNT(*) FROM auth_challenges)`); left != 0 {
		t.Fatalf("a refused %s sign-in left %d sessions and challenges", method, left)
	}
	if events := countRows(t, manager, `
		SELECT COUNT(*) FROM auth_events
		WHERE event_type = ? AND success = 0 AND reason = ? AND subject_user_id = ? AND json_extract(metadata_json, '$.method') = ?`,
		AuthEventLoginFailed, AuthEventReasonPasskeyRequired, userID, method); events != 1 {
		t.Fatalf("refused %s sign-in events = %d", method, events)
	}
}

func passkeyRequiredManager(t *testing.T, passkeyCounts bool) (*Manager, time.Time) {
	t.Helper()
	now := time.Date(2026, time.December, 27, 9, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, secureTokenGenerator{})
	insertPasswordLoginUser(t, manager, "person", "person", UserStatusActive, false, true, false, currentPasswordLoginHash(t), now)
	if _, err := manager.db.Write().ExecContext(t.Context(), `UPDATE users SET mfa_passkey_counts = ? WHERE id = 'person'`, boolInt(passkeyCounts)); err != nil {
		t.Fatal(err)
	}
	return manager, now
}

// Whoever has only the password of someone with a passkey can't choose the
// second step, whether or not the requirement accepts the passkey alone.
func TestAPasswordDoesntSetUpAnAppForSomeoneWithAPasskey(t *testing.T) {
	for _, passkeyCounts := range []bool{true, false} {
		manager, now := passkeyRequiredManager(t, passkeyCounts)
		insertPolicyTestPasskey(t, manager, "person", now)
		insertPasskeyUserHandle(t, manager, "person", now)
		requirePasskeyRefusal(t, manager, "person", AuthenticationMethodPassword)

		// A wrong password doesn't say there's a passkey.
		if _, err := manager.AuthenticatePassword(t.Context(), PasswordLoginOptions{
			Identifier: "person", Password: "not the right passphrase", Source: "198.51.100.60",
		}); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("wrong password error = %v", err)
		}
	}
}

// Someone whose passkeys can't be used to sign in still sets up the app.
func TestAPasskeyThatCantSignInLeavesSettingUpTheApp(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *Manager){
		"removed": func(t *testing.T, manager *Manager) {
			if _, err := manager.db.Write().ExecContext(t.Context(), `UPDATE webauthn_credentials SET revoked_at = created_at`); err != nil {
				t.Fatal(err)
			}
		},
		"left out by the policies": func(t *testing.T, manager *Manager) {
			limitSignInMethods(t, manager, []string{policy.SignInPassword}, "person")
		},
		"at an address without passkeys": func(t *testing.T, manager *Manager) {
			manager.config.BaseURL = "http://gofer.example"
		},
	} {
		t.Run(name, func(t *testing.T) {
			manager, now := passkeyRequiredManager(t, true)
			insertPolicyTestPasskey(t, manager, "person", now)
			insertPasskeyUserHandle(t, manager, "person", now)
			change(t, manager)
			if setUp, challenge, err := signInFirstStep(t, manager, "person", AuthenticationMethodPassword); err != nil || !setUp || challenge == nil {
				t.Fatalf("password sign-in = %t, %#v, %v", setUp, challenge, err)
			}
		})
	}
}

// Administrators can't sign in with a passkey, so theirs don't stop them.
func TestAnAdministratorWithAPasskeyStillSetsUpTheApp(t *testing.T) {
	now := time.Date(2026, time.December, 27, 9, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, secureTokenGenerator{})
	insertPasswordLoginUser(t, manager, "admin", "admin", UserStatusActive, true, false, false, currentPasswordLoginHash(t), now)
	insertPolicyTestPasskey(t, manager, "admin", now)
	insertPasskeyUserHandle(t, manager, "admin", now)
	if setUp, challenge, err := signInFirstStep(t, manager, "admin", AuthenticationMethodPassword); err != nil || !setUp || challenge == nil {
		t.Fatalf("administrator sign-in = %t, %#v, %v", setUp, challenge, err)
	}
}

// Setting up the app after a password stops once the person has a passkey,
// so one started before an upgrade can't be finished either.
func TestSettingUpAnAppStopsOnceThereIsAPasskey(t *testing.T) {
	manager, now := passkeyRequiredManager(t, true)
	_, challenge, err := signInFirstStep(t, manager, "person", AuthenticationMethodPassword)
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://gofer.example"
	state, err := manager.GetMFAEnrollmentState(t.Context(), challenge.Token, origin)
	if err != nil {
		t.Fatal(err)
	}
	insertPolicyTestPasskey(t, manager, "person", now)
	insertPasskeyUserHandle(t, manager, "person", now)
	code := setupTOTPCode(t, strings.ReplaceAll(state.Enrollment.ManualKey, " ", ""), now)
	if _, err := manager.ConfirmMFAEnrollmentTOTP(t.Context(), challenge.Token, origin, code); !errors.Is(err, ErrMFAEnrollmentStateChanged) {
		t.Fatalf("confirming the app's code = %v", err)
	}
}

func TestARefusedProviderSignInUsesUpItsAnswer(t *testing.T) {
	manager, now := passkeyRequiredManager(t, true)
	insertPolicyTestPasskey(t, manager, "person", now)
	insertPasskeyUserHandle(t, manager, "person", now)
	used := 0
	if result, err := manager.completeFederatedPrimaryAuthenticationWithTransition(
		t.Context(), "person", "Browser", AuthenticationMethodFederatedOIDC,
		func(*sql.Tx, time.Time) error { used++; return nil },
	); !errors.Is(err, ErrPasskeySignInRequired) || result != nil || used != 1 {
		t.Fatalf("provider sign-in = %#v, %v, answer used %d times", result, err, used)
	}
	insertLinkedGoogleIdentity(t, manager, "google-identity", "person", "google-subject", "alex@example.com", now)
	claims := &GoogleIDTokenClaims{Subject: "google-subject", Email: "alex@example.com", EmailVerified: true}
	if _, result, err := manager.authenticateGoogleIdentity(t.Context(), claims, "Browser"); result != nil ||
		FederatedLoginReason(err) != FederatedLoginFailurePasskeyRequired {
		t.Fatalf("Google sign-in = %#v, %v", result, err)
	}
}
