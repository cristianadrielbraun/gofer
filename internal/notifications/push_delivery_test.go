package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/cristianadrielbraun/gofer/internal/e2e"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// newPushFixture starts a whole Gofer for alice and bob with the notification
// service beside it, so a test can replace how pushes are sent.
func newPushFixture(t *testing.T) (*e2e.Fixture, *Service) {
	t.Helper()
	f := e2e.New(t)
	service, err := NewWithUserStorage(f.Routing(), f.Events(), "test-vapid-public", "test-vapid-private", "mailto:test@example.com")
	if err != nil {
		t.Fatal(err)
	}
	return f, service
}

func pushResponse(status int) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(strings.NewReader(""))}
}

func TestUserStorageNotificationWorkerUsesDirectoryAndLocalPreferences(t *testing.T) {
	f, service := newPushFixture(t)
	f.Subscribe(t, "alice", "https://push.example/alice")
	f.Subscribe(t, "bob", "https://push.example/bob")
	if rec := f.Request("bob", http.MethodPatch, "/api/settings/ui", `{"desktop_notifications":"false"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	delivered := make(chan string, 4)
	service.sendNotification = func(_ context.Context, _ []byte, sub *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
		delivered <- sub.Endpoint
		return pushResponse(http.StatusCreated), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service.Start(ctx)
	f.Events().Publish(f.Event("alice"))
	select {
	case endpoint := <-delivered:
		if endpoint != "https://push.example/alice" {
			t.Fatal(endpoint)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("worker never delivered notification")
	}
	// Direct calls make negative checks deterministic; the positive call above
	// exercises the event bus and actual background worker entry point.
	service.handleNewMail(t.Context(), f.Event("bob"))
	forged := f.Event("alice")
	forged.UserID = "bob"
	service.handleNewMail(t.Context(), forged)
	forged = f.Event("alice")
	forged.FolderID = "bob-inbox"
	service.handleNewMail(t.Context(), forged)
	select {
	case endpoint := <-delivered:
		t.Fatalf("unexpected foreign/disabled notification: %s", endpoint)
	default:
	}
}

func TestUserStoragePushDeliveryReleasesLeaseAndRejectsStaleAcknowledgement(t *testing.T) {
	f, service := newPushFixture(t)
	f.Subscribe(t, "alice", "https://push.example/shared")
	before, err := f.System().ListWebPushSubscriptions(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	var slotAcquired bool
	service.sendNotification = func(ctx context.Context, _ []byte, _ *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
		work, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := f.Routing().WithUser(work, "bob", func(db *storage.DB) error {
			slotAcquired = true
			return db.SetSetting(work, "bob", "while_alice_pushes", "ok")
		}); err != nil {
			t.Errorf("push pinned sole database slot: %v", err)
		}
		// Renew the same endpoint and keys while its older send is outstanding.
		f.Subscribe(t, "alice", "https://push.example/shared")
		return pushResponse(http.StatusGone), nil
	}
	service.handleNewMail(t.Context(), f.Event("alice"))
	after, err := f.System().ListWebPushSubscriptions(t.Context(), "alice")
	if err != nil || !slotAcquired || len(after) != 1 || after[0].Revision == before[0].Revision {
		t.Fatalf("renewed registration lost: slot=%v subscriptions=%v err=%v", slotAcquired, after, err)
	}
}

func TestUserStoragePushAcknowledgementCannotDeleteReassignedEndpoint(t *testing.T) {
	f, service := newPushFixture(t)
	f.Subscribe(t, "alice", "https://push.example/shared")
	service.sendNotification = func(_ context.Context, _ []byte, _ *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
		if rec := f.Request("alice", http.MethodDelete, "/api/push/subscription", `{"endpoint":"https://push.example/shared"}`); rec.Code != http.StatusOK {
			t.Error(rec.Body.String())
		}
		f.Subscribe(t, "bob", "https://push.example/shared")
		return pushResponse(http.StatusGone), nil
	}
	service.handleNewMail(t.Context(), f.Event("alice"))
	subs, err := f.System().ListWebPushSubscriptions(t.Context(), "bob")
	if err != nil || len(subs) != 1 {
		t.Fatalf("late result deleted another owner's registration: %v %v", subs, err)
	}
}

func TestUserStorageTestPushReachesOnlyTheAskingBrowser(t *testing.T) {
	f, service := newPushFixture(t)
	if rec := f.Request("alice", http.MethodPatch, "/api/settings/ui", `{"notification_title":"gofer","notification_content":"hidden","notification_icon":"gofer"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	f.Subscribe(t, "alice", "https://push.example/alice")
	f.Subscribe(t, "bob", "https://push.example/bob")
	var delivered []string
	var payload map[string]any
	service.sendNotification = func(_ context.Context, body []byte, sub *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
		delivered = append(delivered, sub.Endpoint)
		_ = json.Unmarshal(body, &payload)
		return pushResponse(http.StatusCreated), nil
	}
	if err := service.SendTestPush(t.Context(), "alice", "https://push.example/alice"); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 1 || delivered[0] != "https://push.example/alice" || payload["tag"] != "gofer-test-notification" {
		t.Fatalf("test push went to %v with %v", delivered, payload)
	}
	if payload["title"] != "Gofer" || payload["body"] != "" || payload["icon"] != "/assets/logo.png" {
		t.Fatalf("test push ignored local appearance preferences: %v", payload)
	}
	// Another user's browser, or one that never subscribed, gets nothing.
	for _, endpoint := range []string{"https://push.example/bob", "https://push.example/unknown", ""} {
		if err := service.SendTestPush(t.Context(), "alice", endpoint); !errors.Is(err, storage.ErrNoWebPushSubscription) {
			t.Fatalf("endpoint %q: err = %v", endpoint, err)
		}
	}
	if len(delivered) != 1 {
		t.Fatalf("unexpected deliveries: %v", delivered)
	}

	// An expired subscription is removed and reported as not set up.
	service.sendNotification = func(_ context.Context, _ []byte, _ *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
		return pushResponse(http.StatusGone), nil
	}
	if err := service.SendTestPush(t.Context(), "alice", "https://push.example/alice"); !errors.Is(err, storage.ErrNoWebPushSubscription) {
		t.Fatalf("expired subscription: err = %v", err)
	}
	if subs, err := f.System().ListWebPushSubscriptions(t.Context(), "alice"); err != nil || len(subs) != 0 {
		t.Fatalf("expired subscription kept: %v %v", subs, err)
	}

	// Without a sender configured the route answers that Web Push is not set up.
	if rec := f.Request("alice", http.MethodPost, "/api/push/test", `{"endpoint":"https://push.example/alice"}`); rec.Code != http.StatusConflict {
		t.Fatalf("test push route: %d %s", rec.Code, rec.Body.String())
	}
}

// A due event reminder is pushed to its owner, with their notification
// settings, and never to someone else through another owner's account.
func TestUserStorageNotificationWorkerPushesCalendarReminders(t *testing.T) {
	f, service := newPushFixture(t)
	f.Subscribe(t, "alice", "https://push.example/alice")
	f.Subscribe(t, "bob", "https://push.example/bob")
	if rec := f.Request("bob", http.MethodPatch, "/api/settings/ui", `{"desktop_notifications":"false"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	type push struct {
		endpoint string
		payload  map[string]any
	}
	delivered := make(chan push, 4)
	service.sendNotification = func(_ context.Context, payload []byte, sub *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
		var data map[string]any
		_ = json.Unmarshal(payload, &data)
		delivered <- push{sub.Endpoint, data}
		return pushResponse(http.StatusCreated), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service.Start(ctx)
	reminder := func(owner string) mail.Event {
		return mail.Event{Type: mail.EventCalendarReminder, UserID: owner, AccountID: f.Event(owner).AccountID, Payload: map[string]any{"title": "Planning", "body": "In 10 minutes · 10:00", "tag": "gofer-calendar-reminder-event", "url": "/calendar"}}
	}
	f.Events().Publish(reminder("alice"))
	select {
	case got := <-delivered:
		if got.endpoint != "https://push.example/alice" || got.payload["title"] != "Planning" || got.payload["url"] != "/calendar" {
			t.Fatalf("reminder push %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reminder never pushed")
	}
	service.handleCalendarReminder(t.Context(), reminder("bob"))
	forged := reminder("alice")
	forged.UserID = "bob"
	service.handleCalendarReminder(t.Context(), forged)
	select {
	case got := <-delivered:
		t.Fatalf("unexpected reminder push: %+v", got)
	default:
	}
}

// Contacts waiting to be resolved are pushed to their owner, who has push
// on; contacts are the user's, not an account's.
func TestUserStorageNotificationWorkerPushesContactsToResolve(t *testing.T) {
	f, service := newPushFixture(t)
	f.Subscribe(t, "alice", "https://push.example/alice")
	f.Subscribe(t, "bob", "https://push.example/bob")
	if rec := f.Request("bob", http.MethodPatch, "/api/settings/ui", `{"desktop_notifications":"false"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	delivered := make(chan map[string]any, 4)
	endpoints := make(chan string, 4)
	service.sendNotification = func(_ context.Context, payload []byte, sub *webpush.Subscription, _ *webpush.Options) (*http.Response, error) {
		var data map[string]any
		_ = json.Unmarshal(payload, &data)
		delivered <- data
		endpoints <- sub.Endpoint
		return pushResponse(http.StatusCreated), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service.Start(ctx)
	unresolved := func(owner, eventType string) mail.Event {
		return mail.Event{Type: mail.EventContactActivity, UserID: owner, Payload: map[string]any{"user_id": owner, "event_type": eventType, "email": "Ines Varga", "event_count": 1}}
	}
	// Sync progress is not pushed; contacts to resolve are.
	f.Events().Publish(unresolved("alice", "contact_synced"))
	f.Events().Publish(unresolved("alice", "contacts_unresolved"))
	select {
	case got := <-delivered:
		if endpoint := <-endpoints; endpoint != "https://push.example/alice" || got["url"] != "/contacts?resolve=1" || !strings.Contains(got["title"].(string), "Ines Varga") {
			t.Fatalf("push %v %+v", endpoint, got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("contacts to resolve never pushed")
	}
	service.handleContactsUnresolved(t.Context(), unresolved("bob", "contacts_unresolved"))
	admin := unresolved("alice", "contacts_unresolved")
	admin.AdminOnly = true
	service.handleContactsUnresolved(t.Context(), admin)
	select {
	case got := <-delivered:
		t.Fatalf("unexpected push: %+v", got)
	default:
	}
}
