package auth

import (
	"context"
	"database/sql"
	"fmt"
)

// The changes a person makes to their AI access, shown in their sign-in
// activity.
const (
	AuthEventAITokenCreated AuthEventType = "ai_token_created"
	AuthEventAITokenChanged AuthEventType = "ai_token_changed"
	AuthEventAITokenRevoked AuthEventType = "ai_token_revoked"
	AuthEventAIAppAllowed   AuthEventType = "ai_app_allowed"
	AuthEventAIAppRevoked   AuthEventType = "ai_app_revoked"
)

// AppendAIAccessEvent records, in tx, the transaction that makes the change,
// that userID changed their AI access from sessionID's device. Like every
// event it keeps no names, token characters or app details. sessionID may
// be empty. Any kind but the AI access events is an error.
func (m *Manager) AppendAIAccessEvent(ctx context.Context, tx *sql.Tx, userID, sessionID string, kind AuthEventType, userAgent string) error {
	switch kind {
	case AuthEventAITokenCreated, AuthEventAITokenChanged, AuthEventAITokenRevoked, AuthEventAIAppAllowed, AuthEventAIAppRevoked:
	default:
		return fmt.Errorf("not an AI access event: %q", kind)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO auth_events (
			id, occurred_at, actor_user_id, subject_user_id, session_id,
			event_type, success, reason, user_agent, metadata_json
		) VALUES (lower(hex(randomblob(16))), ?, ?, ?, ?, ?, 1, ?, ?, '{}')`,
		m.clock.Now().UTC(), nullableIdentifier(userID), nullableIdentifier(userID), nullableIdentifier(sessionID),
		kind, AuthEventReasonUserAction, boundedUserAgent(userAgent)); err != nil {
		return fmt.Errorf("record AI access change: %w", err)
	}
	return nil
}
