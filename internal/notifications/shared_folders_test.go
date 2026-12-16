package notifications

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// New mail in a shared mailbox's Junk, Trash or Sent stays as quiet as in
// the account's own; in its Inbox it is announced.
func TestSharedMailboxSpecialFoldersDontNotify(t *testing.T) {
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO users (id, username, username_normalized, name) VALUES ('alex', 'alex', 'alex', 'Alex')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('acc', 'alex', 'imap', 'alex@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{
		{ID: "support_inbox", AccountID: "acc", RemoteID: "Other Users/support/INBOX", Name: "Inbox", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "inbox"},
		{ID: "support_junk", AccountID: "acc", RemoteID: "Other Users/support/Junk", Name: "Junk", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "junk"},
		{ID: "support_trash", AccountID: "acc", RemoteID: "Other Users/support/Trash", Name: "Trash", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "trash"},
		{ID: "support_sent", AccountID: "acc", RemoteID: "Other Users/support/Sent", Name: "Sent", Role: "custom", Selectable: true, SharedMailbox: "support@example.com", SharedRole: "sent"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetUISettings(ctx, "alex", map[string]string{"desktop_notifications": "true", "notification_mode": "web_push"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveWebPushSubscription(ctx, storage.WebPushSubscription{UserID: "alex", Endpoint: "https://push.example/alex", P256DH: "synthetic-public", Auth: "synthetic-auth"}); err != nil {
		t.Fatal(err)
	}
	service := New(db, mail.NewEventBus(), "synthetic-public-key", "synthetic-private-key", "mailto:admin@example.com")
	var pushed []string
	for _, folder := range []string{"support_junk", "support_trash", "support_sent", "support_inbox"} {
		before := len(pushed)
		service.sendNotification = func(_ context.Context, _ []byte, _ *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
			pushed = append(pushed, folder)
			return pushResponse(http.StatusCreated), nil
		}
		service.handleNewMail(ctx, mail.Event{Type: mail.EventNewMail, AccountID: "acc", FolderID: folder, FolderRole: "custom", Payload: map[string]any{"unread_count": 1}})
		if notified := len(pushed) > before; notified != (folder == "support_inbox") {
			t.Errorf("new mail in %s notified = %v", folder, notified)
		}
	}
}
