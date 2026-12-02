package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// A reset token an administrator gives a webmail user can link their Google
// account instead of setting a new password, when this server offers Google
// sign-in and the person's policies allow it. It goes through the same kind
// of Google challenge as an invitation, told apart by the token it carries.
// Like a password reset, it ends the person's sessions and doesn't sign
// them in: they sign in with Google afterwards, which asks for whatever
// second step they need, and refuses a disabled account.

// newGoogleEnrollmentChallenge is a Google challenge for userID that carries
// the invitation or reset token with tokenID, sealed in its draft.
func (m *Manager) newGoogleEnrollmentChallenge(userID, tokenID string, now time.Time) (*PreAuthChallenge, *googleLoginDraft, error) {
	origin, err := canonicalAuthOrigin(m.config.BaseURL)
	if err != nil {
		return nil, nil, err
	}
	id, err := m.tokens.ID()
	if err != nil {
		return nil, nil, fmt.Errorf("generate Google enrollment challenge ID: %w", err)
	}
	state, err := m.tokens.Token(32)
	if err != nil {
		return nil, nil, fmt.Errorf("generate Google enrollment state: %w", err)
	}
	nonce, err := m.tokens.Token(32)
	if err != nil {
		return nil, nil, fmt.Errorf("generate Google enrollment nonce: %w", err)
	}
	draft := &googleLoginDraft{
		Version: googleLoginDraftVersion, CodeVerifier: oauth2.GenerateVerifier(),
		EnrollmentTokenID: tokenID,
	}
	challenge := &PreAuthChallenge{
		ID: id, Token: state, Nonce: nonce, UserID: userID,
		Purpose: ChallengePurposeFederatedEnrollment, Origin: origin, MaxAttempts: 1,
		CreatedAt: now, ExpiresAt: now.Add(defaultPreAuthLifetime),
	}
	payload, err := m.encryptGoogleLoginDraft(challenge, draft)
	if err != nil {
		return nil, nil, err
	}
	challenge.PayloadCiphertext = payload
	return challenge, draft, nil
}

// insertGoogleEnrollmentChallenge stores challenge in place of the person's
// unfinished one from an invitation or a reset.
func insertGoogleEnrollmentChallenge(ctx context.Context, tx *sql.Tx, challenge *PreAuthChallenge, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE auth_challenges
		SET consumed_at = COALESCE(consumed_at, ?), payload_ciphertext = NULL
		WHERE user_id = ? AND purpose = ? AND consumed_at IS NULL`,
		now, challenge.UserID, ChallengePurposeFederatedEnrollment,
	); err != nil {
		return fmt.Errorf("replace Google enrollment challenge: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO auth_challenges (
			id, user_id, session_id, challenge_hash, nonce_hash, purpose, origin,
			attempts, max_attempts, payload_ciphertext, created_at, expires_at
		) VALUES (?, ?, NULL, ?, ?, ?, ?, 0, ?, ?, ?, ?)`,
		challenge.ID, challenge.UserID, hashToken(challenge.Token), hashToken(challenge.Nonce),
		challenge.Purpose, challenge.Origin, challenge.MaxAttempts,
		challenge.PayloadCiphertext, challenge.CreatedAt, challenge.ExpiresAt,
	); err != nil {
		return fmt.Errorf("insert Google enrollment challenge: %w", err)
	}
	return nil
}

// googleEnrollmentStart is where challenge sends the browser: Google, asking
// only who the person is.
func (m *Manager) googleEnrollmentStart(challenge *PreAuthChallenge, draft *googleLoginDraft) *GoogleLoginStart {
	authorizationURL := googleApplicationAuthorizationURL(
		m.config.GoogleLoginClient,
		challenge.Token,
		oauth2.S256ChallengeOption(draft.CodeVerifier),
		oidc.Nonce(challenge.Nonce),
	)
	return &GoogleLoginStart{Challenge: challenge, AuthorizationURL: authorizationURL}
}

// requireGoogleForReset checks that a reset can link Google for userID: a
// webmail user who isn't an administrator (ErrEnrollmentTokenInvalid
// otherwise), whose policies allow Google (ErrSignInMethodNotAllowed).
func requireGoogleForReset(ctx context.Context, queryer authenticationPolicyQueryer, userID string) error {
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
	if methods&signInWithGoogle == 0 {
		return ErrSignInMethodNotAllowed
	}
	return nil
}

// ResetWays are what a reset token can set up for someone. The zero value
// is a password only, as for administrators.
type ResetWays struct {
	// PasswordLeftOut: their policies leave out passwords, so the token
	// can't set one.
	PasswordLeftOut bool
	// Google: the token can link their Google account instead, as this
	// server offers Google sign-in and their policies allow it.
	Google bool
}

