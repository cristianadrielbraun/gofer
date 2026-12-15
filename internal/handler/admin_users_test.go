package handler

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/store"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

var administratorInvitationTokenPattern = regexp.MustCompile(`Invitation token: ([0-9a-f]{64})`)
var administratorCredentialResetTokenPattern = regexp.MustCompile(`Reset token: ([0-9a-f]{64})`)
var administratorInvitationRotateActionPattern = regexp.MustCompile(`href="(/admin/users/invitations/[A-Za-z0-9_-]{43}/rotate)"`)
var administratorInvitationRevokeActionPattern = regexp.MustCompile(`href="(/admin/users/invitations/[A-Za-z0-9_-]{43}/revoke)"`)

// adminUserActionDialog fetches an action's dialog the way the Users page's
// menu does, with htmx, and returns it.
func adminUserActionDialog(t *testing.T, stack http.Handler, cookie *http.Cookie, path string) string {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("HX-Request", "true")
	request.AddCookie(cookie)
	response := httptest.NewRecorder()
	stack.ServeHTTP(response, request)
	html := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(html, `action="`+path+`"`) || strings.Contains(html, "<html") {
		t.Fatalf("dialog at %s = %d %q", path, response.Code, html)
	}
	return html
}

func TestAdminUsersViewDataSummarizesStateRoleAndCurrentUser(t *testing.T) {
	data := adminUsersViewData([]auth.AdministratorUserSummary{
		{ID: "admin", Username: "owner", Status: auth.UserStatusActive, UserType: auth.UserTypeManagement, IsAdmin: true},
		{ID: "pending", Username: "pending", Status: auth.UserStatusPending, UserType: auth.UserTypeWebmail},
		{ID: "disabled", Username: "disabled", Status: auth.UserStatusDisabled, UserType: auth.UserTypeManagement, IsAdmin: true},
	}, "admin", auth.InstanceMFAPolicyAdministrators)
	if data.Total != 3 || data.Active != 1 || data.Pending != 1 || data.Disabled != 1 || data.Administrators != 2 || len(data.Users) != 3 {
		t.Fatalf("adminUsersViewData() = %#v", data)
	}
	if !data.Users[0].Current || data.Users[0].Status != "active" || data.Users[0].Role != "management_admin" ||
		data.Users[1].Current || data.Users[1].Status != "pending" || data.Users[1].Role != "webmail_user" ||
		data.Users[2].Status != "disabled" || data.Users[2].Role != "management_admin" {
		t.Fatalf("admin user rows = %#v", data.Users)
	}
	if data.Users[0].MFALabel != "required" || data.Users[0].MFADetail != "management_policy" || data.Users[0].MFAPolicyPath != "" ||
		data.Users[1].MFALabel != "optional" || data.Users[1].MFAPolicyPath != "/admin/users/pending/mfa-policy" ||
		data.Users[2].MFALabel != "required" || data.Users[2].MFAPolicyPath != "" {
		t.Fatalf("admin user MFA policy rows = %#v", data.Users)
	}
	if data.Users[0].StatusPath != "" || data.Users[1].StatusPath != "" ||
		data.Users[2].StatusPath != "/admin/users/disabled/status" {
		t.Fatalf("admin user status rows = %#v", data.Users)
	}
	// Nobody resets their own sign-in, nor a pending person's; another
	// administrator's sign-in can be reset.
	if data.Users[0].CredentialResetPath != "" || data.Users[1].CredentialResetPath != "" ||
		data.Users[2].CredentialResetPath != "/admin/users/disabled/credential-reset" || data.Users[2].RequiredChangePath != "" {
		t.Fatalf("credential-reset rows = %#v", data.Users)
	}
}

func TestAdministratorCanPermanentlyDeleteDisabledWebmailUserAndLocalData(t *testing.T) {
	manager, db, _, sessionCookie, _ := completedSecuritySettingsStack(t)
	accountStore, err := config.NewAccountStore(db, bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	blobBase := filepath.Join(t.TempDir(), "blobs")
	blobStore := store.NewBlobStore(blobBase)
	h := &Handler{
		db: db, accountStore: accountStore, blobStore: blobStore, auth: manager,
	}
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	stack := manager.Middleware(mux)

	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name, status, auth_version,
			mfa_required, user_type, is_admin, created_at, updated_at
		) VALUES ('delete-target', 'Delete.Target', 'delete.target', 'Delete Target',
			'disabled', 2, 0, 'webmail', 0, ?, ?);
		INSERT INTO password_credentials (user_id, password_hash)
		VALUES ('delete-target', 'private-password-hash');
		INSERT INTO accounts (id, user_id, provider, email_address)
		VALUES ('delete-mailbox', 'delete-target', 'imap', 'private@example.com')`, now, now,
	); err != nil {
		t.Fatal(err)
	}
	rawPath, err := blobStore.StoreRaw(t.Context(), "delete-mailbox", 7, []byte("private mail"))
	if err != nil {
		t.Fatal(err)
	}
	_, composePath, err := blobStore.StoreComposeAttachment(t.Context(), "delete-target", "private.txt", bytes.NewBufferString("private draft"))
	if err != nil {
		t.Fatal(err)
	}

	path := adminUserDeletionPath("delete-target")
	pageRequest := httptest.NewRequest(http.MethodGet, path, nil)
	pageRequest.AddCookie(sessionCookie)
	page := httptest.NewRecorder()
	stack.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK {
		t.Fatalf("administrator users page = %d %q", page.Code, page.Body.String())
	}
	for _, want := range []string{
		"Delete permanently", "Permanently delete Delete.Target?", `action="` + path + `"`,
		"Gofer will permanently remove", "Remote provider data is not changed",
		"This screen cannot export another user&#39;s private mail", "Redacted security-event records are retained",
		`name="confirmation"`, "Delete user and local data",
	} {
		if !strings.Contains(page.Body.String(), want) {
			t.Fatalf("administrator deletion control missing %q: %q", want, page.Body.String())
		}
	}
	withoutCSRF := postSecuritySettings(t, stack, path, url.Values{"confirmation": {"Delete.Target"}}, sessionCookie)
	if withoutCSRF.Code != http.StatusForbidden {
		t.Fatalf("user deletion without CSRF = %d %q", withoutCSRF.Code, withoutCSRF.Body.String())
	}
	wrongConfirmation := postSecuritySettings(t, stack, path, url.Values{
		"confirmation":         {"delete.target"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page.Body.String(), path)},
	}, sessionCookie)
	if wrongConfirmation.Code != http.StatusBadRequest || !strings.Contains(wrongConfirmation.Body.String(), "exact username") {
		t.Fatalf("user deletion with wrong confirmation = %d %q", wrongConfirmation.Code, wrongConfirmation.Body.String())
	}
	var users int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM users WHERE id = 'delete-target'`).Scan(&users); err != nil || users != 1 {
		t.Fatalf("target after rejected deletion = %d, %v", users, err)
	}

	accepted := postSecuritySettings(t, stack, path, url.Values{
		"confirmation":         {"Delete.Target"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page.Body.String(), path)},
	}, sessionCookie)
	if accepted.Code != http.StatusSeeOther || accepted.Header().Get("Location") != "/admin/users" ||
		!strings.Contains(adminFlashMessage(t, accepted), "deletion started") {
		t.Fatalf("start user deletion = %d location:%q body:%q", accepted.Code, accepted.Header().Get("Location"), accepted.Body.String())
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM users WHERE id = 'delete-target'`).Scan(&users); err == nil && users == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if users != 0 {
		var pending int
		_ = db.Read().QueryRow(`SELECT deletion_pending FROM users WHERE id = 'delete-target'`).Scan(&pending)
		t.Fatalf("target deletion did not complete; users=%d pending=%d", users, pending)
	}
	for label, path := range map[string]string{"mailbox blob": rawPath, "compose blob": composePath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s remains at %s: %v", label, path, err)
		}
	}
	var accounts, passwords, completedEvents int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM accounts WHERE id = 'delete-mailbox'`).Scan(&accounts); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM password_credentials WHERE user_id = 'delete-target'`).Scan(&passwords); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM auth_events WHERE event_type = ?`, auth.AuthEventUserDeleted).Scan(&completedEvents); err != nil {
		t.Fatal(err)
	}
	if accounts != 0 || passwords != 0 || completedEvents != 1 {
		t.Fatalf("completed deletion state accounts=%d passwords=%d events=%d", accounts, passwords, completedEvents)
	}
}

