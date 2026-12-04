package auth

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// newPasskeyResetTestManager is a manager for https://gofer.example whose
// browser makes passkeys with the fake it returns.
func newPasskeyResetTestManager(t *testing.T, now time.Time, tokens *deterministicTokenGenerator) (*Manager, *fixedClock, *fakePasskeyRegistration) {
	t.Helper()
	clock := &fixedClock{now: now}
	manager := newDeterministicManager(t, clock, tokens)
	registration := &fakePasskeyRegistration{
		beginCreation: []byte(`{"publicKey":{"challenge":"creation-challenge"}}`),
		beginSession:  []byte(`{"challenge":"server-session"}`),
		finishRecord:  testPasskeyCredentialRecord(t, []byte("first-passkey")),
	}
	manager.passkeyRegistrationFactory = func(origin string) (passkeyRegistrationCeremony, error) {
		if origin != "https://gofer.example" {
			return nil, fmt.Errorf("unexpected origin %q", origin)
		}
		return registration, nil
	}
	return manager, clock, registration
}

// passkeyResetState is what a reset with a passkey leaves behind for userID.
type passkeyResetState struct {
	tokenUsed, challengeConsumed bool
	passkeys, liveSessions       int
	authVersion                  int
	status                       UserStatus
}

func readPasskeyResetState(t *testing.T, manager *Manager, userID, tokenID, challengeID string) passkeyResetState {
	t.Helper()
	var state passkeyResetState
	read := manager.db.Read()
	for _, query := range []struct {
		sql  string
		args []any
		into any
	}{
		{`SELECT used_at IS NOT NULL FROM user_enrollment_tokens WHERE id = ?`, []any{tokenID}, &state.tokenUsed},
		{`SELECT COUNT(*) FROM auth_challenges WHERE id = ? AND consumed_at IS NOT NULL`, []any{challengeID}, &state.challengeConsumed},
		{`SELECT COUNT(*) FROM webauthn_credentials WHERE user_id = ?`, []any{userID}, &state.passkeys},
		{`SELECT COUNT(*) FROM sessions WHERE user_id = ? AND revoked_at IS NULL`, []any{userID}, &state.liveSessions},
		{`SELECT auth_version FROM users WHERE id = ?`, []any{userID}, &state.authVersion},
		{`SELECT status FROM users WHERE id = ?`, []any{userID}, &state.status},
	} {
		if err := read.QueryRowContext(t.Context(), query.sql, query.args...).Scan(query.into); err != nil {
			t.Fatalf("%s: %v", query.sql, err)
		}
	}
	return state
}

