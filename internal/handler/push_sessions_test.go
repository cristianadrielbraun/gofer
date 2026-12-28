package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
)

// A browser registers for notifications with the session it is signed in
// with, and signing out there or from another browser ends them.
func TestNotificationsStopWhenTheBrowserSignsOut(t *testing.T) {
	handler, manager, mux, current, other := passwordSecurityStack(t)
	stack := manager.Middleware(mux)
	register := func(session *auth.Session, name string) int {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/push/subscription", strings.NewReader(`{"endpoint":"https://push.example/`+name+`","keys":{"p256dh":"synthetic-public","auth":"synthetic-auth"}}`))
		request.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
		recorder := httptest.NewRecorder()
		stack.ServeHTTP(recorder, request)
		return recorder.Code
	}
	post := func(session *auth.Session, path string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{auth.CSRFFormFieldName: {csrfProofForSession(t, manager, session.Token, path)}}
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
		recorder := httptest.NewRecorder()
		stack.ServeHTTP(recorder, request)
		return recorder
	}
	requireDevices := func(names ...string) {
		t.Helper()
		subs, err := handler.db.ListWebPushSubscriptions(t.Context(), "person")
		if err != nil || len(subs) != len(names) {
			t.Fatalf("devices = %+v, %v, want %v", subs, err, names)
		}
		for i, name := range names {
			if subs[i].Endpoint != "https://push.example/"+name {
				t.Fatalf("devices = %+v, want %v", subs, names)
			}
		}
	}
	if code := register(current, "current"); code != http.StatusOK {
		t.Fatalf("register = %d", code)
	}
	if code := register(other, "other"); code != http.StatusOK {
		t.Fatalf("register = %d", code)
	}

	if response := post(other, "/auth/logout"); response.Code != http.StatusSeeOther {
		t.Fatalf("logout = %d %q", response.Code, response.Body.String())
	}
	requireDevices("current")
	if code := register(other, "other"); code == http.StatusOK {
		t.Fatal("a signed-out browser registered again")
	}

	// A device keeps its notifications when its session runs out of time, so
	// signing out the others is offered while there is one.
	offered := func() bool {
		t.Helper()
		page := getPasswordSecurityPage(t, manager, mux, current.Token)
		if page.Code != http.StatusOK {
			t.Fatalf("security page = %d", page.Code)
		}
		return strings.Contains(page.Body.String(), securitySessionRevokeOthersPath)
	}
	if offered() {
		t.Fatal("signing out other sessions offered without any")
	}
	expired, err := manager.CreateAuthenticatedSession(t.Context(), "person", "old phone", auth.AuthenticationMethodPassword, auth.AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	if code := register(expired, "old-phone"); code != http.StatusOK {
		t.Fatalf("register = %d", code)
	}
	if _, err := handler.db.Write().ExecContext(t.Context(), `DELETE FROM sessions WHERE id = ?`, expired.ID); err != nil {
		t.Fatal(err)
	}
	if !offered() {
		t.Fatal("signing out other sessions not offered while another device gets notifications")
	}
	if response := post(current, securitySessionRevokeOthersPath); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/settings/security?other_sessions_revoked=1" {
		t.Fatalf("sign out others = %d %q", response.Code, response.Header().Get("Location"))
	}
	requireDevices("current")
	if offered() {
		t.Fatal("signing out other sessions still offered")
	}
}
