package handler

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const (
	savedMessageHeader = "From: Rosa Vidal <rosa@example.com>\r\nSubject: Lunch on Friday?\r\nMIME-Version: 1.0\r\n"
	savedMessageFile   = "Content-Type: application/pdf; name=menu.pdf\r\nContent-Disposition: attachment; filename=menu.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\nTHVuY2g=\r\n"
)

// openSavedMessage returns a function that opens a message, whose original is
// on disk but whose text isn't saved yet, as the reading pane does. It returns
// once the message's files are stored too.
func openSavedMessage(t *testing.T, content string) (*storage.DB, func() *httptest.ResponseRecorder) {
	t.Helper()
	h, db := newAccountOwnershipTestHandler(t)
	rawPath := filepath.Join(t.TempDir(), "raw.eml")
	if err := os.WriteFile(rawPath, []byte(savedMessageHeader+content), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO folders (id, account_id, remote_id, name, role) VALUES ('owner-inbox', 'victim-account', 'INBOX', 'Inbox', 'inbox')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO messages (id, account_id, internet_message_id, thread_id, subject, from_email, raw_path) VALUES (8, 'victim-account', '<lunch@example.com>', 'lunch', 'Lunch on Friday?', 'rosa@example.com', ?)`, rawPath); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO message_folder_state (message_id, folder_id, remote_uid) VALUES (8, 'owner-inbox', 8)`); err != nil {
		t.Fatal(err)
	}
	return db, func() *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/email/8/body", nil)
		req.SetPathValue("id", "8")
		rec := httptest.NewRecorder()
		h.handleEmailBody(rec, ownerRequest(req))
		if saved, ok := h.bodySaves.Load("8"); ok {
			select {
			case <-saved.(chan struct{}):
			case <-time.After(10 * time.Second):
				t.Fatal("the message was not saved")
			}
		}
		return rec
	}
}

func savedFiles(t *testing.T, db *storage.DB) []models.Attachment {
	t.Helper()
	files, err := db.GetAttachmentsInternal(t.Context(), 8)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A message without text has nothing wrong with it: it opens empty, and like
// any other it is saved once, with its file.
func TestMessageWithoutTextOpensEmpty(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		files         int
	}{
		{"empty text", "Content-Type: text/plain\r\n\r\n", 0},
		{"empty HTML", "Content-Type: text/html\r\n\r\n", 0},
		{"only a file", savedMessageFile, 1},
		{"a file in parts", "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n" + savedMessageFile + "--b--\r\n", 1},
		{"empty text and a file", "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\n\r\n--b\r\n" + savedMessageFile + "--b--\r\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, open := openSavedMessage(t, tc.content)
			for i := 1; i <= 3; i++ {
				rec := open()
				if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(body, "emailBodyError") || !strings.Contains(body, "emailBodyReady") {
					t.Fatalf("opening %d = %d %s, want an empty message", i, rec.Code, body)
				}
				if !db.IsBodyFetchedInternal(t.Context(), 8) {
					t.Fatalf("opening %d left the message to be downloaded again", i)
				}
				if files := savedFiles(t, db); len(files) != tc.files {
					t.Fatalf("files after opening %d = %+v, want %d", i, files, tc.files)
				}
			}
		})
	}
}

// A message whose text can't be read isn't saved as an empty one, and its file
// is listed once, with the same link, however often it is opened.
func TestUnreadableMessageKeepsOneFile(t *testing.T) {
	db, open := openSavedMessage(t, "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\nContent-Transfer-Encoding: base64\r\n\r\n%%%%\r\n--b\r\n"+savedMessageFile+"--b--\r\n")
	if rec := open(); !strings.Contains(rec.Body.String(), "emailBodyError") || db.IsBodyFetchedInternal(t.Context(), 8) {
		t.Fatalf("opening = %d %s, want an error", rec.Code, rec.Body.String())
	}
	first := savedFiles(t, db)
	open()
	if again := savedFiles(t, db); len(first) != 1 || len(again) != 1 || again[0].ID != first[0].ID {
		t.Fatalf("files = %+v, then %+v, want the same one", first, again)
	}
}