func TestPasskeyResetAddsAPasskeyEndsSessionsAndUsesTheToken(t *testing.T) {
	now := time.Date(2026, time.December, 2, 10, 0, 0, 0, time.UTC)
	manager, _, registration := newPasskeyResetTestManager(t, now, &deterministicTokenGenerator{
		ids:    []string{"reset-challenge-1", "reset-event-1", "passkey-row-1", "reset-challenge-2", "reset-event-2", "passkey-row-2"},
		tokens: []string{"challenge-token-1", "challenge-token-2"},
	})
	// Ines signs in with a password, which her policies now leave out.
	insertRedemptionUser(t, manager, "ines", UserStatusActive, now)
	insertRedemptionSession(t, manager, "ines-laptop", "ines", now)
	limitSignInMethods(t, manager, []string{policy.SignInPasskey}, "ines")
	insertRedemptionToken(t, manager, "reset-1", "ines", "reset-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	if _, err := manager.db.Write().Exec(`UPDATE users SET password_reset_requested_at = ? WHERE id = 'ines'`, now); err != nil {
		t.Fatal(err)
	}

	options, err := manager.StartPasskeyCredentialReset(t.Context(), " reset-secret ", "https://GOFER.example:443/", "Added with a reset token")
	if err != nil || options == nil {
		t.Fatalf("StartPasskeyCredentialReset() = %#v, %v", options, err)
	}
	challenge := options.Challenge
	if challenge.Purpose != ChallengePurposeEnrollment || challenge.UserID != "ines" || challenge.SessionID != "" ||
		challenge.Origin != "https://gofer.example" || challenge.MaxAttempts != 1 ||
		string(options.CreationJSON) != string(registration.beginCreation) ||
		len(registration.beginUsers) != 1 || len(registration.beginUsers[0].ID) != 32 {
		t.Fatalf("challenge = %#v, users = %#v", challenge, registration.beginUsers)
	}
	if before := readPasskeyResetState(t, manager, "ines", "reset-1", "reset-challenge-1"); before.tokenUsed || before.challengeConsumed || before.liveSessions != 1 {
		t.Fatalf("starting changed something: %+v", before)
	}

	result, err := manager.FinishPasskeyCredentialReset(t.Context(), "challenge-token-1", "https://gofer.example", []byte(`{"id":"first-passkey"}`), "Reset Browser/1.0")
	if err != nil || result == nil || result.UserID != "ines" || result.Purpose != EnrollmentTokenPurposeCredentialReset || result.RevokedSessions != 1 {
		t.Fatalf("FinishPasskeyCredentialReset() = %#v, %v", result, err)
	}
	after := readPasskeyResetState(t, manager, "ines", "reset-1", "reset-challenge-1")
	if !after.tokenUsed || !after.challengeConsumed || after.passkeys != 1 || after.liveSessions != 0 || after.authVersion != 2 || after.status != UserStatusActive {
		t.Fatalf("after the reset: %+v", after)
	}
	var name, rpID string
	var handle []byte
	if err := manager.db.Read().QueryRow(`
		SELECT c.name, c.rp_id, u.user_handle FROM webauthn_credentials c
		JOIN webauthn_users u ON u.user_id = c.user_id AND u.rp_id = c.rp_id
		WHERE c.id = 'passkey-row-1'`).Scan(&name, &rpID, &handle); err != nil {
		t.Fatal(err)
	}
	if name != "Added with a reset token" || rpID != "gofer.example" || !bytes.Equal(handle, registration.beginUsers[0].ID) {
		t.Fatalf("passkey = %q %q %x", name, rpID, handle)
	}
	var requested, ended int
	if err := manager.db.Read().QueryRow(`SELECT password_reset_requested_at IS NOT NULL FROM users WHERE id = 'ines'`).Scan(&requested); err != nil || requested != 0 {
		t.Fatalf("the reset request stayed: %d, %v", requested, err)
	}
	if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = 'ines' AND revocation_reason = ?`, SessionRevocationCredentialReset).Scan(&ended); err != nil || ended != 1 {
		t.Fatalf("sessions ended by the reset = %d, %v", ended, err)
	}
	success, metadata := lastResetEvent(t, manager, "ines")
	if !success || !strings.Contains(metadata, `"method":"passkey"`) || !strings.Contains(metadata, `"result":"added"`) ||
		!strings.Contains(metadata, `"token_id":"reset-1"`) || strings.Contains(metadata, "reset-secret") {
		t.Fatalf("event = %v %s", success, metadata)
	}
	if _, err := manager.FinishPasskeyCredentialReset(t.Context(), "challenge-token-1", "https://gofer.example", []byte(`{"id":"first-passkey"}`), "Reset Browser/1.0"); !errors.Is(err, ErrPasskeyRegistrationInvalid) {
		t.Fatalf("finishing twice = %v", err)
	}
	if _, err := manager.StartPasskeyCredentialReset(t.Context(), "reset-secret", "https://gofer.example", "Added with a reset token"); !errors.Is(err, ErrEnrollmentTokenInvalid) {
		t.Fatalf("a used token started again: %v", err)
	}

	// Another reset adds a second passkey under the same handle, and keeps
	// the first, as a password reset would.
	insertRedemptionToken(t, manager, "reset-2", "ines", "second-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	registration.finishRecord = testPasskeyCredentialRecord(t, []byte("second-passkey"))
	if _, err := manager.StartPasskeyCredentialReset(t.Context(), "second-secret", "https://gofer.example", "Added with a reset token"); err != nil {
		t.Fatal(err)
	}
	if len(registration.beginUsers) != 2 || !bytes.Equal(registration.beginUsers[1].ID, handle) || len(registration.beginUsers[1].Credentials) != 1 {
		t.Fatalf("the second reset's browser user = %#v", registration.beginUsers[1])
	}
	if _, err := manager.FinishPasskeyCredentialReset(t.Context(), "challenge-token-2", "https://gofer.example", []byte(`{"id":"second-passkey"}`), ""); err != nil {
		t.Fatal(err)
	}
	if second := readPasskeyResetState(t, manager, "ines", "reset-2", "reset-challenge-2"); !second.tokenUsed || second.passkeys != 2 {
		t.Fatalf("after the second reset: %+v", second)
	}
}

func TestPasskeyResetRefusesWhatItCantReset(t *testing.T) {
	now := time.Date(2026, time.December, 2, 11, 0, 0, 0, time.UTC)
	manager, _, registration := newPasskeyResetTestManager(t, now, &deterministicTokenGenerator{})
	insertRedemptionUser(t, manager, "quinn", UserStatusPending, now)
	insertRedemptionToken(t, manager, "invite-id", "quinn", "invite-secret", EnrollmentTokenPurposeEnrollment, now.Add(time.Hour))
	insertRedemptionUser(t, manager, "noor", UserStatusActive, now)
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, "noor")
	insertRedemptionToken(t, manager, "noor-reset", "noor", "noor-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	insertRedemptionUser(t, manager, "pavel", UserStatusActive, now)
	insertRedemptionToken(t, manager, "pavel-invite", "pavel", "pavel-invite-secret", EnrollmentTokenPurposeEnrollment, now.Add(time.Hour))
	insertRedemptionToken(t, manager, "pavel-reset", "pavel", "pavel-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	insertRedemptionUser(t, manager, "head-admin", UserStatusActive, now)
	if _, err := manager.db.Write().Exec(`UPDATE users SET user_type = 'management', is_admin = 1 WHERE id = 'head-admin'`); err != nil {
		t.Fatal(err)
	}
	giveAdministratorsRoles(t, manager)
	insertRedemptionToken(t, manager, "admin-reset", "head-admin", "admin-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))

	for _, test := range []struct {
		name, token, origin, passkey string
		want                         error
	}{
		{"an invitation", "invite-secret", "https://gofer.example", "Added", ErrEnrollmentTokenInvalid},
		{"an invitation for someone active", "pavel-invite-secret", "https://gofer.example", "Added", ErrEnrollmentTokenInvalid},
		{"a policy without passkeys", "noor-secret", "https://gofer.example", "Added", ErrSignInMethodNotAllowed},
		{"an administrator", "admin-secret", "https://gofer.example", "Added", ErrEnrollmentTokenInvalid},
		{"an unknown token", "nobody-secret", "https://gofer.example", "Added", ErrEnrollmentTokenInvalid},
		{"a passkey without a name", "pavel-secret", "https://gofer.example", "\n", ErrPasskeyNameInvalid},
	} {
		if options, err := manager.StartPasskeyCredentialReset(t.Context(), test.token, test.origin, test.passkey); options != nil || !errors.Is(err, test.want) {
			t.Errorf("%s = %#v, %v", test.name, options, err)
		}
	}
	if options, err := manager.StartPasskeyCredentialReset(t.Context(), "pavel-secret", "ftp://gofer.example", "Added"); options != nil || err == nil {
		t.Errorf("another origin = %#v, %v", options, err)
	}
	var challenges int
	if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM auth_challenges`).Scan(&challenges); err != nil || challenges != 0 || len(registration.beginUsers) != 0 {
		t.Fatalf("challenges = %d, began = %d, %v", challenges, len(registration.beginUsers), err)
	}
}

