package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// A reset token (credential_reset.go) can link an account from a sign-in
// provider: Google, Microsoft or the organization's. It goes through the
// provider's challenge for invitations and resets, which carries the token.
// The account it links replaces any other the person has from the same
// provider, so someone who lost theirs can link a new one.

// newEnrollmentChallenge is a provider challenge for userID's invitation or
// reset, its draft sealed by seal for the challenge it's given.
func (m *Manager) newEnrollmentChallenge(userID string, now time.Time, seal func(*PreAuthChallenge) ([]byte, error)) (*PreAuthChallenge, error) {
	origin, err := canonicalAuthOrigin(m.config.BaseURL)
	if err != nil {
		return nil, err
	}
	id, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate an enrollment challenge ID: %w", err)
	}
	state, err := m.tokens.Token(32)
	if err != nil {
		return nil, fmt.Errorf("generate an enrollment challenge state: %w", err)
	}
	nonce, err := m.tokens.Token(32)
	if err != nil {
		return nil, fmt.Errorf("generate an enrollment challenge nonce: %w", err)
	}
	challenge := &PreAuthChallenge{
		ID: id, Token: state, Nonce: nonce, UserID: userID,
		Purpose: ChallengePurposeFederatedEnrollment, Origin: origin, MaxAttempts: 1,
		CreatedAt: now, ExpiresAt: now.Add(defaultPreAuthLifetime),
	}
	payload, err := seal(challenge)
	if err != nil {
		return nil, err
	}
	challenge.PayloadCiphertext = payload
	return challenge, nil
}

// newGoogleEnrollmentChallenge is a Google challenge for userID that carries
// the invitation or reset token with tokenID, sealed in its draft.
func (m *Manager) newGoogleEnrollmentChallenge(userID, tokenID string, now time.Time) (*PreAuthChallenge, *googleLoginDraft, error) {
	draft := &googleLoginDraft{
		Version: googleLoginDraftVersion, CodeVerifier: oauth2.GenerateVerifier(),
		EnrollmentTokenID: tokenID,
	}
	challenge, err := m.newEnrollmentChallenge(userID, now, func(challenge *PreAuthChallenge) ([]byte, error) {
		return m.encryptGoogleLoginDraft(challenge, draft)
	})
	return challenge, draft, err
}

