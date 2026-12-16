package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

var (
	ErrAdministratorRequired        = authz.ErrForbidden
	ErrRecentStepUpRequired         = errors.New("recent verification required")
	ErrEnrollmentTokenTargetInvalid = errors.New("user is not eligible for this token purpose")
)

type EnrollmentTokenPurpose string

const (
	EnrollmentTokenPurposeEnrollment      EnrollmentTokenPurpose = "enrollment"
	EnrollmentTokenPurposeCredentialReset EnrollmentTokenPurpose = "credential_reset"

	defaultEnrollmentTokenLifetime      = 24 * time.Hour
	maximumEnrollmentTokenLifetime      = 7 * 24 * time.Hour
	defaultCredentialResetTokenLifetime = 30 * time.Minute
	maximumCredentialResetTokenLifetime = 24 * time.Hour
	minimumEnrollmentTokenLifetime      = time.Minute
	enrollmentTokenRetention            = 30 * 24 * time.Hour
	enrollmentTokenCleanupBatchSize     = 500
)

func (purpose EnrollmentTokenPurpose) Valid() bool {
	return purpose == EnrollmentTokenPurposeEnrollment || purpose == EnrollmentTokenPurposeCredentialReset
}

type EnrollmentToken struct {
	ID        string
	Token     string
	UserID    string
	CreatedBy string
	Purpose   EnrollmentTokenPurpose
	CreatedAt time.Time
	ExpiresAt time.Time
	UsedAt    *time.Time
	RevokedAt *time.Time
}

type IssueEnrollmentTokenOptions struct {
	UserID         string
	CreatedBy      string
	ActorSessionID string
	Purpose        EnrollmentTokenPurpose
	Lifetime       time.Duration
}

const enrollmentTokenSelect = `SELECT id, user_id, COALESCE(created_by, ''), purpose,
	created_at, expires_at, used_at, revoked_at
	FROM user_enrollment_tokens`

func scanEnrollmentToken(row rowScanner) (*EnrollmentToken, error) {
	token := &EnrollmentToken{}
	var usedAt, revokedAt sql.NullTime
	if err := row.Scan(
		&token.ID, &token.UserID, &token.CreatedBy, &token.Purpose,
		&token.CreatedAt, &token.ExpiresAt, &usedAt, &revokedAt,
	); err != nil {
		return nil, err
	}
	if usedAt.Valid {
		token.UsedAt = &usedAt.Time
	}
	if revokedAt.Valid {
		token.RevokedAt = &revokedAt.Time
	}
	return token, nil
}

// IssueEnrollmentToken returns the raw secret only in the newly issued value.
// SQLite stores only its hash. Issuing another token atomically revokes every
// unused token for the same user and purpose before inserting the replacement.
func (m *Manager) IssueEnrollmentToken(ctx context.Context, options IssueEnrollmentTokenOptions) (*EnrollmentToken, error) {
	return m.issueEnrollmentToken(ctx, options, false)
}

// ResetAdministratorSignInOptions names the administrator whose sign-in
// another administrator resets.
type ResetAdministratorSignInOptions struct {
	ActorUserID    string
	ActorSessionID string
	TargetUserID   string
}

// ResetAdministratorSignIn gives another administrator a reset token. Like a
// mail user's, it changes nothing until it's used; using it sets a new
// password, retires their authenticator app, recovery codes and passkeys,
// and signs them out, so their next sign-in sets up two-factor
// authentication again. Nobody resets their own sign-in this way.
func (m *Manager) ResetAdministratorSignIn(ctx context.Context, options ResetAdministratorSignInOptions) (*EnrollmentToken, error) {
	return m.issueEnrollmentToken(ctx, IssueEnrollmentTokenOptions{
		UserID: options.TargetUserID, CreatedBy: options.ActorUserID, ActorSessionID: options.ActorSessionID,
		Purpose: EnrollmentTokenPurposeCredentialReset,
	}, true)
}

