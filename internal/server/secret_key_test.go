package server

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Saved mailbox passwords can be read only with the key they were saved
// with, so a key file that is there but unusable is an error, never replaced
// with a new key.
func TestSecretKeyIsMadeOnlyWhenThereIsNone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data", "secret.key")

	made, err := secretKeyAt(path)
	if err != nil || len(made) != 32 {
		t.Fatalf("new key = %d bytes, %v", len(made), err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("key file = %v, %v", info, err)
	}
	again, err := secretKeyAt(path)
	if err != nil || !bytes.Equal(again, made) {
		t.Fatalf("the saved key wasn't read back: %v", err)
	}

	cut := made[:16]
	if err := os.WriteFile(path, cut, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := secretKeyAt(path); err == nil {
		t.Fatal("a key of the wrong length was accepted")
	}
	if kept, _ := os.ReadFile(path); !bytes.Equal(kept, cut) {
		t.Fatalf("a key of the wrong length was replaced: %d bytes now", len(kept))
	}

	// A key file that can't be read is left alone too.
	unreadable := filepath.Join(dir, "folder.key")
	if err := os.Mkdir(unreadable, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := secretKeyAt(unreadable); err == nil {
		t.Fatal("a key file that can't be read was accepted")
	}
	if info, err := os.Stat(unreadable); err != nil || !info.IsDir() {
		t.Fatalf("an unreadable key file was replaced: %v, %v", info, err)
	}
}