func TestUserDeletionRemainsPendingAndCanResumeAfterBlobCleanupFailure(t *testing.T) {
	manager, db, _, sessionCookie, _ := completedSecuritySettingsStack(t)
	currentSession, err := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	if err != nil || currentSession == nil {
		t.Fatalf("load administrator session = %#v, %v", currentSession, err)
	}
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, status, auth_version,
			mfa_required, user_type, is_admin, created_at, updated_at
		) VALUES ('retry-target', 'retry-target', 'retry-target', 'disabled', 2, 0, 'webmail', 0, ?, ?);
		INSERT INTO accounts (id, user_id, email_address)
		VALUES ('retry-mailbox', 'retry-target', 'private@example.com')`, now, now); err != nil {
		t.Fatal(err)
	}
	prepared, err := manager.PrepareAdministratorUserDeletion(t.Context(), auth.PrepareAdministratorUserDeletionOptions{
		ActorUserID: currentSession.UserID, ActorSessionID: currentSession.ID,
		TargetUserID: "retry-target", Confirmation: "retry-target",
	})
	if err != nil || prepared == nil {
		t.Fatalf("prepare retry deletion = %#v, %v", prepared, err)
	}
	accountStore, err := config.NewAccountStore(db, bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	blockedBase := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedBase, []byte("block"), 0600); err != nil {
		t.Fatal(err)
	}
	h := &Handler{db: db, accountStore: accountStore, blobStore: store.NewBlobStore(blockedBase), auth: manager}
	if err := h.cleanupDeletingUser(t.Context(), "retry-target", currentSession.ID); err == nil {
		t.Fatal("user deletion succeeded despite account blob cleanup failure")
	}
	var users, accounts, pending int
	if err := db.Read().QueryRow(`SELECT COUNT(*), deletion_pending FROM users WHERE id = 'retry-target'`).Scan(&users, &pending); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM accounts WHERE id = 'retry-mailbox'`).Scan(&accounts); err != nil {
		t.Fatal(err)
	}
	if users != 1 || accounts != 1 || pending != 1 {
		t.Fatalf("failed cleanup state users=%d accounts=%d pending=%d", users, accounts, pending)
	}

	h.blobStore = store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	if err := h.cleanupDeletingUser(t.Context(), "retry-target", ""); err != nil {
		t.Fatalf("resume user deletion: %v", err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM users WHERE id = 'retry-target'`).Scan(&users); err != nil || users != 0 {
		t.Fatalf("resumed deletion target count = %d, %v", users, err)
	}
}

func TestAdminUsersViewDataReflectsInstanceAndIndividualMFAPolicies(t *testing.T) {
	users := []auth.AdministratorUserSummary{
		{ID: "instance-user", Username: "instance", Status: auth.UserStatusActive, UserType: auth.UserTypeWebmail},
		{ID: "individual-user", Username: "individual", Status: auth.UserStatusActive, UserType: auth.UserTypeWebmail, MFARequired: true},
	}
	data := adminUsersViewData(users, "admin", auth.InstanceMFAPolicyAllUsers)
	if data.Users[0].MFALabel != "required" || data.Users[0].MFADetail != "instance_policy" || data.Users[0].MFAPolicyPath != "" ||
		data.Users[1].MFALabel != "required" || data.Users[1].MFADetail != "individual_policy" ||
		data.Users[1].MFAPolicyPath != "/admin/users/individual-user/mfa-policy" {
		t.Fatalf("instance and individual MFA rows = %#v", data.Users)
	}
	if data.Users[0].CredentialResetPath != "/admin/users/instance-user/credential-reset" ||
		data.Users[1].CredentialResetPath != "/admin/users/individual-user/credential-reset" {
		t.Fatalf("webmail credential-reset rows = %#v", data.Users)
	}
}

func TestAdminUsersViewDataOffersDeletionOnlyForDisabledOrdinaryWebmailUsers(t *testing.T) {
	users := []auth.AdministratorUserSummary{
		{ID: "active", Username: "active", Status: auth.UserStatusActive, UserType: auth.UserTypeWebmail},
		{ID: "disabled", Username: "disabled", Status: auth.UserStatusDisabled, UserType: auth.UserTypeWebmail},
		{ID: "deleting", Username: "deleting", Status: auth.UserStatusDisabled, UserType: auth.UserTypeWebmail, DeletionPending: true},
		{ID: "protected", Username: "protected", Status: auth.UserStatusDisabled, UserType: auth.UserTypeWebmail, DeletionProtected: true},
		{ID: "management", Username: "management", Status: auth.UserStatusDisabled, UserType: auth.UserTypeManagement, IsAdmin: true},
	}
	data := adminUsersViewData(users, "administrator", auth.InstanceMFAPolicyAdministrators)
	if data.Users[0].DeletionPath != "" || data.Users[1].DeletionPath != "/admin/users/disabled/delete" ||
		data.Users[2].DeletionPath != "/admin/users/deleting/delete" || data.Users[3].DeletionPath != "" ||
		data.Users[4].DeletionPath != "" {
		t.Fatalf("administrator deletion paths = %#v", data.Users)
	}
	if data.Users[2].StatusPath != "" || data.Users[2].CredentialResetPath != "" || data.Users[2].MFAPolicyPath != "" {
		t.Fatalf("pending deletion exposed incompatible actions = %#v", data.Users[2])
	}
}

func TestAdminUsersPageListsOnlyAuthenticationProfileMetadata(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	currentSession, err := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	if err != nil || currentSession == nil {
		t.Fatalf("load administrator session = %#v, %v", currentSession, err)
	}
	currentUser, err := manager.GetUserByID(t.Context(), currentSession.UserID)
	if err != nil || currentUser == nil {
		t.Fatalf("load administrator user = %#v, %v", currentUser, err)
	}
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name, avatar_url,
			status, auth_version, mfa_required, user_type, is_admin, created_at, updated_at
		) VALUES (
			'pending-user-id', 'pending-user', 'pending-user', 'private-profile-name',
			'private-avatar-url', 'pending', 7, 1, 'webmail', 0, ?, ?
		), (
			'disabled-admin-id', 'disabled-admin', 'disabled-admin', 'Disabled administrator', '',
			'disabled', 3, 1, 'management', 1, ?, ?
		);
		INSERT INTO password_credentials (user_id, password_hash)
		VALUES ('pending-user-id', 'private-password-hash');
		INSERT INTO auth_identities (
			id, user_id, provider, issuer, subject, email, email_verified
		) VALUES (
			'private-identity-id', 'pending-user-id', 'google',
			'https://accounts.google.com', 'private-provider-subject',
			'private-provider-email@example.com', 1
		)`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	giveAdministratorsRoles(t, db.Write())

	request := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	request.AddCookie(sessionCookie)
	recorder := httptest.NewRecorder()
	stack.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("administrator users page = %d %q", recorder.Code, recorder.Body.String())
	}
	html := recorder.Body.String()
	for _, want := range []string{
		`data-admin-users`, `href="/admin/users"`, `data-admin-navigation-link`, `data-admin-navigation-loading`,
		`data-admin-navigation-label="Users"`, `aria-current`, "Loading section", "Application users", "Sign-in, invitations and mail",
		"pending-user", "pending-user-id", "Active", "Pending", "Disabled",
		"1 user", "Mailboxes, messages, contacts, credentials",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("administrator users page missing %q: %q", want, html)
		}
	}
	// Administrators, the signed-in one included, have a page of their own.
	for _, forbidden := range []string{
		"disabled-admin", ">" + currentUser.Username + "<", "Management administrator", "Webmail user",
		"private-profile-name", "private-avatar-url",
		"private-password-hash", "private-identity-id", "private-provider-subject",
		"private-provider-email@example.com", sessionCookie.Value,
	} {
		if strings.Contains(html, forbidden) {
			t.Fatalf("administrator users page exposed forbidden value %q", forbidden)
		}
	}
	if recorder.Header().Get("Cache-Control") != "no-store" ||
		recorder.Header().Get("Referrer-Policy") != "no-referrer" ||
		recorder.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("administrator users headers = %#v", recorder.Header())
	}

	partialRequest := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	partialRequest.Header.Set("HX-Request", "true")
	partialRequest.AddCookie(sessionCookie)
	partial := httptest.NewRecorder()
	stack.ServeHTTP(partial, partialRequest)
	if partial.Code != http.StatusOK || !strings.Contains(partial.Body.String(), `id="main-content"`) ||
		!strings.Contains(partial.Body.String(), `data-admin-users`) || strings.Contains(partial.Body.String(), "<!DOCTYPE html>") {
		t.Fatalf("administrator users partial = %d %q", partial.Code, partial.Body.String())
	}
}

