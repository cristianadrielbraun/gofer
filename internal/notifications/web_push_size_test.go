package notifications

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// pushBodyRecorder stands in for the push service and keeps the encrypted
// body of each notification.
type pushBodyRecorder struct{ bodies [][]byte }

func (r *pushBodyRecorder) Do(req *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	r.bodies = append(r.bodies, body)
	return pushResponse(http.StatusCreated), nil
}

// Mozilla's push service refuses a body of 4096 bytes for Firefox for
// Android, so every notification is padded to a smaller length, the same
// for all of them.
func TestWebPushBodiesFitFirefoxForAndroid(t *testing.T) {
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
	if err := db.SetUISettings(ctx, "alex", map[string]string{"desktop_notifications": "true", "notification_mode": "web_push", "notification_content": "preview"}); err != nil {
		t.Fatal(err)
	}
	device, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	if err := db.SaveWebPushSubscription(ctx, storage.WebPushSubscription{
		UserID:   "alex",
		Endpoint: "https://push.example/alex",
		P256DH:   base64.RawURLEncoding.EncodeToString(device.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(auth),
	}); err != nil {
		t.Fatal(err)
	}
	vapidPrivate, vapidPublic, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	service := New(db, mail.NewEventBus(), vapidPublic, vapidPrivate, "mailto:admin@example.com")
	recorder := &pushBodyRecorder{}
	service.sendNotification = func(ctx context.Context, payload []byte, sub *webpush.Subscription, options *webpush.Options) (*http.Response, error) {
		options.HTTPClient = recorder
		return webpush.SendNotificationWithContext(ctx, payload, sub, options)
	}

	service.handleNewMail(ctx, mail.Event{Type: mail.EventNewMail, AccountID: "acc", FolderID: "inbox", FolderRole: "inbox", Payload: map[string]any{
		"unread_count": 1, "from_name": "Sam Rivera", "from_email": "sam@example.com", "subject": "Lunch on Friday?",
		"preview": "Are you free on Friday? There's a new place near the office I'd like to try.",
	}})
	service.handleCalendarReminder(ctx, mail.Event{Type: mail.EventCalendarReminder, UserID: "alex", AccountID: "acc", Payload: map[string]any{
		"title": "Lunch on Friday?", "body": "In 2 hours · 12:30", "tag": "gofer-calendar-reminder-lunch", "url": "/calendar",
		"starts_at": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
	}})
	service.handleContactsUnresolved(ctx, mail.Event{Type: mail.EventContactActivity, UserID: "alex", Payload: map[string]any{"event_type": "contacts_unresolved", "event_count": 2}})
	if err := service.SendTestPush(ctx, "alex", "https://push.example/alex"); err != nil {
		t.Fatal(err)
	}

	if len(recorder.bodies) != 4 {
		t.Fatalf("sent %d notifications, want 4", len(recorder.bodies))
	}
	const limit = 2048
	for i, body := range recorder.bodies {
		if len(body) > limit {
			t.Errorf("notification %d: body of %d bytes, want at most %d", i, len(body), limit)
		}
		if len(body) != len(recorder.bodies[0]) {
			t.Errorf("notification %d: body of %d bytes, want the same as the first, %d", i, len(body), len(recorder.bodies[0]))
		}
	}
}
