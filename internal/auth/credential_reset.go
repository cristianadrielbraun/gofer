package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// An administrator's reset token for a webmail user can set up any way to
// sign in their policies allow: a new password (enrollment_redemption.go), a
// passkey (passkey_credential_reset.go), or an account from a sign-in
// provider this server offers (federated_credential_reset.go). Whichever it
// sets up, it ends the person's sessions and is used up, and it signs
// nobody in: the person then signs in the new way, which asks for whatever
// second step they need, and refuses a disabled account. An
// administrator's reset token sets a password only.

// requireMethodForReset checks that a reset can set up method for userID: a
// webmail user who isn't an administrator (ErrEnrollmentTokenInvalid
// otherwise), whose policies allow method (ErrSignInMethodNotAllowed).
func requireMethodForReset(ctx context.Context, queryer authenticationPolicyQueryer, userID string, method AuthenticationMethod) error {
	bit, ok := signInMethodBit(method)
	if !ok {
		return fmt.Errorf("a reset can't set up %q", method)
	}
	var userType UserType
	var isAdmin int
	err := queryer.QueryRowContext(ctx, `SELECT user_type, is_admin FROM users WHERE id = ?`, userID).Scan(&userType, &isAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrEnrollmentTokenInvalid
	}
	if err != nil {
		return fmt.Errorf("load the person a reset is for: %w", err)
	}
	if userType != UserTypeWebmail || isAdmin == 1 {
		return ErrEnrollmentTokenInvalid
	}
	methods, err := policySignInMethods(ctx, queryer, userID)
	if err != nil {
		return err
	}
	if methods&bit == 0 {
		return ErrSignInMethodNotAllowed
	}
	return nil
}

// ResetWays are what a reset token can set up for someone.
type ResetWays struct {
	// Methods are the ways to sign in the token can set up, in the order
	// the console lists them: a password, a passkey, then the sign-in
	// providers this server offers.
	Methods []AuthenticationMethod
}

// Allows says whether the token can set up method.
func (ways ResetWays) Allows(method AuthenticationMethod) bool {
	return slices.Contains(ways.Methods, method)
}

// resetWaysOrder is the order ResetWays lists methods in.
var resetWaysOrder = []AuthenticationMethod{
	AuthenticationMethodPassword, AuthenticationMethodPasskey,
	AuthenticationMethodFederatedGoogle, AuthenticationMethodFederatedMicrosoft, AuthenticationMethodFederatedOIDC,
}

// CredentialResetWays are what a reset token for userID can set up. An
// administrator's sets a password; a mail user's sets whatever their
// policies allow of the ways this server offers, which may be nothing. An
// unknown person is sql.ErrNoRows.
func (m *Manager) CredentialResetWays(ctx context.Context, userID string) (ResetWays, error) {
	var userType UserType
	var isAdmin int
	if err := m.db.Read().QueryRowContext(ctx, `SELECT user_type, is_admin FROM users WHERE id = ?`, userID).Scan(&userType, &isAdmin); err != nil {
		return ResetWays{}, fmt.Errorf("load the person a reset is for: %w", err)
	}
	if userType != UserTypeWebmail || isAdmin == 1 {
		return ResetWays{Methods: []AuthenticationMethod{AuthenticationMethodPassword}}, nil
	}
	allowed, err := policySignInMethods(ctx, m.db.Read(), userID)
	if err != nil {
		return ResetWays{}, err
	}
	allowed &= m.offeredSignInMethods()
	var ways ResetWays
	for _, method := range resetWaysOrder {
		if bit, _ := signInMethodBit(method); allowed&bit != 0 {
			ways.Methods = append(ways.Methods, method)
		}
	}
	return ways, nil
}

// findResetFor finds the reset that a private, one-time reset token is, to
// set up method with it. A token that isn't a reset for an active or
// disabled webmail user is ErrEnrollmentTokenInvalid; one for someone whose
// policies leave method out is ErrSignInMethodNotAllowed.
func (m *Manager) findResetFor(ctx context.Context, rawToken string, method AuthenticationMethod, now time.Time) (*enrollmentRedemptionCandidate, error) {
	candidate, err := m.findEnrollmentRedemptionCandidate(ctx, rawToken, now)
	if err != nil {
		return nil, err
	}
	// The lookup finds resets only for people who are active or disabled,
	// and requireMethodForReset turns away all but mail users.
	if candidate == nil || candidate.purpose != EnrollmentTokenPurposeCredentialReset {
		return nil, ErrEnrollmentTokenInvalid
	}
	if err := requireMethodForReset(ctx, m.db.Read(), candidate.userID, method); err != nil {
		return nil, err
	}
	return candidate, nil
}