func TestAdministratorCanRequireAndClearIndividualUserMFA(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name, status, auth_version,
			mfa_required, user_type, is_admin, created_at, updated_at
		) VALUES ('policy-target', 'policy-target', 'policy-target', 'Policy Target',
			'active', 1, 0, 'webmail', 0, ?, ?);
		INSERT INTO totp_credentials (
			id, user_id, encrypted_seed, key_version, algorithm, digits,
			period, issuer, enabled, created_at
		) VALUES ('policy-target-totp', 'policy-target', x'01', 1, 'SHA1', 6, 30, 'Gofer', 1, ?)`,
		now, now, now,
	); err != nil {
		t.Fatal(err)
	}
	targetSession, err := manager.CreateAuthenticatedSession(
		t.Context(), "policy-target", "Verified policy browser",
		auth.AuthenticationMethodTOTP, auth.AssuranceLevelMultiFactor,
	)
	if err != nil {
		t.Fatal(err)
	}
	path := adminUserMFAPolicyPath("policy-target")
	page := adminUserActionDialog(t, stack, sessionCookie, path)
	for _, want := range []string{"Require two-factor sign-in for policy-target?", "A passkey is enough", `name="required" value="true"`, `name="passkey" value="true"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("administrator user MFA dialog missing %q: %q", want, page)
		}
	}
	withoutCSRF := postSecuritySettings(t, stack, path, url.Values{"required": {"true"}}, sessionCookie)
	if withoutCSRF.Code != http.StatusForbidden {
		t.Fatalf("user MFA policy without CSRF = %d %q", withoutCSRF.Code, withoutCSRF.Body.String())
	}

	requireForm := url.Values{
		"required":             {"true"},
		"passkey":              {"true"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page, path)},
	}
	required := postSecuritySettings(t, stack, path, requireForm, sessionCookie)
	if required.Code != http.StatusSeeOther || required.Header().Get("Location") != "/admin/users" {
		t.Fatalf("require individual MFA = %d location:%q body:%q", required.Code, required.Header().Get("Location"), required.Body.String())
	}
	var storedRequired, storedPasskey int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT mfa_required, mfa_passkey_counts FROM users WHERE id = 'policy-target'`).Scan(&storedRequired, &storedPasskey); err != nil || storedRequired != 1 || storedPasskey != 1 {
		t.Fatalf("required individual MFA = %d (passkey %d), %v", storedRequired, storedPasskey, err)
	}
	if stored, err := manager.GetSessionByToken(t.Context(), targetSession.Token); err != nil || stored == nil || stored.ID != targetSession.ID {
		t.Fatalf("target session after requiring MFA = %#v, %v", stored, err)
	}
	var events int
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT COUNT(*) FROM auth_events
		WHERE event_type = ? AND subject_user_id = 'policy-target'`, auth.AuthEventSecurityPolicyChanged,
	).Scan(&events); err != nil || events != 1 {
		t.Fatalf("individual MFA policy events = %d, %v", events, err)
	}

	clearPage := adminUserActionDialog(t, stack, sessionCookie, path)
	if !strings.Contains(clearPage, "Remove requirement") || !strings.Contains(clearPage, `name="required" value="false"`) ||
		!regexp.MustCompile(`checked name="passkey" value="true"`).MatchString(clearPage) {
		t.Fatalf("clear individual MFA dialog = %q", clearPage)
	}
	clearForm := url.Values{
		"required":             {"false"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, clearPage, path)},
	}
	cleared := postSecuritySettings(t, stack, path, clearForm, sessionCookie)
	if cleared.Code != http.StatusSeeOther {
		t.Fatalf("clear individual MFA = %d %q", cleared.Code, cleared.Body.String())
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT mfa_required FROM users WHERE id = 'policy-target'`).Scan(&storedRequired); err != nil || storedRequired != 0 {
		t.Fatalf("cleared individual MFA = %d, %v", storedRequired, err)
	}
	if stored, err := manager.GetSessionByToken(t.Context(), targetSession.Token); err != nil || stored == nil || stored.ID != targetSession.ID {
		t.Fatalf("preserved session after clearing = %#v, %v", stored, err)
	}
}

func TestAdministratorCanRequireMFAForFactorlessUser(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name, status, auth_version,
			mfa_required, user_type, is_admin, created_at, updated_at
		) VALUES ('factorless-target', 'factorless-target', 'factorless-target', 'Factorless Target',
			'active', 1, 0, 'webmail', 0, ?, ?)`, now, now,
	); err != nil {
		t.Fatal(err)
	}
	path := adminUserMFAPolicyPath("factorless-target")
	page := adminUserActionDialog(t, stack, sessionCookie, path)
	form := url.Values{
		"required":             {"true"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page, path)},
	}
	response := postSecuritySettings(t, stack, path, form, sessionCookie)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/admin/users" {
		t.Fatalf("factorless individual MFA = %d %q", response.Code, response.Body.String())
	}
	var required, events int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT mfa_required FROM users WHERE id = 'factorless-target'`).Scan(&required); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT COUNT(*) FROM auth_events
		WHERE event_type = ? AND subject_user_id = 'factorless-target'`, auth.AuthEventSecurityPolicyChanged,
	).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if required != 1 || events != 1 {
		t.Fatalf("factorless policy state = required:%d events:%d", required, events)
	}
}

