package notifications

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A phone lying unused only checks for notifications now and then, so the
// push service keeps them for hours. Reminders are kept until their event
// starts and the test notification for a minute, as both are useless late.
func TestWebPushKeepsNotificationsUntilThePhoneWakes(t *testing.T) {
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
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "inbox", AccountID: "acc", RemoteID: "INBOX", Name: "Inbox", Role: "inbox", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SetUISettings(ctx, "alex", map[string]string{"desktop_notifications": "true", "notification_mode": "web_push"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveWebPushSubscription(ctx, storage.WebPushSubscription{UserID: "alex", Endpoint: "https://push.example/alex", P256DH: "synthetic-public", Auth: "synthetic-auth"}); err != nil {
		t.Fatal(err)
	}
	service := New(db, mail.NewEventBus(), "synthetic-public-key", "synthetic-private-key", "mailto:admin@example.com")
	var sent []*webpush.Options
	service.sendNotification = func(_ context.Context, _ []byte, _ *webpush.Subscription, options *webpush.Options) (*http.Response, error) {
		sent = append(sent, options)
		return pushResponse(http.StatusCreated), nil
	}
	push := func(name string, send func()) *webpush.Options {
		t.Helper()
		before := len(sent)
		send()
		if len(sent) != before+1 {
			t.Fatalf("%s: sent %d notifications, want 1", name, len(sent)-before)
		}
		return sent[len(sent)-1]
	}
	const hours6 = 6 * 60 * 60

	newMail := push("new mail", func() {
		service.handleNewMail(ctx, mail.Event{Type: mail.EventNewMail, AccountID: "acc", FolderID: "inbox", FolderRole: "inbox", Payload: map[string]any{"unread_count": 1}})
	})
	if newMail.TTL != hours6 || newMail.Topic != "gofer-new-mail" {
		t.Errorf("new mail: TTL %d topic %q, want %d and gofer-new-mail", newMail.TTL, newMail.Topic, hours6)
	}

	contacts := push("contacts", func() {
		service.handleContactsUnresolved(ctx, mail.Event{Type: mail.EventContactActivity, UserID: "alex", Payload: map[string]any{"event_type": "contacts_unresolved", "event_count": 2}})
	})
	if contacts.TTL != hours6 {
		t.Errorf("contacts to resolve: TTL %d, want %d", contacts.TTL, hours6)
	}

	reminder := func(start time.Time) *webpush.Options {
		return push("reminder", func() {
			service.handleCalendarReminder(ctx, mail.Event{Type: mail.EventCalendarReminder, UserID: "alex", AccountID: "acc", Payload: map[string]any{
				"title": "Lunch on Friday?", "body": "In 2 hours · 12:30", "tag": "gofer-calendar-reminder-lunch", "url": "/calendar",
				"starts_at": start.UTC().Format(time.RFC3339),
			}})
		})
	}
	later := reminder(time.Now().Add(2 * time.Hour))
	if later.TTL < 2*60*60-60 || later.TTL > 2*60*60 {
		t.Errorf("reminder 2 hours ahead: TTL %d, want about %d", later.TTL, 2*60*60)
	}
	// Two reminders waiting for the same phone must both arrive, so they
	// share no topic.
	if later.Topic != "" {
		t.Errorf("reminder topic %q, want none", later.Topic)
	}
	if now := reminder(time.Now()); now.TTL != 60 {
		t.Errorf("reminder starting now: TTL %d, want 60", now.TTL)
	}

	test := push("test notification", func() {
		if err := service.SendTestPush(ctx, "alex", "https://push.example/alex"); err != nil {
			t.Fatal(err)
		}
	})
	if test.TTL != 60 {
		t.Errorf("test notification: TTL %d, want 60", test.TTL)
	}
}
