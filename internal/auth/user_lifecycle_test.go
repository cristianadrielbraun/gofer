package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func newUserLifecycleManager(t *testing.T) *Manager {
	t.Helper()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewManager(&Config{Enabled: true, BaseURL: "https://gofer.example"}, db)
}

// createLifecycleUser adds an active user with username, spelled as given,
// and gives an administrator the super administrator role, as setup and
// invitations do.
func createLifecycleUser(t *testing.T, manager *Manager, username string, isAdmin bool) (*User, error) {
	t.Helper()
	username, normalized, err := PrepareUsername(username)
	if err != nil {
		return nil, err
	}
	admin, userType := 0, UserTypeWebmail
	if isAdmin {
		admin, userType = 1, UserTypeManagement
	}
	id := "user-" + normalized
	if _, err := manager.db.Write().ExecContext(t.Context(), `
		INSERT INTO users (id, username, username_normalized, name, status, user_type, is_admin, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		id, username, normalized, username, UserStatusActive, userType, admin,
	); err != nil {
		return nil, err
	}
	giveAdministratorsRoles(t, manager)
	return manager.GetUserByID(t.Context(), id)
}

func TestUserLifecycleUsesNormalizedIdentifiersAndRevokesSessions(t *testing.T) {
	manager := newUserLifecycleManager(t)
	admin, err := createLifecycleUser(t, manager, "Admin", true)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	user, err := createLifecycleUser(t, manager, " Person.User ", false)
	if err != nil {
		t.Fatalf("create person: %v", err)
	}
	found, err := manager.GetUserByUsername(t.Context(), "person.user")
	if err != nil || found == nil || found.ID != user.ID || found.UsernameNormalized != "person.user" {
		t.Fatalf("normalized lookup = %#v, %v", found, err)
	}
	session, err := manager.CreateAuthenticatedSession(
		t.Context(), user.ID, "test-agent", AuthenticationMethodPassword, AssuranceLevelMultiFactor,
	)
	if err != nil {
		t.Fatalf("CreateAuthenticatedSession() error = %v", err)
	}
	if err := manager.SetUserStatus(t.Context(), user.ID, UserStatusDisabled, admin.ID); err != nil {
		t.Fatalf("SetUserStatus(disabled) error = %v", err)
	}
	disabled, err := manager.GetUserByID(t.Context(), user.ID)
	if err != nil || disabled.Status != UserStatusDisabled || disabled.AuthVersion != 2 || disabled.DisabledAt == nil || disabled.DisabledBy != admin.ID {
		t.Fatalf("disabled user = %#v, %v", disabled, err)
	}
	if got, err := manager.GetSessionByToken(t.Context(), session.Token); err != nil || got != nil {
		t.Fatalf("revoked session = %#v, %v", got, err)
	}
	sessions, err := manager.ListSessions(t.Context(), user.ID)
	if err != nil || len(sessions) != 1 || sessions[0].RevokedAt == nil || sessions[0].RevocationReason != SessionRevocationUserDisabled || sessions[0].RevokedBy != admin.ID {
		t.Fatalf("disabled user sessions = %#v, %v", sessions, err)
	}
	if session, err := manager.CreateSession(t.Context(), user.ID, "disabled-agent"); !errors.Is(err, ErrUserNotActive) || session != nil {
		t.Fatalf("CreateSession(disabled) = %#v, %v, want ErrUserNotActive", session, err)
	}
}

func TestUserLifecycleProtectsLastActiveAdministrator(t *testing.T) {
	manager := newUserLifecycleManager(t)
	admin, err := createLifecycleUser(t, manager, "admin", true)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := manager.SetUserStatus(t.Context(), admin.ID, UserStatusDisabled, admin.ID); !errors.Is(err, ErrLastActiveAdmin) {
		t.Fatalf("SetUserStatus(last admin) error = %v, want ErrLastActiveAdmin", err)
	}
}

// Under the requirement for everyone, someone without an authenticator app
// can still be activated: they set it up at their next sign-in.
func TestUserLifecycleActivatesWithoutAnAppUnderGlobalMFA(t *testing.T) {
	manager := newUserLifecycleManager(t)
	admin, err := createLifecycleUser(t, manager, "admin", true)
	if err != nil {
		t.Fatal(err)
	}
	user, err := createLifecycleUser(t, manager, "user", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.SetUserStatus(t.Context(), user.ID, UserStatusPending, admin.ID); err != nil {
		t.Fatalf("SetUserStatus(pending) error = %v", err)
	}
	if _, err := manager.db.Write().ExecContext(t.Context(), `
		INSERT INTO auth_system_state (id, initialized, owner_user_id, mfa_policy)
		VALUES (1, 1, ?, 'all_users')`, admin.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetUserStatus(t.Context(), user.ID, UserStatusActive, admin.ID); err != nil {
		t.Fatalf("SetUserStatus(factorless active) error = %v", err)
	}
	active, err := manager.GetUserByID(t.Context(), user.ID)
	if err != nil || active.Status != UserStatusActive {
		t.Fatalf("activated user = %#v, %v", active, err)
	}
}

func TestMiddlewareRejectsDisabledUserWithExistingSession(t *testing.T) {
	manager := newUserLifecycleManager(t)
	user, err := createLifecycleUser(t, manager, "user", false)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	session, err := manager.CreateAuthenticatedSession(t.Context(), user.ID, "test-agent", AuthenticationMethodPassword, AssuranceLevelMultiFactor)
	if err != nil {
		t.Fatalf("CreateAuthenticatedSession() error = %v", err)
	}
	if _, err := manager.db.Write().ExecContext(t.Context(), `UPDATE users SET status = 'disabled', disabled_at = CURRENT_TIMESTAMP WHERE id = ?`, user.ID); err != nil {
		t.Fatalf("disable user directly: %v", err)
	}

	called := false
	handler := manager.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if called || rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("disabled request called=%t status=%d location=%q", called, rec.Code, rec.Header().Get("Location"))
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != sessionCookieName || cookies[0].MaxAge != -1 {
		t.Fatalf("disabled response cookies = %#v, want cleared session", cookies)
	}
}