// recheckResetFor confirms, in a transaction, that rawToken is still the
// reset findResetFor found, and can still set up method.
func recheckResetFor(ctx context.Context, tx *sql.Tx, rawToken string, candidate *enrollmentRedemptionCandidate, method AuthenticationMethod, now time.Time) error {
	current, err := scanEnrollmentRedemptionCandidate(tx.QueryRowContext(ctx, `
		SELECT t.id, t.user_id, t.purpose, u.status,
		       u.username, u.user_type, COALESCE(t.created_by, '')
		FROM user_enrollment_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE t.id = ? AND t.token_hash = ?
		  AND t.used_at IS NULL AND t.revoked_at IS NULL AND t.expires_at > ?
		  AND u.deletion_pending = 0`,
		candidate.tokenID, hashToken(rawToken), now,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrEnrollmentTokenInvalid
	}
	if err != nil {
		return fmt.Errorf("recheck the reset token: %w", err)
	}
	if !sameEnrollmentRedemptionCandidate(current, candidate) {
		return ErrEnrollmentTokenInvalid
	}
	return requireMethodForReset(ctx, tx, current.userID, method)
}

// recheckResetToken confirms, in a transaction, that the reset token with
// tokenID can still set up method for userID: unused, unrevoked and
// unexpired, for them, while they're active or disabled. Its errors are
// findResetFor's.
func recheckResetToken(ctx context.Context, tx *sql.Tx, tokenID, userID string, method AuthenticationMethod, now time.Time) error {
	var tokenUserID string
	var purpose EnrollmentTokenPurpose
	var status UserStatus
	err := tx.QueryRowContext(ctx, `
		SELECT t.user_id, t.purpose, u.status
		FROM user_enrollment_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.id = ? AND t.used_at IS NULL AND t.revoked_at IS NULL AND t.expires_at > ?
		  AND u.deletion_pending = 0`,
		tokenID, now,
	).Scan(&tokenUserID, &purpose, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrEnrollmentTokenInvalid
	}
	if err != nil {
		return fmt.Errorf("recheck the reset token: %w", err)
	}
	if tokenUserID != userID || purpose != EnrollmentTokenPurposeCredentialReset ||
		(status != UserStatusActive && status != UserStatusDisabled) {
		return ErrEnrollmentTokenInvalid
	}
	return requireMethodForReset(ctx, tx, userID, method)
}

// useResetToken ends userID's sessions and uses up their reset token with
// tokenID, once it has set up a way to sign in, and returns how many
// sessions ended.
func useResetToken(ctx context.Context, tx *sql.Tx, userID, tokenID string, now time.Time) (int64, error) {
	reset, err := tx.ExecContext(ctx, `
		UPDATE users
		SET auth_version = auth_version + 1, password_reset_requested_at = NULL, updated_at = ?
		WHERE id = ? AND status IN ('active', 'disabled')`, now, userID)
	if err != nil {
		return 0, fmt.Errorf("invalidate reset user authentication version: %w", err)
	}
	if count, err := reset.RowsAffected(); err != nil || count != 1 {
		return 0, ErrEnrollmentTokenInvalid
	}
	revoked, err := tx.ExecContext(ctx, `
		UPDATE sessions
		SET revoked_at = ?, revoked_by = ?, revocation_reason = ?
		WHERE user_id = ? AND revoked_at IS NULL`,
		now, userID, SessionRevocationCredentialReset, userID,
	)
	if err != nil {
		return 0, fmt.Errorf("revoke sessions after credential reset: %w", err)
	}
	revokedSessions, err := revoked.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count sessions revoked after credential reset: %w", err)
	}
	consumed, err := tx.ExecContext(ctx, `
		UPDATE user_enrollment_tokens SET used_at = ?
		WHERE id = ? AND user_id = ? AND purpose = ?
		  AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
		now, tokenID, userID, EnrollmentTokenPurposeCredentialReset, now,
	)
	if err != nil {
		return 0, fmt.Errorf("consume the reset token: %w", err)
	}
	if count, err := consumed.RowsAffected(); err != nil || count != 1 {
		return 0, ErrEnrollmentTokenInvalid
	}
	return revokedSessions, nil
}

// refuseCredentialReset uses up the reset's challenge with challengeID and
// records that userID came back to policies that now leave method out.
func (m *Manager) refuseCredentialReset(ctx context.Context, challengeID, userID string, method AuthenticationMethod) {
	_ = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			UPDATE auth_challenges
			SET attempts = CASE WHEN attempts < max_attempts THEN attempts + 1 ELSE attempts END,
			    consumed_at = COALESCE(consumed_at, ?), payload_ciphertext = NULL
			WHERE id = ?`, m.clock.Now().UTC(), challengeID); err != nil {
			return err
		}
		return m.appendTransitionEvent(ctx, tx, "", userID, "", AuthEventCredentialResetCompleted, false,
			AuthEventReasonMethodNotAllowed, transitionEventMetadata{Method: method})
	})
}

// credentialReset is what a reset's event records about it.
type credentialReset struct {
	TokenID string               `json:"token_id"`
	Method  AuthenticationMethod `json:"method"`
	// Result is what came of it, such as "linked" or "added".
	Result          string `json:"result"`
	RevokedSessions int64  `json:"revoked_sessions,omitempty"`
	// ReplacedAccounts are the person's accounts from the same provider
	// that the one a reset linked replaced.
	ReplacedAccounts int64 `json:"replaced_accounts,omitempty"`
}

// recordCredentialReset records, in a transaction, a reset that set up a
// way to sign in for userID, or failed to.
func recordCredentialReset(
	ctx context.Context, tx *sql.Tx, eventID string, now time.Time, userID, userAgent string,
	success bool, reason AuthEventReason, reset credentialReset,
) error {
	metadata, err := json.Marshal(struct {
		Purpose EnrollmentTokenPurpose `json:"purpose"`
		credentialReset
	}{EnrollmentTokenPurposeCredentialReset, reset})
	if err != nil {
		return fmt.Errorf("encode a reset's event metadata: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO auth_events (
			id, occurred_at, actor_user_id, subject_user_id, event_type,
			success, reason, user_agent, metadata_json
		) VALUES (?, ?, NULL, ?, ?, ?, ?, ?, ?)`,
		eventID, now, userID, AuthEventCredentialResetCompleted,
		boolInt(success), reason, userAgent, string(metadata),
	); err != nil {
		return fmt.Errorf("record a reset: %w", err)
	}
	return nil
}