// insertEnrollmentChallenge stores challenge in place of the person's
// unfinished one from an invitation or a reset, whatever its provider.
func insertEnrollmentChallenge(ctx context.Context, tx *sql.Tx, challenge *PreAuthChallenge, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE auth_challenges
		SET consumed_at = COALESCE(consumed_at, ?), payload_ciphertext = NULL
		WHERE user_id = ? AND purpose = ? AND consumed_at IS NULL`,
		now, challenge.UserID, ChallengePurposeFederatedEnrollment,
	); err != nil {
		return fmt.Errorf("replace an enrollment challenge: %w", err)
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
		return fmt.Errorf("insert an enrollment challenge: %w", err)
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

// beginProviderCredentialReset checks a private, one-time reset token for
// linking method's account, and stores the challenge newChallenge makes for
// it. Its errors are findResetFor's.
func (m *Manager) beginProviderCredentialReset(
	ctx context.Context, resetToken string, method AuthenticationMethod,
	newChallenge func(userID, tokenID string, now time.Time) (*PreAuthChallenge, error),
) (*PreAuthChallenge, error) {
	rawToken := strings.TrimSpace(resetToken)
	now := m.clock.Now().UTC()
	candidate, err := m.findResetFor(ctx, rawToken, method, now)
	if err != nil {
		return nil, err
	}
	challenge, err := newChallenge(candidate.userID, candidate.tokenID, now)
	if err != nil {
		return nil, err
	}
	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if err := recheckResetFor(ctx, tx, rawToken, candidate, method, now); err != nil {
			return err
		}
		return insertEnrollmentChallenge(ctx, tx, challenge, now)
	})
	if err != nil {
		return nil, err
	}
	return challenge, nil
}

// BeginGoogleCredentialReset exchanges a private, one-time reset token for a
// short-lived Google challenge, like BeginGoogleEnrollment does for an
// invitation. Its errors are beginProviderCredentialReset's.
func (m *Manager) BeginGoogleCredentialReset(ctx context.Context, resetToken string) (*GoogleLoginStart, error) {
	if !m.HasGoogleLogin() || m.db == nil {
		return nil, fmt.Errorf("Google application login is not configured")
	}
	var draft *googleLoginDraft
	challenge, err := m.beginProviderCredentialReset(ctx, resetToken, AuthenticationMethodFederatedGoogle,
		func(userID, tokenID string, now time.Time) (*PreAuthChallenge, error) {
			challenge, made, err := m.newGoogleEnrollmentChallenge(userID, tokenID, now)
			draft = made
			return challenge, err
		})
	if err != nil {
		return nil, err
	}
	return m.googleEnrollmentStart(challenge, draft), nil
}

// BeginMicrosoftCredentialReset exchanges a private, one-time reset token
// for a short-lived Microsoft challenge. Its errors are
// beginProviderCredentialReset's.
func (m *Manager) BeginMicrosoftCredentialReset(ctx context.Context, resetToken string) (*MicrosoftLoginStart, error) {
	if !m.HasMicrosoftLogin() || m.db == nil {
		return nil, fmt.Errorf("Microsoft application login is not configured")
	}
	var draft *microsoftLoginDraft
	challenge, err := m.beginProviderCredentialReset(ctx, resetToken, AuthenticationMethodFederatedMicrosoft,
		func(userID, tokenID string, now time.Time) (*PreAuthChallenge, error) {
			draft = &microsoftLoginDraft{
				Version: microsoftLoginDraftVersion, CodeVerifier: oauth2.GenerateVerifier(),
				EnrollmentTokenID: tokenID,
			}
			return m.newEnrollmentChallenge(userID, now, func(challenge *PreAuthChallenge) ([]byte, error) {
				return m.encryptMicrosoftLoginDraft(challenge, draft)
			})
		})
	if err != nil {
		return nil, err
	}
	authorizationURL := microsoftApplicationAuthorizationURL(
		m.config.MicrosoftLoginClient, challenge.Token,
		oauth2.S256ChallengeOption(draft.CodeVerifier), oidc.Nonce(challenge.Nonce),
	)
	return &MicrosoftLoginStart{Challenge: challenge, AuthorizationURL: authorizationURL}, nil
}

// BeginOIDCCredentialReset exchanges a private, one-time reset token for a
// short-lived challenge with the organization's sign-in provider. Its
// errors are beginProviderCredentialReset's.
func (m *Manager) BeginOIDCCredentialReset(ctx context.Context, resetToken string) (*OIDCLoginStart, error) {
	if !m.HasOIDCLogin() || m.db == nil {
		return nil, fmt.Errorf("OIDC application login is not configured")
	}
	client, err := m.oidcOAuthClient(ctx)
	if err != nil {
		return nil, err
	}
	var draft *oidcLoginDraft
	challenge, err := m.beginProviderCredentialReset(ctx, resetToken, AuthenticationMethodFederatedOIDC,
		func(userID, tokenID string, now time.Time) (*PreAuthChallenge, error) {
			draft = &oidcLoginDraft{
				Version: oidcLoginDraftVersion, CodeVerifier: oauth2.GenerateVerifier(),
				EnrollmentTokenID: tokenID,
			}
			return m.newEnrollmentChallenge(userID, now, func(challenge *PreAuthChallenge) ([]byte, error) {
				return m.encryptOIDCLoginDraft(challenge, draft)
			})
		})
	if err != nil {
		return nil, err
	}
	authorizationURL := oidcApplicationAuthorizationURL(
		client, challenge.Token, oauth2.S256ChallengeOption(draft.CodeVerifier), oidc.Nonce(challenge.Nonce),
	)
	return &OIDCLoginStart{Challenge: challenge, AuthorizationURL: authorizationURL}, nil
}

// EnrollmentChallengeIsReset says whether the provider challenge with
// token, finished or not, came from a reset rather than an invitation. Only
// people still invited have invitations, so a challenge for anyone else
// came from a reset. It changes nothing, so a provider's callback can tell
// which to finish, and which page to go back to.
func (m *Manager) EnrollmentChallengeIsReset(ctx context.Context, challengeToken string) bool {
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

// providerAccount is the account a sign-in provider vouched for when it
// came back to a reset's challenge.
type providerAccount struct {
	provider, issuer, subject string
	email                     string
	emailVerified             bool
	// nonce is the one the provider's ID token carried.
	nonce string
}

// CompleteGoogleCredentialReset finishes a reset that went to Google, as
// completeProviderCredentialReset does.
func (m *Manager) CompleteGoogleCredentialReset(ctx context.Context, challengeToken, code, userAgent string) (*EnrollmentRedemptionResult, error) {
	challenge, draft, claims, err := m.verifyGoogleCallback(ctx, challengeToken, ChallengePurposeFederatedEnrollment, code)
	if err != nil {
		return nil, err
	}
	account := providerAccount{
		provider: googleIdentityProvider, issuer: googleLoginIssuer, subject: claims.Subject,
		email: strings.TrimSpace(claims.Email), emailVerified: true, nonce: claims.Nonce,
	}
	return m.completeProviderCredentialReset(ctx, challengeToken, userAgent, AuthenticationMethodFederatedGoogle,
		challenge, draft.EnrollmentTokenID, account, func(tx *sql.Tx) error {
			current, currentDraft, nonceHash, err := m.currentGoogleAuthorizationChallenge(ctx, tx, challengeToken, ChallengePurposeFederatedEnrollment)
			if err != nil || current.ID != challenge.ID || current.UserID != challenge.UserID ||
				!sameGoogleLoginDraft(currentDraft, draft) ||
				subtle.ConstantTimeCompare([]byte(hashToken(claims.Nonce)), []byte(nonceHash)) != 1 {
				return ErrPreAuthChallengeInvalid
			}
			return nil
		})
}

// CompleteMicrosoftCredentialReset finishes a reset that went to
// Microsoft, as completeProviderCredentialReset does.
func (m *Manager) CompleteMicrosoftCredentialReset(ctx context.Context, challengeToken, code, userAgent string) (*EnrollmentRedemptionResult, error) {
	challenge, draft, claims, err := m.verifyMicrosoftCallback(ctx, challengeToken, ChallengePurposeFederatedEnrollment, code)
	if err != nil {
		return nil, err
	}
	account := providerAccount{
		provider: microsoftIdentityProvider, issuer: claims.Issuer, subject: claims.Subject,
		email: claims.DisplayEmail(), nonce: claims.Nonce,
	}
	return m.completeProviderCredentialReset(ctx, challengeToken, userAgent, AuthenticationMethodFederatedMicrosoft,
		challenge, draft.EnrollmentTokenID, account, func(tx *sql.Tx) error {
			current, currentDraft, nonceHash, err := m.currentMicrosoftAuthorizationChallenge(ctx, tx, challengeToken, ChallengePurposeFederatedEnrollment)
			if err != nil || current.ID != challenge.ID || current.UserID != challenge.UserID ||
				!sameMicrosoftLoginDraft(currentDraft, draft) ||
				subtle.ConstantTimeCompare([]byte(hashToken(claims.Nonce)), []byte(nonceHash)) != 1 {
				return ErrPreAuthChallengeInvalid
			}
			return nil
		})
}

// CompleteOIDCCredentialReset finishes a reset that went to the
// organization's sign-in provider, as completeProviderCredentialReset does.
func (m *Manager) CompleteOIDCCredentialReset(ctx context.Context, challengeToken, code, userAgent string) (*EnrollmentRedemptionResult, error) {
	challenge, draft, claims, err := m.verifyOIDCCallback(ctx, challengeToken, ChallengePurposeFederatedEnrollment, code)
	if err != nil {
		return nil, err
	}
	account := providerAccount{
		provider: oidcIdentityProvider, issuer: claims.Issuer, subject: claims.Subject,
		email: claims.DisplayEmail(), emailVerified: claims.DisplayEmailVerified(), nonce: claims.Nonce,
	}
	return m.completeProviderCredentialReset(ctx, challengeToken, userAgent, AuthenticationMethodFederatedOIDC,
		challenge, draft.EnrollmentTokenID, account, func(tx *sql.Tx) error {
			current, currentDraft, nonceHash, err := m.currentOIDCAuthorizationChallenge(ctx, tx, challengeToken, ChallengePurposeFederatedEnrollment)
			if err != nil || current.ID != challenge.ID || current.UserID != challenge.UserID ||
				!sameOIDCLoginDraft(currentDraft, draft) ||
				subtle.ConstantTimeCompare([]byte(hashToken(claims.Nonce)), []byte(nonceHash)) != 1 {
				return ErrPreAuthChallengeInvalid
			}
			return nil
		})
}

// completeProviderCredentialReset links the account a provider vouched for
// at a reset's challenge to the person the reset token with tokenID is for,
// in place of any other account they have from that provider, ends their
// sessions and uses the token up, as redeeming it with a password would.
// recheck confirms, in the transaction, that the challenge is still the
// one the provider answered. An account already linked to them is fine;
// one linked to someone else is ErrFederatedIdentityConflict and leaves the
// token for another try. It signs nobody in.
func (m *Manager) completeProviderCredentialReset(
	ctx context.Context, challengeToken, userAgent string, method AuthenticationMethod,
	challenge *PreAuthChallenge, tokenID string, account providerAccount, recheck func(*sql.Tx) error,
) (*EnrollmentRedemptionResult, error) {
	end := func(failure FederatedLoginFailureReason) error {
		_ = m.TerminatePreAuthChallenge(ctx, challengeToken, ChallengePurposeFederatedEnrollment, m.config.BaseURL)
		return federatedLoginError(failure)
	}
	refuse := func() error {
		m.refuseCredentialReset(ctx, challenge.ID, challenge.UserID, method)
		return federatedLoginError(FederatedLoginFailureMethodNotAllowed)
	}
	if err := requireMethodForReset(ctx, m.db.Read(), challenge.UserID, method); err != nil {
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
		if err := recheck(tx); err != nil {
			return err
		}
		if err := recheckResetToken(ctx, tx, tokenID, challenge.UserID, method, now); err != nil {
			return err
		}

		var owner string
		err = tx.QueryRowContext(ctx, `SELECT user_id FROM auth_identities WHERE issuer = ? AND subject = ?`,
			account.issuer, account.subject).Scan(&owner)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("find whose account a reset found: %w", err)
		}
		conflict = owner != "" && owner != challenge.UserID
		var replaced int64
		if !conflict {
			removed, err := tx.ExecContext(ctx, `
				DELETE FROM auth_identities
				WHERE user_id = ? AND provider = ? AND NOT (issuer = ? AND subject = ?)`,
				challenge.UserID, account.provider, account.issuer, account.subject)
			if err != nil {
				return fmt.Errorf("replace the person's other account from the provider: %w", err)
			}
			if replaced, err = removed.RowsAffected(); err != nil {
				return fmt.Errorf("count the accounts a reset replaced: %w", err)
			}
			// An account already theirs stays as it is.
			if owner == "" {
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO auth_identities (
						id, user_id, provider, issuer, subject, email, email_verified, created_at, linked_at
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					identityID, challenge.UserID, account.provider, account.issuer, account.subject,
					account.email, boolInt(account.emailVerified), now, now); err != nil {
					return fmt.Errorf("link the account for a reset: %w", err)
				}
			}

			if result.RevokedSessions, err = useResetToken(ctx, tx, challenge.UserID, tokenID, now); err != nil {
				return err
			}
		}

		consumedChallenge, err := tx.ExecContext(ctx, `
			UPDATE auth_challenges
			SET attempts = attempts + 1, consumed_at = ?, payload_ciphertext = NULL
			WHERE id = ? AND challenge_hash = ? AND nonce_hash = ? AND purpose = ?
			  AND origin = ? AND user_id = ? AND session_id IS NULL
			  AND consumed_at IS NULL AND expires_at > ? AND attempts < max_attempts`,
			now, challenge.ID, hashToken(challengeToken), hashToken(account.nonce),
			ChallengePurposeFederatedEnrollment, challenge.Origin, challenge.UserID, now,
		)
		if err != nil {
			return fmt.Errorf("consume the reset's challenge: %w", err)
		}
		if count, err := consumedChallenge.RowsAffected(); err != nil || count != 1 {
			return ErrPreAuthChallengeInvalid
		}

		success, reason := true, AuthEventReasonChallengeConsumed
		reset := credentialReset{
			TokenID: tokenID, Method: method, Result: "linked",
			RevokedSessions: result.RevokedSessions, ReplacedAccounts: replaced,
		}
		if conflict {
			// The account is someone else's: this attempt is used up and
			// recorded, but the token and the person stay as they were.
			success, reason, reset.Result = false, AuthEventReasonInvalidCredentials, "identity_conflict"
		}
		return recordCredentialReset(ctx, tx, eventID, now, challenge.UserID, userAgent, success, reason, reset)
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
