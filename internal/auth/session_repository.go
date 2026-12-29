package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

var ErrSessionNotActive = errors.New("session is not active")

const (
	sessionLastUsedWriteInterval = 5 * time.Minute
	sessionRevokedRetention      = 30 * 24 * time.Hour
	sessionCleanupBatchSize      = 500
	securitySessionListLimit     = 50
)

// sessionExpiry is when a session userID starts at now ends: after the
// idle timeout their policies give them without use, and after their
// session lifetime in all (policy.SessionLengths), read with q.
func sessionExpiry(ctx context.Context, q policy.Querier, userID string, now time.Time) (idle, absolute time.Time, err error) {
	idleFor, lifetime, err := policy.SessionLengths(ctx, q, userID)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	absolute = now.Add(lifetime)
	return earliest(now.Add(idleFor), absolute), absolute, nil
}

// sessionIdleExpiry is when a session of userID's, used at now, ends
// without more use: after the idle timeout their policies give them now,
// and no later than the session's absolute end.
func sessionIdleExpiry(ctx context.Context, q policy.Querier, userID string, now, absolute time.Time) (time.Time, error) {
	idleFor, _, err := policy.SessionLengths(ctx, q, userID)
	if err != nil {
		return time.Time{}, err
	}
	return earliest(now.Add(idleFor), absolute), nil
}

func earliest(a, b time.Time) time.Time {
	if a.After(b) {
		return b
	}
	return a
}

const sessionSelect = `SELECT id, user_id, auth_version, authentication_method,
	assurance_level, user_agent, authenticated_at, last_used_at,
	idle_expires_at, absolute_expires_at, step_up_at, step_up_method,
	revoked_at, COALESCE(revoked_by, ''), revocation_reason, created_at,
	EXISTS(SELECT 1 FROM password_credentials p WHERE p.user_id = sessions.user_id AND p.must_change = 1)
	FROM sessions`

func scanSession(row rowScanner) (*Session, error) {
	session := &Session{}
	var stepUpAt, revokedAt sql.NullTime
	if err := row.Scan(
		&session.ID, &session.UserID, &session.AuthVersion,
		&session.AuthenticationMethod, &session.AssuranceLevel, &session.UserAgent,
		&session.AuthenticatedAt, &session.LastUsedAt, &session.IdleExpiresAt,
		&session.AbsoluteExpiresAt, &stepUpAt, &session.StepUpMethod,
		&revokedAt, &session.RevokedBy, &session.RevocationReason, &session.CreatedAt, &session.PasswordChangeRequired,
	); err != nil {
		return nil, err
	}
	if stepUpAt.Valid {
		session.StepUpAt = &stepUpAt.Time
	}
	if revokedAt.Valid {
		session.RevokedAt = &revokedAt.Time
	}
	return session, nil
}

func (m *Manager) CreateSession(ctx context.Context, userID, userAgent string) (*Session, error) {
	return m.CreateAuthenticatedSession(ctx, userID, userAgent, AuthenticationMethodLegacy, AssuranceLevelLegacy)
}

