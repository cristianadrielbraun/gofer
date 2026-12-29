package storage

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/store"
)

// Bodies are saved compressed; the reader gets them back as they were, and
// bodies saved before compression keep working.
func TestEmailBodyReadsCompressedAndPlainFiles(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "bodies.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Write().Exec(`INSERT INTO users(id, username, username_normalized) VALUES ('ana', 'ana', 'ana');
		INSERT INTO accounts(id, user_id, provider, email_address, display_name, color, initials) VALUES ('acc', 'ana', 'imap', 'ana@example.test', 'Ana', '#336699', 'A');
		INSERT INTO messages(id, account_id, from_email) VALUES (1, 'acc', 'ben@example.test'), (2, 'acc', 'ben@example.test')`); err != nil {
		t.Fatal(err)
	}

	blobs := store.NewBlobStore(t.TempDir())
	html := []byte(strings.Repeat("<p>The garden committee meets on Friday at six.</p>\n", 300))
	compressedPath, err := blobs.StoreBodyHTML(ctx, "acc", 1, html)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(compressedPath); err != nil || info.Size() >= int64(len(html))/4 {
		t.Fatalf("body was not saved compressed: %v, %v", info, err)
	}
	plainPath := filepath.Join(t.TempDir(), "body.html")
	if err := os.WriteFile(plainPath, html, 0o644); err != nil {
		t.Fatal(err)
	}
	for id, path := range map[string]string{"1": compressedPath, "2": plainPath} {
		if _, err := db.Write().Exec(`UPDATE messages SET body_html_path = ? WHERE id = ?`, path, id); err != nil {
			t.Fatal(err)
		}
		body, err := db.GetEmailBodyForUser(ctx, id, "ana")
		if err != nil || !bytes.Equal(body, html) {
			t.Fatalf("message %s: got %d bytes, err %v; want the %d byte body", id, len(body), err, len(html))
		}
	}
}

func TestEmailTextViewChoosesCachedTextAlternative(t *testing.T) {
	ctx := context.Background()
	db, err := New(filepath.Join(t.TempDir(), "text-view.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Write().Exec(`INSERT INTO users(id, username, username_normalized) VALUES ('ana', 'ana', 'ana');
		INSERT INTO accounts(id, user_id, provider, email_address, display_name, color, initials) VALUES ('acc', 'ana', 'imap', 'ana@example.test', 'Ana', '#336699', 'A');
		INSERT INTO messages(id, account_id, from_email) VALUES (1, 'acc', 'ben@example.test'), (2, 'acc', 'ben@example.test'), (3, 'acc', 'ben@example.test'), (4, 'acc', 'ben@example.test')`); err != nil {
		t.Fatal(err)
	}
	blobs := store.NewBlobStore(t.TempDir())
	for _, tc := range []struct {
		id   int64
		text string
		html string
	}{
		{1, "Your email client does not support HTML.", "<p>Readable HTML content.</p>"},
		{2, " \n", `<img src="https://example.test/pixel">`},
		{3, "List settings and unsubscribe instructions.", "<p>Today's report covers the team meeting, the delivery schedule, and the people who will handle the remaining tasks.</p>"},
		{4, "A readable plain alternative.", "<p>Unavailable HTML.</p>"},
	} {
		textPath, err := blobs.StoreBodyText(ctx, "acc", tc.id, []byte(tc.text))
		if err != nil {
			t.Fatal(err)
		}
		htmlPath, err := blobs.StoreBodyHTML(ctx, "acc", tc.id, []byte(tc.html))
		if err != nil {
			t.Fatal(err)
		}
		if tc.id == 4 {
			htmlPath += ".missing"
		}
		if _, err := db.Write().Exec(`UPDATE messages SET body_text_path = ?, body_html_path = ? WHERE id = ?`, textPath, htmlPath, tc.id); err != nil {
			t.Fatal(err)
		}
		body, err := db.GetEmailTextViewForUser(ctx, strconv.FormatInt(tc.id, 10), "ana")
		if err != nil {
			t.Fatalf("GetEmailTextViewForUser(%d): %v", tc.id, err)
		}
		if tc.id == 1 && !strings.Contains(string(body), "Readable HTML content.") {
			t.Fatalf("placeholder did not fall back to HTML: %q", body)
		}
		if tc.id == 3 && !strings.Contains(string(body), "the delivery schedule") {
			t.Fatalf("plain footer hid the cached HTML message: %q", body)
		}
		if tc.id == 2 && body == nil {
			t.Fatal("cached but empty text view returned nil and could be retried as a missing body")
		}
		if tc.id == 4 && !strings.Contains(string(body), tc.text) {
			t.Fatalf("missing cached HTML hid usable plain text: %q", body)
		}
		if strings.Contains(string(body), "example.test/pixel") {
			t.Fatalf("text view exposed an image source: %q", body)
		}
	}
}
