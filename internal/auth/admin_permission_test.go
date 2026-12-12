package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/authz"
)

func TestRequireAdministratorPermissionFollowsTheCatalog(t *testing.T) {
	now := time.Date(2026, time.November, 10, 6, 0, 0, 0, time.UTC)
	manager := newDeterministicManager(t, &fixedClock{now: now}, secureTokenGenerator{})
	insertActiveUser(t, manager, "administrator", true, now)
	insertActiveUser(t, manager, "ordinary", false, now)
	adminSessionID := insertEnrollmentStepUpSession(t, manager, "administrator", now, now)
	ordinarySessionID := insertEnrollmentStepUpSession(t, manager, "ordinary", now, now)

	for _, permission := range authz.All() {
		if err := manager.RequireAdministratorPermission(t.Context(), "administrator", adminSessionID, permission); err != nil {
			t.Errorf("verified administrator refused %s: %v", permission, err)
		}
		if err := manager.RequireAdministratorPermission(t.Context(), "ordinary", ordinarySessionID, permission); !errors.Is(err, ErrAdministratorRequired) {
			t.Errorf("ordinary user given %s: %v", permission, err)
		}
	}

	if _, err := manager.db.Write().ExecContext(t.Context(), `
		UPDATE sessions SET step_up_at = ? WHERE id = ?`, now.Add(-securityStepUpMaximumAge-time.Second), adminSessionID,
	); err != nil {
		t.Fatal(err)
	}
	for _, permission := range authz.All() {
		err := manager.RequireAdministratorPermission(t.Context(), "administrator", adminSessionID, permission)
		switch {
		case authz.NeedsStepUp(permission) && !errors.Is(err, ErrRecentStepUpRequired):
			t.Errorf("stale session given %s: %v", permission, err)
		case !authz.NeedsStepUp(permission) && err != nil:
			t.Errorf("stale session refused %s, which needs no verification: %v", permission, err)
		}
	}
	if err := manager.RequireAdministratorPermission(t.Context(), "administrator", "another-session", authz.SecurityChange); !errors.Is(err, ErrRecentStepUpRequired) {
		t.Fatalf("someone else's session = %v", err)
	}
}

// A long change verified when it started keeps that verification after
// ten minutes, on the same session only, and no longer than the session
// itself and the administrator's access last.
func TestVerifyLongChangeKeepsTheVerificationItStartedWith(t *testing.T) {
	now := time.Date(2026, time.November, 10, 6, 0, 0, 0, time.UTC)
	clock := &fixedClock{now: now}
	manager := newDeterministicManager(t, clock, secureTokenGenerator{})
	insertActiveUser(t, manager, "administrator", true, now)
	sessionID := insertEnrollmentStepUpSession(t, manager, "administrator", now, now)
	otherID := "administrator-other-session"
	if _, err := manager.db.Write().ExecContext(t.Context(), `
		INSERT INTO sessions (id, user_id, token_hash, auth_version, authentication_method, assurance_level, user_agent,
			authenticated_at, last_used_at, idle_expires_at, absolute_expires_at, step_up_at, step_up_method, created_at)
		SELECT ?, user_id, ?, auth_version, authentication_method, assurance_level, user_agent,
			authenticated_at, last_used_at, idle_expires_at, absolute_expires_at, step_up_at, step_up_method, created_at
		FROM sessions WHERE id = ?`, otherID, hashToken("other-raw"), sessionID); err != nil {
		t.Fatal(err)
	}

	long, err := manager.VerifyLongChange(t.Context(), "administrator", sessionID, authz.UsersAccess)
	if err != nil {
		t.Fatal(err)
	}
	clock.now = now.Add(securityStepUpMaximumAge + time.Minute)
	if err := manager.RequireAdministratorPermission(t.Context(), "administrator", sessionID, authz.UsersAccess); !errors.Is(err, ErrRecentStepUpRequired) {
		t.Fatalf("an ordinary change after the verification aged = %v", err)
	}
	if err := manager.RequireAdministratorPermission(long, "administrator", sessionID, authz.UsersAccess); err != nil {
		t.Fatalf("the long change was refused as it went on: %v", err)
	}
	if err := manager.RequireAdministratorPermission(long, "administrator", otherID, authz.UsersAccess); !errors.Is(err, ErrRecentStepUpRequired) {
		t.Fatalf("the long change's verification counted for another session: %v", err)
	}
	// A long change can't start on an aged verification, even inside
	// another one.
	if _, err := manager.VerifyLongChange(long, "administrator", sessionID, authz.UsersAccess); !errors.Is(err, ErrRecentStepUpRequired) {
		t.Fatalf("a new long change started on an aged verification: %v", err)
	}
	if _, err := manager.db.Write().ExecContext(t.Context(), `UPDATE sessions SET revoked_at = ?, revocation_reason = 'logout' WHERE id = ?`, clock.now, sessionID); err != nil {
		t.Fatal(err)
	}
	if err := manager.RequireAdministratorPermission(long, "administrator", sessionID, authz.UsersAccess); !errors.Is(err, ErrRecentStepUpRequired) {
		t.Fatalf("the long change went on after its session ended: %v", err)
	}
}