func (m *Manager) CreateAuthenticatedSession(ctx context.Context, userID, userAgent string, method AuthenticationMethod, assurance AssuranceLevel) (*Session, error) {
	if !method.Valid() {
		return nil, fmt.Errorf("invalid authentication method %q", method)
	}
	if !assurance.Valid() {
		return nil, fmt.Errorf("invalid assurance level %q", assurance)
	}
	id, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate session ID: %w", err)
	}
	token, err := m.tokens.Token(32)
	if err != nil {
		return nil, fmt.Errorf("generate session token: %w", err)
	}
	now := m.clock.Now().UTC()
	idleExpiresAt, absoluteExpiresAt, err := sessionExpiry(ctx, m.db.Read(), userID, now)
	if err != nil {
		return nil, err
	}
	var authVersion int64
	err = m.runSecurityTransition(ctx, SecurityTransitionLoginCompletion, func(tx *sql.Tx) error {
		policy, err := m.requireAuthenticationAssurance(ctx, tx, userID, 0, assurance)
		if err != nil {
			return err
		}
		authVersion = policy.AuthVersion
		if _, err := tx.ExecContext(ctx, `INSERT INTO sessions (
				id, user_id, token_hash, auth_version, authentication_method, assurance_level,
				user_agent, authenticated_at, last_used_at, idle_expires_at, absolute_expires_at, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, userID, hashToken(token), authVersion, method, assurance, userAgent,
			now, now, idleExpiresAt, absoluteExpiresAt, now,
		); err != nil {
			return fmt.Errorf("insert session: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &Session{
		ID:                   id,
		UserID:               userID,
		Token:                token,
		AuthVersion:          authVersion,
		AuthenticationMethod: method,
		AssuranceLevel:       assurance,
		UserAgent:            userAgent,
		AuthenticatedAt:      now,
		LastUsedAt:           now,
		IdleExpiresAt:        idleExpiresAt,
		AbsoluteExpiresAt:    absoluteExpiresAt,
		CreatedAt:            now,
	}, nil
}

// GetSessionByToken is the signed-in session token belongs to, or nil when
// it has ended or the token names none. It counts as use: the session's
// idle time starts again (touchSession).
func (m *Manager) GetSessionByToken(ctx context.Context, token string) (*Session, error) {
	return m.sessionByToken(ctx, token, true)
}

// PeekSessionByToken is GetSessionByToken for a request the person didn't
// make themselves, such as an open page refreshing after a live update: it
// doesn't count as use, so a page left open doesn't keep the session from
// ending when it's idle.
func (m *Manager) PeekSessionByToken(ctx context.Context, token string) (*Session, error) {
	return m.sessionByToken(ctx, token, false)
}

func (m *Manager) sessionByToken(ctx context.Context, token string, use bool) (*Session, error) {
	if strings.TrimSpace(token) == "" {
		return nil, nil
	}
	now := m.clock.Now().UTC()
	session, err := scanSession(m.db.Read().QueryRowContext(ctx, sessionSelect+`
		WHERE token_hash = ? AND revoked_at IS NULL
		  AND idle_expires_at > ? AND absolute_expires_at > ?
		  AND EXISTS (
			SELECT 1 FROM users u
			WHERE u.id = sessions.user_id AND u.status = 'active'
			  AND u.auth_version = sessions.auth_version
		  )`, hashToken(token), now, now))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	policy, err := m.loadAuthenticationPolicy(ctx, m.db.Read(), session.UserID, session.AuthVersion)
	if errors.Is(err, ErrUserNotActive) || (err == nil && !policy.allowsExistingSession(session.AssuranceLevel)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !use {
		return session, nil
	}
	if err := m.touchSession(ctx, session, now); err != nil {
		return nil, err
	}
	return session, nil
}

// SessionActive reports whether a session is still signed in, by the same
// rules as GetSessionByToken, without counting as use. Links that act for a
// session without carrying its cookie stop working once it ends.
func (m *Manager) SessionActive(ctx context.Context, sessionID, userID string) (bool, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(userID) == "" {
		return false, nil
	}
	now := m.clock.Now().UTC()
	session, err := scanSession(m.db.Read().QueryRowContext(ctx, sessionSelect+`
		WHERE id = ? AND user_id = ? AND revoked_at IS NULL
		  AND idle_expires_at > ? AND absolute_expires_at > ?
		  AND EXISTS (
			SELECT 1 FROM users u
			WHERE u.id = sessions.user_id AND u.status = 'active'
			  AND u.auth_version = sessions.auth_version
		  )`, sessionID, userID, now, now))
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	policy, err := m.loadAuthenticationPolicy(ctx, m.db.Read(), session.UserID, session.AuthVersion)
	if errors.Is(err, ErrUserNotActive) || (err == nil && !policy.allowsExistingSession(session.AssuranceLevel)) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (m *Manager) touchSession(ctx context.Context, session *Session, now time.Time) error {
	// A session's use is written every few minutes, and more often when it
	// may stay idle only a short time, so it ends no more than a tenth of
	// that time before it says.
	interval := sessionLastUsedWriteInterval
	if idle := session.IdleExpiresAt.Sub(session.LastUsedAt) / 10; idle < interval {
		interval = idle
	}
	if session.LastUsedAt.After(now.Add(-interval)) {
		return nil
	}
	idleExpiresAt, err := sessionIdleExpiry(ctx, m.db.Read(), session.UserID, now, session.AbsoluteExpiresAt)
	if err != nil {
		return err
	}
	result, err := m.db.Write().ExecContext(ctx, `
		UPDATE sessions
		SET last_used_at = ?, idle_expires_at = ?
		WHERE id = ? AND revoked_at IS NULL AND last_used_at = ?
		  AND idle_expires_at > ? AND absolute_expires_at > ?`,
		now, idleExpiresAt, session.ID, session.LastUsedAt, now, now,
	)
	if err != nil {
		return fmt.Errorf("update session activity: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("inspect session activity update: %w", err)
	}
	if changed == 1 {
		session.LastUsedAt = now
		session.IdleExpiresAt = idleExpiresAt
	}
	return nil
}

func (m *Manager) ListSessions(ctx context.Context, userID string) ([]Session, error) {
	rows, err := m.db.Read().QueryContext(ctx, sessionSelect+`
		WHERE user_id = ? ORDER BY created_at DESC, id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []Session
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, *session)
	}
	return sessions, rows.Err()
}

