package auth

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// requireAdministratorPermission checks, inside the change's transaction,
// that the actor may use permission (internal/authz decides), and that
// their session verified recently when the permission needs it. A request
// made with an API token needs the token to still be good instead of a
// verification, and is never allowed admins.manage.
//
// A refusal is noted for the audit log (see WithDeniedAttempts).
func requireAdministratorPermission(
	ctx context.Context, tx *sql.Tx, actorUserID, actorSessionID string, permission authz.Permission, now time.Time,
) error {
	var err error
	if tokenID := apiTokenFrom(ctx); tokenID != "" {
		// A token is checked again here, so a change can't outlive the
		// token being revoked, and it never manages administrators,
		// whatever its service account's role says.
		err = requireAPIToken(ctx, tx, actorUserID, tokenID, now)
		if err == nil && permission == authz.AdminsManage {
			err = authz.ErrForbidden
		}
		if err == nil {
			err = authz.Require(ctx, tx, actorUserID, permission)
		}
	} else {
		err = authz.Require(ctx, tx, actorUserID, permission)
		if err == nil && authz.NeedsStepUp(permission) {
			err = requireRecentAdministratorStepUp(ctx, tx, actorUserID, actorSessionID, now)
		}
	}
	if err != nil {
		noteDeniedAttempt(ctx, actorUserID, actorSessionID, permission, err)
	}
	return err
}

// RequireAdministratorPermission checks that the actor may use permission
// now, for administrative changes made outside auth's own transactions,
// such as the mail security settings.
func (m *Manager) RequireAdministratorPermission(ctx context.Context, actorUserID, actorSessionID string, permission authz.Permission) error {
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin administrator permission check: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return requireAdministratorPermission(
		ctx, tx, strings.TrimSpace(actorUserID), strings.TrimSpace(actorSessionID), permission, m.clock.Now().UTC(),
	)
}

// enrollmentTokenPermission is what issuing or revoking a token of purpose
// takes: invitations are part of inviting people, reset tokens part of
// managing their credentials.
func enrollmentTokenPermission(purpose EnrollmentTokenPurpose) authz.Permission {
	if purpose == EnrollmentTokenPurposeEnrollment {
		return authz.UsersInvite
	}
	return authz.UsersCredentials
}

// requirePersonInScope returns notFound unless the person with
// targetUserID is someone the administrator's scope reaches, so someone
// outside it looks the same as someone who doesn't exist.
func requirePersonInScope(ctx context.Context, tx *sql.Tx, actorUserID, targetUserID string, notFound error) error {
	in, err := authz.InScope(ctx, tx, actorUserID, targetUserID)
	if err != nil {
		return err
	}
	if !in {
		return notFound
	}
	return nil
}

// requireAdministratorTargetPermission adds admins.manage to a change's own
// permission when the person it changes is an administrator.
func requireAdministratorTargetPermission(ctx context.Context, tx *sql.Tx, actorUserID, actorSessionID, targetUserID string, now time.Time) error {
	var administrator int
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = ? AND user_type = 'management')`, targetUserID).Scan(&administrator); err != nil {
		return fmt.Errorf("check whether the target is an administrator: %w", err)
	}
	if administrator == 0 {
		return nil
	}
	return requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now)
}

// longChangeKey marks a context for a long change whose administrator
// verified when it started (VerifyLongChange). Only this package makes
// the mark.
type longChangeKey struct{}

type longChange struct {
	userID, sessionID string
	verifiedAt        time.Time
}

// VerifyLongChange checks that the actor may make changes that need
// permission now, verification included, and returns ctx marked so that
// the change, however long it runs, keeps that verification instead of
// needing it again after ten minutes. Everything else is still checked
// at each step: the same session, not ended or expired, an active
// administrator who keeps the permission. ErrRecentStepUpRequired means
// they need to verify first.
func (m *Manager) VerifyLongChange(ctx context.Context, actorUserID, actorSessionID string, permission authz.Permission) (context.Context, error) {
	actorUserID, actorSessionID = strings.TrimSpace(actorUserID), strings.TrimSpace(actorSessionID)
	verifiedAt := m.clock.Now().UTC()
	// The permission check verifies the session too, when the permission
	// needs it.
	if err := m.RequireAdministratorPermission(withoutLongChange(ctx), actorUserID, actorSessionID, permission); err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, longChangeKey{}, longChange{userID: actorUserID, sessionID: actorSessionID, verifiedAt: verifiedAt}), nil
}

// withoutLongChange drops a long change's mark, so verifying for a new one
// asks for a fresh verification.
func withoutLongChange(ctx context.Context) context.Context {
	return context.WithValue(ctx, longChangeKey{}, nil)
}
