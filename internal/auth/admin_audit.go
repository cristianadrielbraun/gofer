package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

const (
	// DefaultAdminAuditRetentionDays keeps administration events two years
	// unless an administrator chooses between 90 and 3,650 days.
	DefaultAdminAuditRetentionDays = 730
	// AuditPruneBatchSize bounds one pruning transaction.
	AuditPruneBatchSize = 500
)

// What the administration audit log names the targets of auth's changes.
const (
	auditTargetUser     = "user"
	auditTargetInstance = "instance"
	// auditTargetMailLoginServer is a domain's approved mail server.
	auditTargetMailLoginServer = "mail_login_server"
)

// auditAdministratorChange records, inside the change's transaction, a
// change the administrator actorUserID made from actorSessionID, or with
// the API token on ctx (WithAPIToken). If the record can't be written, the
// change fails with it. People are named as they are now, so the record
// still reads after renames and deletions.
func (m *Manager) auditAdministratorChange(ctx context.Context, tx *sql.Tx, actorUserID, actorSessionID string, event audit.Event) error {
	label, err := usernameForAudit(ctx, tx, actorUserID)
	if err != nil {
		return err
	}
	event.Actor = audit.Actor{Kind: audit.ActorAdmin, ID: actorUserID, Label: label, SessionID: actorSessionID}
	if tokenID := apiTokenFrom(ctx); tokenID != "" {
		event.Actor = audit.Actor{Kind: audit.ActorToken, ID: actorUserID, Label: label, TokenID: tokenID}
	}
	return m.auditChange(ctx, tx, event)
}

// auditChange records event, naming a user target that has no name yet.
func (m *Manager) auditChange(ctx context.Context, tx *sql.Tx, event audit.Event) error {
	if event.Target.Kind == auditTargetUser && event.Target.Label == "" {
		label, err := usernameForAudit(ctx, tx, event.Target.ID)
		if err != nil {
			return err
		}
		event.Target.Label = label
	}
	if _, err := m.audit.WriteTx(ctx, tx, event); err != nil {
		return fmt.Errorf("record administrative change %s: %w", event.Action, err)
	}
	return nil
}

func usernameForAudit(ctx context.Context, tx *sql.Tx, userID string) (string, error) {
	if userID == "" {
		return "", nil
	}
	var username string
	err := tx.QueryRowContext(ctx, `SELECT username FROM users WHERE id = ?`, userID).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("name person for the audit log: %w", err)
	}
	return username, nil
}

// RecordAdministratorChangeTx records, inside tx, a change the
// administrator made outside auth's own transitions, such as a mail
// security setting (storage.WithChangeRecorder).
func (m *Manager) RecordAdministratorChangeTx(ctx context.Context, tx *sql.Tx, actorUserID, actorSessionID string, event audit.Event) error {
	return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, event)
}

// enrollmentTokenAuditAction names issuing or revoking a token of purpose:
// invitations for people who haven't joined, reset tokens for those who
// have.
// issuedTokenAuditAction names issuing a token; resetting an
// administrator's sign-in has its own name, since it retires their factors.
func issuedTokenAuditAction(purpose EnrollmentTokenPurpose, administrator bool) string {
	if administrator {
		return "user.administrator_sign_in_reset"
	}
	return enrollmentTokenAuditAction(purpose, "issued")
}

func enrollmentTokenAuditAction(purpose EnrollmentTokenPurpose, verb string) string {
	if purpose == EnrollmentTokenPurposeEnrollment {
		return "invitation." + verb
	}
	return "user.credential_reset_" + verb
}

// PruneAuditEvents removes one batch of administration events older than
// their retention, and says how many went and the cutoff it used. The
// chain still verifies from the events left (audit.Prune).
func (m *Manager) PruneAuditEvents(ctx context.Context, now time.Time, batch int) (int64, time.Time, error) {
	tx, err := m.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("begin administration event pruning: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	days := DefaultAdminAuditRetentionDays
	err = tx.QueryRowContext(ctx, `SELECT admin_audit_retention_days FROM auth_system_state WHERE id = 1`).Scan(&days)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, time.Time{}, fmt.Errorf("read administration event retention: %w", err)
	}
	cutoff := now.UTC().Add(-time.Duration(days) * 24 * time.Hour)
	deleted, err := audit.Prune(ctx, tx, cutoff, batch, now)
	if err != nil {
		return 0, time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return 0, time.Time{}, fmt.Errorf("commit administration event pruning: %w", err)
	}
	return deleted, cutoff, nil
}

