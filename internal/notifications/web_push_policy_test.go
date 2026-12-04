package notifications

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"testing"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// While the policies don't allow Web Push, nothing is sent to the devices
// set up for it, test notifications included, and the devices stay set up
// for when it's allowed again.
func TestWebPushFollowsThePolicies(t *testing.T) {
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().Exec(`INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatal(err)
	}
	if err := db.SetUISettings(ctx, "default", map[string]string{"desktop_notifications": "true", "notification_mode": "web_push"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveWebPushSubscription(ctx, storage.WebPushSubscription{Endpoint: "https://push.example/default", UserID: "default", P256DH: "synthetic-public", Auth: "synthetic-auth"}); err != nil {
		t.Fatal(err)
	}
	service := New(db, mail.NewEventBus(), "public-key", "private-key", "mailto:admin@example.com")
	sent := 0
	service.sendNotification = func(context.Context, []byte, *webpush.Subscription, *webpush.Options) (*http.Response, error) {
		sent++
		return pushResponse(http.StatusCreated), nil
	}
	unresolved := mail.Event{Type: mail.EventContactActivity, UserID: "default", Payload: map[string]any{"event_type": "contacts_unresolved", "event_count": 1}}
	setAllowed := func(value string) {
		t.Helper()
		for _, statement := range []struct {
			query string
			args  []any
		}{
			{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
			{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP) ON CONFLICT DO UPDATE SET value_json = excluded.value_json`, []any{policy.DefaultID, policy.WebPush.Key, value}},
			{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}},
		} {
			if _, err := db.Write().Exec(statement.query, statement.args...); err != nil {
				t.Fatal(err)
			}
		}
	}

	setAllowed("false")
	service.handleContactsUnresolved(ctx, unresolved)
	if err := service.SendTestPush(ctx, "default", "https://push.example/default"); !errors.Is(err, ErrWebPushNotAllowed) {
		t.Fatalf("test notification while not allowed: %v", err)
	}
	if sent != 0 {
		t.Fatalf("sent %d notifications while not allowed", sent)
	}
	if subs, err := db.ListWebPushSubscriptions(ctx, "default"); err != nil || len(subs) != 1 {
		t.Fatalf("devices while not allowed = %v, %v", subs, err)
	}

	setAllowed("true")
	service.handleContactsUnresolved(ctx, unresolved)
	if sent != 1 {
		t.Fatalf("sent %d notifications once allowed again", sent)
	}
}
