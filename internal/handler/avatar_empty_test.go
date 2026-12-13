package handler

import (
	"path/filepath"
	"testing"
	"time"

	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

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