// ListSecuritySessions returns the current user's active sessions and the
// recently revoked history retained by the session cleanup policy. The exact
// active session token establishes ownership; no raw session token is returned.
func (m *Manager) ListSecuritySessions(ctx context.Context, sessionToken string) (*SecuritySessionList, error) {
	return m.listSecuritySessions(ctx, sessionToken, securitySessionListLimit, 1, false)
}

// ListSecuritySessionPage exposes five sessions at a time only after fresh verification.
func (m *Manager) ListSecuritySessionPage(ctx context.Context, sessionToken string, page int64) (*SecuritySessionList, error) {
	return m.listSecuritySessions(ctx, sessionToken, 5, page, true)
}

func (m *Manager) listSecuritySessions(ctx context.Context, sessionToken string, limit int64, page int64, requireRecent bool) (*SecuritySessionList, error) {
	now := m.clock.Now().UTC()
	tx, err := m.db.Read().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin security session list: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	current, err := m.currentSecuritySession(ctx, tx, sessionToken, now, requireRecent)
	if err != nil {
		return nil, err
	}
	const filter = ` WHERE user_id = ? AND (
		id = ? OR (revoked_at IS NULL AND auth_version = ? AND idle_expires_at > ? AND absolute_expires_at > ?)
		OR (revoked_at IS NOT NULL AND revoked_at > ?))`
	args := []any{current.UserID, current.ID, current.AuthVersion, now, now, now.Add(-sessionRevokedRetention)}
	var count int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions `+filter, args...).Scan(&count); err != nil {
		return nil, fmt.Errorf("count security sessions: %w", err)
	}
	totalPages := max(int64(1), (count+limit-1)/limit)
	page = max(int64(1), min(page, totalPages))
	args = append(args, current.ID, limit+1, (page-1)*limit)
	rows, err := tx.QueryContext(ctx, sessionSelect+filter+`
		ORDER BY CASE WHEN id = ? THEN 0 WHEN revoked_at IS NULL THEN 1 ELSE 2 END,
		         COALESCE(revoked_at, last_used_at, created_at) DESC, id DESC
		LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("list security sessions: %w", err)
	}
	defer rows.Close()
	result := &SecuritySessionList{
		Sessions: make([]SecuritySessionSummary, 0, limit),
		Page:     page, TotalPages: totalPages,
	}
	for rows.Next() {
		session, err := scanSession(rows)
		if err != nil {
			return nil, fmt.Errorf("scan security session: %w", err)
		}
		if int64(len(result.Sessions)) == limit {
			result.Truncated = true
			break
		}
		summary := SecuritySessionSummary{
			ID: session.ID, Current: session.ID == current.ID,
			Active: session.RevokedAt == nil && session.AuthVersion == current.AuthVersion &&
				session.IdleExpiresAt.After(now) && session.AbsoluteExpiresAt.After(now),
			AuthenticationMethod: session.AuthenticationMethod,
			AssuranceLevel:       session.AssuranceLevel,
			UserAgent:            session.UserAgent,
			AuthenticatedAt:      session.AuthenticatedAt,
			LastUsedAt:           session.LastUsedAt,
			RevokedAt:            session.RevokedAt,
		}
		if summary.Active && !summary.Current {
			summary.ActionReference, err = m.securitySessionActionReference(current.ID, session.ID)
			if err != nil {
				return nil, err
			}
		}
		result.Sessions = append(result.Sessions, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate security sessions: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close security session list: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit security session list: %w", err)
	}
	return result, nil
}

func (m *Manager) RevokeSessionByToken(ctx context.Context, token, actorID string, reason SessionRevocationReason) (bool, error) {
	if strings.TrimSpace(token) == "" {
		return false, nil
	}
	return m.revokeSessions(ctx, `token_hash = ?`, []any{hashToken(token)}, actorID, reason)
}