func TestPasskeyResetWorksForDisabledPeopleAndKeepsThemDisabled(t *testing.T) {
	now := time.Date(2026, time.December, 2, 12, 0, 0, 0, time.UTC)
	manager, _, _ := newPasskeyResetTestManager(t, now, &deterministicTokenGenerator{
		ids: []string{"olek-challenge", "olek-event", "olek-row"}, tokens: []string{"olek-challenge-token"},
	})
	insertRedemptionUser(t, manager, "olek", UserStatusDisabled, now)
	insertRedemptionToken(t, manager, "olek-reset", "olek", "olek-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	if _, err := manager.StartPasskeyCredentialReset(t.Context(), "olek-secret", "https://gofer.example", "Added"); err != nil {
		t.Fatalf("StartPasskeyCredentialReset() = %v", err)
	}
	if _, err := manager.FinishPasskeyCredentialReset(t.Context(), "olek-challenge-token", "https://gofer.example", []byte(`{}`), ""); err != nil {
		t.Fatalf("FinishPasskeyCredentialReset() = %v", err)
	}
	if state := readPasskeyResetState(t, manager, "olek", "olek-reset", "olek-challenge"); !state.tokenUsed || state.passkeys != 1 || state.status != UserStatusDisabled {
		t.Fatalf("after the reset: %+v", state)
	}
}