// issueEnrollmentToken issues a token; administrator is a reset of another
// administrator's sign-in, which asks for admins.manage.
func (m *Manager) issueEnrollmentToken(ctx context.Context, options IssueEnrollmentTokenOptions, administrator bool) (*EnrollmentToken, error) {
	userID := strings.TrimSpace(options.UserID)
	createdBy := strings.TrimSpace(options.CreatedBy)
	actorSessionID := strings.TrimSpace(options.ActorSessionID)
	if userID == "" {
		return nil, ErrEnrollmentTokenTargetInvalid
	}
	if createdBy == "" {
		return nil, ErrAdministratorRequired
	}
	if !hasSessionOrToken(ctx, actorSessionID) {
		return nil, ErrRecentStepUpRequired
	}
	if !options.Purpose.Valid() {
		return nil, fmt.Errorf("invalid enrollment token purpose %q", options.Purpose)
	}
	lifetime, err := enrollmentTokenLifetime(options.Purpose, options.Lifetime)
	if err != nil {
		return nil, err
	}

	id, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate enrollment token ID: %w", err)
	}
	rawToken, err := m.tokens.Token(32)
	if err != nil {
		return nil, fmt.Errorf("generate enrollment token: %w", err)
	}
	eventID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate enrollment token event ID: %w", err)
	}

	now := m.clock.Now().UTC()
	token := &EnrollmentToken{
		ID:        id,
		Token:     rawToken,
		UserID:    userID,
		CreatedBy: createdBy,
		Purpose:   options.Purpose,
		CreatedAt: now,
		ExpiresAt: now.Add(lifetime),
	}
	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		permission := enrollmentTokenPermission(options.Purpose)
		if administrator {
			permission = authz.AdminsManage
		}
		if err := requireAdministratorPermission(ctx, tx, createdBy, actorSessionID, permission, now); err != nil {
			return err
		}
		if err := requirePersonInScope(ctx, tx, createdBy, userID, ErrEnrollmentTokenTargetInvalid); err != nil {
			return err
		}
		if administrator {
			if err := requireAdministratorResetTarget(ctx, tx, userID, createdBy); err != nil {
				return err
			}
		} else if err := requireEnrollmentTokenTarget(ctx, tx, userID, options.Purpose); err != nil {
			return err
		}
		if options.Purpose == EnrollmentTokenPurposeCredentialReset {
			if _, err := tx.ExecContext(ctx, `
				UPDATE users
				SET password_reset_requested_at = NULL, updated_at = ?
				WHERE id = ?`, now, userID,
			); err != nil {
				return fmt.Errorf("resolve password reset request: %w", err)
			}
		}

		replaced, err := tx.ExecContext(ctx, `
			UPDATE user_enrollment_tokens
			SET revoked_at = ?
			WHERE user_id = ? AND purpose = ?
			  AND used_at IS NULL AND revoked_at IS NULL`,
			now, userID, options.Purpose,
		)
		if err != nil {
			return fmt.Errorf("revoke replaced enrollment tokens: %w", err)
		}
		replacedCount, err := replaced.RowsAffected()
		if err != nil {
			return fmt.Errorf("count replaced enrollment tokens: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO user_enrollment_tokens (
				id, user_id, created_by, token_hash, purpose, created_at, expires_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			token.ID, token.UserID, token.CreatedBy, hashToken(token.Token), token.Purpose,
			token.CreatedAt, token.ExpiresAt,
		); err != nil {
			return fmt.Errorf("insert enrollment token: %w", err)
		}

		metadata, err := enrollmentTokenEventJSON(token.ID, token.Purpose, replacedCount)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_events (
				id, occurred_at, actor_user_id, subject_user_id, session_id, event_type,
				success, reason, metadata_json
			) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			eventID, now, createdBy, userID, nullableIdentifier(actorSessionID), AuthEventEnrollmentIssued,
			AuthEventReasonAdministratorAction, metadata,
		); err != nil {
			return fmt.Errorf("record enrollment token issuance: %w", err)
		}
		if err := m.auditAdministratorChange(ctx, tx, createdBy, actorSessionID, audit.Event{
			Action:        issuedTokenAuditAction(token.Purpose, administrator),
			Target:        audit.Target{Kind: auditTargetUser, ID: userID},
			Metadata:      map[string]any{"replaced_count": replacedCount, "expires_at": token.ExpiresAt.UTC()},
			CorrelationID: eventID,
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return token, nil
}

// ListEnrollmentTokens returns metadata only; raw token values and hashes are
// never exposed through this read path.
func (m *Manager) ListEnrollmentTokens(ctx context.Context, actorID, userID string) ([]EnrollmentToken, error) {
	actorID = strings.TrimSpace(actorID)
	userID = strings.TrimSpace(userID)
	if err := authz.Require(ctx, m.db.Read(), actorID, authz.UsersRead); err != nil {
		return nil, err
	}
	if in, err := authz.InScope(ctx, m.db.Read(), actorID, userID); err != nil {
		return nil, err
	} else if !in {
		return nil, ErrAdministratorUserNotFound
	}
	rows, err := m.db.Read().QueryContext(ctx, enrollmentTokenSelect+`
		WHERE user_id = ? ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list enrollment tokens: %w", err)
	}
	defer rows.Close()
	var tokens []EnrollmentToken
	for rows.Next() {
		token, err := scanEnrollmentToken(rows)
		if err != nil {
			return nil, fmt.Errorf("scan enrollment token: %w", err)
		}
		tokens = append(tokens, *token)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate enrollment tokens: %w", err)
	}
	return tokens, nil
}

// RevokeEnrollmentToken uses the target user and token ID together so foreign
// and missing records are indistinguishable to the caller.
func (m *Manager) RevokeEnrollmentToken(ctx context.Context, actorID, actorSessionID, userID, tokenID string) (bool, error) {
	actorID = strings.TrimSpace(actorID)
	actorSessionID = strings.TrimSpace(actorSessionID)
	userID = strings.TrimSpace(userID)
	tokenID = strings.TrimSpace(tokenID)
	if actorID == "" {
		return false, ErrAdministratorRequired
	}
	if actorSessionID == "" {
		return false, ErrRecentStepUpRequired
	}
	if userID == "" || tokenID == "" {
		return false, nil
	}
	eventID, err := m.tokens.ID()
	if err != nil {
		return false, fmt.Errorf("generate enrollment revocation event ID: %w", err)
	}
	now := m.clock.Now().UTC()
	revoked := false
	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorID, actorSessionID, authz.UsersCredentials, now); err != nil {
			return err
		}
		if err := requirePersonInScope(ctx, tx, actorID, userID, ErrEnrollmentTokenTargetInvalid); err != nil {
			return err
		}
		if err := requireAdministratorTargetPermission(ctx, tx, actorID, actorSessionID, userID, now); err != nil {
			return err
		}
		var purpose EnrollmentTokenPurpose
		err := tx.QueryRowContext(ctx, `
			UPDATE user_enrollment_tokens
			SET revoked_at = ?
			WHERE id = ? AND user_id = ? AND used_at IS NULL AND revoked_at IS NULL
			  AND expires_at > ?
			RETURNING purpose`,
			now, tokenID, userID, now,
		).Scan(&purpose)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("revoke enrollment token: %w", err)
		}
		metadata, err := enrollmentTokenEventJSON(tokenID, purpose, 0)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_events (
				id, occurred_at, actor_user_id, subject_user_id, session_id, event_type,
				success, reason, metadata_json
			) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			eventID, now, actorID, userID, nullableIdentifier(actorSessionID), AuthEventEnrollmentRevoked,
			AuthEventReasonAdministratorAction, metadata,
		); err != nil {
			return fmt.Errorf("record enrollment token revocation: %w", err)
		}
		if err := m.auditAdministratorChange(ctx, tx, actorID, actorSessionID, audit.Event{
			Action:        enrollmentTokenAuditAction(purpose, "revoked"),
			Target:        audit.Target{Kind: auditTargetUser, ID: userID},
			CorrelationID: eventID,
		}); err != nil {
			return err
		}
		revoked = true
		return nil
	})
	return revoked, err
}

func (m *Manager) CleanupEnrollmentTokens(ctx context.Context) error {
	now := m.clock.Now().UTC()
	retainedAfter := now.Add(-enrollmentTokenRetention)
	_, err := m.db.Write().ExecContext(ctx, `
		DELETE FROM user_enrollment_tokens
		WHERE id IN (
			SELECT id FROM user_enrollment_tokens
			WHERE (used_at IS NULL AND revoked_at IS NULL AND expires_at <= ?)
			   OR (used_at IS NOT NULL AND used_at <= ?)
			   OR (revoked_at IS NOT NULL AND revoked_at <= ?)
			ORDER BY COALESCE(used_at, revoked_at, expires_at), id
			LIMIT ?
		)`, now, retainedAfter, retainedAfter, enrollmentTokenCleanupBatchSize)
	if err != nil {
		return fmt.Errorf("clean enrollment tokens: %w", err)
	}
	return nil
}

func enrollmentTokenLifetime(purpose EnrollmentTokenPurpose, requested time.Duration) (time.Duration, error) {
	defaultLifetime := defaultEnrollmentTokenLifetime
	maximumLifetime := maximumEnrollmentTokenLifetime
	if purpose == EnrollmentTokenPurposeCredentialReset {
		defaultLifetime = defaultCredentialResetTokenLifetime
		maximumLifetime = maximumCredentialResetTokenLifetime
	}
	if requested == 0 {
		return defaultLifetime, nil
	}
	if requested < minimumEnrollmentTokenLifetime || requested > maximumLifetime {
		return 0, fmt.Errorf("%s token lifetime must be between %s and %s", purpose, minimumEnrollmentTokenLifetime, maximumLifetime)
	}
	return requested, nil
}

func requireRecentAdministratorStepUp(ctx context.Context, tx *sql.Tx, userID, sessionID string, now time.Time) error {
	session, err := scanSession(tx.QueryRowContext(ctx, sessionSelect+`
		WHERE id = ? AND user_id = ? AND revoked_at IS NULL
		  AND idle_expires_at > ? AND absolute_expires_at > ?`, sessionID, userID, now, now))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrRecentStepUpRequired
	}
	if err != nil {
		return fmt.Errorf("load administrator verification session: %w", err)
	}
	var authVersion int64
	var isAdmin int
	if err := tx.QueryRowContext(ctx, `
		SELECT auth_version, is_admin
		FROM users WHERE id = ? AND status = 'active' AND auth_version = ?`,
		userID, session.AuthVersion,
	).Scan(&authVersion, &isAdmin); errors.Is(err, sql.ErrNoRows) {
		return ErrRecentStepUpRequired
	} else if err != nil {
		return fmt.Errorf("load administrator verification policy: %w", err)
	}
	policy, err := queryAuthenticationPolicy(ctx, tx, userID, authVersion)
	if err != nil {
		return fmt.Errorf("load administrator verification policy: %w", err)
	}
	if isAdmin != 1 {
		return ErrRecentStepUpRequired
	}
	if hasRecentSecurityStepUp(session, policy, now) {
		return nil
	}
	// A long change verified when it started keeps that verification for
	// as long as it runs, on the same session (VerifyLongChange).
	if mark, ok := ctx.Value(longChangeKey{}).(longChange); ok && mark.userID == userID && mark.sessionID == sessionID &&
		hasSecurityStepUpSince(session, policy, mark.verifiedAt.Add(-securityStepUpMaximumAge)) {
		return nil
	}
	return ErrRecentStepUpRequired
}

func requireEnrollmentTokenTarget(ctx context.Context, tx *sql.Tx, userID string, purpose EnrollmentTokenPurpose) error {
	var status UserStatus
	var userType UserType
	var isAdmin, deletionPending int
	if err := tx.QueryRowContext(ctx, `
		SELECT status, user_type, is_admin, deletion_pending
		FROM users WHERE id = ?`, userID,
	).Scan(&status, &userType, &isAdmin, &deletionPending); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrEnrollmentTokenTargetInvalid
		}
		return fmt.Errorf("read enrollment token target: %w", err)
	}
	eligibleWebmailUser := userType == UserTypeWebmail && isAdmin == 0 && deletionPending == 0
	eligible := eligibleWebmailUser && (purpose == EnrollmentTokenPurposeEnrollment && status == UserStatusPending ||
		purpose == EnrollmentTokenPurposeCredentialReset && (status == UserStatusActive || status == UserStatusDisabled))
	if !eligible {
		return ErrEnrollmentTokenTargetInvalid
	}
	return nil
}

// requireAdministratorResetTarget accepts another administrator who has
// signed up, enabled or disabled, whose sign-in can be reset. A service
// account has no sign-in to reset.
func requireAdministratorResetTarget(ctx context.Context, tx *sql.Tx, userID, actorUserID string) error {
	if userID == actorUserID {
		return ErrEnrollmentTokenTargetInvalid
	}
	var eligible int
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM users
		WHERE id = ? AND user_type = 'management' AND is_admin = 1
		  AND status IN ('active', 'disabled') AND deletion_pending = 0
		  AND `+notServiceAccountSQL("users.id")+`)`, userID,
	).Scan(&eligible); err != nil {
		return fmt.Errorf("read administrator reset target: %w", err)
	}
	if eligible == 0 {
		return ErrEnrollmentTokenTargetInvalid
	}
	return nil
}

func enrollmentTokenEventJSON(tokenID string, purpose EnrollmentTokenPurpose, replacedCount int64) (string, error) {
	metadata := struct {
		TokenID       string                 `json:"token_id"`
		Purpose       EnrollmentTokenPurpose `json:"purpose"`
		ReplacedCount int64                  `json:"replaced_count,omitempty"`
	}{TokenID: tokenID, Purpose: purpose, ReplacedCount: replacedCount}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return "", fmt.Errorf("encode enrollment token event metadata: %w", err)
	}
	return string(encoded), nil
}
