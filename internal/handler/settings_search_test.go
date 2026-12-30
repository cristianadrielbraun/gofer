package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/views"
)

// Search lists only the settings a person has, which their policies decide.
func TestSettingsSearchFollowsEachPersonsPolicies(t *testing.T) {
	f := newUserOAuthFixture(t, nil)
	search := func(owner string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		f.h.auth.Middleware(http.HandlerFunc(f.h.handleSettingsSearch)).ServeHTTP(rec, f.request(owner, http.MethodGet, views.SettingsSearchPath, ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s's search = %d %q", owner, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	const proxies, sessions, exceptions = `href="/settings/security#own-proxies"`, `href="/settings/security#sessions"`, `href="/settings/security#mail-security"`
	if err := f.h.mailAllowlistDB().SetPeopleMayAddOutboundProxies(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if body := search("alice"); strings.Contains(body, proxies) || strings.Contains(body, exceptions) || !strings.Contains(body, sessions) {
		t.Fatalf("without proxies: %s", body)
	}
	if err := f.h.mailAllowlistDB().SetPeopleMayAddOutboundProxies(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if body := search("alice"); !strings.Contains(body, proxies) {
		t.Fatalf("with proxies: %s", body)
	}
}

// The list's address isn't taken for a Settings section.
func TestSettingsSearchRoute(t *testing.T) {
	h, _ := newAccountOwnershipTestHandler(t)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, views.SettingsSearchPath, nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/settings/regional#week-start"`) {
		t.Fatalf("search = %d %q", rec.Code, rec.Body.String())
	}
}