func TestPasskeyResetKeepsTheTokenWhenThePasskeyDoesntDo(t *testing.T) {
	now := time.Date(2026, time.December, 2, 13, 0, 0, 0, time.UTC)
	manager, _, registration := newPasskeyResetTestManager(t, now, &deterministicTokenGenerator{
		ids: []string{
			"ines-challenge-1", "ines-event-1",
			"olek-challenge", "olek-event", "olek-row",
			"ines-challenge-2", "ines-event-2", "ines-row-2",
			"ines-challenge-3", "ines-event-3", "ines-row-3",
		},
		tokens: []string{"ines-token-1", "olek-token", "ines-token-2", "ines-token-3"},
	})
	insertRedemptionUser(t, manager, "ines", UserStatusActive, now)
	insertRedemptionSession(t, manager, "ines-laptop", "ines", now)
	insertRedemptionToken(t, manager, "ines-reset", "ines", "ines-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	insertRedemptionUser(t, manager, "olek", UserStatusActive, now)
	insertRedemptionToken(t, manager, "olek-reset", "olek", "olek-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	start := func(token string) {
		t.Helper()
		if _, err := manager.StartPasskeyCredentialReset(t.Context(), token, "https://gofer.example", "Added"); err != nil {
			t.Fatalf("StartPasskeyCredentialReset(%s) = %v", token, err)
		}
	}
	finish := func(challengeToken string) error {
		_, err := manager.FinishPasskeyCredentialReset(t.Context(), challengeToken, "https://gofer.example", []byte(`{}`), "")
		return err
	}

	// The browser's answer doesn't verify.
	start("ines-secret")
	registration.finishErr = errors.New("attestation doesn't verify")
	var invalid *PasskeyRegistrationValidationError
	if err := finish("ines-token-1"); !errors.As(err, &invalid) {
		t.Fatalf("a rejected passkey = %v", err)
	}
	if state := readPasskeyResetState(t, manager, "ines", "ines-reset", "ines-challenge-1"); state.tokenUsed || !state.challengeConsumed || state.passkeys != 0 || state.liveSessions != 1 {
		t.Fatalf("after a rejected passkey: %+v", state)
	}
	if success, metadata := lastResetEvent(t, manager, "ines"); success || !strings.Contains(metadata, `"result":"rejected"`) {
		t.Fatalf("event = %v %s", success, metadata)
	}
	registration.finishErr = nil
	if err := finish("ines-token-1"); !errors.Is(err, ErrPasskeyRegistrationInvalid) {
		t.Fatalf("a used-up challenge = %v", err)
	}

	// Olek saves a passkey, and Ines's browser offers the same one.
	registration.finishRecord = testPasskeyCredentialRecord(t, []byte("shared-passkey"))
	start("olek-secret")
	if err := finish("olek-token"); err != nil {
		t.Fatal(err)
	}
	start("ines-secret")
	if err := finish("ines-token-2"); !errors.Is(err, ErrPasskeyDuplicate) {
		t.Fatalf("someone else's passkey = %v", err)
	}
	if state := readPasskeyResetState(t, manager, "ines", "ines-reset", "ines-challenge-2"); state.tokenUsed || !state.challengeConsumed || state.passkeys != 0 || state.liveSessions != 1 || state.authVersion != 1 {
		t.Fatalf("after someone else's passkey: %+v", state)
	}
	if success, metadata := lastResetEvent(t, manager, "ines"); success || !strings.Contains(metadata, `"result":"duplicate"`) {
		t.Fatalf("event = %v %s", success, metadata)
	}

	// The token still works for a passkey of her own.
	registration.finishRecord = testPasskeyCredentialRecord(t, []byte("ines-passkey"))
	start("ines-secret")
	if err := finish("ines-token-3"); err != nil {
		t.Fatal(err)
	}
	if state := readPasskeyResetState(t, manager, "ines", "ines-reset", "ines-challenge-3"); !state.tokenUsed || state.passkeys != 1 || state.liveSessions != 0 {
		t.Fatalf("after her own passkey: %+v", state)
	}
}

func TestPasskeyResetRechecksAtTheEnd(t *testing.T) {
	now := time.Date(2026, time.December, 2, 14, 0, 0, 0, time.UTC)
	manager, clock, _ := newPasskeyResetTestManager(t, now, &deterministicTokenGenerator{
		ids: []string{
			"policy-challenge", "policy-event", "policy-row",
			"revoked-challenge", "revoked-event", "revoked-row",
			"replaced-challenge", "newer-challenge",
			"late-challenge",
		},
		tokens: []string{"policy-token", "revoked-token", "replaced-token", "newer-token", "late-token"},
	})
	insertRedemptionUser(t, manager, "ines", UserStatusActive, now)
	insertRedemptionSession(t, manager, "ines-laptop", "ines", now)
	insertRedemptionToken(t, manager, "ines-reset", "ines", "ines-secret", EnrollmentTokenPurposeCredentialReset, now.Add(time.Hour))
	start := func() {
		t.Helper()
		if _, err := manager.StartPasskeyCredentialReset(t.Context(), "ines-secret", "https://gofer.example", "Added"); err != nil {
			t.Fatalf("StartPasskeyCredentialReset() = %v", err)
		}
	}
	finish := func(challengeToken, origin string) error {
		_, err := manager.FinishPasskeyCredentialReset(t.Context(), challengeToken, origin, []byte(`{}`), "")
		return err
	}
	unchanged := func(name, challengeID string) {
		t.Helper()
		if state := readPasskeyResetState(t, manager, "ines", "ines-reset", challengeID); state.tokenUsed || state.passkeys != 0 || state.liveSessions != 1 {
			t.Fatalf("%s changed something: %+v", name, state)
		}
	}

	// Her policies leave passkeys out by the time she's back.
	start()
	limitSignInMethods(t, manager, []string{policy.SignInPassword}, "ines")
	if err := finish("policy-token", "https://gofer.example"); !errors.Is(err, ErrSignInMethodNotAllowed) {
		t.Fatalf("a policy that left passkeys out = %v", err)
	}
	unchanged("a policy that left passkeys out", "policy-challenge")
	if state := readPasskeyResetState(t, manager, "ines", "ines-reset", "policy-challenge"); !state.challengeConsumed {
		t.Fatal("the refused challenge stayed usable")
	}
	var reason string
	if err := manager.db.Read().QueryRow(`SELECT reason FROM auth_events WHERE subject_user_id = 'ines' ORDER BY rowid DESC LIMIT 1`).Scan(&reason); err != nil || reason != string(AuthEventReasonMethodNotAllowed) {
		t.Fatalf("event reason = %q, %v", reason, err)
	}
	limitSignInMethods(t, manager, []string{policy.SignInPassword, policy.SignInPasskey}, "ines")

	// The token was revoked meanwhile.
	start()
	if _, err := manager.db.Write().Exec(`UPDATE user_enrollment_tokens SET revoked_at = ? WHERE id = 'ines-reset'`, now); err != nil {
		t.Fatal(err)
	}
	if err := finish("revoked-token", "https://gofer.example"); !errors.Is(err, ErrEnrollmentTokenInvalid) {
		t.Fatalf("a revoked token = %v", err)
	}
	unchanged("a revoked token", "revoked-challenge")
	if _, err := manager.db.Write().Exec(`UPDATE user_enrollment_tokens SET revoked_at = NULL WHERE id = 'ines-reset'`); err != nil {
		t.Fatal(err)
	}

	// Starting again replaces the unfinished start; another origin and a
	// late finish don't do either.
	start()
	start()
	if err := finish("replaced-token", "https://gofer.example"); !errors.Is(err, ErrPasskeyRegistrationInvalid) {
		t.Fatalf("a replaced start = %v", err)
	}
	if err := finish("newer-token", "https://other.example"); !errors.Is(err, ErrPasskeyRegistrationInvalid) {
		t.Fatalf("another origin = %v", err)
	}
	start()
	clock.now = now.Add(passkeyCeremonyLifetime + time.Second)
	if err := finish("late-token", "https://gofer.example"); !errors.Is(err, ErrPasskeyRegistrationInvalid) {
		t.Fatalf("a late finish = %v", err)
	}
	unchanged("the refused finishes", "late-challenge")
}

func TestPasskeyResetAndSecurityPageChallengesDontMix(t *testing.T) {
	fixture := newPasskeyTestFixture(t, false)
	ctx := t.Context()
	insertRedemptionToken(t, fixture.manager, "own-reset", "passkey-user", "own-secret", EnrollmentTokenPurposeCredentialReset, fixture.clock.now.Add(time.Hour))

	page, err := fixture.manager.StartPasskeyRegistration(ctx, fixture.session.Token, "https://gofer.example", "Work laptop")
	if err != nil {
		t.Fatal(err)
	}
	reset, err := fixture.manager.StartPasskeyCredentialReset(ctx, "own-secret", "https://gofer.example", "Added")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.manager.FinishPasskeyCredentialReset(ctx, page.Challenge.Token, "https://gofer.example", []byte(`{}`), ""); !errors.Is(err, ErrPasskeyRegistrationInvalid) {
		t.Fatalf("the security page's challenge finished a reset: %v", err)
	}
	if _, err := fixture.manager.FinishPasskeyRegistration(ctx, reset.Challenge.Token, fixture.session.Token, "https://gofer.example", []byte(`{}`), ""); !errors.Is(err, ErrPasskeyRegistrationInvalid) {
		t.Fatalf("a reset's challenge finished on the security page: %v", err)
	}
	// Starting the reset left the security page's start alone.
	if _, err := fixture.manager.FinishPasskeyRegistration(ctx, page.Challenge.Token, fixture.session.Token, "https://gofer.example", []byte(`{}`), ""); err != nil {
		t.Fatalf("the security page's passkey = %v", err)
	}
}