func TestAdministratorCanDisableAndEnableUserWithoutChangingCredentials(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name, status, auth_version,
			mfa_required, user_type, is_admin, created_at, updated_at
		) VALUES ('status-target', 'status-target', 'status-target', 'Status Target',
			'active', 1, 0, 'webmail', 0, ?, ?);
		INSERT INTO password_credentials (user_id, password_hash)
		VALUES ('status-target', 'preserved-password-hash')`, now, now,
	); err != nil {
		t.Fatal(err)
	}
	first, err := manager.CreateAuthenticatedSession(
		t.Context(), "status-target", "First target browser",
		auth.AuthenticationMethodPassword, auth.AssuranceLevelSingleFactor,
	)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.CreateAuthenticatedSession(
		t.Context(), "status-target", "Second target browser",
		auth.AuthenticationMethodPassword, auth.AssuranceLevelSingleFactor,
	)
	if err != nil {
		t.Fatal(err)
	}
	path := adminUserStatusPath("status-target")
	pageRequest := httptest.NewRequest(http.MethodGet, path, nil)
	pageRequest.AddCookie(sessionCookie)
	page := httptest.NewRecorder()
	stack.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK {
		t.Fatalf("administrator users page = %d %q", page.Code, page.Body.String())
	}
	for _, want := range []string{
		"Disable status-target?", `action="` + path + `"`, `name="status" value="disabled"`,
		"signed out everywhere immediately", "Their mail, accounts, credentials, and settings remain stored",
	} {
		if !strings.Contains(page.Body.String(), want) {
			t.Fatalf("administrator disable control missing %q: %q", want, page.Body.String())
		}
	}
	withoutCSRF := postSecuritySettings(t, stack, path, url.Values{"status": {"disabled"}}, sessionCookie)
	if withoutCSRF.Code != http.StatusForbidden {
		t.Fatalf("disable user without CSRF = %d %q", withoutCSRF.Code, withoutCSRF.Body.String())
	}
	disabled := postSecuritySettings(t, stack, path, url.Values{
		"status":               {"disabled"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page.Body.String(), path)},
	}, sessionCookie)
	if disabled.Code != http.StatusSeeOther || disabled.Header().Get("Location") != "/admin/users" {
		t.Fatalf("disable user = %d location:%q body:%q", disabled.Code, disabled.Header().Get("Location"), disabled.Body.String())
	}
	if message := adminFlashMessage(t, disabled); !strings.Contains(message, "2 active sessions revoked") {
		t.Fatalf("disable user notice = %q", message)
	}
	for _, session := range []*auth.Session{first, second} {
		if stored, err := manager.GetSessionByToken(t.Context(), session.Token); err != nil || stored != nil {
			t.Fatalf("disabled session %q = %#v, %v", session.ID, stored, err)
		}
	}
	var status string
	var authVersion, passwords, disabledEvents int
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT status, auth_version FROM users WHERE id = 'status-target'`,
	).Scan(&status, &authVersion); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM password_credentials WHERE user_id = 'status-target'`).Scan(&passwords); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM auth_events WHERE event_type = ? AND subject_user_id = 'status-target'`, auth.AuthEventUserDisabled).Scan(&disabledEvents); err != nil {
		t.Fatal(err)
	}
	if status != string(auth.UserStatusDisabled) || authVersion != 2 || passwords != 1 || disabledEvents != 1 {
		t.Fatalf("disabled user state = status:%q version:%d passwords:%d events:%d", status, authVersion, passwords, disabledEvents)
	}

	enablePage := adminUserActionDialog(t, stack, sessionCookie, path)
	for _, want := range []string{
		"Enable status-target?", `name="status" value="active"`,
		"revoked sessions stay revoked and the user must sign in again",
	} {
		if !strings.Contains(enablePage, want) {
			t.Fatalf("administrator enable dialog missing %q: %q", want, enablePage)
		}
	}
	enabled := postSecuritySettings(t, stack, path, url.Values{
		"status":               {"active"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, enablePage, path)},
	}, sessionCookie)
	if enabled.Code != http.StatusSeeOther || enabled.Header().Get("Location") != "/admin/users" {
		t.Fatalf("enable user = %d location:%q body:%q", enabled.Code, enabled.Header().Get("Location"), enabled.Body.String())
	}
	var activeSessions, enabledEvents int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT status FROM users WHERE id = 'status-target'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM sessions WHERE user_id = 'status-target' AND revoked_at IS NULL`).Scan(&activeSessions); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM auth_events WHERE event_type = ? AND subject_user_id = 'status-target'`, auth.AuthEventUserEnabled).Scan(&enabledEvents); err != nil {
		t.Fatal(err)
	}
	if status != string(auth.UserStatusActive) || activeSessions != 0 || enabledEvents != 1 {
		t.Fatalf("enabled user state = status:%q activeSessions:%d events:%d", status, activeSessions, enabledEvents)
	}
}