func (m *Manager) RevokeSession(ctx context.Context, userID, sessionID, actorID string, reason SessionRevocationReason) (bool, error) {
	return m.revokeSessions(ctx, `user_id = ? AND id = ?`, []any{userID, sessionID}, actorID, reason)
}

func (m *Manager) RevokeAllSessions(ctx context.Context, userID, actorID string, reason SessionRevocationReason) (int64, error) {
	changed, err := m.revokeSessionRows(ctx, `user_id = ?`, []any{userID}, actorID, reason)
	return changed, err
}

func (m *Manager) RecordSessionStepUp(ctx context.Context, userID, sessionID string, method AuthenticationMethod) (bool, error) {
	if !method.Valid() || method == AuthenticationMethodLegacy {
		return false, fmt.Errorf("invalid step-up authentication method %q", method)
	}
	now := m.clock.Now().UTC()
	result, err := m.db.Write().ExecContext(ctx, `
		UPDATE sessions
		SET step_up_at = ?, step_up_method = ?
		WHERE id = ? AND user_id = ? AND revoked_at IS NULL
		  AND idle_expires_at > ? AND absolute_expires_at > ?
		  AND EXISTS (
			SELECT 1 FROM users u
			WHERE u.id = sessions.user_id AND u.status = 'active'
			  AND u.auth_version = sessions.auth_version
		  )`, now, method, sessionID, userID, now, now)
	if err != nil {
		return false, err
	}
	changed, err := result.RowsAffected()
	return changed == 1, err
}

func (m *Manager) RevokeOtherSessions(ctx context.Context, userID, currentSessionID, actorID string, reason SessionRevocationReason) (int64, error) {
	if !reason.Valid() {
		return 0, fmt.Errorf("invalid session revocation reason %q", reason)
	}
	tx, err := m.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := m.clock.Now().UTC()
	var active int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sessions
		WHERE id = ? AND user_id = ? AND revoked_at IS NULL
		  AND idle_expires_at > ? AND absolute_expires_at > ?
		  AND EXISTS (
			SELECT 1 FROM users u
			WHERE u.id = sessions.user_id AND u.status = 'active'
			  AND u.auth_version = sessions.auth_version
		  )`, currentSessionID, userID, now, now).Scan(&active); err != nil {
		return 0, err
	}
	if active != 1 {
		return 0, ErrSessionNotActive
	}
	var actor any
	if value := strings.TrimSpace(actorID); value != "" {
		actor = value
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE sessions
		SET revoked_at = ?, revoked_by = ?, revocation_reason = ?
		WHERE revoked_at IS NULL AND user_id = ? AND id != ?`,
		now, actor, reason, userID, currentSessionID,
	)
	if err != nil {
		return 0, err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if _, err := storage.EndOtherWebPush(ctx, tx, userID, currentSessionID); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return changed, nil
}

func (m *Manager) revokeSessions(ctx context.Context, predicate string, args []any, actorID string, reason SessionRevocationReason) (bool, error) {
	changed, err := m.revokeSessionRows(ctx, predicate, args, actorID, reason)
	return changed == 1, err
}

