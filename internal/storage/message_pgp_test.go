package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Only a message whose kept parts show an encrypted message is worth
// fetching whole for Mailvelope.
func TestMayCarryPGPMessage(t *testing.T) {
	ctx := context.Background()
	db := newContactsTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, email_address) VALUES ('acc', 'default', 'alex@example.com')`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	text := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, m := range []struct {
		id       int64
		textPath string
	}{
		{1, ""},
		{2, text("inline.txt", "See below.\n\n-----BEGIN PGP MESSAGE-----\n\nhQEMA0xh\n-----END PGP MESSAGE-----\n")},
		{3, text("plain.txt", "Lunch on Friday?")},
		{4, filepath.Join(dir, "gone.txt")},
		{5, ""},
	} {
		if _, err := db.Write().ExecContext(ctx, `INSERT INTO messages (id, account_id, internet_message_id, subject, from_email, body_text_path) VALUES (?, 'acc', printf('<m%d@example.com>', ?), 'Lunch on Friday?', 'jordan@example.com', ?)`, m.id, m.id, m.textPath); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO attachments (message_id, filename, content_type, storage_path) VALUES (1, 'attachment-1', 'application/pgp-encrypted', 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO attachments (message_id, filename, content_type, storage_path) VALUES (5, 'menu.pdf', 'application/pdf', 'y')`); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int64]bool{1: true, 2: true, 3: false, 4: true, 5: false, 99: false} {
		got, err := db.MayCarryPGPMessage(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("message %d: MayCarryPGPMessage = %t, want %t", id, got, want)
		}
	}
}
