package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func createMainAuthCommandDatabase(t *testing.T) string {
	t.Helper()
	databasePath := filepath.Join(t.TempDir(), "data", "gofer.db")
	db, err := storage.New(databasePath)
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	if _, err := db.Write().Exec(`
		INSERT INTO users (id, username, username_normalized, name, status, auth_version, is_admin, user_type)
		VALUES ('owner', 'owner', 'owner', 'Owner', 'active', 1, 1, 'management')`); err != nil {
		db.Close()
		t.Fatalf("insert auth command owner: %v", err)
	}
	if _, err := db.Write().Exec(`
		INSERT INTO sessions (
			id, user_id, token_hash, auth_version, authentication_method,
			assurance_level, authenticated_at, last_used_at,
			idle_expires_at, absolute_expires_at, created_at
		) VALUES (
			'owner-session', 'owner', ?, 1, 'password', 'single_factor',
			CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, datetime('now', '+1 hour'),
			datetime('now', '+1 day'), CURRENT_TIMESTAMP
		)`, strings.Repeat("c", 64)); err != nil {
		db.Close()
		t.Fatalf("insert auth command session: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close auth command database: %v", err)
	}
	return databasePath
}

func TestRunApplicationDispatchesAuthBeforeServerStartup(t *testing.T) {
	databasePath := createMainAuthCommandDatabase(t)
	t.Setenv("GOFER_DB_PATH", databasePath)
	t.Setenv("GOFER_ADDR", "invalid-listen-address")
	t.Setenv("GOFER_BASE_URL", "://invalid-http-origin")
	t.Setenv("GOFER_SECRET_KEY", "invalid-secret-key")
	t.Setenv("GOFER_SETUP_TOKEN", "short")

	var stdout, stderr bytes.Buffer
	serverStarted := false
	exitCode := runApplication(t.Context(), []string{"auth", "status"}, &stdout, &stderr, func() {
		serverStarted = true
	})
	if exitCode != 0 || serverStarted {
		t.Fatalf("auth command dispatch = code:%d serverStarted:%t stderr:%q", exitCode, serverStarted, stderr.String())
	}
	if !strings.Contains(stdout.String(), "authentication_initialized: false") || !strings.Contains(stdout.String(), "active_administrators: 1") || stderr.Len() != 0 {
		t.Fatalf("auth status output = stdout:%q stderr:%q", stdout.String(), stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	serverStarted = false
	exitCode = runApplication(t.Context(), []string{"auth", "setup-token", "rotate"}, &stdout, &stderr, func() {
		serverStarted = true
	})
	if exitCode != 0 || serverStarted || !strings.Contains(stdout.String(), "expires_at: ") || !strings.Contains(stdout.String(), "setup_token: ") || stderr.Len() != 0 {
		t.Fatalf("auth setup-token rotation dispatch = code:%d serverStarted:%t stdout:%q stderr:%q", exitCode, serverStarted, stdout.String(), stderr.String())
	}
	dataDirectory := filepath.Dir(databasePath)
	for _, runtimeSecret := range []string{"secret.key", "vapid_private.key", "vapid_public.key"} {
		if _, err := os.Stat(filepath.Join(dataDirectory, runtimeSecret)); !os.IsNotExist(err) {
			t.Fatalf("auth command created runtime secret %q: %v", runtimeSecret, err)
		}
	}

	stdout.Reset()
	stderr.Reset()
	serverStarted = false
	exitCode = runApplication(t.Context(), []string{"auth", "sessions", "revoke", "--user-id", "owner", "--confirm", "owner"}, &stdout, &stderr, func() {
		serverStarted = true
	})
	if exitCode != 0 || serverStarted || stdout.String() != "user_id: \"owner\"\nrevoked_sessions: 1\nrevoked_ai_access: 0\n" || stderr.Len() != 0 {
		t.Fatalf("auth session revocation dispatch = code:%d serverStarted:%t stdout:%q stderr:%q", exitCode, serverStarted, stdout.String(), stderr.String())
	}
}

func TestRunApplicationStartsServerOnlyWithoutArguments(t *testing.T) {
	serverStarts := 0
	if code := runApplication(t.Context(), nil, &bytes.Buffer{}, &bytes.Buffer{}, func() { serverStarts++ }); code != 0 || serverStarts != 1 {
		t.Fatalf("server dispatch = code:%d starts:%d", code, serverStarts)
	}
	for _, args := range [][]string{{"unexpected"}, {"test", "invalid"}, {"help", "extra"}} {
		var stdout, stderr bytes.Buffer
		serverStarts = 0
		code := runApplication(t.Context(), args, &stdout, &stderr, func() { serverStarts++ })
		if code != 2 || serverStarts != 0 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "unknown command") || !strings.Contains(stderr.String(), "gofer help") {
			t.Fatalf("Run(%v) = code:%d starts:%d stdout:%q stderr:%q", args, code, serverStarts, stdout.String(), stderr.String())
		}
	}
}

func TestRunApplicationPrintsHelpWithoutStartingServer(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		var stdout, stderr bytes.Buffer
		started := false
		code := runApplication(t.Context(), []string{arg}, &stdout, &stderr, func() { started = true })
		if code != 0 || started || stderr.Len() != 0 || !strings.Contains(stdout.String(), "gofer auth recover") || !strings.Contains(stdout.String(), "gofer storage inspect") {
			t.Fatalf("Run(%s) = code:%d started:%t stdout:%q stderr:%q", arg, code, started, stdout.String(), stderr.String())
		}
	}
}