func TestAdministratorCanIssueAndRedeemWebmailUserCredentialReset(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name, status, auth_version,
			mfa_required, password_reset_requested_at, user_type, is_admin, created_at, updated_at
		) VALUES ('reset-target', 'reset-target', 'reset-target', 'Reset Target',
			'active', 1, 0, ?, 'webmail', 0, ?, ?);
		INSERT INTO password_credentials (user_id, password_hash)
		VALUES ('reset-target', 'preserved-password-hash');
		INSERT INTO totp_credentials (
			id, user_id, encrypted_seed, key_version, algorithm, digits,
			period, issuer, enabled, created_at
		) VALUES ('reset-target-totp', 'reset-target', x'01', 1, 'SHA1', 6, 30, 'Gofer', 1, ?)`,
		now, now, now, now,
	); err != nil {
		t.Fatal(err)
	}
	targetSession, err := manager.CreateAuthenticatedSession(
		t.Context(), "reset-target", "Existing target browser",
		auth.AuthenticationMethodPassword, auth.AssuranceLevelMultiFactor,
	)
	if err != nil {
		t.Fatal(err)
	}

	path := adminUserCredentialResetPath("reset-target")
	pageRequest := httptest.NewRequest(http.MethodGet, path, nil)
	pageRequest.AddCookie(sessionCookie)
	page := httptest.NewRecorder()
	stack.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK {
		t.Fatalf("administrator users page = %d %q", page.Code, page.Body.String())
	}
	for _, want := range []string{
		"Password reset requested", "Generate reset token", "Issue a reset token for reset-target?",
		`action="` + path + `"`, "Generate reset token",
		"does not change how they sign in or sign them out yet",
	} {
		if !strings.Contains(page.Body.String(), want) {
			t.Fatalf("administrator credential-reset control missing %q: %q", want, page.Body.String())
		}
	}
	withoutCSRF := postSecuritySettings(t, stack, path, url.Values{}, sessionCookie)
	if withoutCSRF.Code != http.StatusForbidden {
		t.Fatalf("credential reset without CSRF = %d %q", withoutCSRF.Code, withoutCSRF.Body.String())
	}
	var stillRequested int
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT password_reset_requested_at IS NOT NULL FROM users WHERE id = 'reset-target'`,
	).Scan(&stillRequested); err != nil || stillRequested != 1 {
		t.Fatalf("credential reset request after rejected issuance = %d, %v", stillRequested, err)
	}
	issued := postAdminResult(t, stack, path, url.Values{
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page.Body.String(), path)},
	}, sessionCookie)
	if issued.Code != http.StatusOK {
		t.Fatalf("issue credential reset = %d %q", issued.Code, issued.Body.String())
	}
	match := administratorCredentialResetTokenPattern.FindStringSubmatch(issued.Body.String())
	if len(match) != 2 {
		t.Fatalf("credential-reset result omitted one-time token: %q", issued.Body.String())
	}
	rawToken := match[1]
	for _, want := range []string{
		"Reset token created", "Reset token ready for reset-target",
		"Gofer stores only a hash of the token", "https://gofer.example/account/redeem",
		"Successful redemption signs the user out everywhere, keeps their authenticator app (TOTP)",
	} {
		if !strings.Contains(issued.Body.String(), want) {
			t.Fatalf("credential-reset result missing %q: %q", want, issued.Body.String())
		}
	}
	if strings.Contains(issued.Body.String(), "/account/redeem?token=") || strings.Contains(issued.Header().Get("Location"), rawToken) {
		t.Fatalf("credential-reset token leaked into URL or redirect: headers:%#v body:%q", issued.Header(), issued.Body.String())
	}
	digest := sha256.Sum256([]byte(rawToken))
	var storedHash, purpose, createdBy, passwordHash string
	var activeSessions, totpFactors, requestCleared int
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT token_hash, purpose, COALESCE(created_by, '')
		FROM user_enrollment_tokens
		WHERE user_id = 'reset-target' AND used_at IS NULL AND revoked_at IS NULL`,
	).Scan(&storedHash, &purpose, &createdBy); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT password_hash FROM password_credentials WHERE user_id = 'reset-target'`).Scan(&passwordHash); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM sessions WHERE user_id = 'reset-target' AND revoked_at IS NULL`).Scan(&activeSessions); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM totp_credentials WHERE user_id = 'reset-target' AND enabled = 1`).Scan(&totpFactors); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT password_reset_requested_at IS NULL FROM users WHERE id = 'reset-target'`).Scan(&requestCleared); err != nil {
		t.Fatal(err)
	}
	if requestCleared != 1 {
		t.Fatal("credential reset issuance did not clear the pending request")
	}
	if storedHash != hex.EncodeToString(digest[:]) || storedHash == rawToken ||
		purpose != string(auth.EnrollmentTokenPurposeCredentialReset) || createdBy == "" ||
		passwordHash != "preserved-password-hash" || activeSessions != 1 || totpFactors != 1 {
		t.Fatalf("issued credential-reset state = hash:%q purpose:%q createdBy:%q password:%q sessions:%d totp:%d",
			storedHash, purpose, createdBy, passwordHash, activeSessions, totpFactors)
	}

	refreshedRequest := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	refreshedRequest.AddCookie(sessionCookie)
	refreshed := httptest.NewRecorder()
	stack.ServeHTTP(refreshed, refreshedRequest)
	if refreshed.Code != http.StatusOK || strings.Contains(refreshed.Body.String(), rawToken) {
		t.Fatalf("refreshed administrator page retained reset token = %d %q", refreshed.Code, refreshed.Body.String())
	}

	newPassword := "a private replacement password"
	redeemed := postPasswordToken(stack, credentialRedemptionPath, rawToken, newPassword, newPassword)
	if redeemed.Code != http.StatusSeeOther || redeemed.Header().Get("Location") != credentialRedemptionCompletePath {
		t.Fatalf("redeem administrator reset token = %d location:%q body:%q", redeemed.Code, redeemed.Header().Get("Location"), redeemed.Body.String())
	}
	if stored, err := manager.GetSessionByToken(t.Context(), targetSession.Token); err != nil || stored != nil {
		t.Fatalf("target session after reset redemption = %#v, %v", stored, err)
	}
	var status string
	var authVersion int64
	if err := db.Read().QueryRowContext(t.Context(), `SELECT status, auth_version FROM users WHERE id = 'reset-target'`).Scan(&status, &authVersion); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT password_hash FROM password_credentials WHERE user_id = 'reset-target'`).Scan(&passwordHash); err != nil {
		t.Fatal(err)
	}
	matches, _, err := auth.VerifyPassword(passwordHash, newPassword)
	if err != nil || !matches || status != string(auth.UserStatusActive) || authVersion != 2 {
		t.Fatalf("redeemed credential-reset state = passwordMatches:%t status:%q version:%d err:%v", matches, status, authVersion, err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM totp_credentials WHERE user_id = 'reset-target' AND enabled = 1`).Scan(&totpFactors); err != nil || totpFactors != 1 {
		t.Fatalf("preserved reset target TOTP factors = %d, %v", totpFactors, err)
	}
	replay := postPasswordToken(stack, credentialRedemptionPath, rawToken, newPassword, newPassword)
	if replay.Code != http.StatusBadRequest {
		t.Fatalf("credential-reset token replay = %d %q", replay.Code, replay.Body.String())
	}
}

func TestAdministratorCanCreateAndRedeemSingleUseUserInvitation(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)

	pageRequest := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	pageRequest.AddCookie(sessionCookie)
	page := httptest.NewRecorder()
	stack.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK {
		t.Fatalf("administrator users page = %d %q", page.Code, page.Body.String())
	}
	for _, want := range []string{
		"Invite user", `action="/admin/users/invitations"`, `name="name"`,
		`name="username"`, "does not create, connect, or authorize a mailbox",
	} {
		if !strings.Contains(page.Body.String(), want) {
			t.Fatalf("administrator invitation form missing %q: %q", want, page.Body.String())
		}
	}

	invitationForm := url.Values{
		"name":     {"Invited Person"},
		"username": {"invited.person"},
	}
	withoutCSRF := postSecuritySettings(t, stack, adminUserInvitationPath, invitationForm, sessionCookie)
	if withoutCSRF.Code != http.StatusForbidden {
		t.Fatalf("invitation without CSRF = %d %q", withoutCSRF.Code, withoutCSRF.Body.String())
	}
	var before int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM users WHERE username_normalized = 'invited.person'`).Scan(&before); err != nil || before != 0 {
		t.Fatalf("user after rejected invitation = %d, %v", before, err)
	}

	invitationForm.Set(auth.CSRFFormFieldName, csrfProofFromForm(t, page.Body.String(), adminUserInvitationPath))
	created := postAdminResult(t, stack, adminUserInvitationPath, invitationForm, sessionCookie)
	if created.Code != http.StatusOK {
		t.Fatalf("created invitation = %d %q", created.Code, created.Body.String())
	}
	if created.Header().Get("Location") != "" || created.Header().Get("Cache-Control") != "no-store" ||
		created.Header().Get("Referrer-Policy") != "no-referrer" || created.Header().Get("X-Robots-Tag") != "noindex, nofollow" {
		t.Fatalf("created invitation headers = %#v", created.Header())
	}
	html := created.Body.String()
	match := administratorInvitationTokenPattern.FindStringSubmatch(html)
	if len(match) != 2 {
		t.Fatalf("created invitation omitted one-time token: %q", html)
	}
	rawToken := match[1]
	for _, want := range []string{
		"Invitation created", "invited.person is pending enrollment",
		"https://gofer.example/account/enroll", "Copy invitation details",
		"token is deliberately not placed in the URL", "1 user",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("created invitation missing %q: %q", want, html)
		}
	}
	if strings.Contains(html, "/account/enroll?token=") || strings.Contains(html, sessionCookie.Value) {
		t.Fatal("created invitation exposed its token in a URL or exposed the session bearer")
	}

	var userID, username, name, status string
	var isAdmin, mfaRequired int
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT id, username, name, status, is_admin, mfa_required
		FROM users WHERE username_normalized = 'invited.person'`,
	).Scan(&userID, &username, &name, &status, &isAdmin, &mfaRequired); err != nil {
		t.Fatal(err)
	}
	if username != "invited.person" || name != "Invited Person" ||
		status != string(auth.UserStatusPending) || isAdmin != 0 || mfaRequired != 0 {
		t.Fatalf("created invited user = id:%q username:%q name:%q status:%q admin:%d mfa:%d",
			userID, username, name, status, isAdmin, mfaRequired)
	}
	var storedHash string
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT token_hash FROM user_enrollment_tokens
		WHERE user_id = ? AND purpose = 'enrollment' AND used_at IS NULL AND revoked_at IS NULL`, userID,
	).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(rawToken))
	if storedHash != hex.EncodeToString(digest[:]) || storedHash == rawToken {
		t.Fatalf("stored invitation hash = %q", storedHash)
	}
	for _, table := range []string{"accounts", "password_credentials", "webauthn_credentials", "totp_credentials", "recovery_codes", "auth_identities", "sessions"} {
		var count int
		if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM `+table+` WHERE user_id = ?`, userID).Scan(&count); err != nil {
			t.Fatalf("count invited user %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("new invitation unexpectedly created %d %s rows", count, table)
		}
	}

	refreshedRequest := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	refreshedRequest.AddCookie(sessionCookie)
	refreshed := httptest.NewRecorder()
	stack.ServeHTTP(refreshed, refreshedRequest)
	if refreshed.Code != http.StatusOK || strings.Contains(refreshed.Body.String(), rawToken) {
		t.Fatalf("refreshed users page retained one-time token = %d %q", refreshed.Code, refreshed.Body.String())
	}

	password := "a reliable invited account passphrase"
	redeem := httptest.NewRequest(http.MethodPost, invitationEnrollmentPath, strings.NewReader(url.Values{
		"token": {rawToken}, "new_password": {password}, "confirm_password": {password},
	}.Encode()))
	redeem.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	redeemed := httptest.NewRecorder()
	stack.ServeHTTP(redeemed, redeem)
	if redeemed.Code != http.StatusSeeOther || redeemed.Header().Get("Location") != invitationEnrollmentCompletePath {
		t.Fatalf("redeem created invitation = %d %q body=%q", redeemed.Code, redeemed.Header().Get("Location"), redeemed.Body.String())
	}
	var activeStatus string
	var passwords, usedTokens int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT status FROM users WHERE id = ?`, userID).Scan(&activeStatus); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM password_credentials WHERE user_id = ?`, userID).Scan(&passwords); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM user_enrollment_tokens WHERE user_id = ? AND used_at IS NOT NULL`, userID).Scan(&usedTokens); err != nil {
		t.Fatal(err)
	}
	if activeStatus != string(auth.UserStatusActive) || passwords != 1 || usedTokens != 1 {
		t.Fatalf("redeemed invited user = status:%q passwords:%d usedTokens:%d", activeStatus, passwords, usedTokens)
	}
	if replay := postSecuritySettings(t, stack, invitationEnrollmentPath, url.Values{
		"token": {rawToken}, "new_password": {password}, "confirm_password": {password},
	}); replay.Code != http.StatusBadRequest {
		t.Fatalf("replayed invitation = %d %q", replay.Code, replay.Body.String())
	}
}

