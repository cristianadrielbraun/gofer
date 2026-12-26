package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// checkRemoteImages reads a message's body page: whether its remote image
// shows, whether the page is told that images are blocked, and whether it is
// told that they show without asking.
func checkRemoteImages(t *testing.T, when string, rec *httptest.ResponseRecorder, shows, blocked, withoutAsking bool) {
	t.Helper()
	page := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status = %d body = %q", when, rec.Code, page)
	}
	if got := strings.Contains(page, ` src="/api/message-file/`); got != shows {
		t.Errorf("%s: image shows = %v, want %v: %s", when, got, shows, page)
	}
	if got := strings.Contains(page, "remoteContentBlocked"); got != blocked {
		t.Errorf("%s: page told that images are blocked = %v, want %v", when, got, blocked)
	}
	if got := strings.Contains(page, "remoteContentShown"); got != withoutAsking {
		t.Errorf("%s: page told that images show without asking = %v, want %v", when, got, withoutAsking)
	}
}

func TestOwnedRemoteImagesFollowTheSettingUntilTheSenderIsBlocked(t *testing.T) {
	f := newOwnedMessageContentFixture(t)
	f.h.googleTranslator = contentTranslationConnector(t, nil)
	f.h.remoteResourceDownloader = func(context.Context, string) ([]byte, error) { return []byte("owned image"), nil }
	for _, owner := range []string{"alice", "bob"} {
		rec := httptest.NewRecorder()
		f.h.handleUserTranslateMessage(rec, ownedContentRequest(owner, "/api/messages/1/translate", `{}`))
		if rec.Code != http.StatusOK {
			t.Fatal(owner, rec.Code, rec.Body.String())
		}
	}
	setting := func(value string) {
		t.Helper()
		if err := f.h.withUserDB(t.Context(), "alice", func(db *storage.DB) error {
			return db.SetUISettings(t.Context(), "alice", map[string]string{storage.RemoteImagesSetting: value})
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when, owner, query string, shows, blocked, withoutAsking bool) {
		t.Helper()
		body := httptest.NewRecorder()
		f.h.handleUserEmailBody(body, ownedContentRequest(owner, "/email/1/body?theme=light"+query, ""))
		checkRemoteImages(t, when, body, shows, blocked, withoutAsking)
		translated := httptest.NewRecorder()
		f.h.handleUserTranslatedEmailBody(translated, ownedContentRequest(owner, "/email/1/body/translated?theme=light"+query, ""))
		checkRemoteImages(t, when+", translated", translated, shows, blocked, withoutAsking)
	}

	check("by default", "alice", "", false, true, false)
	check("loaded once", "alice", "&remote=true", true, false, false)
	setting(storage.RemoteImagesAlways)
	check("always", "alice", "", true, false, true)
	check("another person", "bob", "", false, true, false)

	// Allowing the sender saves the images, and blocking them hides the
	// saved ones too.
	setting(storage.RemoteImagesAsk)
	rec := httptest.NewRecorder()
	f.h.handleUserAllowRemoteContent(rec, ownedContentRequest("alice", "/api/remote-content/1/allow", `{"mode":"sender"}`))
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body.String())
	}
	check("sender allowed", "alice", "", true, false, true)
	setting(storage.RemoteImagesAlways)
	rec = httptest.NewRecorder()
	f.h.handleBlockRemoteSender(rec, ownedContentRequest("alice", "/api/remote-content/1/block-sender", " "))
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body.String())
	}
	check("sender blocked", "alice", "", false, true, false)
	check("sender blocked, loaded once", "alice", "&remote=true", true, false, false)
}

// The same with mail in one shared database.
func TestRemoteImagesFollowTheSettingUntilTheSenderIsBlocked(t *testing.T) {
	fixture := newMessageActionOwnershipFixture(t)
	fixture.handler.messageFileKey = newMessageFileKey()
	id := strconv.FormatInt(fixture.victimMessageID, 10)
	mux := http.NewServeMux()
	fixture.handler.RegisterRoutes(mux)
	send := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, ownerRequest(httptest.NewRequest(method, path, nil)))
		return rec
	}
	body := "/email/" + id + "/body?theme=light"

	checkRemoteImages(t, "by default", send(http.MethodGet, body), false, true, false)
	checkRemoteImages(t, "loaded once", send(http.MethodGet, body+"&remote=true"), true, false, false)
	if err := fixture.db.SetUISettings(t.Context(), "owner", map[string]string{storage.RemoteImagesSetting: storage.RemoteImagesAlways}); err != nil {
		t.Fatal(err)
	}
	checkRemoteImages(t, "always", send(http.MethodGet, body), true, false, true)

	if rec := send(http.MethodPost, "/api/remote-content/"+id+"/block-sender"); rec.Code != http.StatusOK {
		t.Fatalf("block sender = %d %q", rec.Code, rec.Body.String())
	}
	checkRemoteImages(t, "sender blocked", send(http.MethodGet, body), false, true, false)
}
