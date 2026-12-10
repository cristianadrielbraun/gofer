package auth

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// setSessionLengths makes policyID say sessions last idle without use and
// lifetime in all, and assigns it to userIDs; policy.DefaultID is the
// Default policy. An empty length leaves that one unset.
func setSessionLengths(t *testing.T, manager *Manager, policyID, idle, lifetime string, userIDs ...string) {
	t.Helper()
	for _, length := range []struct{ key, value string }{
		{policy.SessionIdleTimeout.Key, idle}, {policy.SessionLifetime.Key, lifetime},
	} {
		stored := ""
		if length.value != "" {
			stored = `"` + length.value + `"`
		}
		setPolicyValue(t, manager, policyID, length.key, stored, userIDs...)
	}
}

// setPolicyValue makes policyID store raw for key, or nothing when raw is
// empty, and assigns it to userIDs; policy.DefaultID is the Default
// policy, and a new named policy comes last.
func setPolicyValue(t *testing.T, manager *Manager, policyID, key, raw string, userIDs ...string) {
	t.Helper()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := manager.db.Write().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(query, err)
		}
	}
	if policyID == policy.DefaultID {
		exec(`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at)
			VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, policyID)
	} else {
		exec(`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at)
			SELECT ?, ?, ?, 0, (SELECT COALESCE(MAX(priority), 0) + 1 FROM policies), CURRENT_TIMESTAMP, CURRENT_TIMESTAMP
			WHERE NOT EXISTS (SELECT 1 FROM policies WHERE id = ?)`, policyID, policyID, policyID, policyID)
	}
	if raw == "" {
		exec(`DELETE FROM policy_values WHERE policy_id = ? AND setting_key = ?`, policyID, key)
	} else {
		exec(`INSERT OR REPLACE INTO policy_values (policy_id, setting_key, value_json, updated_at)
			VALUES (?, ?, ?, CURRENT_TIMESTAMP)`, policyID, key, raw)
	}
	for _, userID := range userIDs {
		exec(`INSERT OR IGNORE INTO policy_assignments (policy_id, target_kind, target_id, created_at)
			VALUES (?, 'user', ?, CURRENT_TIMESTAMP)`, policyID, userID)
	}
}

// requireSessionEnds checks that session, and its stored row, end idle at
// idle and in all at absolute.
func requireSessionEnds(t *testing.T, manager *Manager, session *Session, idle, absolute time.Time) {
	t.Helper()
	if session == nil {
		t.Fatal("no session")
	}
	var storedIdle, storedAbsolute time.Time
	if err := manager.db.Read().QueryRowContext(t.Context(), `
		SELECT idle_expires_at, absolute_expires_at FROM sessions WHERE id = ?`, session.ID,
	).Scan(&storedIdle, &storedAbsolute); err != nil {
		t.Fatal(err)
	}
	if !session.IdleExpiresAt.Equal(idle) || !storedIdle.Equal(idle) ||
		!session.AbsoluteExpiresAt.Equal(absolute) || !storedAbsolute.Equal(absolute) {
		t.Fatalf("session %s ends idle at %v (stored %v) and in all at %v (stored %v), want %v and %v",
			session.ID, session.IdleExpiresAt, storedIdle, session.AbsoluteExpiresAt, storedAbsolute, idle, absolute)
	}
}

func TestSessionsLastAsLongAsThePoliciesSay(t *testing.T) {
	start := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	clock := &fixedClock{now: start}
	manager := newDeterministicManager(t, clock, &deterministicTokenGenerator{
		ids:    []string{"admin-session", "ines-session", "olek-session", "admin-later", "admin-rotated"},
		tokens: []string{"admin-session-token", "ines-session-token", "olek-session-token", "admin-later-token", "admin-rotated-token"},
	})
	insertActiveUser(t, manager, "head-admin", true, start)
	insertActiveUser(t, manager, "ines", false, start)
	insertActiveUser(t, manager, "olek", false, start)
	setSessionLengths(t, manager, policy.DefaultID, "1h", "8h")
	// Ines's policy lets her stay idle longer than her sessions last.
	setSessionLengths(t, manager, "p-ines", "90d", "1d", "ines")

	// The Default policy's lengths apply to administrators too.
	admin, err := manager.CreateAuthenticatedSession(t.Context(), "head-admin", "Admin Browser", AuthenticationMethodPassword, AssuranceLevelMultiFactor)
	if err != nil {
		t.Fatal(err)
	}
	requireSessionEnds(t, manager, admin, start.Add(time.Hour), start.Add(8*time.Hour))
	// A session never stays idle past its end.
	ines, err := manager.CreateAuthenticatedSession(t.Context(), "ines", "Ines Browser", AuthenticationMethodPassword, AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	requireSessionEnds(t, manager, ines, start.Add(24*time.Hour), start.Add(24*time.Hour))
	// Olek's policy sets only how long sessions last; idle, the Default
	// policy's hour applies.
	setSessionLengths(t, manager, "p-olek", "", "1d", "olek")
	olek, err := manager.CreateAuthenticatedSession(t.Context(), "olek", "Olek Browser", AuthenticationMethodPassword, AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	requireSessionEnds(t, manager, olek, start.Add(time.Hour), start.Add(24*time.Hour))

	// A shorter idle timeout applies from a session's next use; a shorter
	// lifetime only from the next sign-in.
	setSessionLengths(t, manager, "p-admins", "15m", "4h", "head-admin")
	clock.now = start.Add(10 * time.Minute)
	used, err := manager.GetSessionByToken(t.Context(), "admin-session-token")
	if err != nil {
		t.Fatal(err)
	}
	requireSessionEnds(t, manager, used, clock.now.Add(15*time.Minute), start.Add(8*time.Hour))
	// With only 15 minutes, use is written every minute and a half, not
	// every 5 minutes, so the session doesn't end long before it says.
	clock.now = start.Add(12 * time.Minute)
	if used, err = manager.GetSessionByToken(t.Context(), "admin-session-token"); err != nil {
		t.Fatal(err)
	}
	requireSessionEnds(t, manager, used, clock.now.Add(15*time.Minute), start.Add(8*time.Hour))
	clock.now = start.Add(13 * time.Minute)
	if used, err = manager.GetSessionByToken(t.Context(), "admin-session-token"); err != nil {
		t.Fatal(err)
	}
	requireSessionEnds(t, manager, used, start.Add(27*time.Minute), start.Add(8*time.Hour))
	later, err := manager.CreateAuthenticatedSession(t.Context(), "head-admin", "Admin Browser", AuthenticationMethodPassword, AssuranceLevelMultiFactor)
	if err != nil {
		t.Fatal(err)
	}
	requireSessionEnds(t, manager, later, clock.now.Add(15*time.Minute), clock.now.Add(4*time.Hour))

	// A session that replaces another keeps its end.
	clock.now = start.Add(20 * time.Minute)
	rotated, err := manager.RotateSession(t.Context(), "admin-session-token", "Admin Browser")
	if err != nil {
		t.Fatal(err)
	}
	requireSessionEnds(t, manager, rotated, clock.now.Add(15*time.Minute), start.Add(8*time.Hour))

	// Left idle past its end, it's over.
	clock.now = start.Add(36 * time.Minute)
	if gone, err := manager.GetSessionByToken(t.Context(), "admin-rotated-token"); gone != nil {
		t.Fatalf("a session idle past its end = %#v, %v", gone, err)
	}
}

func TestEverySignInUsesThePoliciesLengths(t *testing.T) {
	t.Run("password", func(t *testing.T) {
		now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
		manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{
			ids: []string{"password-session"}, tokens: []string{"password-session-token"},
		})
		insertPasswordLoginUser(t, manager, "person", "person", UserStatusActive, false, false, false, currentPasswordLoginHash(t), now)
		setSessionLengths(t, manager, "p-person", "4h", "12h", "person")
		result, err := manager.AuthenticatePassword(t.Context(), PasswordLoginOptions{
			Identifier: "person", Password: passwordLoginTestPassword, Source: "198.51.100.7",
		})
		if err != nil || result == nil {
			t.Fatalf("AuthenticatePassword() = %#v, %v", result, err)
		}
		requireSessionEnds(t, manager, result.Session, now.Add(4*time.Hour), now.Add(12*time.Hour))
	})
	t.Run("passkey", func(t *testing.T) {
		fixture := newPasskeyAuthenticationFixture(t, 7)
		now := fixture.clock.now
		setSessionLengths(t, fixture.manager, "p-person", "30m", "1d", fixture.userID)
		started, err := fixture.manager.StartPasskeyLogin(t.Context(), fixture.userID, "https://gofer.example", "198.51.100.20")
		if err != nil {
			t.Fatal(err)
		}
		result, err := fixture.manager.FinishPasskeyLogin(
			t.Context(), started.Challenge.Token, "https://gofer.example", []byte(`{"assertion":true}`), "198.51.100.20", "Browser",
		)
		if err != nil || result == nil {
			t.Fatalf("FinishPasskeyLogin() = %#v, %v", result, err)
		}
		requireSessionEnds(t, fixture.manager, result.Session, now.Add(30*time.Minute), now.Add(24*time.Hour))
	})
	t.Run("provider", func(t *testing.T) {
		now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
		manager := newDeterministicManager(t, &fixedClock{now: now}, &deterministicTokenGenerator{
			ids: []string{"federated-session"}, tokens: []string{"federated-session-token"},
		})
		insertActiveUser(t, manager, "person", false, now)
		setSessionLengths(t, manager, "p-field", "8h", "7d", "person")
		result, err := manager.completeFederatedPrimaryAuthenticationWithTransition(
			t.Context(), "person", "Browser", AuthenticationMethodFederatedMicrosoft, func(*sql.Tx, time.Time) error { return nil },
		)
		if err != nil || result == nil {
			t.Fatalf("federated sign-in = %#v, %v", result, err)
		}
		requireSessionEnds(t, manager, result.Session, now.Add(8*time.Hour), now.Add(7*24*time.Hour))
	})
	t.Run("authenticator app code", func(t *testing.T) {
		now := time.Date(2026, time.August, 9, 22, 30, 0, 0, time.UTC)
		manager, secret, _ := prepareTOTPLoginManager(t, now, secureTokenGenerator{})
		setSessionLengths(t, manager, "p-person", "1h", "8h", totpLoginTestUserID)
		started, err := manager.completeFederatedPrimaryAuthentication(t.Context(), totpLoginTestUserID, "Browser", AuthenticationMethodFederatedGoogle)
		if err != nil || started == nil || started.PreAuthChallenge == nil {
			t.Fatalf("completeFederatedPrimaryAuthentication() = %#v, %v", started, err)
		}
		session, err := manager.CompleteTOTPLogin(t.Context(), TOTPLoginOptions{
			Token: started.PreAuthChallenge.Token, Code: setupTOTPCode(t, secret, now),
			Origin: totpLoginTestOrigin, Source: "198.51.100.91", UserAgent: "Browser",
		})
		if err != nil {
			t.Fatal(err)
		}
		requireSessionEnds(t, manager, session, now.Add(time.Hour), now.Add(8*time.Hour))
	})
	t.Run("invitation through Google", func(t *testing.T) {
		now := time.Date(2026, time.August, 15, 10, 0, 0, 0, time.UTC)
		manager := newGoogleEnrollmentTestManager(t, now, &deterministicTokenGenerator{
			ids:    []string{"google-challenge", "google-identity", "enrollment-event", "session-id"},
			tokens: []string{"state-token", "nonce-token", "session-token"},
		})
		insertRedemptionUser(t, manager, "invitee", UserStatusPending, now)
		insertRedemptionToken(t, manager, "invitation-id", "invitee", "private-invitation", EnrollmentTokenPurposeEnrollment, now.Add(time.Hour))
		setSessionLengths(t, manager, "p-invitees", "4h", "14d", "invitee")
		start, err := manager.BeginGoogleEnrollment(t.Context(), "private-invitation")
		if err != nil {
			t.Fatal(err)
		}
		verifyGoogleEnrollmentClaims(manager, start.Challenge, "google-subject", "alex@example.com")
		result, err := manager.CompleteGoogleEnrollment(googleOAuthTestContext(t), start.Challenge.Token, "authorization-code", "Browser")
		if err != nil || result == nil {
			t.Fatalf("CompleteGoogleEnrollment() = %#v, %v", result, err)
		}
		requireSessionEnds(t, manager, result.Session, now.Add(4*time.Hour), now.Add(14*24*time.Hour))
	})
	t.Run("two-factor setup", func(t *testing.T) {
		now := time.Date(2026, time.August, 24, 12, 0, 0, 0, time.UTC)
		manager := newDeterministicManager(t, &fixedClock{now: now}, secureTokenGenerator{})
		insertPasswordLoginUser(t, manager, "person", "person", UserStatusActive, false, true, false, currentPasswordLoginHash(t), now.Add(-time.Hour))
		setSessionLengths(t, manager, "p-person", "8h", "7d", "person")
		login, err := manager.AuthenticatePassword(t.Context(), PasswordLoginOptions{
			Identifier: "person", Password: passwordLoginTestPassword, Source: "198.51.100.60",
		})
		if err != nil || login == nil || login.PreAuthChallenge == nil || !login.MFAEnrollmentRequired {
			t.Fatalf("AuthenticatePassword(required enrollment) = %#v, %v", login, err)
		}
		state, err := manager.GetMFAEnrollmentState(t.Context(), login.PreAuthChallenge.Token, "https://gofer.example")
		if err != nil || state == nil || state.Enrollment == nil {
			t.Fatalf("GetMFAEnrollmentState() = %#v, %v", state, err)
		}
		secret := strings.ReplaceAll(state.Enrollment.ManualKey, " ", "")
		if _, err := manager.ConfirmMFAEnrollmentTOTP(t.Context(), login.PreAuthChallenge.Token, "https://gofer.example", setupTOTPCode(t, secret, now)); err != nil {
			t.Fatal(err)
		}
		batch, err := manager.GenerateMFAEnrollmentRecoveryCodes(t.Context(), login.PreAuthChallenge.Token, "https://gofer.example", false)
		if err != nil {
			t.Fatal(err)
		}
		session, err := manager.CompleteMFAEnrollment(t.Context(), CompleteMFAEnrollmentOptions{
			Token: login.PreAuthChallenge.Token, Origin: "https://gofer.example", BatchID: batch.RecoveryBatchID, Saved: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		requireSessionEnds(t, manager, session, now.Add(8*time.Hour), now.Add(7*24*time.Hour))
	})
	t.Run("recovery code", func(t *testing.T) {
		now := time.Date(2026, 9, 10, 1, 0, 0, 0, time.UTC)
		manager, oldBatch := prepareRecoveryLoginManager(t, now, secureTokenGenerator{})
		setSessionLengths(t, manager, "p-person", "30m", "12h", totpLoginTestUserID)
		repair, err := startRecoveryRepair(t, manager, recoveryLoginTestToken, oldBatch.Codes[0])
		if err != nil {
			t.Fatal(err)
		}
		_, draft, _, err := manager.readRecoveryRepairDraft(t.Context(), repair.Token, totpLoginTestOrigin)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := manager.ConfirmRecoveryRepairTOTP(t.Context(), repair.Token, totpLoginTestOrigin, setupTOTPCode(t, draft.TOTPSecret, now)); err != nil {
			t.Fatal(err)
		}
		batch, err := manager.GenerateRecoveryRepairCodes(t.Context(), repair.Token, totpLoginTestOrigin, false)
		if err != nil {
			t.Fatal(err)
		}
		session, err := manager.CompleteRecoveryRepair(t.Context(), CompleteRecoveryRepairOptions{
			Token: repair.Token, Origin: totpLoginTestOrigin, BatchID: batch.RecoveryBatchID, Saved: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		requireSessionEnds(t, manager, session, now.Add(30*time.Minute), now.Add(12*time.Hour))
	})
}

// A session that replaces another after a security change keeps the old
// one's end, and the idle timeout its policies give it now.
func TestReplacedSessionsKeepTheirEnd(t *testing.T) {
	t.Run("password change", func(t *testing.T) {
		manager, clock, current, _ := newPasswordChangeFixture(t)
		setSessionLengths(t, manager, "p-person", "1h", "1d", "person")
		result, err := manager.ChangePassword(t.Context(), PasswordChangeOptions{
			SessionToken: current.Token, CurrentPassword: passwordLoginTestPassword,
			NewPassword: changedPasswordTestValue, UserAgent: "Browser",
		})
		if err != nil || result == nil {
			t.Fatalf("ChangePassword() = %#v, %v", result, err)
		}
		requireSessionEnds(t, manager, result.Session, clock.now.Add(time.Hour), current.AbsoluteExpiresAt)
	})
	t.Run("security setting", func(t *testing.T) {
		now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
		manager, clock, _, session := prepareMFAManagement(t, now, true)
		if _, err := manager.db.Write().ExecContext(t.Context(), `UPDATE users SET user_type='webmail', is_admin=0, mfa_required=0 WHERE id=?`, session.UserID); err != nil {
			t.Fatal(err)
		}
		setSessionLengths(t, manager, "p-person", "1h", "1d", session.UserID)
		clock.now = now.Add(5 * time.Minute)
		rotated, err := manager.SetPasskeyTOTPRequired(t.Context(), session.Token, false, "Browser")
		if err != nil {
			t.Fatal(err)
		}
		requireSessionEnds(t, manager, rotated, clock.now.Add(time.Hour), session.AbsoluteExpiresAt)
	})
}

// A page left open refreshes itself after live updates and reopens its
// stream of them; neither counts as use, so its session still ends when
// it's idle. What the person does counts.
func TestOnlyWhatPeopleDoKeepsASessionFromIdling(t *testing.T) {
	start := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	clock := &fixedClock{now: start}
	manager := newDeterministicManager(t, clock, &deterministicTokenGenerator{ids: []string{"ines-session"}, tokens: []string{"ines-session-token"}})
	insertActiveUser(t, manager, "ines", false, start)
	setSessionLengths(t, manager, "p-ines", "15m", "1d", "ines")
	session, err := manager.CreateAuthenticatedSession(t.Context(), "ines", "Browser", AuthenticationMethodPassword, AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	reached := 0
	handler := manager.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached++ }))
	serve := func(header http.Header) bool {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/folders", nil)
		for name, values := range header {
			request.Header[name] = values
		}
		request.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
		before := reached
		handler.ServeHTTP(httptest.NewRecorder(), request)
		return reached > before
	}
	background := []http.Header{{"X-Gofer-Background": {"1"}}, {"Accept": {"text/event-stream"}}}

	clock.now = start.Add(10 * time.Minute)
	for _, header := range background {
		if !serve(header) {
			t.Fatalf("a working session's %v request was refused", header)
		}
	}
	requireSessionEnds(t, manager, session, start.Add(15*time.Minute), start.Add(24*time.Hour))

	if !serve(http.Header{"X-Gofer-Background": {"0"}}) {
		t.Fatal("a request of the person's own was refused")
	}
	stored, err := manager.PeekSessionByToken(t.Context(), session.Token)
	if err != nil || stored == nil {
		t.Fatalf("PeekSessionByToken() = %#v, %v", stored, err)
	}
	requireSessionEnds(t, manager, stored, clock.now.Add(15*time.Minute), start.Add(24*time.Hour))

	// Left alone, the next refresh finds it over.
	clock.now = clock.now.Add(16 * time.Minute)
	for _, header := range background {
		if serve(header) {
			t.Fatalf("an idle session's %v request went through", header)
		}
	}
}
