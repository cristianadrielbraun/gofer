package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const securitySessionActionReferenceContext = "gofer/auth/security-session-action-reference/v1"

var ErrSecuritySessionTargetInvalid = errors.New("security session target is invalid")

type SecuritySessionRevocationResult struct {
	RevokedSessions int64
	// RevokedAIAccess counts the AI apps and access tokens for the MCP
	// server that signing out other sessions ended.
	RevokedAIAccess int64
	// EndedPushDevices counts the devices that signing out other sessions
	// stopped notifications on, also when their session had run out of time.
	EndedPushDevices int64
}

func (m *Manager) securitySessionActionReference(currentSessionID, targetSessionID string) (string, error) {
	return m.sessionActionReference(securitySessionActionReferenceContext, currentSessionID, targetSessionID)
}

// sessionActionReference names targetID to the session currentSessionID
// only, under label.
func (m *Manager) sessionActionReference(label, currentSessionID, targetID string) (string, error) {
	if len(m.bucketHashKey) < minimumBucketHashKeyBytes {
		return "", fmt.Errorf("security session action key must be at least %d bytes", minimumBucketHashKeyBytes)
	}
	currentDigest := sha256.Sum256([]byte(currentSessionID))
	targetDigest := sha256.Sum256([]byte(targetID))
	mac := hmac.New(sha256.New, m.bucketHashKey)
	_, _ = mac.Write([]byte(label))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(currentDigest[:])
	_, _ = mac.Write(targetDigest[:])
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func canonicalSecuritySessionActionReference(reference string) bool {
	if len(reference) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(reference)
	return err == nil && len(decoded) == sha256.Size &&
		base64.RawURLEncoding.EncodeToString(decoded) == reference
}

// RevokeSecuritySession signs out one active non-current session selected by
// an opaque reference bound to the exact current session. It independently
// enforces recent verification and exact ownership at mutation time.
func (m *Manager) RevokeSecuritySession(
	ctx context.Context, sessionToken, actionReference, userAgent string,
) (*SecuritySessionRevocationResult, error) {
	if !canonicalSecuritySessionActionReference(actionReference) {
		return nil, ErrSecuritySessionTargetInvalid
	}
	eventID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate session revocation event ID: %w", err)
	}
	userAgent = boundedUserAgent(userAgent)
	now := m.clock.Now().UTC()
	result := &SecuritySessionRevocationResult{}
	err = m.runSecurityTransition(ctx, SecurityTransitionSessionRevocation, func(tx *sql.Tx) error {
		current, err := m.currentSecuritySession(ctx, tx, sessionToken, now, true)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT id FROM sessions
			WHERE user_id = ? AND id != ? AND auth_version = ?
			  AND revoked_at IS NULL AND idle_expires_at > ? AND absolute_expires_at > ?
			ORDER BY id`,
			current.UserID, current.ID, current.AuthVersion, now, now,
		)
		if err != nil {
			return fmt.Errorf("list revocable security sessions: %w", err)
		}
		targetSessionID := ""
		for rows.Next() {
			var candidateID string
			if err := rows.Scan(&candidateID); err != nil {
				_ = rows.Close()
				return fmt.Errorf("scan revocable security session: %w", err)
			}
			candidateReference, err := m.securitySessionActionReference(current.ID, candidateID)
			if err != nil {
				_ = rows.Close()
				return err
			}
			if hmac.Equal([]byte(candidateReference), []byte(actionReference)) {
				targetSessionID = candidateID
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return fmt.Errorf("iterate revocable security sessions: %w", err)
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close revocable security sessions: %w", err)
		}
		if targetSessionID == "" {
			return ErrSecuritySessionTargetInvalid
		}

		revoked, err := tx.ExecContext(ctx, `
			UPDATE sessions
			SET revoked_at = ?, revoked_by = ?, revocation_reason = ?
			WHERE id = ? AND user_id = ? AND id != ? AND auth_version = ?
			  AND revoked_at IS NULL AND idle_expires_at > ? AND absolute_expires_at > ?`,
			now, current.UserID, SessionRevocationLogout, targetSessionID,
			current.UserID, current.ID, current.AuthVersion, now, now,
		)
		if err != nil {
			return fmt.Errorf("revoke security session: %w", err)
		}
		result.RevokedSessions, err = revoked.RowsAffected()
		if err != nil {
			return fmt.Errorf("count revoked security session: %w", err)
		}
		if result.RevokedSessions != 1 {
			return ErrSecuritySessionTargetInvalid
		}
		return recordUserSessionRevocationEvent(
			ctx, tx, eventID, current, "single", result.RevokedSessions, userAgent, now,
		)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// RevokeOtherSecuritySessions signs out every other active session on the
// current auth version while preserving the exact verified current session.
// The user's AI apps and access tokens for the MCP server are other ways in
// too, so it revokes them as well.
func (m *Manager) RevokeOtherSecuritySessions(
	ctx context.Context, sessionToken, userAgent string,
) (*SecuritySessionRevocationResult, error) {
	eventID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate other-session revocation event ID: %w", err)
	}
	userAgent = boundedUserAgent(userAgent)
	now := m.clock.Now().UTC()
	result := &SecuritySessionRevocationResult{}
	err = m.runSecurityTransition(ctx, SecurityTransitionSessionRevocation, func(tx *sql.Tx) error {
		current, err := m.currentSecuritySession(ctx, tx, sessionToken, now, true)
		if err != nil {
			return err
		}
		if result.EndedPushDevices, err = storage.EndOtherWebPush(ctx, tx, current.UserID, current.ID); err != nil {
			return err
		}
		revoked, err := tx.ExecContext(ctx, `
			UPDATE sessions
			SET revoked_at = ?, revoked_by = ?, revocation_reason = ?
			WHERE user_id = ? AND id != ? AND auth_version = ?
			  AND revoked_at IS NULL AND idle_expires_at > ? AND absolute_expires_at > ?`,
			now, current.UserID, SessionRevocationLogout, current.UserID,
			current.ID, current.AuthVersion, now, now,
		)
		if err != nil {
			return fmt.Errorf("revoke other security sessions: %w", err)
		}
		result.RevokedSessions, err = revoked.RowsAffected()
		if err != nil {
			return fmt.Errorf("count revoked other security sessions: %w", err)
		}
		if result.RevokedAIAccess, err = revokeMCPAccess(ctx, tx, current.UserID, now); err != nil {
			return err
		}
		if result.RevokedSessions == 0 && result.RevokedAIAccess == 0 && result.EndedPushDevices == 0 {
			return nil
		}
		return recordUserSessionRevocationEvent(
			ctx, tx, eventID, current, "others", result.RevokedSessions, userAgent, now,
		)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// revokeMCPAccess revokes every AI app (OAuth grant) and access token the
// user has for the MCP server, and returns how many apps and personal tokens
// it ended; an app's own short-lived tokens go with it uncounted. An app the
// user has just let in, but that hasn't traded its code for tokens yet, can't
// do so any more.
func revokeMCPAccess(ctx context.Context, tx *sql.Tx, userID string, now time.Time) (int64, error) {
	grants, err := tx.ExecContext(ctx, `UPDATE mcp_oauth_grants SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`, now, userID)
	if err != nil {
		return 0, fmt.Errorf("revoke AI apps: %w", err)
	}
	personal, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = ? WHERE user_id = ? AND kind = 'personal' AND revoked_at IS NULL`, now, userID)
	if err != nil {
		return 0, fmt.Errorf("revoke AI access tokens: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_tokens SET revoked_at = ? WHERE user_id = ? AND kind = 'oauth' AND revoked_at IS NULL`, now, userID); err != nil {
		return 0, fmt.Errorf("revoke AI app tokens: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_oauth_codes SET used_at = ? WHERE user_id = ? AND used_at IS NULL`, now, userID); err != nil {
		return 0, fmt.Errorf("revoke AI app sign-ins: %w", err)
	}
	apps, err := grants.RowsAffected()
	if err != nil {
		return 0, err
	}
	tokens, err := personal.RowsAffected()
	if err != nil {
		return 0, err
	}
	return apps + tokens, nil
}

func recordUserSessionRevocationEvent(
	ctx context.Context, tx *sql.Tx, eventID string, current *Session,
	scope string, revokedSessions int64, userAgent string, now time.Time,
) error {
	metadata, err := json.Marshal(struct {
		Scope           string `json:"scope"`
		RevokedSessions int64  `json:"revoked_sessions"`
	}{Scope: scope, RevokedSessions: revokedSessions})
	if err != nil {
		return fmt.Errorf("encode session revocation event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO auth_events (
			id, occurred_at, actor_user_id, subject_user_id, session_id,
			event_type, success, reason, user_agent, metadata_json
		) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?, ?)`,
		eventID, now, current.UserID, current.UserID, current.ID,
		AuthEventSessionRevoked, AuthEventReasonUserAction, userAgent, string(metadata),
	); err != nil {
		return fmt.Errorf("record session revocation event: %w", err)
	}
	return nil
}
