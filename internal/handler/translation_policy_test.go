package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// Translating sends a message's text to the service, so it's refused,
// before anything is sent, with a service the person's policies don't
// allow. Others go on translating.
func TestTranslationFollowsThePoliciesServices(t *testing.T) {
	f := newOwnedMessageContentFixture(t)
	var sent atomic.Int32
	f.h.googleTranslator = contentTranslationConnector(t, func(*http.Request) { sent.Add(1) })
	// The Default policy allows no service; Bob's own policy allows Google's.
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, '[]', CURRENT_TIMESTAMP)`, []any{policy.DefaultID, policy.TranslationProviders.Key}},
		{`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-office', ?, '["google_web_basic"]', CURRENT_TIMESTAMP)`, []any{policy.TranslationProviders.Key}},
		{`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-office', 'user', 'bob', CURRENT_TIMESTAMP)`, nil},
		// What the console does after a change, so policies read before
		// it aren't kept.
		{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}},
	} {
		if _, err := f.system.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.query, err)
		}
	}

	refused := "Your administrator doesn&#39;t allow translating messages with this service."
	r := httptest.NewRecorder()
	f.h.handleUserTranslateMessage(r, ownedContentRequest("alice", "/api/messages/1/translate", `{}`))
	if r.Code != http.StatusForbidden || !strings.Contains(r.Body.String(), "Your administrator doesn't allow translating messages with this service.") {
		t.Fatalf("Alice's translation = %d %q", r.Code, r.Body.String())
	}
	r = httptest.NewRecorder()
	f.h.handleUserTranslatedEmailBody(r, ownedContentRequest("alice", "/email/1/body/translated", ""))
	if r.Code != http.StatusForbidden || !strings.Contains(r.Body.String(), refused) || strings.Contains(r.Body.String(), "alice private body") {
		t.Fatalf("Alice's translated document = %d %q", r.Code, r.Body.String())
	}
	if sent.Load() != 0 {
		t.Fatalf("Alice's refused translations sent %d requests", sent.Load())
	}

	r = httptest.NewRecorder()
	f.h.handleUserTranslateMessage(r, ownedContentRequest("bob", "/api/messages/1/translate", `{}`))
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), "translated-de") || sent.Load() == 0 {
		t.Fatalf("Bob's translation = %d %q", r.Code, r.Body.String())
	}
}

// The Default policy's Compose and display area chooses the translation
// services, and a choice of none is allowed: it turns translating off.
// A named policy can do the same with "Only these services".
func TestPoliciesChooseTranslationServices(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	key := policy.TranslationProviders.Key
	area := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabComposeDisplay), sessionCookie).Body.String()
	}
	shown := area()
	for _, want := range []string{">Compose and display<", "Translation services", `data-admin-policy-section="compose-display"`} {
		if !strings.Contains(shown, want) {
			t.Fatalf("the area lacks %s: %q", want, shown)
		}
	}
	if got := policyRowValue(t, shown, key); got != "Every service" {
		t.Fatalf("the row = %q", got)
	}
	action := views.AdminPolicySettingPath(key)
	choose := func(options ...string) *http.Response {
		t.Helper()
		form := formFields(t, getSecuritySettingsPath(t, stack, action, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
		form["option"] = options
		return postSecuritySettings(t, stack, action, form, sessionCookie).Result()
	}
	if saved := choose(); saved.StatusCode != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != "[]" {
		t.Fatalf("no service = %d, stored %s", saved.StatusCode, storedPolicyValue(t, db, policy.DefaultID, key))
	}
	if got := policyRowValue(t, area(), key); got != "None: translating isn't allowed" {
		t.Fatalf("after no service the row = %q", got)
	}
	if saved := choose("google_web_basic"); saved.StatusCode != http.StatusSeeOther || storedPolicyValue(t, db, policy.DefaultID, key) != `["google_web_basic"]` {
		t.Fatalf("Google's = %d, stored %s", saved.StatusCode, storedPolicyValue(t, db, policy.DefaultID, key))
	}

	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	named := views.AdminNamedPolicySettingPath("p-office", key)
	form := formFields(t, getSecuritySettingsPath(t, stack, named, sessionCookie).Body.String(), `data-admin-policy-form="`+key+`"`)
	form.Set("value", "set")
	delete(form, "option")
	if saved := postSecuritySettings(t, stack, named, form, sessionCookie); saved.Code != http.StatusSeeOther || storedPolicyValue(t, db, "p-office", key) != "[]" {
		t.Fatalf("Only these with none = %d, stored %s", saved.Code, storedPolicyValue(t, db, "p-office", key))
	}
}

// Pages learn from the request whether the signed-in person may translate,
// from their policies, worked out only when a page asks.
func TestLocaleMiddlewareSaysWhetherPeopleMayTranslate(t *testing.T) {
	f := newOwnedMessageContentFixture(t)
	if _, err := f.system.Write().Exec(`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, policy.DefaultID); err != nil {
		t.Fatal(err)
	}
	allowed := func() bool {
		t.Helper()
		var got bool
		f.h.LocaleMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got = views.TranslationAllowed(r.Context())
		})).ServeHTTP(httptest.NewRecorder(), ownedContentRequest("alice", "/", ""))
		return got
	}
	if !allowed() {
		t.Fatal("with every service allowed, translating isn't")
	}
	if _, err := f.system.Write().Exec(`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES (?, ?, '[]', CURRENT_TIMESTAMP)`, policy.DefaultID, policy.TranslationProviders.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := f.system.Write().Exec(`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, directory.RevisionPolicy); err != nil {
		t.Fatal(err)
	}
	if allowed() {
		t.Fatal("with no service allowed, translating is")
	}
}
