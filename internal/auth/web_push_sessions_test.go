package auth

import (
	"slices"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func addPushDevice(t *testing.T, manager *Manager, userID, sessionID string) {
	t.Helper()
	if err := manager.db.SaveWebPushSubscription(t.Context(), storage.WebPushSubscription{
		Endpoint: "https://push.example/" + sessionID, UserID: userID, SessionID: sessionID, P256DH: "synthetic-public", Auth: "synthetic-auth",
	}); err != nil {
		t.Fatal(err)
	}
}

// requirePushDevices checks which devices get userID's notifications, by the
// session they registered with, and that the hourly cleanup changes nothing
// about it.
func requirePushDevices(t *testing.T, manager *Manager, userID string, registered ...string) {
	t.Helper()
	for _, when := range []string{"before", "after"} {
		subs, err := manager.db.ListWebPushSubscriptions(t.Context(), userID)
		if err != nil {
			t.Fatal(err)
		}
		var got, want []string
		for _, sub := range subs {
			got = append(got, sub.Endpoint)
		}
		for _, id := range registered {
			want = append(want, "https://push.example/"+id)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("devices of %s %s the cleanup = %v, want %v", userID, when, got, want)
		}
		if err := manager.CleanupExpiredSessions(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// newPushDevicesManager has a person with notifications on a laptop, on a
// phone and on a tablet whose session ran out of time and was removed, and
// another person with one device.
func newPushDevicesManager(t *testing.T) (manager *Manager, clock *fixedClock, laptop, phone, tablet, foreign *Session) {
	t.Helper()
	clock = &fixedClock{now: time.Date(2026, time.November, 10, 15, 0, 0, 0, time.UTC)}
	manager = newDeterministicManager(t, clock, secureTokenGenerator{})
	insertPasswordLoginUser(t, manager, "person", "person", UserStatusActive, false, false, false, currentPasswordLoginHash(t), clock.now)
	insertActiveUser(t, manager, "other-person", false, clock.now)
	signIn := func(userID, agent string) *Session {
		t.Helper()
		session, err := manager.CreateAuthenticatedSession(t.Context(), userID, agent, AuthenticationMethodPassword, AssuranceLevelSingleFactor)
		if err != nil {
			t.Fatal(err)
		}
		addPushDevice(t, manager, userID, session.ID)
		return session
	}
	laptop, phone, tablet, foreign = signIn("person", "Laptop"), signIn("person", "Phone"), signIn("person", "Tablet"), signIn("other-person", "Laptop")
	if _, err := manager.db.Write().ExecContext(t.Context(), `UPDATE sessions SET idle_expires_at = ? WHERE id = ?`, clock.now.Add(-time.Minute), tablet.ID); err != nil {
		t.Fatal(err)
	}
	if steppedUp, err := manager.RecordSessionStepUp(t.Context(), "person", laptop.ID, AuthenticationMethodPassword); err != nil || !steppedUp {
		t.Fatalf("RecordSessionStepUp() = %t, %v", steppedUp, err)
	}
	requirePushDevices(t, manager, "person", laptop.ID, phone.ID, tablet.ID)
	return manager, clock, laptop, phone, tablet, foreign
}

func TestSigningOutEndsTheDevicesNotifications(t *testing.T) {
	manager, clock, laptop, phone, tablet, foreign := newPushDevicesManager(t)
	if revoked, err := manager.RevokeSessionByToken(t.Context(), phone.Token, "person", SessionRevocationLogout); err != nil || !revoked {
		t.Fatalf("RevokeSessionByToken() = %t, %v", revoked, err)
	}
	requirePushDevices(t, manager, "person", laptop.ID, tablet.ID)
	// Signed-out sessions are deleted in the end. The device stays out.
	clock.now = clock.now.Add(sessionRevokedRetention + time.Hour)
	requirePushDevices(t, manager, "person", laptop.ID, tablet.ID)
	requirePushDevices(t, manager, "other-person", foreign.ID)
}

func TestSigningOutOtherSessionsEndsTheirNotifications(t *testing.T) {
	manager, _, laptop, phone, tablet, foreign := newPushDevicesManager(t)
	result, err := manager.RevokeOtherSecuritySessions(t.Context(), laptop.Token, "Laptop")
	if err != nil || result.RevokedSessions != 1 || result.EndedPushDevices != 2 {
		t.Fatalf("RevokeOtherSecuritySessions() = %#v, %v (phone %s, tablet %s)", result, err, phone.ID, tablet.ID)
	}
	requirePushDevices(t, manager, "person", laptop.ID)
	requirePushDevices(t, manager, "other-person", foreign.ID)
	if result, err = manager.RevokeOtherSecuritySessions(t.Context(), laptop.Token, "Laptop"); err != nil || result.RevokedSessions != 0 || result.EndedPushDevices != 0 {
		t.Fatalf("second RevokeOtherSecuritySessions() = %#v, %v", result, err)
	}
}

func TestSigningOutOneSessionEndsItsNotifications(t *testing.T) {
	manager, _, laptop, phone, tablet, _ := newPushDevicesManager(t)
	list, err := manager.ListSecuritySessions(t.Context(), laptop.Token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RevokeSecuritySession(t.Context(), laptop.Token, securitySessionActionReferenceFor(t, list, phone.ID), "Laptop"); err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, manager, "person", laptop.ID, tablet.ID)
}

// The browser the password is changed in keeps its notifications, under the
// session that replaces the one it had.
func TestChangePasswordEndsNotificationsElsewhere(t *testing.T) {
	manager, _, laptop, _, _, foreign := newPushDevicesManager(t)
	result, err := manager.ChangePassword(t.Context(), PasswordChangeOptions{
		SessionToken: laptop.Token, CurrentPassword: passwordLoginTestPassword, NewPassword: changedPasswordTestValue, UserAgent: "Laptop",
	})
	if err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, manager, "person", laptop.ID)
	requirePushDevices(t, manager, "other-person", foreign.ID)
	if revoked, err := manager.RevokeSessionByToken(t.Context(), result.Session.Token, "person", SessionRevocationLogout); err != nil || !revoked {
		t.Fatalf("RevokeSessionByToken() = %t, %v", revoked, err)
	}
	requirePushDevices(t, manager, "person")
}

func TestRotateSessionKeepsItsNotifications(t *testing.T) {
	manager, _, laptop, phone, tablet, _ := newPushDevicesManager(t)
	rotated, err := manager.RotateSession(t.Context(), laptop.Token, "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, manager, "person", laptop.ID, phone.ID, tablet.ID)
	if revoked, err := manager.RevokeOtherSessions(t.Context(), "person", rotated.ID, "person", SessionRevocationLogout); err != nil || revoked != 1 {
		t.Fatalf("RevokeOtherSessions() = %d, %v", revoked, err)
	}
	requirePushDevices(t, manager, "person", laptop.ID)
}

// Adding or removing a passkey signs out everywhere else, and the browser it
// is done in keeps its notifications.
func TestPasskeyChangesKeepNotificationsOnlyHere(t *testing.T) {
	fixture := newPasskeyTestFixture(t, false)
	manager, now := fixture.manager, fixture.clock.now
	addPushDevice(t, manager, "passkey-user", fixture.session.ID)
	addPushDevice(t, manager, "passkey-user", "")
	started, err := manager.StartPasskeyRegistration(t.Context(), fixture.session.Token, "https://gofer.example", "Laptop")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.FinishPasskeyRegistration(t.Context(), started.Challenge.Token, fixture.session.Token, "https://gofer.example", []byte(`{}`), "Browser"); err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, manager, "passkey-user", fixture.session.ID)
	if _, err := manager.RemovePasskey(t.Context(), fixture.session.Token, "passkey-row-1", "Browser"); err != nil {
		t.Fatal(err)
	}
	if session, err := manager.GetSessionByToken(t.Context(), fixture.session.Token); err != nil || session != nil {
		t.Fatalf("session from before the removal at %v = %#v, %v", now, session, err)
	}
	requirePushDevices(t, manager, "passkey-user", fixture.session.ID)
}

// Signing someone out everywhere also reaches a device whose session ran out
// of time, and is recorded when that was all there was.
func TestAdministratorsAndOperatorsEndNotifications(t *testing.T) {
	manager, clock, _, _, _, foreign := newPushDevicesManager(t)
	insertActiveUser(t, manager, "administrator", true, clock.now)
	insertPolicyTestTOTP(t, manager, "administrator", clock.now)
	adminSession := createPolicyAdministratorSession(t, manager)
	options := SignOutAdministratorUserOptions{ActorUserID: "administrator", ActorSessionID: adminSession.ID, TargetUserID: "person"}
	result, err := manager.SignOutAdministratorUser(t.Context(), options)
	if err != nil || result.RevokedSessions != 2 || result.EndedPushDevices != 3 {
		t.Fatalf("SignOutAdministratorUser() = %#v, %v", result, err)
	}
	requirePushDevices(t, manager, "person")
	requirePushDevices(t, manager, "other-person", foreign.ID)

	addPushDevice(t, manager, "person", "")
	if result, err = manager.SignOutAdministratorUser(t.Context(), options); err != nil || result.RevokedSessions != 0 || result.EndedPushDevices != 1 {
		t.Fatalf("SignOutAdministratorUser() without sessions = %#v, %v", result, err)
	}
	requirePushDevices(t, manager, "person")
	if records := auditRecords(t, manager); len(records) != 2 {
		t.Fatalf("audit records = %+v, want 2", records)
	}

	addPushDevice(t, manager, "person", "")
	if _, err := manager.RevokeUserSessionsLocally(t.Context(), "person"); err != nil {
		t.Fatal(err)
	}
	requirePushDevices(t, manager, "person")
	requirePushDevices(t, manager, "other-person", foreign.ID)
}
