package handler

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Each owner gets the encrypted message of their own message 1, or nothing
// when it carries none. A message whose saved text shows no encrypted block
// is answered without reading its original at all.
func TestUserMessagePGPReadsTheOwnersMessage(t *testing.T) {
	f := newOwnedMessageContentFixture(t)
	const armored = "-----BEGIN PGP MESSAGE-----\n\nhQEMA0xhbHVuY2hvbmZyaWRheQ==\n=AbCd\n-----END PGP MESSAGE-----"
	messages := map[string]struct{ raw, text string }{
		"alice": {"From: alex@example.com\r\nSubject: Lunch on Friday?\r\nContent-Type: text/plain\r\n\r\n" + armored + "\r\n", armored},
		"bob":   {"", "See you there."},
	}
	for owner, m := range messages {
		textPath, err := f.h.blobStore.StoreBodyText(t.Context(), f.accounts[owner].ID, 1, []byte(m.text))
		if err != nil {
			t.Fatal(err)
		}
		// Bob's original is missing: reading it would fail the request.
		rawPath := filepath.Join(t.TempDir(), "missing.eml")
		if m.raw != "" {
			if rawPath, err = f.h.blobStore.StoreRaw(t.Context(), f.accounts[owner].ID, 1, []byte(m.raw)); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.h.withUserDB(t.Context(), owner, func(db *storage.DB) error {
			_, err := db.Write().Exec(`UPDATE messages SET raw_path=?, body_text_path=? WHERE id=1`, rawPath, textPath)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	rec := httptest.NewRecorder()
	f.h.handleUserMessagePGP(rec, ownedContentRequest("alice", "/api/messages/1/pgp", ""))
	if rec.Code != http.StatusOK || rec.Body.String() != armored {
		t.Fatalf("alice: status %d, body %q", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("alice: X-Content-Type-Options = %q", got)
	}

	rec = httptest.NewRecorder()
	f.h.handleUserMessagePGP(rec, ownedContentRequest("bob", "/api/messages/1/pgp", ""))
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("bob: status %d, body %q", rec.Code, rec.Body.String())
	}
}