func TestAdministratorCanRotateAndRevokeInvitationWithoutExposingInternalTargets(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	pageRequest := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	pageRequest.AddCookie(sessionCookie)
	page := httptest.NewRecorder()
	stack.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK {
		t.Fatalf("administrator users page = %d %q", page.Code, page.Body.String())
	}
	createForm := url.Values{
		"name": {"Lifecycle Person"}, "username": {"lifecycle.person"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page.Body.String(), adminUserInvitationPath)},
	}
	created := postAdminResult(t, stack, adminUserInvitationPath, createForm, sessionCookie)
	if created.Code != http.StatusOK {
		t.Fatalf("create lifecycle invitation = %d %q", created.Code, created.Body.String())
	}
	originalMatch := administratorInvitationTokenPattern.FindStringSubmatch(created.Body.String())
	rotateMatch := administratorInvitationRotateActionPattern.FindStringSubmatch(created.Body.String())
	revokeMatch := administratorInvitationRevokeActionPattern.FindStringSubmatch(created.Body.String())
	if len(originalMatch) != 2 || len(rotateMatch) != 2 || len(revokeMatch) != 2 {
		t.Fatalf("created invitation lifecycle controls missing: %q", created.Body.String())
	}
	originalToken := originalMatch[1]
	rotatePath := rotateMatch[1]
	var userID, originalTokenID, originalHash string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT id FROM users WHERE username_normalized = 'lifecycle.person'`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT id, token_hash FROM user_enrollment_tokens
		WHERE user_id = ? AND used_at IS NULL AND revoked_at IS NULL`, userID,
	).Scan(&originalTokenID, &originalHash); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{userID, originalTokenID, originalHash, originalToken} {
		if strings.Contains(rotatePath, forbidden) || strings.Contains(revokeMatch[1], forbidden) {
			t.Fatalf("invitation action path exposed internal target %q", forbidden)
		}
	}
	withoutCSRF := postSecuritySettings(t, stack, rotatePath, url.Values{}, sessionCookie)
	if withoutCSRF.Code != http.StatusForbidden {
		t.Fatalf("invitation rotation without CSRF = %d %q", withoutCSRF.Code, withoutCSRF.Body.String())
	}
	rotateForm := url.Values{
		auth.CSRFFormFieldName: {csrfProofFromForm(t, adminUserActionDialog(t, stack, sessionCookie, rotatePath), rotatePath)},
	}
	// The new invitation shows once, on the page the redirect leads to;
	// reloading that page, or sending the change again, doesn't repeat it.
	rotated := postAdminResult(t, stack, rotatePath, rotateForm, sessionCookie)
	if rotated.Code != http.StatusOK {
		t.Fatalf("rotate invitation = %d %q", rotated.Code, rotated.Body.String())
	}
	rotatedHTML := rotated.Body.String()
	replacementMatch := administratorInvitationTokenPattern.FindStringSubmatch(rotatedHTML)
	if len(replacementMatch) != 2 || replacementMatch[1] == originalToken ||
		!strings.Contains(rotatedHTML, "Invitation rotated") ||
		!strings.Contains(rotatedHTML, "New invitation ready for lifecycle.person") {
		t.Fatalf("rotated invitation result = %q", rotatedHTML)
	}
	if reloaded := getSecuritySettingsPath(t, stack, adminUsersPath, sessionCookie); strings.Contains(reloaded.Body.String(), "Invitation rotated") {
		t.Fatalf("reloaded list shows the invitation again: %q", reloaded.Body.String())
	}
	replacementToken := replacementMatch[1]
	var originalRevoked int
	var activeTokens int
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT revoked_at IS NOT NULL FROM user_enrollment_tokens WHERE id = ?`, originalTokenID,
	).Scan(&originalRevoked); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT COUNT(*) FROM user_enrollment_tokens
		WHERE user_id = ? AND used_at IS NULL AND revoked_at IS NULL AND expires_at > CURRENT_TIMESTAMP`, userID,
	).Scan(&activeTokens); err != nil {
		t.Fatal(err)
	}
	if originalRevoked != 1 || activeTokens != 1 {
		t.Fatalf("rotated invitation database state = original revoked:%d active:%d", originalRevoked, activeTokens)
	}

	refreshRequest := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	refreshRequest.AddCookie(sessionCookie)
	refreshed := httptest.NewRecorder()
	stack.ServeHTTP(refreshed, refreshRequest)
	if refreshed.Code != http.StatusOK || strings.Contains(refreshed.Body.String(), replacementToken) {
		t.Fatalf("refreshed invitation page retained replacement token = %d %q", refreshed.Code, refreshed.Body.String())
	}
	revokeMatch = administratorInvitationRevokeActionPattern.FindStringSubmatch(refreshed.Body.String())
	if len(revokeMatch) != 2 {
		t.Fatalf("refreshed invitation page omitted revoke action: %q", refreshed.Body.String())
	}
	revokePath := revokeMatch[1]
	revokeForm := url.Values{
		auth.CSRFFormFieldName: {csrfProofFromForm(t, adminUserActionDialog(t, stack, sessionCookie, revokePath), revokePath)},
	}
	revoked := postSecuritySettings(t, stack, revokePath, revokeForm, sessionCookie)
	if revoked.Code != http.StatusSeeOther || revoked.Header().Get("Location") != "/admin/users" ||
		revoked.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("revoke invitation = %d location:%q headers:%#v body:%q",
			revoked.Code, revoked.Header().Get("Location"), revoked.Header(), revoked.Body.String())
	}
	if flash, ok := adminFlashOf(t, revoked); !ok || flash.Variant != views.AdminToastSuccess || flash.Message != "Invitation revoked." {
		t.Fatalf("revoke invitation result = %+v %v", flash, ok)
	}
	resultRequest := httptest.NewRequest(http.MethodGet, revoked.Header().Get("Location"), nil)
	resultRequest.AddCookie(sessionCookie)
	for _, cookie := range revoked.Result().Cookies() {
		resultRequest.AddCookie(cookie)
	}
	result := httptest.NewRecorder()
	stack.ServeHTTP(result, resultRequest)
	if toasts := pageToasts(t, result.Body.String()); len(toasts) != 1 || toasts[0].Message != "Invitation revoked." {
		t.Fatalf("revoked invitation page toasts = %+v", toasts)
	}
	if result.Code != http.StatusOK ||
		!strings.Contains(result.Body.String(), "Revoked") || !strings.Contains(result.Body.String(), "Issue invitation") ||
		strings.Contains(result.Body.String(), replacementToken) {
		t.Fatalf("revoked invitation page = %d %q", result.Code, result.Body.String())
	}
	password := "a reliable lifecycle account passphrase"
	for _, token := range []string{originalToken, replacementToken} {
		redeem := httptest.NewRequest(http.MethodPost, invitationEnrollmentPath, strings.NewReader(url.Values{
			"token": {token}, "new_password": {password}, "confirm_password": {password},
		}.Encode()))
		redeem.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		recorder := httptest.NewRecorder()
		stack.ServeHTTP(recorder, redeem)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("revoked invitation token %q redemption = %d %q", token, recorder.Code, recorder.Body.String())
		}
	}
}