// CredentialResetWays are what a reset token for userID can set up. An
// administrator's sets a password; a mail user's sets what their policies
// allow of a password and Google. An unknown person is sql.ErrNoRows.
func (m *Manager) CredentialResetWays(ctx context.Context, userID string) (ResetWays, error) {
	var userType UserType
	var isAdmin int
	if err := m.db.Read().QueryRowContext(ctx, `SELECT user_type, is_admin FROM users WHERE id = ?`, userID).Scan(&userType, &isAdmin); err != nil {
		return ResetWays{}, fmt.Errorf("load the person a reset is for: %w", err)
	}
	if userType != UserTypeWebmail || isAdmin == 1 {
		return ResetWays{}, nil
	}
	methods, err := policySignInMethods(ctx, m.db.Read(), userID)
	if err != nil {
		return ResetWays{}, err
	}
	return ResetWays{
		PasswordLeftOut: methods&signInWithPassword == 0,
		Google:          m.HasGoogleLogin() && methods&signInWithGoogle != 0,
	}, nil
}

// BeginGoogleCredentialReset exchanges a private, one-time reset token for a
// short-lived Google challenge, like BeginGoogleEnrollment does for an
// invitation. A token that isn't a reset for an active or disabled webmail
// user is ErrEnrollmentTokenInvalid; one for someone whose policies leave
// Google out is ErrSignInMethodNotAllowed.
func (m *Manager) BeginGoogleCredentialReset(ctx context.Context, resetToken string) (*GoogleLoginStart, error) {
	if !m.HasGoogleLogin() || m.db == nil {
		return nil, fmt.Errorf("Google application login is not configured")
	}
	rawToken := strings.TrimSpace(resetToken)
	now := m.clock.Now().UTC()
	candidate, err := m.findEnrollmentRedemptionCandidate(ctx, rawToken, now)
	if err != nil {
		return nil, err
	}
	// The lookup finds resets only for people who are active or disabled,
	// and requireGoogleForReset turns away all but mail users.
	if candidate == nil || candidate.purpose != EnrollmentTokenPurposeCredentialReset {
		return nil, ErrEnrollmentTokenInvalid
	}
	if err := requireGoogleForReset(ctx, m.db.Read(), candidate.userID); err != nil {
		return nil, err
	}
	challenge, draft, err := m.newGoogleEnrollmentChallenge(candidate.userID, candidate.tokenID, now)
	if err != nil {
		return nil, err
	}
	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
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
			return fmt.Errorf("recheck the reset token for Google: %w", err)
		}
		if !sameEnrollmentRedemptionCandidate(current, candidate) {
			return ErrEnrollmentTokenInvalid
		}
		if err := requireGoogleForReset(ctx, tx, current.userID); err != nil {
			return err
		}
		return insertGoogleEnrollmentChallenge(ctx, tx, challenge, now)
	})
	if err != nil {
		return nil, err
	}
	return m.googleEnrollmentStart(challenge, draft), nil
}

// GoogleChallengeIsReset says whether the Google challenge with token,
// finished or not, came from a reset rather than an invitation. Only people
// still invited have invitations, so a challenge for anyone else came from
// a reset. It changes nothing, so the Google callback can tell which to
// finish, and which page to go back to.
func (m *Manager) GoogleChallengeIsReset(ctx context.Context, challengeToken string) bool {
	if m.db == nil || strings.TrimSpace(challengeToken) == "" {
		return false
	}
	var status UserStatus
	err := m.db.Read().QueryRowContext(ctx, `
		SELECT u.status FROM auth_challenges c JOIN users u ON u.id = c.user_id
		WHERE c.challenge_hash = ? AND c.purpose = ?`,
		hashToken(challengeToken), ChallengePurposeFederatedEnrollment).Scan(&status)
	return err == nil && status != UserStatusPending
}