// RecordAuditPruning notes in the log itself that retention removed
// deleted events from before cutoff.
func (m *Manager) RecordAuditPruning(ctx context.Context, deleted int64, cutoff time.Time) error {
	tx, err := m.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin recording administration event pruning: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := m.auditChange(ctx, tx, audit.Event{
		Action:   "audit.pruned",
		Actor:    audit.Actor{Kind: audit.ActorSystem},
		Target:   audit.Target{Kind: auditTargetInstance},
		Metadata: map[string]any{"deleted": deleted, "older_than": cutoff.UTC()},
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// ListAdministrationEvents returns a page of the administration audit log,
// newest first, to an administrator who may read activity: like sign-in
// activity, that needs a recent verification.
func (m *Manager) ListAdministrationEvents(ctx context.Context, actorUserID, actorSessionID string, filter audit.Filter, cursor int64, limit int) (audit.Page, error) {
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return audit.Page{}, fmt.Errorf("begin administration event listing: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireAdministratorPermission(ctx, tx, strings.TrimSpace(actorUserID), strings.TrimSpace(actorSessionID), authz.ActivityRead, m.clock.Now().UTC()); err != nil {
		return audit.Page{}, err
	}
	if filter, err = auditWithinScope(ctx, tx, actorUserID, filter); err != nil {
		return audit.Page{}, err
	}
	return audit.List(ctx, tx, filter, cursor, limit)
}

// auditWithinScope limits filter, for an administrator limited to some
// groups, to the changes made to their people and their groups: the rest
// is about people and groups they can't see.
func auditWithinScope(ctx context.Context, q authz.Querier, actorUserID string, filter audit.Filter) (audit.Filter, error) {
	scope, err := authz.ActiveScope(ctx, q, actorUserID)
	if err != nil {
		return filter, err
	}
	if scope == authz.ScopeEveryone {
		return filter, nil
	}
	filter.Within = `(target_kind = '` + auditTargetUser + `' AND target_id IN (
			SELECT member.user_id FROM directory_group_members member
			JOIN admin_role_scope_groups chosen ON chosen.group_id = member.group_id
			WHERE chosen.user_id = ?))
		OR (target_kind = '` + auditTargetGroup + `' AND target_id IN (
			SELECT chosen.group_id FROM admin_role_scope_groups chosen WHERE chosen.user_id = ?))`
	filter.WithinArgs = []any{strings.TrimSpace(actorUserID), strings.TrimSpace(actorUserID)}
	return filter, nil
}

// AuditKey is the key that chains the administration audit log, for
// verifying it.
func (m *Manager) AuditKey() []byte {
	return m.audit.Key()
}

// RecordJobStopped notes in the log that the administrator stopped a job
// on the console's Jobs page: kind names the work, and forUserID and
// forUsername the person it was for, both "" when it was for everyone. It
// refuses an administrator who may no longer operate diagnostics, so the
// job is only stopped once this succeeds.
func (m *Manager) RecordJobStopped(ctx context.Context, actorUserID, actorSessionID, kind, forUserID, forUsername string) error {
	now := m.clock.Now().UTC()
	target := audit.Target{Kind: auditTargetInstance}
	if forUserID != "" {
		target = audit.Target{Kind: auditTargetUser, ID: forUserID, Label: forUsername}
	}
	return m.runSecurityTransition(ctx, SecurityTransitionPolicyChange, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.DiagnosticsOperate, now); err != nil {
			return err
		}
		return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action:   "job.stopped",
			Target:   target,
			Metadata: map[string]any{"job": kind},
		})
	})
}