func TestAdministratorUserInvitationRequiresRecentStrongVerification(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	currentSession, err := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	if err != nil || currentSession == nil {
		t.Fatalf("load administrator session = %#v, %v", currentSession, err)
	}
	now := time.Now().UTC()
	if _, err := db.Write().ExecContext(t.Context(), `
		INSERT INTO users (
			id, username, username_normalized, name, status, user_type, is_admin, created_at, updated_at
		) VALUES ('stale-status-target', 'stale-status-target', 'stale-status-target',
			'Stale Status Target', 'active', 'webmail', 0, ?, ?)`, now, now,
	); err != nil {
		t.Fatal(err)
	}
	// Dialogs opened while the session was fresh, then submitted after it
	// went stale.
	statusPath := adminUserStatusPath("stale-status-target")
	statusDialog := adminUserActionDialog(t, stack, sessionCookie, statusPath)
	resetPath := adminUserCredentialResetPath("stale-status-target")
	resetDialog := adminUserActionDialog(t, stack, sessionCookie, resetPath)
	if _, err := db.Write().ExecContext(t.Context(), `UPDATE sessions SET step_up_at = ? WHERE id = ?`,
		time.Now().UTC().Add(-11*time.Minute), currentSession.ID); err != nil {
		t.Fatal(err)
	}

	pageRequest := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	pageRequest.AddCookie(sessionCookie)
	page := httptest.NewRecorder()
	stack.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `data-admin-security-verification`) ||
		!strings.Contains(page.Body.String(), `action="/settings/security/step-up"`) ||
		!strings.Contains(page.Body.String(), `data-step-up`) {
		t.Fatalf("stale administrator users page = %d %q", page.Code, page.Body.String())
	}
	form := url.Values{
		"name": {"Blocked Person"}, "username": {"blocked.person"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page.Body.String(), adminUserInvitationPath)},
	}
	blocked := postSecuritySettings(t, stack, adminUserInvitationPath, form, sessionCookie)
	if blocked.Code != http.StatusForbidden || !strings.Contains(blocked.Body.String(), "Verify this administrator session") ||
		!strings.Contains(blocked.Body.String(), `id="admin-security-verification-dialog" role="dialog" tabindex="-1" data-base-ui-focusable data-slot="dialog-content" data-templ-default-open`) {
		t.Fatalf("stale administrator invitation = %d %q", blocked.Code, blocked.Body.String())
	}
	var users, tokens int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM users WHERE username_normalized = 'blocked.person'`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM user_enrollment_tokens WHERE created_by = ?`, currentSession.UserID).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if users != 0 || tokens != 0 {
		t.Fatalf("stale administrator invitation mutated state = users:%d tokens:%d", users, tokens)
	}
	statusBlocked := postSecuritySettings(t, stack, statusPath, url.Values{
		"status":               {"disabled"},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, statusDialog, statusPath)},
	}, sessionCookie)
	if statusBlocked.Code != http.StatusForbidden || !strings.Contains(statusBlocked.Body.String(), "Verify this administrator session") ||
		!strings.Contains(statusBlocked.Body.String(), `name="return_to" value="`+statusPath+`"`) {
		t.Fatalf("stale administrator status change = %d %q", statusBlocked.Code, statusBlocked.Body.String())
	}
	var status string
	var statusEvents int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT status FROM users WHERE id = 'stale-status-target'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT COUNT(*) FROM auth_events
		WHERE subject_user_id = 'stale-status-target' AND event_type IN ('user_disabled', 'user_enabled')`,
	).Scan(&statusEvents); err != nil {
		t.Fatal(err)
	}
	if status != string(auth.UserStatusActive) || statusEvents != 0 {
		t.Fatalf("stale status mutation = status:%q events:%d", status, statusEvents)
	}
	resetBlocked := postSecuritySettings(t, stack, resetPath, url.Values{
		auth.CSRFFormFieldName: {csrfProofFromForm(t, resetDialog, resetPath)},
	}, sessionCookie)
	if resetBlocked.Code != http.StatusForbidden || !strings.Contains(resetBlocked.Body.String(), "Verify this administrator session") {
		t.Fatalf("stale administrator credential reset = %d %q", resetBlocked.Code, resetBlocked.Body.String())
	}
	var resetTokens int
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT COUNT(*) FROM user_enrollment_tokens
		WHERE user_id = 'stale-status-target' AND purpose = 'credential_reset'`,
	).Scan(&resetTokens); err != nil {
		t.Fatal(err)
	}
	if resetTokens != 0 {
		t.Fatalf("stale administrator credential reset created %d tokens", resetTokens)
	}
}

