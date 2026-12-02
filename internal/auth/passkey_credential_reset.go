package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// A reset token (credential_reset.go) can add a passkey. The browser makes
// it in two steps, as on the security settings page, with the token in
// place of a signed-in session: StartPasskeyCredentialReset checks the
// token and asks the browser for a passkey, and
// FinishPasskeyCredentialReset saves the one it made and uses the token
// up. Its challenge is an enrollment challenge for the person without a
// session, which setup's (for nobody) and the settings page's (with one)
// aren't. Passkeys the person already has stay, as a password reset leaves
// them.

// StartPasskeyCredentialReset checks a private, one-time reset token for
// adding a passkey called name, and returns what the browser needs to make
// one for origin. Its errors are findResetFor's, and ErrPasskeyNameInvalid.
func (m *Manager) StartPasskeyCredentialReset(ctx context.Context, resetToken, origin, name string) (*PasskeyRegistrationOptions, error) {
	if m.db == nil {
		return nil, fmt.Errorf("passkey resets need a database")
	}
	rawToken := strings.TrimSpace(resetToken)
	now := m.clock.Now().UTC()
	name, err := normalizePasskeyName(name)
	if err != nil {
		return nil, err
	}
	canonicalOrigin, rpID, err := canonicalWebAuthnRelyingParty(origin)
	if err != nil {
		return nil, fmt.Errorf("validate passkey relying party: %w", err)
	}
	candidate, err := m.findResetFor(ctx, rawToken, AuthenticationMethodPasskey, now)
	if err != nil {
		return nil, err
	}
	user, err := m.GetUserByID(ctx, candidate.userID)
	if err != nil {
		return nil, fmt.Errorf("load the person a passkey reset is for: %w", err)
	}
	if user == nil {
		return nil, ErrEnrollmentTokenInvalid
	}
	loaded, err := m.loadPasskeyCredentials(ctx, user, rpID)
	if err != nil {
		return nil, err
	}
	if len(loaded.WebAuthn.ID) == 0 {
		loaded.WebAuthn.ID = make([]byte, 32)
		if _, err := io.ReadFull(rand.Reader, loaded.WebAuthn.ID); err != nil {
			return nil, fmt.Errorf("generate WebAuthn user handle: %w", err)
		}
	}
	registration, err := m.passkeyRegistrationFactory(canonicalOrigin)
	if err != nil {
		return nil, err
	}
	creationJSON, sessionJSON, err := registration.Begin(loaded.WebAuthn)
	if err != nil {
		return nil, fmt.Errorf("begin passkey registration: %w", err)
	}
	if len(creationJSON) == 0 || len(sessionJSON) == 0 || len(sessionJSON) > passkeyRecordMaximumBytes {
		return nil, fmt.Errorf("WebAuthn registration adapter returned invalid state")
	}
	challengeID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate passkey reset challenge ID: %w", err)
	}
	challengeToken, err := m.tokens.Token(32)
	if err != nil {
		return nil, fmt.Errorf("generate passkey reset challenge token: %w", err)
	}
	challenge := &PreAuthChallenge{
		ID: challengeID, Token: challengeToken, UserID: candidate.userID,
		Purpose: ChallengePurposeEnrollment, Origin: canonicalOrigin, MaxAttempts: 1,
		CreatedAt: now, ExpiresAt: now.Add(passkeyCeremonyLifetime),
	}
	draft := &passkeyRegistrationDraft{
		Version: passkeyRegistrationDraftVersion, AuthVersion: loaded.AuthVersion,
		Name: name, RPID: rpID, UserHandle: append([]byte(nil), loaded.WebAuthn.ID...),
		SessionJSON: append(json.RawMessage(nil), sessionJSON...), EnrollmentTokenID: candidate.tokenID,
	}
	if challenge.PayloadCiphertext, err = m.encryptPasskeyRegistrationDraft(challenge, draft); err != nil {
		return nil, err
	}
	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if err := recheckResetFor(ctx, tx, rawToken, candidate, AuthenticationMethodPasskey, now); err != nil {
			return err
		}
		// A new start replaces the person's unfinished one.
		if _, err := tx.ExecContext(ctx, `
			UPDATE auth_challenges SET consumed_at = COALESCE(consumed_at, ?), payload_ciphertext = NULL
			WHERE user_id = ? AND session_id IS NULL AND purpose = ? AND consumed_at IS NULL`,
			now, challenge.UserID, ChallengePurposeEnrollment,
		); err != nil {
			return fmt.Errorf("replace a passkey reset challenge: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_challenges (
				id, user_id, session_id, challenge_hash, purpose, origin, attempts,
				max_attempts, payload_ciphertext, created_at, expires_at
			) VALUES (?, ?, NULL, ?, ?, ?, 0, ?, ?, ?, ?)`,
			challenge.ID, challenge.UserID, hashToken(challenge.Token), challenge.Purpose, challenge.Origin,
			challenge.MaxAttempts, challenge.PayloadCiphertext, challenge.CreatedAt, challenge.ExpiresAt,
		); err != nil {
			return fmt.Errorf("insert a passkey reset challenge: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &PasskeyRegistrationOptions{Challenge: challenge, CreationJSON: creationJSON}, nil
}

// currentPasskeyResetChallenge is the unfinished passkey reset challenge
// with challengeToken for origin, and its draft; anything else is
// ErrPasskeyRegistrationInvalid.
func (m *Manager) currentPasskeyResetChallenge(ctx context.Context, queryer authenticationPolicyQueryer, challengeToken, origin string, now time.Time) (*PreAuthChallenge, *passkeyRegistrationDraft, error) {
	if strings.TrimSpace(challengeToken) == "" {
		return nil, nil, ErrPasskeyRegistrationInvalid
	}
	challenge, err := scanPreAuthChallenge(queryer.QueryRowContext(ctx, preAuthChallengeSelect+`
		WHERE challenge_hash = ? AND purpose = ? AND origin = ?
		  AND user_id IS NOT NULL AND session_id IS NULL AND consumed_at IS NULL
		  AND expires_at > ? AND attempts < max_attempts`,
		hashToken(challengeToken), ChallengePurposeEnrollment, origin, now,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrPasskeyRegistrationInvalid
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load a passkey reset challenge: %w", err)
	}
	draft, err := m.decryptPasskeyRegistrationDraft(challenge, challenge.PayloadCiphertext)
	if err != nil || draft.Version != passkeyRegistrationDraftVersion || draft.EnrollmentTokenID == "" ||
		draft.Name == "" || draft.RPID == "" ||
		len(draft.UserHandle) < 16 || len(draft.UserHandle) > 64 || len(draft.SessionJSON) == 0 {
		return nil, nil, ErrPasskeyRegistrationInvalid
	}
	return challenge, draft, nil
}

// FinishPasskeyCredentialReset saves the passkey the browser made for the
// reset's challenge with challengeToken, ends the person's sessions and
// uses the token up. It signs nobody in. A response that doesn't verify is
// a PasskeyRegistrationValidationError, and a passkey already saved is
// ErrPasskeyDuplicate: both use the challenge up and leave the token for
// another try. A challenge that's gone is ErrPasskeyRegistrationInvalid, a
// token that's gone ErrEnrollmentTokenInvalid, and policies that now leave
// passkeys out ErrSignInMethodNotAllowed.
func (m *Manager) FinishPasskeyCredentialReset(ctx context.Context, challengeToken, origin string, responseJSON []byte, userAgent string) (*EnrollmentRedemptionResult, error) {
	if len(responseJSON) == 0 || len(responseJSON) > passkeyRegistrationMaxBodyBytes {
		return nil, &PasskeyRegistrationValidationError{}
	}
	canonicalOrigin, rpID, err := canonicalWebAuthnRelyingParty(origin)
	if err != nil || m.db == nil {
		return nil, ErrPasskeyRegistrationInvalid
	}
	challenge, draft, err := m.currentPasskeyResetChallenge(ctx, m.db.Read(), challengeToken, canonicalOrigin, m.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	if draft.RPID != rpID {
		return nil, ErrPasskeyRegistrationInvalid
	}
	user, err := m.GetUserByID(ctx, challenge.UserID)
	if err != nil {
		return nil, fmt.Errorf("load the person a passkey reset is for: %w", err)
	}
	if user == nil {
		return nil, ErrPasskeyRegistrationInvalid
	}
	loaded, err := m.loadPasskeyCredentials(ctx, user, rpID)
	if err != nil {
		return nil, err
	}
	if len(loaded.WebAuthn.ID) == 0 {
		loaded.WebAuthn.ID = append([]byte(nil), draft.UserHandle...)
	} else if !bytes.Equal(loaded.WebAuthn.ID, draft.UserHandle) {
		return nil, ErrPasskeyRegistrationInvalid
	}
	registration, err := m.passkeyRegistrationFactory(canonicalOrigin)
	if err != nil {
		return nil, err
	}
	eventID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate passkey reset event ID: %w", err)
	}
	userAgent = boundedUserAgent(userAgent)
	record, err := registration.Finish(loaded.WebAuthn, draft.SessionJSON, responseJSON)
	if err == nil {
		err = validatePasskeyRegistrationRecord(record)
	}
	if err != nil {
		// The browser's answer doesn't do: this challenge is used up and
		// recorded, and the token is left for another try.
		now := m.clock.Now().UTC()
		if err := m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
			if err := consumePasskeyResetChallenge(ctx, tx, challenge.ID, challengeToken, now); err != nil {
				return err
			}
			return recordCredentialReset(ctx, tx, eventID, now, challenge.UserID, userAgent, false, AuthEventReasonInvalidCredentials,
				credentialReset{TokenID: draft.EnrollmentTokenID, Method: AuthenticationMethodPasskey, Result: "rejected"})
		}); err != nil {
			return nil, err
		}
		return nil, &PasskeyRegistrationValidationError{}
	}
	rowID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate passkey credential ID: %w", err)
	}
	ciphertext, err := m.encryptPasskeyCredential(challenge.UserID, rowID, record.Record)
	if err != nil {
		return nil, err
	}
	transportsJSON, err := json.Marshal(record.Transports)
	if err != nil {
		return nil, fmt.Errorf("encode passkey transports: %w", err)
	}
	now := m.clock.Now().UTC()
	result := &EnrollmentRedemptionResult{UserID: challenge.UserID, Purpose: EnrollmentTokenPurposeCredentialReset}
	duplicate := false
	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		current, currentDraft, err := m.currentPasskeyResetChallenge(ctx, tx, challengeToken, canonicalOrigin, now)
		if err != nil || current.ID != challenge.ID || current.UserID != challenge.UserID ||
			!samePasskeyRegistrationDraft(currentDraft, draft) {
			return ErrPasskeyRegistrationInvalid
		}
		if err := recheckResetToken(ctx, tx, draft.EnrollmentTokenID, challenge.UserID, AuthenticationMethodPasskey, now); err != nil {
			return err
		}
		if err := consumePasskeyResetChallenge(ctx, tx, challenge.ID, challengeToken, now); err != nil {
			return err
		}
		reset := credentialReset{TokenID: draft.EnrollmentTokenID, Method: AuthenticationMethodPasskey}
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT user_id FROM webauthn_credentials WHERE credential_id = ?`, record.CredentialID).Scan(&existing)
		if err == nil {
			// This passkey is saved already: this attempt is used up and
			// recorded, but the token and the person stay as they were.
			duplicate = true
			reset.Result = "duplicate"
			return recordCredentialReset(ctx, tx, eventID, now, challenge.UserID, userAgent, false, AuthEventReasonInvalidCredentials, reset)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check duplicate passkey credential: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO webauthn_users (user_id, rp_id, user_handle, created_at)
			VALUES (?, ?, ?, ?)`, challenge.UserID, rpID, draft.UserHandle, now,
		); err != nil {
			return fmt.Errorf("persist WebAuthn user handle: %w", err)
		}
		var storedHandle []byte
		if err := tx.QueryRowContext(ctx, `
			SELECT user_handle FROM webauthn_users WHERE user_id = ? AND rp_id = ?`,
			challenge.UserID, rpID,
		).Scan(&storedHandle); err != nil || !bytes.Equal(storedHandle, draft.UserHandle) {
			return ErrPasskeyRegistrationInvalid
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO webauthn_credentials (
				id, user_id, credential_id, public_key, credential_ciphertext, key_version,
				sign_count, aaguid, transports, attachment, backup_eligible,
				backup_state, name, created_at, rp_id, flags, clone_warning
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			rowID, challenge.UserID, record.CredentialID, record.PublicKey, ciphertext,
			passkeyCredentialKeyVersion, record.SignCount, nullableBytes(record.AAGUID), string(transportsJSON),
			record.Attachment, boolInt(record.BackupEligible), boolInt(record.BackupState), draft.Name, now,
			rpID, record.Flags, boolInt(record.CloneWarning),
		); err != nil {
			return fmt.Errorf("persist passkey credential: %w", err)
		}
		if result.RevokedSessions, err = useResetToken(ctx, tx, challenge.UserID, draft.EnrollmentTokenID, now); err != nil {
			return err
		}
		reset.Result, reset.RevokedSessions = "added", result.RevokedSessions
		return recordCredentialReset(ctx, tx, eventID, now, challenge.UserID, userAgent, true, AuthEventReasonChallengeVerified, reset)
	})
	if errors.Is(err, ErrSignInMethodNotAllowed) {
		m.refuseCredentialReset(ctx, challenge.ID, challenge.UserID, AuthenticationMethodPasskey)
	}
	if err != nil {
		return nil, err
	}
	if duplicate {
		return nil, ErrPasskeyDuplicate
	}
	return result, nil
}

// consumePasskeyResetChallenge uses up the passkey reset challenge with id
// and challengeToken, in a transaction; one already used up or expired is
// ErrPasskeyRegistrationInvalid.
func consumePasskeyResetChallenge(ctx context.Context, tx *sql.Tx, id, challengeToken string, now time.Time) error {
	consumed, err := tx.ExecContext(ctx, `
		UPDATE auth_challenges SET attempts = max_attempts, consumed_at = ?, payload_ciphertext = NULL
		WHERE id = ? AND challenge_hash = ? AND consumed_at IS NULL AND expires_at > ?`,
		now, id, hashToken(challengeToken), now,
	)
	if err != nil {
		return fmt.Errorf("consume a passkey reset challenge: %w", err)
	}
	if count, err := consumed.RowsAffected(); err != nil || count != 1 {
		return ErrPasskeyRegistrationInvalid
	}
	return nil
}
