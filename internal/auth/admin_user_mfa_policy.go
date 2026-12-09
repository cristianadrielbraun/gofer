package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

var (
	ErrAdministratorUserMFATargetInvalid = errors.New("administrator user MFA target is invalid")
)

type SetAdministratorUserMFAPolicyOptions struct {
	ActorUserID    string
	ActorSessionID string
	TargetUserID   string
	Required       bool
	// PasskeyCounts lets a verified passkey satisfy the requirement on its
	// own. It only applies while Required is set.
	PasskeyCounts bool
}

type SetAdministratorUserMFAPolicyResult struct {
	Required      bool
	PasskeyCounts bool
	Changed       bool
}

// SetAdministratorUserMFAPolicy changes the individual MFA requirement for
// one webmail user. This transition changes only future authentication and
// factor-removal policy: existing sessions and authenticators are preserved.
// A factorless user is directed into restricted MFA enrollment after their
// next successful primary authentication.
func (m *Manager) SetAdministratorUserMFAPolicy(
	ctx context.Context, options SetAdministratorUserMFAPolicyOptions,
) (*SetAdministratorUserMFAPolicyResult, error) {
	actorUserID := strings.TrimSpace(options.ActorUserID)
	actorSessionID := strings.TrimSpace(options.ActorSessionID)
	targetUserID := strings.TrimSpace(options.TargetUserID)
	if actorUserID == "" {
		return nil, ErrAdministratorRequired
	}
	if !hasSessionOrToken(ctx, actorSessionID) {
		return nil, ErrRecentStepUpRequired
	}
	if targetUserID == "" {
		return nil, ErrAdministratorUserMFATargetInvalid
	}

	now := m.clock.Now().UTC()
	wantPasskey := options.Required && options.PasskeyCounts
	result := &SetAdministratorUserMFAPolicyResult{Required: options.Required, PasskeyCounts: wantPasskey}
	err := m.runSecurityTransition(ctx, SecurityTransitionPolicyChange, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.UsersMFAPolicy, now); err != nil {
			return err
		}
		if err := requirePersonInScope(ctx, tx, actorUserID, targetUserID, ErrAdministratorUserMFATargetInvalid); err != nil {
			return err
		}

		var currentRequired, currentPasskeyCounts, isAdmin, deletionPending int
		var status UserStatus
		var userType UserType
		err := tx.QueryRowContext(ctx, `
			SELECT status, user_type, is_admin, mfa_required, mfa_passkey_counts, deletion_pending
			FROM users WHERE id = ?`, targetUserID,
		).Scan(&status, &userType, &isAdmin, &currentRequired, &currentPasskeyCounts, &deletionPending)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAdministratorUserMFATargetInvalid
		}
		if err != nil {
			return fmt.Errorf("load administrator user MFA target: %w", err)
		}
		if userType != UserTypeWebmail || isAdmin != 0 || deletionPending != 0 ||
			(status != UserStatusPending && status != UserStatusActive && status != UserStatusDisabled) {
			return ErrAdministratorUserMFATargetInvalid
		}
		current := currentRequired == 1
		currentPasskey := current && currentPasskeyCounts == 1
		if current == options.Required && currentPasskey == wantPasskey {
			return nil
		}

		eventID, err := m.tokens.ID()
		if err != nil {
			return fmt.Errorf("generate user MFA policy event ID: %w", err)
		}
		updated, err := tx.ExecContext(ctx, `
			UPDATE users SET mfa_required = ?, mfa_passkey_counts = ?, updated_at = ?
			WHERE id = ? AND user_type = 'webmail' AND is_admin = 0 AND mfa_required = ? AND mfa_passkey_counts = ?`,
			boolInt(options.Required), boolInt(wantPasskey), now, targetUserID, boolInt(current), currentPasskeyCounts,
		)
		if err != nil {
			return fmt.Errorf("update user MFA policy: %w", err)
		}
		updatedCount, err := updated.RowsAffected()
		if err != nil {
			return fmt.Errorf("count updated user MFA policies: %w", err)
		}
		if updatedCount != 1 {
			return fmt.Errorf("user MFA policy changed concurrently")
		}

		metadata, err := json.Marshal(struct {
			From        bool `json:"from"`
			To          bool `json:"to"`
			PasskeyFrom bool `json:"passkey_from"`
			PasskeyTo   bool `json:"passkey_to"`
		}{From: current, To: options.Required, PasskeyFrom: currentPasskey, PasskeyTo: wantPasskey})
		if err != nil {
			return fmt.Errorf("encode user MFA policy event: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_events (
				id, occurred_at, actor_user_id, subject_user_id, session_id, event_type,
				success, reason, metadata_json
			) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			eventID, now, actorUserID, targetUserID, nullableIdentifier(actorSessionID),
			AuthEventSecurityPolicyChanged, AuthEventReasonAdministratorAction, string(metadata),
		); err != nil {
			return fmt.Errorf("record user MFA policy change: %w", err)
		}
		action := "user.mfa_cleared"
		if options.Required {
			action = "user.mfa_required"
		}
		if err := m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action: action,
			Target: audit.Target{Kind: auditTargetUser, ID: targetUserID},
			Changes: map[string]audit.Change{
				"mfa_required":       {From: current, To: options.Required},
				"mfa_passkey_counts": {From: currentPasskey, To: wantPasskey},
			},
			CorrelationID: eventID,
		}); err != nil {
			return err
		}
		result.Changed = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
