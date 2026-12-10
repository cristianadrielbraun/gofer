package auth

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// The Security overview counts working sessions by how they were signed
// in, failed sign-ins in the last day and week with those throttled, and
// administrators without a passkey or running low on recovery codes. Only
// roles that may see security settings read it.
func TestSecurityOverviewCountsSignInSecurity(t *testing.T) {
	manager, _ := scopedAdministratorFixture(t)
	ctx := t.Context()
	now := time.Date(2026, time.December, 4, 18, 0, 0, 0, time.UTC)
	before, err := manager.SecurityOverview(ctx, "administrator")
	if err != nil {
		t.Fatal(err)
	}

	for _, session := range []struct {
		user      string
		method    AuthenticationMethod
		assurance AssuranceLevel
	}{
		{"alex.rowe", AuthenticationMethodPassword, AssuranceLevelSingleFactor},
		{"jo.marin", AuthenticationMethodPassword, AssuranceLevelSingleFactor},
		{"jo.marin", AuthenticationMethodPasskey, AssuranceLevelPhishingResistant},
	} {
		if _, err := manager.CreateAuthenticatedSession(ctx, session.user, "Invented browser", session.method, session.assurance); err != nil {
			t.Fatal(err)
		}
	}
	ended, err := manager.CreateAuthenticatedSession(ctx, "alex.rowe", "Ended browser", AuthenticationMethodPassword, AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.db.Write().Exec(`UPDATE sessions SET revoked_at = ?, revocation_reason = 'logout' WHERE id = ?`, now, ended.ID); err != nil {
		t.Fatal(err)
	}

	for i, event := range []struct {
		ago     time.Duration
		success bool
		reason  AuthEventReason
	}{
		{time.Hour, false, ""},
		{2 * time.Hour, false, AuthEventReasonThrottled},
		{3 * 24 * time.Hour, false, AuthEventReasonThrottled},
		{6 * 24 * time.Hour, false, ""},
		{8 * 24 * time.Hour, false, ""},
		{time.Hour, true, ""},
	} {
		if _, err := manager.db.Write().Exec(`INSERT INTO auth_events (id, occurred_at, event_type, success, reason) VALUES (?, ?, ?, ?, ?)`,
			fmt.Sprintf("event-%d", i), now.Add(-event.ago), string(AuthEventLoginFailed), event.success, string(event.reason)); err != nil {
			t.Fatal(err)
		}
	}

	// A second administrator with a passkey and exactly FewRecoveryCodes
	// codes left; the first has no passkey and no codes.
	insertActiveUser(t, manager, "sam.ortiz", true, now)
	if _, err := manager.db.Write().Exec(`INSERT INTO webauthn_credentials (id, user_id, credential_id, public_key, name) VALUES ('passkey-sam', 'sam.ortiz', x'01', x'02', 'Laptop')`); err != nil {
		t.Fatal(err)
	}
	for i := range FewRecoveryCodes {
		if _, err := manager.db.Write().Exec(`INSERT INTO recovery_codes (id, user_id, batch_id, code_hash) VALUES (?, 'sam.ortiz', 'batch-sam', ?)`,
			fmt.Sprintf("code-%d", i), fmt.Sprintf("hash-%d", i)); err != nil {
			t.Fatal(err)
		}
	}

	after, err := manager.SecurityOverview(ctx, "administrator")
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Sessions["password"] - before.Sessions["password"]; got != 2 {
		t.Errorf("new password-only sessions = %d, want 2", got)
	}
	if got := after.Sessions["passkey"] - before.Sessions["passkey"]; got != 1 {
		t.Errorf("new passkey sessions = %d, want 1", got)
	}
	if after.FailedDay != 2 || after.ThrottledDay != 1 || after.FailedWeek != 4 || after.ThrottledWeek != 2 {
		t.Errorf("failed sign-ins = day %d (%d throttled), week %d (%d throttled)", after.FailedDay, after.ThrottledDay, after.FailedWeek, after.ThrottledWeek)
	}
	if after.Administrators != 2 || after.AdministratorsNoPasskey != 1 || after.AdministratorsFewCodes != 2 {
		t.Errorf("administrators = %d, %d without a passkey, %d low on codes", after.Administrators, after.AdministratorsNoPasskey, after.AdministratorsFewCodes)
	}

	limitAdministrator(t, manager, authz.RoleHelpDesk)
	if _, err := manager.SecurityOverview(ctx, "administrator"); !errors.Is(err, authz.ErrForbidden) {
		t.Errorf("Help desk reading the Security overview = %v", err)
	}
	if _, err := manager.SecurityOverview(ctx, "alex.rowe"); err == nil {
		t.Error("a mail user read the Security overview")
	}
}
