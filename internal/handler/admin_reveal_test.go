package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAdminRevealShowsOnceToItsOwnSession(t *testing.T) {
	h := &Handler{}
	keepFor := func(session string) *http.Cookie {
		recorder := httptest.NewRecorder()
		h.setAdminReveal(recorder, session, "Lunch on Friday?")
		cookies := recorder.Result().Cookies()
		if len(cookies) != 1 || cookies[0].Name != adminRevealCookie || cookies[0].Value == "Lunch on Friday?" {
			t.Fatalf("reveal cookie = %+v", cookies)
		}
		return cookies[0]
	}
	keep := func() *http.Cookie { return keepFor("session-a") }
	take := func(cookie *http.Cookie, session string) (any, bool) {
		request := httptest.NewRequest(http.MethodGet, "/admin/service-accounts/sa-1", nil)
		request.AddCookie(cookie)
		return h.takeAdminReveal(httptest.NewRecorder(), request, session)
	}

	cookie := keep()
	if value, ok := take(cookie, "session-b"); ok {
		t.Fatalf("another session took %v", value)
	}
	// The other session used it up.
	if _, ok := take(cookie, "session-a"); ok {
		t.Fatal("reveal shown after another session asked for it")
	}

	cookie = keep()
	if value, ok := take(cookie, "session-a"); !ok || value != "Lunch on Friday?" {
		t.Fatalf("own session took %v, %v", value, ok)
	}
	if _, ok := take(cookie, "session-a"); ok {
		t.Fatal("reveal shown twice")
	}

	cookie = keep()
	adminReveals.Lock()
	reveal := adminReveals.byID[cookie.Value]
	reveal.expires = time.Now().Add(-time.Second)
	adminReveals.byID[cookie.Value] = reveal
	adminReveals.Unlock()
	if _, ok := take(cookie, "session-a"); ok {
		t.Fatal("expired reveal shown")
	}
	// A change made without a session, such as with a token, shows nothing.
	if _, ok := take(keepFor(""), ""); ok {
		t.Fatal("reveal shown without a session")
	}
}