func TestAdministratorUserInvitationReturnsSafeFieldErrorsWithoutMutation(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	currentSession, err := manager.GetSessionByToken(t.Context(), sessionCookie.Value)
	if err != nil || currentSession == nil {
		t.Fatalf("load administrator session = %#v, %v", currentSession, err)
	}
	currentUser, err := manager.GetUserByID(t.Context(), currentSession.UserID)
	if err != nil || currentUser == nil {
		t.Fatalf("load administrator user = %#v, %v", currentUser, err)
	}

	pageRequest := httptest.NewRequest(http.MethodGet, "/admin/users", nil)
	pageRequest.AddCookie(sessionCookie)
	page := httptest.NewRecorder()
	stack.ServeHTTP(page, pageRequest)
	if page.Code != http.StatusOK {
		t.Fatalf("administrator users page = %d %q", page.Code, page.Body.String())
	}
	form := url.Values{
		"name": {`<Conflicting Person>`}, "username": {currentUser.Username},
		auth.CSRFFormFieldName: {csrfProofFromForm(t, page.Body.String(), adminUserInvitationPath)},
	}
	rejected := postSecuritySettings(t, stack, adminUserInvitationPath, form, sessionCookie)
	if rejected.Code != http.StatusBadRequest {
		t.Fatalf("colliding invitation = %d %q", rejected.Code, rejected.Body.String())
	}
	html := rejected.Body.String()
	for _, want := range []string{
		"Correct the highlighted invitation details.",
		"That username is already used by another Gofer user.",
		`value="&lt;Conflicting Person&gt;"`, `data-templ-default-open`, `aria-invalid="true"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("colliding invitation response missing %q: %q", want, html)
		}
	}
	if strings.Contains(html, sessionCookie.Value) {
		t.Fatal("colliding invitation response exposed the session bearer")
	}
	var users, tokens int
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM users`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if err := db.Read().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM user_enrollment_tokens`).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if users != 1 || tokens != 0 {
		t.Fatalf("colliding invitation mutated state = users:%d tokens:%d", users, tokens)
	}
}

// The Users page lists people a page at a time, narrowed and ordered as
// its address says; a person's dialogs work wherever they are in the list.
func TestAdminUsersPageSearchesFiltersAndPages(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	now := time.Now().UTC()
	for i := 0; i < 60; i++ {
		status := "active"
		if i%10 == 0 {
			status = "pending"
		}
		id := fmt.Sprintf("sample-%02d", i)
		if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO users (id, username, username_normalized, name, status, auth_version, user_type, is_admin, created_at, updated_at)
			VALUES (?, ?, ?, '', ?, 1, 'webmail', 0, ?, ?)`, id, id, id, status, now, now); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string) string {
		t.Helper()
		response := getSecuritySettingsPath(t, stack, path, sessionCookie)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %q", path, response.Code, response.Body.String())
		}
		return response.Body.String()
	}

	first := get("/admin/users")
	if !strings.Contains(first, "1–50 of 60") || !strings.Contains(first, `href="/admin/users?page=2"`) || strings.Contains(first, ">sample-59<") ||
		!strings.Contains(first, `data-admin-users-filters`) || !strings.Contains(first, `id="admin-users-results"`) {
		t.Fatalf("first page = %q", first)
	}
	second := get("/admin/users?page=2")
	if !strings.Contains(second, "51–60 of 60") || !strings.Contains(second, ">sample-59<") || !strings.Contains(second, `href="/admin/users"`) {
		t.Fatalf("second page = %q", second)
	}
	if past := get("/admin/users?page=9"); !strings.Contains(past, "51–60 of 60") {
		t.Fatal("a page past the end didn't show the last one")
	}
	narrowed := get("/admin/users?q=SAMPLE-1&status=pending")
	if !strings.Contains(narrowed, ">sample-10<") || strings.Contains(narrowed, ">sample-11<") || !strings.Contains(narrowed, "1–1 of 1") ||
		!strings.Contains(narrowed, `value="SAMPLE-1"`) {
		t.Fatalf("narrowed page = %q", narrowed)
	}
	if none := get("/admin/users?q=nobody-here"); !strings.Contains(none, "No one matches.") || !strings.Contains(none, "Clear the search and filters") {
		t.Fatalf("no match = %q", none)
	}
	if junk := get("/admin/users?status=everyone&attention=all&sort=random&page=-3"); !strings.Contains(junk, "1–50 of 60") {
		t.Fatal("unknown values weren't ignored")
	}
	if newest := get("/admin/users?sort=newest&attention=mfa_setup"); !strings.Contains(newest, "No one matches.") {
		t.Fatal("a needs-attention filter showed people who don't need it")
	}

	// sample-59 is on the second page; its dialog doesn't care.
	request := httptest.NewRequest(http.MethodGet, "/admin/users/sample-59/status", nil)
	request.AddCookie(sessionCookie)
	request.Header.Set("HX-Request", "true")
	dialog := httptest.NewRecorder()
	stack.ServeHTTP(dialog, request)
	if dialog.Code != http.StatusOK || !strings.Contains(dialog.Body.String(), "sample-59") || !strings.Contains(dialog.Body.String(), `action="/admin/users/sample-59/status"`) {
		t.Fatalf("dialog for someone on page two = %d %q", dialog.Code, dialog.Body.String())
	}
	full := get("/admin/users/sample-59/status")
	if !strings.Contains(full, `action="/admin/users/sample-59/status"`) {
		t.Fatal("the dialog's address doesn't open it with the page")
	}
}

// A change made from a narrowed list returns to that list; an address that
// isn't the Users page's own is ignored.
func TestAdminUserChangeReturnsToItsList(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	now := time.Now().UTC()
	for _, id := range []string{"kept-alpha", "kept-bravo"} {
		if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO users (id, username, username_normalized, name, status, auth_version, user_type, is_admin, created_at, updated_at)
			VALUES (?, ?, ?, '', 'active', 1, 'webmail', 0, ?, ?)`, id, id, id, now, now); err != nil {
			t.Fatal(err)
		}
	}
	list := getSecuritySettingsPath(t, stack, "/admin/users?q=kept&sort=newest", sessionCookie).Body.String()
	if !strings.Contains(list, `/admin/users/kept-alpha/status?list=`+url.QueryEscape("/admin/users?q=kept&amp;sort=newest")) &&
		!strings.Contains(list, `/admin/users/kept-alpha/status?list=`+url.QueryEscape("/admin/users?q=kept&sort=newest")) {
		t.Fatalf("the menu doesn't say which list it's in: %q", list)
	}
	path := "/admin/users/kept-alpha/status"
	dialog := getSecuritySettingsPath(t, stack, path+"?list="+url.QueryEscape("/admin/users?q=kept&sort=newest"), sessionCookie).Body.String()
	if !strings.Contains(dialog, `name="list" value="/admin/users?q=kept&amp;sort=newest"`) {
		t.Fatalf("the dialog doesn't carry its list: %q", dialog)
	}
	for _, test := range []struct{ list, want string }{
		{"/admin/users?q=kept&sort=newest", "/admin/users?q=kept&sort=newest"},
		{"https://elsewhere.example/admin/users", "/admin/users"},
		{"/admin/overview", "/admin/users"},
	} {
		status := "disabled"
		if test.want != "/admin/users?q=kept&sort=newest" {
			status = "active"
		}
		response := postSecuritySettings(t, stack, path, url.Values{
			"status": {status}, "list": {test.list}, auth.CSRFFormFieldName: {csrfProofFromForm(t, dialog, path)},
		}, sessionCookie)
		if response.Code != http.StatusSeeOther || response.Header().Get("Location") != test.want {
			t.Errorf("list %q: %d %q, want %q", test.list, response.Code, response.Header().Get("Location"), test.want)
		}
	}
}
