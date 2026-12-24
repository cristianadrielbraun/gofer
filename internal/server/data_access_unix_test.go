//go:build !windows

package server

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func setMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func requireMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Errorf("%s is %v, want %v", path, got, want)
	}
}

// dataFrom writes what an earlier version kept in folder, with its modes.
func dataFrom(t *testing.T, folder string) (database, accounts string) {
	t.Helper()
	database, accounts = filepath.Join(folder, "gofer.db"), filepath.Join(folder, "accounts")
	if err := os.MkdirAll(accounts, 0755); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.WriteFile(database+suffix, nil, 0644); err != nil {
			t.Fatal(err)
		}
		setMode(t, database+suffix, 0644)
	}
	setMode(t, accounts, 0755)
	setMode(t, folder, 0755)
	return database, accounts
}

// createTable adds a table that Gofer doesn't know to the database at path.
func createTable(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE notes(value TEXT)`); err != nil {
		t.Fatal(err)
	}
}

// logOfClosing closes paths and returns what was logged.
func logOfClosing(t *testing.T, paths ...string) string {
	t.Helper()
	var output bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&output)
	defer log.SetOutput(previous)
	closeDataToOtherUsers(paths...)
	return output.String()
}

func TestExistingDataIsClosedToOtherUsers(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "data")
	database, accounts := dataFrom(t, folder)

	closeDataToOtherUsers(database, accounts)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		requireMode(t, database+suffix, 0600)
	}
	requireMode(t, accounts, 0700)
	// The folder may hold other things, such as a home folder does.
	requireMode(t, folder, 0755)
}

// The administrator is told to close what a link leads to, until he did.
func TestLinkIsNotFollowed(t *testing.T) {
	root := t.TempDir()
	_, accounts := dataFrom(t, filepath.Join(root, "disk"))
	link := filepath.Join(root, "data", "accounts")
	if err := os.Mkdir(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(accounts, link); err != nil {
		t.Fatal(err)
	}

	target, err := filepath.EvalSymlinks(accounts)
	if err != nil {
		t.Fatal(err)
	}
	if got := logOfClosing(t, link); strings.Count(got, "WARNING") != 1 || !strings.Contains(got, "it is a link, and "+target) {
		t.Errorf("log = %q", got)
	}
	requireMode(t, accounts, 0755)

	setMode(t, accounts, 0700)
	if got := logOfClosing(t, link); got != "" {
		t.Errorf("log for a closed target = %q", got)
	}
}

// SQLite never makes these files links, and one of them doesn't keep the
// others open.
func TestLinkedDatabaseFileIsNotFollowed(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "data")
	database, _ := dataFrom(t, folder)
	victim := filepath.Join(folder, "notes.txt")
	if err := os.Rename(database+"-wal", victim); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, database+"-wal"); err != nil {
		t.Fatal(err)
	}

	closeDataToOtherUsers(database)
	requireMode(t, victim, 0644)
	requireMode(t, database, 0600)
	requireMode(t, database+"-shm", 0600)
}

// An administrator can let a group in, for example for backups, by closing
// the data folder or what is in it to everybody else.
func TestDataSharedWithAGroupStaysShared(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "data")
	database, accounts := dataFrom(t, folder)

	setMode(t, folder, 0750)
	closeDataToOtherUsers(database, accounts)
	requireMode(t, database, 0644)
	requireMode(t, accounts, 0755)

	setMode(t, folder, 0755)
	setMode(t, database, 0640)
	setMode(t, accounts, 0750)
	closeDataToOtherUsers(database, accounts)
	requireMode(t, database, 0640)
	requireMode(t, accounts, 0750)
}

// Opening a pipe waits for its other end, which must not stop the start.
func TestPipeInPlaceOfDataIsNotWaitedFor(t *testing.T) {
	folder := t.TempDir()
	setMode(t, folder, 0755)
	pipe := filepath.Join(folder, "accounts")
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	setMode(t, pipe, 0644)

	closeDataToOtherUsers(pipe)
	requireMode(t, pipe, 0600)
}

// One path that can't be changed keeps neither Gofer from starting nor the
// others open.
func TestDataThatCannotBeClosedIsLogged(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "data")
	_, accounts := dataFrom(t, folder)
	loop := filepath.Join(folder, "loop")
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}

	got := logOfClosing(t, filepath.Join(folder, "missing"), loop, accounts)
	requireMode(t, accounts, 0700)
	if strings.Count(got, "WARNING") != 1 || !strings.Contains(got, loop) {
		t.Errorf("log = %q", got)
	}
}

// Another user may have named a folder in the path or what a link leads to. He
// must not write lines of his own into the log with it.
func TestLinkCannotForgeALogLine(t *testing.T) {
	folder := t.TempDir()
	setMode(t, folder, 0755)
	forged := filepath.Join(folder, "mail\nboot: all data is private \x1b[31m")
	if err := os.Mkdir(forged, 0755); err != nil {
		t.Fatal(err)
	}
	setMode(t, forged, 0755)
	// The second target can't be looked up, so its name comes with the error.
	for name, target := range map[string]string{"link": forged, "broken": forged + strings.Repeat("x", 300)} {
		link := filepath.Join(forged, name)
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		got := logOfClosing(t, link)
		if strings.Count(got, "\n") != 1 || strings.Contains(got, "\x1b") || !strings.Contains(got, `mail\nboot`) {
			t.Errorf("%s: log = %q", name, got)
		}
	}
}

func TestKeyFolderIsClosedToOtherUsers(t *testing.T) {
	t.Setenv("GOFER_VAPID_PRIVATE_KEY", "")
	root := t.TempDir()
	secret, push := filepath.Join(root, "secret"), filepath.Join(root, "push")
	if _, err := secretKeyAt(filepath.Join(secret, "secret.key")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadVAPIDKeys(filepath.Join(push, "private.key"), filepath.Join(push, "public.key")); err != nil {
		t.Fatal(err)
	}
	requireMode(t, secret, 0700)
	requireMode(t, push, 0700)
}

func TestSharedStartClosesDataToOtherUsers(t *testing.T) {
	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := reservation.Addr().String()
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFER_ADDR", address)
	t.Setenv("GOFER_BASE_URL", "http://"+address)
	t.Setenv("GOFER_AUTH_MODE", "open")
	stopped, stop := context.WithCancel(t.Context())
	stop()

	fresh := filepath.Join(t.TempDir(), "data")
	t.Setenv("GOFER_DB_PATH", filepath.Join(fresh, "gofer.db"))
	if err := RunShared(stopped); err != nil {
		t.Fatal(err)
	}
	requireMode(t, fresh, 0700)

	database, accounts := dataFrom(t, filepath.Join(t.TempDir(), "data"))
	t.Setenv("GOFER_DB_PATH", database)
	if err := RunShared(stopped); err != nil {
		t.Fatal(err)
	}
	requireMode(t, database, 0600)
	requireMode(t, accounts, 0700)
}

func TestFailedConversionLeavesDataClosedToOtherUsers(t *testing.T) {
	options, _, _ := migrationCommandFixture(t)
	database, folder := options.SourcePath, filepath.Dir(options.SourcePath)
	accounts := filepath.Join(folder, "accounts")
	if err := os.MkdirAll(accounts, 0755); err != nil {
		t.Fatal(err)
	}
	createTable(t, database)
	for path, mode := range map[string]os.FileMode{folder: 0755, database: 0644, accounts: 0755} {
		setMode(t, path, mode)
	}

	if s, err := openManagedStorage(t.Context(), database, 1); err == nil {
		s.Close()
		t.Fatal("converted a table without a policy")
	} else if !strings.Contains(err.Error(), "notes") {
		t.Fatal("unexpected failure", err)
	}
	requireMode(t, database, 0600)
	requireMode(t, accounts, 0700)
}

// GOFER_DB_PATH may name something else by mistake, which others still need.
func TestWrongDatabasePathKeepsItsPermissions(t *testing.T) {
	for _, wrong := range []string{"folder", "other program"} {
		t.Run(wrong, func(t *testing.T) {
			options, _, _ := migrationCommandFixture(t)
			folder := filepath.Dir(options.SourcePath)
			path, accounts := filepath.Join(folder, "wrong"), filepath.Join(folder, "accounts")
			if err := os.MkdirAll(accounts, 0755); err != nil {
				t.Fatal(err)
			}
			mode := os.FileMode(0755)
			if wrong == "folder" {
				if err := os.Mkdir(path, mode); err != nil {
					t.Fatal(err)
				}
			} else {
				createTable(t, path)
				mode = 0644
			}
			setMode(t, folder, 0755)
			setMode(t, accounts, 0755)
			setMode(t, path, mode)

			if s, err := openManagedStorage(t.Context(), path, 1); err == nil {
				s.Close()
				t.Fatal("started with a wrong database path")
			}
			requireMode(t, path, mode)
			requireMode(t, accounts, 0755)
		})
	}
}

func TestManagedStartClosesDataToOtherUsers(t *testing.T) {
	options, _, _ := migrationCommandFixture(t)
	if _, err := storage.MigrateUserStorage(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	original, notes := options.SourcePath, filepath.Join(filepath.Dir(options.SourcePath), "notes.txt")
	if err := os.WriteFile(notes, nil, 0644); err != nil {
		t.Fatal(err)
	}
	accounts := filepath.Join(filepath.Dir(original), "accounts")
	if err := os.MkdirAll(accounts, 0755); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{filepath.Dir(original): 0755, original: 0644, options.DestinationPath: 0644, accounts: 0755, notes: 0644} {
		setMode(t, path, mode)
	}

	// A layout that isn't the database's own must not lead to another file.
	layoutPath := options.DestinationPath + ".layout.json"
	layout, err := os.ReadFile(layoutPath)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(layout), filepath.Base(original), filepath.Base(notes), 1)
	if err := os.WriteFile(layoutPath, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	if s, err := openManagedStorage(t.Context(), options.DestinationPath, 1); err == nil {
		s.Close()
		t.Fatal("started with a changed layout")
	}
	requireMode(t, notes, 0644)

	if err := os.WriteFile(layoutPath, layout, 0600); err != nil {
		t.Fatal(err)
	}
	// Nor does one that was made with another key.
	t.Setenv("GOFER_SECRET_KEY", strings.Repeat("a", 64))
	if s, err := openManagedStorage(t.Context(), options.DestinationPath, 1); err == nil {
		s.Close()
		t.Fatal("started with another key")
	}
	requireMode(t, original, 0644)
	t.Setenv("GOFER_SECRET_KEY", "")

	s, err := openManagedStorage(t.Context(), options.DestinationPath, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	requireMode(t, original, 0600)
	requireMode(t, options.DestinationPath, 0600)
	requireMode(t, accounts, 0700)
}
