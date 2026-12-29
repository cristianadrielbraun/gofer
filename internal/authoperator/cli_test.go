package authoperator

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/runtimeguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func createOperatorTestDatabase(t *testing.T) string {
	t.Helper()
	databasePath := filepath.Join(t.TempDir(), "gofer.db")
	db, err := storage.New(databasePath)
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	ownerID := "owner\x1b[31m"
	if _, err := db.Write().Exec(`
		INSERT INTO users (
			id, username, username_normalized, name,
			status, auth_version, is_admin, user_type
		) VALUES
			(?, 'Owner', 'owner', 'Owner', 'active', 3, 1, 'management'),
			('disabled-user', 'disabled-user', 'disabled-user', 'Disabled', 'disabled', 2, 0, 'webmail')`,
		ownerID,
	); err != nil {
		db.Close()
		t.Fatalf("insert operator users: %v", err)
	}
	// A service account is an administrator nobody signs in as, so it
	// isn't counted among the active administrators.
	for _, statement := range []string{
		`INSERT INTO users (id, username, username_normalized, status, auth_version, is_admin, user_type) VALUES ('hr-sync', 'hr-sync', 'hr-sync', 'active', 1, 1, 'management')`,
		`INSERT INTO service_accounts (user_id, created_at) VALUES ('hr-sync', CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			db.Close()
			t.Fatalf("insert service account: %v", err)
		}
	}
	if _, err := db.Write().Exec(`
		INSERT INTO auth_system_state (id, initialized, owner_user_id, initialized_at, cutover_version)
		VALUES (1, 1, ?, CURRENT_TIMESTAMP, 1)`, ownerID); err != nil {
		db.Close()
		t.Fatalf("insert auth system state: %v", err)
	}
	if _, err := db.Write().Exec(`
		INSERT INTO password_credentials (user_id, password_hash)
		VALUES (?, 'do-not-print-password-hash')`, ownerID); err != nil {
		db.Close()
		t.Fatalf("insert password fixture: %v", err)
	}
	if _, err := db.Write().Exec(`
		INSERT INTO user_enrollment_tokens (
			id, user_id, token_hash, purpose, expires_at
		) VALUES ('private-token-id', 'disabled-user', 'do-not-print-token-hash',
		          'credential_reset', datetime('now', '+1 hour'))`); err != nil {
		db.Close()
		t.Fatalf("insert token fixture: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close operator test database: %v", err)
	}
	return databasePath
}

func TestStatusReportsInitializationAndActiveAdministratorsWithoutSecretsOrWrites(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)
	before, err := os.ReadFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"status"}, databasePath, &stdout, &stderr); code != 0 {
		t.Fatalf("Run(status) code = %d stderr=%q", code, stderr.String())
	}
	expected := fmt.Sprintf("schema_version: %d\n", storage.CurrentSchemaVersion) +
		"authentication_initialized: true\n" +
		"owner_user_id: \"owner\\x1b[31m\"\n" +
		"setup_token_configured: false\n" +
		"setup_token_expires_at: -\n" +
		"setup_token_attempts: 0\n" +
		"active_administrators: 1\n"
	if stdout.String() != expected || stderr.Len() != 0 {
		t.Fatalf("status output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "do-not-print") || strings.ContainsRune(stdout.String(), '\x1b') {
		t.Fatal("status output exposed a secret or unescaped terminal control")
	}
	after, err := os.ReadFile(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(before) != sha256.Sum256(after) {
		t.Fatal("read-only status command changed the database file")
	}
}

func TestUsersListIsDeterministicScopedAndTerminalSafe(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"users", "list"}, databasePath, &stdout, &stderr); code != 0 {
		t.Fatalf("Run(users list) code = %d stderr=%q", code, stderr.String())
	}
	output := stdout.String()
	for _, required := range []string{
		"ID", "USERNAME", "STATUS", "TYPE", "ROLE",
		`"disabled-user"`, "disabled", "webmail", "user",
		`"owner\x1b[31m"`, `"Owner"`, "active", "management", "administrator",
	} {
		if !strings.Contains(output, required) {
			t.Fatalf("users list missing %q: %q", required, output)
		}
	}
	if strings.Index(output, `"disabled-user"`) > strings.Index(output, `"owner\x1b[31m"`) {
		t.Fatalf("users list is not deterministically sorted: %q", output)
	}
	if strings.Contains(output, "do-not-print") || strings.Contains(output, "private-token-id") || strings.ContainsRune(output, '\x1b') || stderr.Len() != 0 {
		t.Fatalf("users list exposed private data or terminal controls: stdout:%q stderr:%q", output, stderr.String())
	}
}

func TestCLIHelpAndUsageDoNotOpenOrCreateDatabase(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "missing", "gofer.db")
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout bool
	}{
		{name: "help", args: []string{"--help"}, wantCode: 0, wantStdout: true},
		{name: "missing command", wantCode: 2},
		{name: "unknown command", args: []string{"recover"}, wantCode: 2},
		{name: "extra argument", args: []string{"status", "extra"}, wantCode: 2},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), test.args, missingPath, &stdout, &stderr); code != test.wantCode {
				t.Fatalf("Run(%v) code = %d, want %d", test.args, code, test.wantCode)
			}
			if test.wantStdout != (stdout.Len() > 0) || !strings.Contains(stdout.String()+stderr.String(), "gofer auth status") {
				t.Fatalf("Run(%v) output = stdout:%q stderr:%q", test.args, stdout.String(), stderr.String())
			}
		})
	}
	if _, err := os.Stat(filepath.Dir(missingPath)); !os.IsNotExist(err) {
		t.Fatalf("help or usage created database directory: %v", err)
	}
}

func TestCLIReportsMissingDatabaseWithoutCreatingIt(t *testing.T) {
	missingDirectory := filepath.Join(t.TempDir(), "missing")
	missingPath := filepath.Join(missingDirectory, "gofer.db")
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"status"}, missingPath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(missing status) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "auth status: open database") {
		t.Fatalf("missing status output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
	if _, err := os.Stat(missingDirectory); !os.IsNotExist(err) {
		t.Fatalf("status created missing database directory: %v", err)
	}
}

func TestRecoverRequiresExactConfirmationBeforeOpeningDatabase(t *testing.T) {
	missingDirectory := filepath.Join(t.TempDir(), "missing")
	databasePath := filepath.Join(missingDirectory, "gofer.db")
	tests := [][]string{
		{"recover", "--user-id", "target", "--confirm", "other"},
		{"recover", "--user-id", "target", "--username", "target"},
		{"recover", "--user-id", "target", "--unknown", "target"},
		{"recover", "--user-id", "target"},
		{"recover", "--user", "target", "--confirm", "target"},
		{"recover", "--username", "target", "--confirm", "Target"},
	}
	for _, args := range tests {
		var stdout, stderr bytes.Buffer
		if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 2 {
			t.Fatalf("Run(%v) code = %d, stderr=%q", args, code, stderr.String())
		}
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "gofer auth recover") {
			t.Fatalf("Run(%v) output = stdout:%q stderr:%q", args, stdout.String(), stderr.String())
		}
	}
	if _, err := os.Stat(missingDirectory); !os.IsNotExist(err) {
		t.Fatalf("invalid recovery created database directory: %v", err)
	}
}

func TestRecoverCommitsResetAndPrintsRawTokenExactlyOnce(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)
	db, err := storage.OpenExisting(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`
		INSERT INTO sessions (
			id, user_id, token_hash, auth_version, authentication_method,
			assurance_level, authenticated_at, last_used_at,
			idle_expires_at, absolute_expires_at, created_at
		) VALUES (
			'disabled-session', 'disabled-user', ?, 2, 'password',
			'single_factor', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP,
			datetime('now', '+1 hour'), datetime('now', '+1 day'), CURRENT_TIMESTAMP
		)`, strings.Repeat("a", 64)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"recover", "--user-id", "disabled-user", "--confirm", "disabled-user"}, databasePath, &stdout, &stderr); code != 0 {
		t.Fatalf("Run(recover) code = %d stderr=%q", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("Run(recover) stderr = %q", stderr.String())
	}
	output := stdout.String()
	for _, required := range []string{
		`user_id: "disabled-user"`, "token_purpose: credential_reset", "revoked_sessions: 1", "replaced_reset_tokens: 1", "reset_token: ",
	} {
		if !strings.Contains(output, required) {
			t.Fatalf("recovery output missing %q: %q", required, output)
		}
	}
	var rawToken string
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "reset_token: ") {
			rawToken = strings.TrimPrefix(line, "reset_token: ")
		}
	}
	if rawToken == "" || strings.Count(output, rawToken) != 1 {
		t.Fatalf("raw reset token was not printed exactly once: %q", output)
	}
	if strings.Contains(output, "do-not-print-token-hash") || strings.Contains(output, "do-not-print-password-hash") {
		t.Fatalf("recovery output exposed stored secret material: %q", output)
	}

	reopened, err := storage.OpenReadOnly(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var status string
	var authVersion int64
	if err := reopened.Read().QueryRow(`SELECT status, auth_version FROM users WHERE id = 'disabled-user'`).Scan(&status, &authVersion); err != nil {
		t.Fatal(err)
	}
	if status != "disabled" || authVersion != 3 {
		t.Fatalf("recovered user state = status:%q version:%d", status, authVersion)
	}
	var storedHash string
	if err := reopened.Read().QueryRow(`
		SELECT token_hash FROM user_enrollment_tokens
		WHERE user_id = 'disabled-user' AND purpose = 'credential_reset' AND revoked_at IS NULL`,
	).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	expectedHash := sha256.Sum256([]byte(rawToken))
	if storedHash != fmt.Sprintf("%x", expectedHash) || storedHash == rawToken {
		t.Fatalf("persisted recovery token hash = %q", storedHash)
	}
	var activeSessions int
	if err := reopened.Read().QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = 'disabled-user' AND revoked_at IS NULL`).Scan(&activeSessions); err != nil || activeSessions != 0 {
		t.Fatalf("active sessions after recovery = %d, %v", activeSessions, err)
	}
}

