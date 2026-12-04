package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// While the policies don't allow Web Push, the page gets no key to sign
// the browser up with its push service, and setting up or testing a device
// is refused. Pages are told, for Settings to say why.
func TestWebPushSetupFollowsThePolicies(t *testing.T) {
	f := newOwnedMessageContentFixture(t)
	f.h.vapidPublicKey = "synthetic-public-key"
	tested := 0
	f.h.testPush = func(context.Context, string, string) error { tested++; return nil }
	device := `{"endpoint":"https://push.example.test/alice","keys":{"p256dh":"synthetic-public","auth":"synthetic-auth"}}`
	serve := func(handler http.HandlerFunc, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		f.h.LocaleMiddleware(handler).ServeHTTP(rec, ownedContentRequest("alice", path, body))
		return rec
	}
	allowedOnPages := func() bool {
		t.Helper()
		var got bool
		serve(func(_ http.ResponseWriter, r *http.Request) { got = views.WebPushAllowed(r.Context()) }, "/", "")
		return got
	}
	if key := serve(f.h.handlePushVAPIDPublicKey, "/api/push/vapid-public-key", ""); !strings.Contains(key.Body.String(), "synthetic-public-key") || !allowedOnPages() {
		t.Fatalf("by default the key = %q", key.Body.String())
	}

	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, 'false', CURRENT_TIMESTAMP)`, []any{policy.DefaultID, policy.WebPush.Key}},
		{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}},
	} {
		if _, err := f.system.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if key := serve(f.h.handlePushVAPIDPublicKey, "/api/push/vapid-public-key", "").Body.String(); strings.Contains(key, "synthetic-public-key") || !strings.Contains(key, `"not_allowed":true`) {
		t.Fatalf("while not allowed the key = %q", key)
	}
	if saved := serve(f.h.handleSavePushSubscription, "/api/push/subscription", device); saved.Code != http.StatusForbidden || !strings.Contains(saved.Body.String(), "Your administrator doesn't allow Web Push notifications.") {
		t.Fatalf("set up a device while not allowed: %d %q", saved.Code, saved.Body.String())
	}
	if test := serve(f.h.handleTestPush, "/api/push/test", `{"endpoint":"https://push.example.test/alice"}`); test.Code != http.StatusForbidden || tested != 0 {
		t.Fatalf("test while not allowed: %d, sent %d", test.Code, tested)
	}
	if allowedOnPages() {
		t.Fatal("pages say Web Push is allowed")
	}
}
