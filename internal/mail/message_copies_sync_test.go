package mail

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// Someone who has a message can send a copy of it with other recipients and
// other text. Synced from a real server, into Junk or into the same folder,
// that copy leaves the stored message as it was, and opening it downloads the
// message that was there first. When that one is deleted elsewhere, the copy
// still on the server keeps the message in the folder.
func TestSyncAccountKeepsAMessageWhenAFurtherCopyArrives(t *testing.T) {
	ctx := context.Background()
	host, port, seed := startRulesIMAPServer(t)
	db := newLabelSyncTestDB(t)
	if err := db.AddPlaintextTransportException(ctx, "imap", host, port, "default"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPrivateTargetException(ctx, "imap", host, port, "default"); err != nil {
		t.Fatal(err)
	}
	accountStore, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	account, err := accountStore.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		EmailAddress: "user@example.com", IMAPHost: host, IMAPPort: port, IMAPTLSMode: "plaintext",
		SMTPHost: "smtp.example.com", Username: "user@example.com", Password: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	orchestrator := NewSyncOrchestrator(db, accountStore, nil, nil)
	deliver := func(folder, name, cc, body string) {
		t.Helper()
		raw := fmt.Sprintf("From: %s <alex@example.org>\r\nTo: user@example.com\r\n%sMessage-ID: <invoice-7731@example.org>\r\nDate: Tue, 01 Dec 2026 09:30:00 +0000\r\nSubject: Invoice 7731\r\n\r\n%s\r\n", name, cc, body)
		if _, err := seed.AppendMessage(ctx, folder, []byte(raw), nil, time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	// stored syncs, checks there is one message, and returns its sender's
	// name, its recipients, and the folder and UID its body comes from.
	stored := func() (string, string) {
		t.Helper()
		if err := orchestrator.syncAccount(ctx, account.ID, true); err != nil {
			t.Fatal(err)
		}
		var id int64
		var messages int
		var details string
		if err := db.Read().QueryRow(`
			SELECT COUNT(*), MAX(m.id), MAX(m.from_name || ', to ' ||
				(SELECT group_concat(email, ' ') FROM (SELECT email FROM message_recipients WHERE message_id = m.id ORDER BY email)))
			FROM messages m`).Scan(&messages, &id, &details); err != nil {
			t.Fatal(err)
		}
		if messages != 1 {
			t.Fatalf("messages = %d, want the copies as one", messages)
		}
		info, err := db.GetMessageFetchInfoForUser(ctx, id, "default")
		if err != nil || info == nil {
			t.Fatalf("body source = %+v, %v", info, err)
		}
		raw, err := seed.FetchBody(ctx, info.FolderRemoteID, info.RemoteUID)
		if err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(string(raw), "\r\n\r\n")
		return details, strings.TrimSpace(body)
	}

	const details = "Alex, to user@example.com"
	deliver("INBOX", "Alex", "", "Bank details unchanged.")
	if got, body := stored(); got != details || body != "Bank details unchanged." {
		t.Fatalf("first copy = %q, %q", got, body)
	}
	for _, folder := range []string{"Junk", "INBOX"} {
		deliver(folder, "Alex (Finance)", "Cc: billing@attacker.example\r\n", "New bank details.")
		for range 2 {
			if got, body := stored(); got != details || body != "Bank details unchanged." {
				t.Fatalf("after a copy in %s = %q, %q; want the message as it was", folder, got, body)
			}
		}
	}

	if err := seed.DeleteMessages(ctx, "INBOX", []uint32{1}); err != nil {
		t.Fatal(err)
	}
	stored()
	var uid uint32
	if err := db.Read().QueryRow(`SELECT s.remote_uid FROM message_folder_state s JOIN folders f ON f.id = s.folder_id WHERE f.role = 'inbox' AND s.is_deleted = 0`).Scan(&uid); err != nil || uid != 2 {
		t.Fatalf("Inbox copy left = %d, %v; want the one still on the server", uid, err)
	}
}
