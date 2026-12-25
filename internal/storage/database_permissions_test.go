package storage

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNewDatabaseIsClosedToOtherUsers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows doesn't keep Unix permissions")
	}
	path := filepath.Join(t.TempDir(), "data", "gofer.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for name, want := range map[string]os.FileMode{filepath.Dir(path): 0700, path: 0600, path + "-wal": 0600, path + "-shm": 0600} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s is %v, want %v", name, got, want)
		}
	}
}