func (m *Manager) revokeSessionRows(ctx context.Context, predicate string, args []any, actorID string, reason SessionRevocationReason) (int64, error) {
	if !reason.Valid() {
		return 0, fmt.Errorf("invalid session revocation reason %q", reason)
	}
	var actor any
	if value := strings.TrimSpace(actorID); value != "" {
		actor = value
	}
	var changed int64
	err := m.runSecurityTransition(ctx, SecurityTransitionSessionRevocation, func(tx *sql.Tx) error {
		queryArgs := []any{m.clock.Now().UTC(), actor, reason}
		queryArgs = append(queryArgs, args...)
		rows, err := tx.QueryContext(ctx, `
			UPDATE sessions
			SET revoked_at = ?, revoked_by = ?, revocation_reason = ?
			WHERE revoked_at IS NULL AND `+predicate+`
			RETURNING id, user_id`, queryArgs...)
		if err != nil {
			return err
		}
		type target struct{ session, user string }
		var targets []target
		for rows.Next() {
			var value target
			if err := rows.Scan(&value.session, &value.user); err != nil {
				_ = rows.Close()
				return err
			}
			targets = append(targets, value)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, target := range targets {
			eventActor := strings.TrimSpace(actorID)
			eventReason := AuthEventReasonAdministratorAction
			if reason == SessionRevocationLogout {
				// Possession of this exact bearer identifies the session being signed out.
				eventActor = target.user
				eventReason = AuthEventReasonUserAction
			}
			if err := m.appendTransitionEvent(ctx, tx, eventActor, target.user, target.session, AuthEventSessionRevoked, true, eventReason, transitionEventMetadata{Revocation: reason}); err != nil {
				return err
			}
		}
		changed = int64(len(targets))
		return nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

func (m *Manager) RotateSession(ctx context.Context, currentToken, userAgent string) (*Session, error) {
	if strings.TrimSpace(currentToken) == "" {
		return nil, ErrSessionNotActive
	}
	id, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate rotated session ID: %w", err)
	}
	token, err := m.tokens.Token(32)
	if err != nil {
		return nil, fmt.Errorf("generate rotated session token: %w", err)
	}
	now := m.clock.Now().UTC()
	var rotated *Session
	err = m.runSecurityTransition(ctx, SecurityTransitionSessionRotation, func(tx *sql.Tx) error {
		current, err := scanSession(tx.QueryRowContext(ctx, sessionSelect+`
		WHERE token_hash = ? AND revoked_at IS NULL
		  AND idle_expires_at > ? AND absolute_expires_at > ?
		  AND EXISTS (
			SELECT 1 FROM users u
			WHERE u.id = sessions.user_id AND u.status = 'active'
			  AND u.auth_version = sessions.auth_version
		  )`, hashToken(currentToken), now, now))
		if err == sql.ErrNoRows {
			return ErrSessionNotActive
		}
		if err != nil {
			return err
		}
		policy, err := m.loadAuthenticationPolicy(ctx, tx, current.UserID, current.AuthVersion)
		if err != nil {
			if errors.Is(err, ErrUserNotActive) {
				return ErrSessionNotActive
			}
			return err
		}
		if !policy.allowsExistingSession(current.AssuranceLevel) {
			return ErrSessionNotActive
		}
		result, err := tx.ExecContext(ctx, `
		UPDATE sessions
		SET revoked_at = ?, revoked_by = ?, revocation_reason = ?
		WHERE id = ? AND revoked_at IS NULL`,
			now, current.UserID, SessionRevocationRotation, current.ID,
		)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return ErrSessionNotActive
		}
		idleExpiresAt, err := sessionIdleExpiry(ctx, tx, current.UserID, now, current.AbsoluteExpiresAt)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
		INSERT INTO sessions (
			id, user_id, token_hash, auth_version, authentication_method, assurance_level,
			user_agent, authenticated_at, last_used_at, idle_expires_at, absolute_expires_at,
			step_up_at, step_up_method, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, current.UserID, hashToken(token), current.AuthVersion,
			current.AuthenticationMethod, current.AssuranceLevel, userAgent,
			current.AuthenticatedAt, now, idleExpiresAt, current.AbsoluteExpiresAt,
			nullableSessionTime(current.StepUpAt), current.StepUpMethod, now,
		); err != nil {
			return err
		}
		if err := storage.KeepWebPushForSession(ctx, tx, current.ID, id); err != nil {
			return err
		}
		rotated = &Session{
			ID:                   id,
			UserID:               current.UserID,
			Token:                token,
			AuthVersion:          current.AuthVersion,
			AuthenticationMethod: current.AuthenticationMethod,
			AssuranceLevel:       current.AssuranceLevel,
			UserAgent:            userAgent,
			AuthenticatedAt:      current.AuthenticatedAt,
			LastUsedAt:           now,
			IdleExpiresAt:        idleExpiresAt,
			AbsoluteExpiresAt:    current.AbsoluteExpiresAt,
			StepUpAt:             current.StepUpAt,
			StepUpMethod:         current.StepUpMethod,
			CreatedAt:            now,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rotated, nil
}

func (m *Manager) CleanupExpiredSessions(ctx context.Context) error {
	now := m.clock.Now().UTC()
	revokedBefore := now.Add(-sessionRevokedRetention)
	tx, err := m.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := storage.DeleteEndedWebPush(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM sessions
		WHERE id IN (
			SELECT id FROM sessions
			WHERE idle_expires_at <= ? OR absolute_expires_at <= ?
			   OR (revoked_at IS NOT NULL AND revoked_at <= ?)
			ORDER BY COALESCE(revoked_at, idle_expires_at, absolute_expires_at), id
			LIMIT ?
		)`, now, now, revokedBefore, sessionCleanupBatchSize); err != nil {
		return err
	}
	return tx.Commit()
}

func nullableSessionTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return *value
}
