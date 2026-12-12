package server

import (
	"path/filepath"
	"testing"
	"time"

	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

func TestManagedStartForgetsEmptyAvatars(t *testing.T) {
	managedTestEnvironment(t)
	path := filepath.Join(t.TempDir(), "central.db")
	open := func() *managedApplication {
		t.Helper()
		app, err := newManagedApplication(t.Context(), path, 1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = app.Close() })
		return app
	}
	status := func(app *managedApplication, email string) string {
		t.Helper()
		rec, err := app.storage.central.GetSenderAvatarByHash(t.Context(), avatarresolver.GravatarHash(email))
		if err != nil || rec == nil {
			t.Fatalf("avatar of %s = %v, %v", email, rec, err)
		}
		return rec.Status
	}

	app := open()
	blobs := store.NewBlobStore(app.storage.layout.BlobDirectory)
	save := func(email, file string) {
		t.Helper()
		if err := app.storage.central.SaveSenderAvatarFound(t.Context(), avatarresolver.GravatarHash(email), email, "domain_icon", "image/png", file, nil, time.Now().Add(time.Hour), "missing", "missing"); err != nil {
			t.Fatal(err)
		}
	}
	for email, content := range map[string]string{"empty@brand.example": "", "icon@other.example": "png"} {
		file, err := blobs.StoreAvatar(avatarresolver.GravatarHash(email), "image/png", []byte(content))
		if err != nil {
			t.Fatal(err)
		}
		save(email, file)
	}
	// A file that can't be read says nothing about the icon in it.
	save("unreadable@third.example", filepath.Join("avatars", "not", "there.png"))
	if err := app.Close(); err != nil {
		t.Fatal(err)
	}

	app = open()
	for deadline := time.Now().Add(10 * time.Second); status(app, "empty@brand.example") != "pending"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the empty icon is still handed out after a managed start")
		}
	}
	// Closing waits for the pass, so nothing is left to change.
	app.mailbox.WaitAvatarWorkers()
	for _, email := range []string{"icon@other.example", "unreadable@third.example"} {
		if got := status(app, email); got != "found" {
			t.Errorf("avatar of %s = %s, want it kept", email, got)
		}
	}
}
