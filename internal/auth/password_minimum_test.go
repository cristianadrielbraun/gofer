package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// requireTooShort checks that err refuses a password for having fewer than
// minimum characters, and says so.
func requireTooShort(t *testing.T, err error, minimum int) {
	t.Helper()
	var short PasswordTooShortError
	if !errors.Is(err, ErrPasswordTooShort) || !errors.As(err, &short) || short.Minimum != minimum {
		t.Fatalf("error = %v, want too short for %d", err, minimum)
	}
	if want := "password must contain at least " + map[int]string{24: "24", 32: "32"}[minimum] + " characters"; err.Error() != want {
		t.Fatalf("error says %q, want %q", err.Error(), want)
	}
}

func TestAChangedPasswordNeedsThePolicysMinimum(t *testing.T) {
	manager, _, current, _ := newPasswordChangeFixture(t)
	setPolicyValue(t, manager, "p-long", policy.PasswordMinimumLength.Key, `32`, "person")
	if minimum, err := manager.PasswordMinimumLength(t.Context(), "person"); err != nil || minimum != 32 {
		t.Fatalf("PasswordMinimumLength(person) = %d, %v", minimum, err)
	}
	// 30 characters is enough for Gofer, not for this policy.
	result, err := manager.ChangePassword(t.Context(), PasswordChangeOptions{
		SessionToken: current.Token, CurrentPassword: passwordLoginTestPassword,
		NewPassword: "lanterns over the quiet harbor", UserAgent: "Browser",
	})
	if result != nil {
		t.Fatalf("a short password was taken: %#v", result)
	}
	requireTooShort(t, err, 32)
	if found, err := manager.GetSessionByToken(t.Context(), current.Token); err != nil || found == nil {
		t.Fatalf("a refused password ended the session: %#v, %v", found, err)
	}
	result, err = manager.ChangePassword(t.Context(), PasswordChangeOptions{
		SessionToken: current.Token, CurrentPassword: passwordLoginTestPassword,
		NewPassword: "violet pebbles drifting slowly by", UserAgent: "Browser",
	})
	if err != nil || result == nil {
		t.Fatalf("ChangePassword(33 characters) = %#v, %v", result, err)
	}
}

func TestAResetTokensPasswordNeedsThePolicysMinimum(t *testing.T) {
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, secureTokenGenerator{})
	insertRedemptionUser(t, manager, "person", UserStatusActive, now)
	insertRedemptionToken(t, manager, "token", "person", "reset-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	setPolicyValue(t, manager, "p-long", policy.PasswordMinimumLength.Key, `24`, "person")
	redeem := func(password string) (*EnrollmentRedemptionResult, error) {
		return manager.RedeemEnrollmentToken(t.Context(), RedeemEnrollmentTokenOptions{
			Token: "reset-secret", NewPassword: password, Purpose: EnrollmentTokenPurposeCredentialReset,
		})
	}
	result, err := redeem("violet pebbles drifting")
	if result != nil {
		t.Fatalf("a short password was taken: %#v", result)
	}
	requireTooShort(t, err, 24)
	if unused := countRows(t, manager, `SELECT COUNT(*) FROM user_enrollment_tokens WHERE id = 'token' AND used_at IS NULL`); unused != 1 {
		t.Fatal("a refused password used the token up")
	}
	if result, err := redeem(redemptionTestPassword); err != nil || result == nil {
		t.Fatalf("RedeemEnrollmentToken(32 characters) = %#v, %v", result, err)
	}
}

// A longer minimum doesn't stop anyone signing in with the password they
// have; administrators follow the Default policy's.
func TestALongerMinimumKeepsPasswordsWorking(t *testing.T) {
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{
		ids: []string{"person-session"}, tokens: []string{"person-session-token"},
	})
	insertPasswordLoginUser(t, manager, "person", "person", UserStatusActive, false, false, false, currentPasswordLoginHash(t), now)
	insertActiveUser(t, manager, "head-admin", true, now)
	setPolicyValue(t, manager, policy.DefaultID, policy.PasswordMinimumLength.Key, `20`)
	setPolicyValue(t, manager, "p-longest", policy.PasswordMinimumLength.Key, `64`, "person")
	result, err := manager.AuthenticatePassword(t.Context(), PasswordLoginOptions{
		Identifier: "person", Password: passwordLoginTestPassword, Source: "198.51.100.7",
	})
	if err != nil || result == nil || result.Session == nil {
		t.Fatalf("signing in with a password shorter than the new minimum = %#v, %v", result, err)
	}
	for userID, want := range map[string]int{"person": 64, "head-admin": 20, "nobody": 20} {
		if minimum, err := manager.PasswordMinimumLength(t.Context(), userID); err != nil || minimum != want {
			t.Fatalf("PasswordMinimumLength(%s) = %d, %v, want %d", userID, minimum, err, want)
		}
	}
}
