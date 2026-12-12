package handler

import (
	"path/filepath"
	"testing"
	"time"

	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

func TestEmptyStoredAvatarsAreLookedUpAgain(t *testing.T) {
	dir := t.TempDir()
	db, err := storage.New(filepath.Join(dir, "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := &Handler{db: db, blobStore: store.NewBlobStore(filepath.Join(dir, "blobs"))}
	if _, err := db.Write().Exec(`
		INSERT INTO users (id, username, username_normalized, name, is_admin, user_type) VALUES ('owner', 'owner', 'owner', 'Owner', 0, 'webmail');
		INSERT INTO accounts (id, user_id, email_address) VALUES ('acc', 'owner', 'owner@example.com');
		INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('inbox', 'acc', 'INBOX', 'Inbox', 'inbox')`); err != nil {
		t.Fatal(err)
	}
	// Two senders share the empty icon of their domain.
	files := map[string]string{"empty@brand.example": "", "shares@brand.example": "", "icon@other.example": "png"}
	ids := map[string]string{"empty@brand.example": "1", "shares@brand.example": "2", "icon@other.example": "3"}
	shared := ""
	for _, email := range []string{"empty@brand.example", "shares@brand.example", "icon@other.example"} {
		hash := avatarresolver.GravatarHash(email)
		path := shared
		if email != "shares@brand.example" {
			if path, err = h.blobStore.StoreAvatar(hash, "image/png", []byte(files[email])); err != nil {
				t.Fatal(err)
			}
			shared = path
		}
		if err := db.SaveSenderAvatarFound(t.Context(), hash, email, "domain_icon", "image/png", path, nil, time.Now().Add(avatarFoundTTL), "missing", "missing"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().Exec(`INSERT INTO messages (id, account_id, subject, from_email) VALUES (?, 'acc', 'Note', ?)`, ids[email], email); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().Exec(`INSERT INTO message_folder_state (message_id, folder_id) VALUES (?, 'inbox')`, ids[email]); err != nil {
			t.Fatal(err)
		}
	}

	h.forgetEmptyAvatars(t.Context())

	candidates, err := db.GetDueSenderAvatarCandidates(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	due := map[string]bool{}
	for _, c := range candidates {
		due[c.Email] = true
	}
	for email, content := range files {
		message, err := db.GetEmailByIDInternal(t.Context(), ids[email])
		if err != nil {
			t.Fatal(err)
		}
		if empty := content == ""; due[email] != empty || (message.From.AvatarURL == "") != empty {
			t.Errorf("%s: looked up again = %v, URL %q, want the empty one without a URL and due", email, due[email], message.From.AvatarURL)
		}
	}
	// The empty icon isn't passed on to another sender of the domain either.
	if _, _, found, err := h.reuseStoredDomainIconAvatar(t.Context(), avatarresolver.GravatarHash("new@brand.example"), "new@brand.example", "missing", "missing"); found || err != nil {
		t.Fatalf("reused an empty icon: %v, %v", found, err)
	}
}

// Two senders of a domain would otherwise pass the same empty icon back and
// forth, each time with a new lifetime.
func TestEmptyStoredIconIsNotPassedOn(t *testing.T) {
	dir := t.TempDir()
	db, err := storage.New(filepath.Join(dir, "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := &Handler{db: db, blobStore: store.NewBlobStore(filepath.Join(dir, "blobs"))}
	empty, err := h.blobStore.StoreAvatar(avatarresolver.GravatarHash("a@brand.example"), "image/png", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{empty, filepath.Join("avatars", "not", "there.png")} {
		if err := db.SaveSenderAvatarFound(t.Context(), avatarresolver.GravatarHash("a@brand.example"), "a@brand.example", "domain_icon", "image/png", file, nil, time.Now().Add(avatarFoundTTL), "missing", "missing"); err != nil {
			t.Fatal(err)
		}
		hash := avatarresolver.GravatarHash("b@brand.example")
		if _, _, found, err := h.reuseStoredDomainIconAvatar(t.Context(), hash, "b@brand.example", "missing", "missing"); found || err != nil {
			t.Errorf("passed on %s: %v, %v", file, found, err)
		}
		if rec, err := db.GetSenderAvatarByHash(t.Context(), hash); rec != nil || err != nil {
			t.Errorf("the other sender got %+v, %v", rec, err)
		}
	}
}