func TestRunApplicationDispatchesStorageBeforeServerStartup(t *testing.T) {
	var stdout, stderr bytes.Buffer
	started := false
	if code := runApplication(t.Context(), []string{"storage"}, &stdout, &stderr, func() { started = true }); code != 2 || started || !strings.Contains(stderr.String(), "usage: gofer storage") {
		t.Fatalf("storage dispatch: code=%d started=%v stderr=%q", code, started, stderr.String())
	}
}

func TestAuthCommandSubprocessRemainsIsolatedFromServerRuntime(t *testing.T) {
	databasePath := createMainAuthCommandDatabase(t)
	command := exec.Command(os.Args[0], "-test.run=^TestAuthCommandHelperProcess$", "--", "auth", "users", "list")
	command.Dir = t.TempDir()
	command.Env = append(os.Environ(),
		"GOFER_AUTH_COMMAND_HELPER=1",
		"GOFER_DB_PATH="+databasePath,
		"GOFER_ADDR=invalid-listen-address",
		"GOFER_BASE_URL=://invalid-http-origin",
		"GOFER_SECRET_KEY=invalid-secret-key",
	)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("auth command subprocess error = %v output=%q", err, output)
	}
	text := string(output)
	if !strings.Contains(text, `"owner"`) || !strings.Contains(text, "USERNAME") {
		t.Fatalf("auth command subprocess output = %q", text)
	}
	for _, forbidden := range []string{"server-started", "boot:", "Gofer running on", "listening on"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("auth command subprocess entered server runtime (%q): %q", forbidden, text)
		}
	}
}

func TestAuthCommandHelperProcess(t *testing.T) {
	if os.Getenv("GOFER_AUTH_COMMAND_HELPER") != "1" {
		return
	}
	separator := -1
	for index, argument := range os.Args {
		if argument == "--" {
			separator = index
			break
		}
	}
	if separator < 0 {
		fmt.Fprintln(os.Stderr, "missing helper argument separator")
		os.Exit(98)
	}
	exitCode := runApplication(context.Background(), os.Args[separator+1:], os.Stdout, os.Stderr, func() {
		fmt.Fprintln(os.Stderr, "server-started")
	})
	os.Exit(exitCode)
}

// "gofer admin users" and "gofer admin groups" go to the admin API's
// client; "gofer admin audit" still reads the database here.
func TestRunApplicationDispatchesAdminCommands(t *testing.T) {
	serve := func() { t.Fatal("the server started") }
	var stdout, stderr bytes.Buffer
	if code := runApplication(context.Background(), []string{"admin", "users", "--help"}, &stdout, &stderr, serve); code != 0 || !strings.Contains(stdout.String(), "GOFER_ADMIN_URL") {
		t.Fatalf("admin users --help = %d %q %q", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	t.Setenv("GOFER_ADMIN_URL", "")
	if code := runApplication(context.Background(), []string{"admin", "groups", "list"}, &stdout, &stderr, serve); code != 2 || !strings.Contains(stderr.String(), "set GOFER_ADMIN_URL") {
		t.Fatalf("admin groups list = %d %q", code, stderr.String())
	}
	stdout.Reset()
	if code := runApplication(context.Background(), []string{"admin", "--help"}, &stdout, &stderr, serve); code != 0 || !strings.Contains(stdout.String(), "gofer admin audit verify") {
		t.Fatalf("admin --help = %d %q", code, stdout.String())
	}
}