func TestRecoverRefusesToRunWhileRuntimeLockIsHeld(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)
	lock, err := runtimeguard.Acquire(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"recover", "--user-id", "disabled-user", "--confirm", "disabled-user"}, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(recover while locked) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "stop the server") {
		t.Fatalf("locked recovery output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
	db, err := storage.OpenReadOnly(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var authVersion int64
	if err := db.Read().QueryRow(`SELECT auth_version FROM users WHERE id = 'disabled-user'`).Scan(&authVersion); err != nil || authVersion != 2 {
		t.Fatalf("locked recovery changed auth version = %d, %v", authVersion, err)
	}
}

func TestSessionRevocationRequiresExactConfirmationBeforeOpeningDatabase(t *testing.T) {
	missingDirectory := filepath.Join(t.TempDir(), "missing")
	databasePath := filepath.Join(missingDirectory, "gofer.db")
	tests := [][]string{
		{"sessions", "revoke", "--user-id", "target", "--confirm", "other"},
		{"sessions", "revoke", "--user-id", "target", "--username", "target"},
		{"sessions", "revoke", "--unknown", "target", "--confirm", "target"},
		{"sessions", "revoke", "--user-id", "target"},
	}
	for _, args := range tests {
		var stdout, stderr bytes.Buffer
		if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 2 {
			t.Fatalf("Run(%v) code = %d, stderr=%q", args, code, stderr.String())
		}
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "gofer auth sessions revoke") {
			t.Fatalf("Run(%v) output = stdout:%q stderr:%q", args, stdout.String(), stderr.String())
		}
	}
	if _, err := os.Stat(missingDirectory); !os.IsNotExist(err) {
		t.Fatalf("invalid session revocation created database directory: %v", err)
	}
}

func TestSessionRevocationCommitsExactTargetAndPrintsSecretFreeCount(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)
	db, err := storage.OpenExisting(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`
		INSERT INTO sessions (
			id, user_id, token_hash, auth_version, authentication_method,
			assurance_level, authenticated_at, last_used_at,
			idle_expires_at, absolute_expires_at, created_at
		) VALUES (
			'private-session-id', 'disabled-user', ?, 2, 'password',
			'single_factor', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP,
			datetime('now', '+1 hour'), datetime('now', '+1 day'), CURRENT_TIMESTAMP
		)`, strings.Repeat("b", 64)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	args := []string{"sessions", "revoke", "--user-id", "disabled-user", "--confirm", "disabled-user"}
	if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 0 {
		t.Fatalf("Run(sessions revoke) code = %d stderr=%q", code, stderr.String())
	}
	expected := "user_id: \"disabled-user\"\nrevoked_sessions: 1\nrevoked_ai_access: 0\n"
	if stdout.String() != expected || stderr.Len() != 0 {
		t.Fatalf("session revocation output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
	for _, secret := range []string{"private-session-id", strings.Repeat("b", 64), "private-token-id", "do-not-print-token-hash", "do-not-print-password-hash", "reset_token"} {
		if strings.Contains(stdout.String(), secret) {
			t.Fatalf("session revocation output exposed %q: %q", secret, stdout.String())
		}
	}

	reopened, err := storage.OpenReadOnly(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var status string
	var authVersion int64
	var activeSessions int
	var activeResetTokens int
	if err := reopened.Read().QueryRow(`SELECT status, auth_version FROM users WHERE id = 'disabled-user'`).Scan(&status, &authVersion); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Read().QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = 'disabled-user' AND revoked_at IS NULL`).Scan(&activeSessions); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Read().QueryRow(`
		SELECT COUNT(*) FROM user_enrollment_tokens
		WHERE user_id = 'disabled-user' AND revoked_at IS NULL AND used_at IS NULL`,
	).Scan(&activeResetTokens); err != nil {
		t.Fatal(err)
	}
	if status != "disabled" || authVersion != 2 || activeSessions != 0 || activeResetTokens != 1 {
		t.Fatalf("persisted session revocation = status:%q version:%d sessions:%d resetTokens:%d", status, authVersion, activeSessions, activeResetTokens)
	}
}

func TestSessionRevocationRefusesToRunWhileRuntimeLockIsHeld(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)
	lock, err := runtimeguard.Acquire(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	var stdout, stderr bytes.Buffer
	args := []string{"sessions", "revoke", "--user-id", "disabled-user", "--confirm", "disabled-user"}
	if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(sessions revoke while locked) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "stop the server") {
		t.Fatalf("locked session revocation output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
}

func createUninitializedOperatorTestDatabase(t *testing.T) string {
	t.Helper()
	databasePath := filepath.Join(t.TempDir(), "gofer.db")
	db, err := storage.New(databasePath)
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	if _, err := db.Write().Exec(`
		INSERT INTO auth_system_state (
			id, initialized, setup_token_hash, setup_expires_at, setup_attempts, cutover_version
		) VALUES (1, 0, ?, datetime('now', '-1 minute'), 6, 0)`, strings.Repeat("d", 64)); err != nil {
		db.Close()
		t.Fatalf("insert uninitialized setup state: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close uninitialized operator database: %v", err)
	}
	return databasePath
}

func TestSetupTokenRotationPrintsOneReplacementAndPersistsOnlyItsHash(t *testing.T) {
	databasePath := createUninitializedOperatorTestDatabase(t)
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"setup-token", "rotate"}, databasePath, &stdout, &stderr); code != 0 {
		t.Fatalf("Run(setup-token rotate) code = %d stderr=%q", code, stderr.String())
	}
	if stderr.Len() != 0 || !strings.Contains(stdout.String(), "expires_at: ") || !strings.Contains(stdout.String(), "setup_token: ") {
		t.Fatalf("setup token rotation output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
	var rawToken string
	for _, line := range strings.Split(stdout.String(), "\n") {
		if strings.HasPrefix(line, "setup_token: ") {
			rawToken = strings.TrimPrefix(line, "setup_token: ")
		}
	}
	if rawToken == "" || strings.Count(stdout.String(), rawToken) != 1 {
		t.Fatalf("replacement setup token was not printed exactly once: %q", stdout.String())
	}
	if strings.Contains(stdout.String(), strings.Repeat("d", 64)) {
		t.Fatalf("setup token rotation exposed the replaced hash: %q", stdout.String())
	}

	reopened, err := storage.OpenReadOnly(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var storedHash string
	var attempts int64
	var rotatedAt sql.NullTime
	if err := reopened.Read().QueryRow(`
		SELECT setup_token_hash, setup_attempts, setup_rotated_at
		FROM auth_system_state WHERE id = 1`,
	).Scan(&storedHash, &attempts, &rotatedAt); err != nil {
		t.Fatal(err)
	}
	expectedHash := sha256.Sum256([]byte(rawToken))
	if storedHash != fmt.Sprintf("%x", expectedHash) || storedHash == rawToken || attempts != 0 || !rotatedAt.Valid {
		t.Fatalf("persisted replacement = hash:%q attempts:%d rotated:%#v", storedHash, attempts, rotatedAt)
	}
	var eventType, reason, metadata string
	if err := reopened.Read().QueryRow(`
		SELECT event_type, reason, metadata_json FROM auth_events
		WHERE event_type = 'setup_token_rotated'`,
	).Scan(&eventType, &reason, &metadata); err != nil {
		t.Fatal(err)
	}
	if reason != "local_operator" || strings.Contains(metadata, rawToken) || strings.Contains(metadata, storedHash) {
		t.Fatalf("setup rotation event = type:%q reason:%q metadata:%q", eventType, reason, metadata)
	}

	var statusOut, statusErr bytes.Buffer
	if code := Run(t.Context(), []string{"status"}, databasePath, &statusOut, &statusErr); code != 0 {
		t.Fatalf("Run(status after setup rotation) code = %d stderr=%q", code, statusErr.String())
	}
	if !strings.Contains(statusOut.String(), "authentication_initialized: false\n") ||
		!strings.Contains(statusOut.String(), "setup_token_configured: true\n") ||
		!strings.Contains(statusOut.String(), "setup_token_expires_at: ") ||
		!strings.Contains(statusOut.String(), "setup_token_attempts: 0\n") ||
		strings.Contains(statusOut.String(), rawToken) || strings.Contains(statusOut.String(), storedHash) {
		t.Fatalf("status after setup rotation exposed incorrect metadata: %q", statusOut.String())
	}
}

func TestSetupTokenRotationRejectsInitializedInstanceWithoutOutput(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"setup-token", "rotate"}, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(setup-token rotate initialized) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "authentication setup is already complete") || strings.Contains(stderr.String(), "setup_token: ") {
		t.Fatalf("initialized setup rotation output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
}

func TestSetupTokenRotationRefusesToRunWhileRuntimeLockIsHeld(t *testing.T) {
	databasePath := createUninitializedOperatorTestDatabase(t)
	lock, err := runtimeguard.Acquire(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"setup-token", "rotate"}, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(setup-token rotate while locked) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "stop the server") {
		t.Fatalf("locked setup rotation output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
}

func TestRecoverAcceptsUsernameCaseInsensitively(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)

	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"recover", "--username", "Disabled-User", "--confirm", "Disabled-User"}, databasePath, &stdout, &stderr); code != 0 {
		t.Fatalf("Run(recover by username) code = %d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `user_id: "disabled-user"`) {
		t.Fatalf("recovery by username output = %q", stdout.String())
	}
}

func TestSessionRevocationAcceptsUsername(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)

	var stdout, stderr bytes.Buffer
	args := []string{"sessions", "revoke", "--username", "owner", "--confirm", "owner"}
	if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 0 {
		t.Fatalf("Run(sessions revoke by username) code = %d stderr=%q", code, stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), `user_id: "owner\x1b[31m"`) {
		t.Fatalf("session revocation by username output = %q", stdout.String())
	}
}

func TestRecoverReportsUnknownUser(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)

	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"recover", "--username", "nobody", "--confirm", "nobody"}, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(recover unknown) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), `no user has username "nobody"`) {
		t.Fatalf("unknown user output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
}

func TestRecoverReportsUnknownUserID(t *testing.T) {
	databasePath := createOperatorTestDatabase(t)

	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"recover", "--user-id", "Disabled-User", "--confirm", "Disabled-User"}, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(recover unknown ID) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), `no user has ID "Disabled-User"`) {
		t.Fatalf("unknown user ID output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
}

func setManagedInvitationEnvironment(t *testing.T) {
	t.Helper()
	t.Setenv("GOFER_AUTH_MODE", "managed")
	t.Setenv("GOFER_ADDR", "127.0.0.1:8090")
	t.Setenv("GOFER_BASE_URL", "https://mail.example.test/")
}

func TestInvitationRequiresNameAndUsernameBeforeOpeningDatabase(t *testing.T) {
	missingDirectory := filepath.Join(t.TempDir(), "missing")
	databasePath := filepath.Join(missingDirectory, "gofer.db")
	tests := [][]string{
		{"invite", "create"},
		{"invite", "create", "--name", "Ada Example"},
		{"invite", "create", "--username", "ada"},
		{"invite", "create", "--name", "Ada Example", "--username"},
		{"invite", "create", "--name", "Ada Example", "--username", "ada", "--name", "Other"},
		{"invite", "create", "--name", "Ada Example", "--username", "ada", "--admin", "yes"},
		{"invite", "create", "--name", "Ada Example", "--username", "ada", "--expires-in", "2d"},
		{"invite", "create", "--name", "Ada Example", "--username", "ada", "--expires-in", "-1h"},
		{"invite", "create", "--name", "Ada Example", "--username", "ada", "--administrator", "--administrator"},
	}
	for _, args := range tests {
		var stdout, stderr bytes.Buffer
		if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 2 {
			t.Fatalf("Run(%v) code = %d, stderr=%q", args, code, stderr.String())
		}
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "gofer auth invite create") {
			t.Fatalf("Run(%v) output = stdout:%q stderr:%q", args, stdout.String(), stderr.String())
		}
	}
	if _, err := os.Stat(missingDirectory); !os.IsNotExist(err) {
		t.Fatalf("invalid invitation created database directory: %v", err)
	}
}

func TestInvitationCreatesPendingUserAndPersistsOnlyTokenHash(t *testing.T) {
	setManagedInvitationEnvironment(t)
	databasePath := createOperatorTestDatabase(t)
	var stdout, stderr bytes.Buffer
	args := []string{"invite", "create", "--name", "Ada Example", "--username", "Ada", "--expires-in", "48h"}
	if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 0 {
		t.Fatalf("Run(invite create) code = %d stderr=%q", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("invitation stderr = %q", stderr.String())
	}
	fields := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if !ok {
			t.Fatalf("invitation output line %q is not key: value", line)
		}
		fields[key] = value
	}
	if fields["username"] != `"Ada"` || fields["enrollment_url"] != "https://mail.example.test/account/enroll" {
		t.Fatalf("invitation output = %q", stdout.String())
	}
	token := fields["invitation_token"]
	if token == "" || fields["user_id"] == "" || fields["expires_at"] == "" {
		t.Fatalf("invitation output is missing fields: %q", stdout.String())
	}

	db, err := storage.OpenReadOnly(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var userID, status, userType, name string
	var isAdmin int
	if err := db.Read().QueryRow(`
		SELECT id, status, user_type, is_admin, name FROM users WHERE username_normalized = 'ada'`,
	).Scan(&userID, &status, &userType, &isAdmin, &name); err != nil {
		t.Fatal(err)
	}
	if `"`+userID+`"` != fields["user_id"] || status != "pending" || userType != "webmail" || isAdmin != 0 || name != "Ada Example" {
		t.Fatalf("invited user = id:%q status:%q type:%q admin:%d name:%q", userID, status, userType, isAdmin, name)
	}
	var tokenHash, purpose string
	var createdBy sql.NullString
	var createdAt, expiresAt time.Time
	if err := db.Read().QueryRow(`
		SELECT token_hash, purpose, created_by, created_at, expires_at
		FROM user_enrollment_tokens WHERE user_id = ?`, userID,
	).Scan(&tokenHash, &purpose, &createdBy, &createdAt, &expiresAt); err != nil {
		t.Fatal(err)
	}
	lifetimeHours := expiresAt.Sub(createdAt).Hours()
	digest := sha256.Sum256([]byte(token))
	if tokenHash != fmt.Sprintf("%x", digest) || tokenHash == token || purpose != "enrollment" || createdBy.Valid || lifetimeHours != 48 {
		t.Fatalf("invitation token row = hash:%q purpose:%q created_by:%v lifetime:%vh", tokenHash, purpose, createdBy, lifetimeHours)
	}
	var reason string
	if err := db.Read().QueryRow(`
		SELECT reason FROM auth_events
		WHERE subject_user_id = ? AND event_type = 'enrollment_token_issued' AND actor_user_id IS NULL`, userID,
	).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason != "local_operator" {
		t.Fatalf("invitation event reason = %q", reason)
	}
}

func TestInvitationCanInviteAnAdministrator(t *testing.T) {
	setManagedInvitationEnvironment(t)
	databasePath := createOperatorTestDatabase(t)
	var stdout, stderr bytes.Buffer
	args := []string{"invite", "create", "--administrator", "--name", "Bram Ostler", "--username", "bram.ostler"}
	if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 0 {
		t.Fatalf("Run(invite create --administrator) code = %d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "enrollment_url: https://mail.example.test/admin/enroll\n") {
		t.Fatalf("administrator invitation output = %q", stdout.String())
	}
	db, err := storage.OpenReadOnly(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var status, userType string
	var isAdmin int
	if err := db.Read().QueryRow(`SELECT status, user_type, is_admin FROM users WHERE username_normalized = 'bram.ostler'`).Scan(&status, &userType, &isAdmin); err != nil ||
		status != "pending" || userType != "management" || isAdmin != 1 {
		t.Fatalf("invited administrator = %s %s %d, %v", status, userType, isAdmin, err)
	}
}

func TestInvitationReportsUsernameCollisionWithoutOutput(t *testing.T) {
	setManagedInvitationEnvironment(t)
	databasePath := createOperatorTestDatabase(t)
	var stdout, stderr bytes.Buffer
	args := []string{"invite", "create", "--name", "Another Owner", "--username", "OWNER"}
	if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(invite create collision) code = %d stderr=%q", code, stderr.String())
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "--username: That username is already used") {
		t.Fatalf("collision output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
}

func TestInvitationRequiresManagedMode(t *testing.T) {
	t.Setenv("GOFER_AUTH_MODE", "personal")
	databasePath := createOperatorTestDatabase(t)
	var stdout, stderr bytes.Buffer
	args := []string{"invite", "create", "--name", "Ada Example", "--username", "ada"}
	if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(invite create personal) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "managed mode") {
		t.Fatalf("personal-mode invitation output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
}

func TestInvitationRequiresCompletedSetup(t *testing.T) {
	setManagedInvitationEnvironment(t)
	databasePath := createUninitializedOperatorTestDatabase(t)
	var stdout, stderr bytes.Buffer
	args := []string{"invite", "create", "--name", "Ada Example", "--username", "ada"}
	if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(invite create before setup) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "authentication setup is not complete") {
		t.Fatalf("pre-setup invitation output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
}

func TestInvitationRefusesToRunWhileRuntimeLockIsHeld(t *testing.T) {
	setManagedInvitationEnvironment(t)
	databasePath := createOperatorTestDatabase(t)
	lock, err := runtimeguard.Acquire(databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	var stdout, stderr bytes.Buffer
	args := []string{"invite", "create", "--name", "Ada Example", "--username", "ada"}
	if code := Run(t.Context(), args, databasePath, &stdout, &stderr); code != 1 {
		t.Fatalf("Run(invite create while locked) code = %d", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "stop the server") {
		t.Fatalf("locked invitation output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}
}