// CompleteGoogleCredentialReset links the Google account that answered a
// reset's challenge to the person the reset token is for, ends their
// sessions and uses the token up, as redeeming it with a password would. A
// Google account already linked to them is fine; one linked to someone else
// is ErrFederatedIdentityConflict and leaves the token for another try. It
// signs nobody in.
func (m *Manager) CompleteGoogleCredentialReset(ctx context.Context, challengeToken, code, userAgent string) (*EnrollmentRedemptionResult, error) {
	challenge, draft, claims, err := m.verifyGoogleCallback(ctx, challengeToken, ChallengePurposeFederatedEnrollment, code)
	if err != nil {
		return nil, err
	}
	end := func(failure FederatedLoginFailureReason) error {
		_ = m.TerminatePreAuthChallenge(ctx, challengeToken, ChallengePurposeFederatedEnrollment, m.config.BaseURL)
		return federatedLoginError(failure)
	}
	// refuse records that the person came back from Google to a policy that
	// now leaves Google out, using up the challenge.
	refuse := func() error {
		_ = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `
				UPDATE auth_challenges
				SET attempts = CASE WHEN attempts < max_attempts THEN attempts + 1 ELSE attempts END,
				    consumed_at = COALESCE(consumed_at, ?), payload_ciphertext = NULL
				WHERE id = ?`, m.clock.Now().UTC(), challenge.ID); err != nil {
				return err
			}
			return m.appendTransitionEvent(ctx, tx, "", challenge.UserID, "", AuthEventCredentialResetCompleted, false,
				AuthEventReasonMethodNotAllowed, transitionEventMetadata{Method: AuthenticationMethodFederatedGoogle})
		})
		return federatedLoginError(FederatedLoginFailureMethodNotAllowed)
	}
	if err := requireGoogleForReset(ctx, m.db.Read(), challenge.UserID); err != nil {
		if errors.Is(err, ErrSignInMethodNotAllowed) {
			return nil, refuse()
		}
		return nil, end(FederatedLoginFailureChallengeInvalid)
	}
	identityID, err := m.tokens.ID()
	if err != nil {
		return nil, end(FederatedLoginFailureInternal)
	}
	eventID, err := m.tokens.ID()
	if err != nil {
		return nil, end(FederatedLoginFailureInternal)
	}
	now := m.clock.Now().UTC()
	userAgent = boundedUserAgent(userAgent)
	result := &EnrollmentRedemptionResult{UserID: challenge.UserID, Purpose: EnrollmentTokenPurposeCredentialReset}
	conflict := false
	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		current, currentDraft, nonceHash, err := m.currentGoogleAuthorizationChallenge(ctx, tx, challengeToken, ChallengePurposeFederatedEnrollment)
		if err != nil || current.ID != challenge.ID || current.UserID != challenge.UserID ||
			!sameGoogleLoginDraft(currentDraft, draft) ||
			subtle.ConstantTimeCompare([]byte(hashToken(claims.Nonce)), []byte(nonceHash)) != 1 {
			return ErrPreAuthChallengeInvalid
		}
		var tokenUserID string
		var tokenPurpose EnrollmentTokenPurpose
		var status UserStatus
		err = tx.QueryRowContext(ctx, `
			SELECT t.user_id, t.purpose, u.status
			FROM user_enrollment_tokens t JOIN users u ON u.id = t.user_id
			WHERE t.id = ? AND t.used_at IS NULL AND t.revoked_at IS NULL AND t.expires_at > ?
			  AND u.deletion_pending = 0`,
			currentDraft.EnrollmentTokenID, now,
		).Scan(&tokenUserID, &tokenPurpose, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrEnrollmentTokenInvalid
		}
		if err != nil {
			return fmt.Errorf("recheck the reset token for Google: %w", err)
		}
		if tokenUserID != current.UserID || tokenPurpose != EnrollmentTokenPurposeCredentialReset ||
			(status != UserStatusActive && status != UserStatusDisabled) {
			return ErrEnrollmentTokenInvalid
		}
		if err := requireGoogleForReset(ctx, tx, current.UserID); err != nil {
			return err
		}

		inserted, err := tx.ExecContext(ctx, `
			INSERT INTO auth_identities (
				id, user_id, provider, issuer, subject, email, email_verified,
				created_at, linked_at, last_used_at
			) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)
			ON CONFLICT(issuer, subject) DO NOTHING`,
			identityID, current.UserID, googleIdentityProvider, googleLoginIssuer,
			claims.Subject, strings.TrimSpace(claims.Email), now, now, now,
		)
		if err != nil {
			return fmt.Errorf("link Google for a reset: %w", err)
		}
		if count, err := inserted.RowsAffected(); err != nil {
			return fmt.Errorf("count the Google account linked for a reset: %w", err)
		} else if count != 1 {
			var owner string
			if err := tx.QueryRowContext(ctx, `SELECT user_id FROM auth_identities WHERE issuer = ? AND subject = ?`,
				googleLoginIssuer, claims.Subject).Scan(&owner); err != nil {
				return fmt.Errorf("find whose Google account a reset found: %w", err)
			}
			conflict = owner != current.UserID
		}

		if !conflict {
			reset, err := tx.ExecContext(ctx, `
				UPDATE users
				SET auth_version = auth_version + 1, password_reset_requested_at = NULL, updated_at = ?
				WHERE id = ? AND status IN ('active', 'disabled')`, now, current.UserID)
			if err != nil {
				return fmt.Errorf("invalidate reset user authentication version: %w", err)
			}
			if count, err := reset.RowsAffected(); err != nil || count != 1 {
				return ErrEnrollmentTokenInvalid
			}
			revoked, err := tx.ExecContext(ctx, `
				UPDATE sessions
				SET revoked_at = ?, revoked_by = ?, revocation_reason = ?
				WHERE user_id = ? AND revoked_at IS NULL`,
				now, current.UserID, SessionRevocationCredentialReset, current.UserID,
			)
			if err != nil {
				return fmt.Errorf("revoke sessions after credential reset: %w", err)
			}
			if result.RevokedSessions, err = revoked.RowsAffected(); err != nil {
				return fmt.Errorf("count sessions revoked after credential reset: %w", err)
			}
			consumed, err := tx.ExecContext(ctx, `
				UPDATE user_enrollment_tokens SET used_at = ?
				WHERE id = ? AND user_id = ? AND purpose = ?
				  AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
				now, currentDraft.EnrollmentTokenID, current.UserID, EnrollmentTokenPurposeCredentialReset, now,
			)
			if err != nil {
				return fmt.Errorf("consume the reset token: %w", err)
			}
			if count, err := consumed.RowsAffected(); err != nil || count != 1 {
				return ErrEnrollmentTokenInvalid
			}
		}

		consumedChallenge, err := tx.ExecContext(ctx, `
			UPDATE auth_challenges
			SET attempts = attempts + 1, consumed_at = ?, payload_ciphertext = NULL
			WHERE id = ? AND challenge_hash = ? AND nonce_hash = ? AND purpose = ?
			  AND origin = ? AND user_id = ? AND session_id IS NULL
			  AND consumed_at IS NULL AND expires_at > ? AND attempts < max_attempts`,
			now, current.ID, hashToken(challengeToken), hashToken(claims.Nonce),
			ChallengePurposeFederatedEnrollment, current.Origin, current.UserID, now,
		)
		if err != nil {
			return fmt.Errorf("consume the reset's Google challenge: %w", err)
		}
		if count, err := consumedChallenge.RowsAffected(); err != nil || count != 1 {
			return ErrPreAuthChallengeInvalid
		}

		outcome, success, reason := "linked", 1, AuthEventReasonChallengeConsumed
		if conflict {
			// The Google account is someone else's: this attempt is used up and
			// recorded, but the token and the person stay as they were.
			outcome, success, reason = "identity_conflict", 0, AuthEventReasonInvalidCredentials
		}
		metadata, err := googleCredentialResetEventJSON(currentDraft.EnrollmentTokenID, outcome, result.RevokedSessions)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_events (
				id, occurred_at, actor_user_id, subject_user_id, event_type,
				success, reason, user_agent, metadata_json
			) VALUES (?, ?, NULL, ?, ?, ?, ?, ?, ?)`,
			eventID, now, current.UserID, AuthEventCredentialResetCompleted,
			success, reason, userAgent, metadata,
		); err != nil {
			return fmt.Errorf("record the reset with Google: %w", err)
		}
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrSignInMethodNotAllowed):
			return nil, refuse()
		case errors.Is(err, ErrEnrollmentTokenInvalid), errors.Is(err, ErrPreAuthChallengeInvalid):
			return nil, end(FederatedLoginFailureChallengeInvalid)
		default:
			return nil, end(FederatedLoginFailurePolicyCompletion)
		}
	}
	if conflict {
		return nil, ErrFederatedIdentityConflict
	}
	return result, nil
}

func googleCredentialResetEventJSON(tokenID, outcome string, revokedSessions int64) (string, error) {
	metadata := struct {
		TokenID         string                 `json:"token_id"`
		Purpose         EnrollmentTokenPurpose `json:"purpose"`
		Method          AuthenticationMethod   `json:"method"`
		Result          string                 `json:"result"`
		RevokedSessions int64                  `json:"revoked_sessions,omitempty"`
	}{
		TokenID: tokenID, Purpose: EnrollmentTokenPurposeCredentialReset,
		Method: AuthenticationMethodFederatedGoogle, Result: outcome, RevokedSessions: revokedSessions,
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return "", fmt.Errorf("encode the reset with Google's event metadata: %w", err)
	}
	return string(encoded), nil
}
