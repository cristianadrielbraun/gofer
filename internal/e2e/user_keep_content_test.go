package e2e

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestUserKeepContentDialog(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	alice, bob := f.accounts["alice"].ID, f.accounts["bob"].ID
	level := func(owner, account string) models.KeepContent {
		t.Helper()
		var got models.KeepContent
		if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
			var err error
			got, err = db.AccountKeepContent(t.Context(), owner, account)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	response := f.request("alice", http.MethodGet, "/api/accounts/"+alice+"/keep-content/manage", "")
	if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, `data-saved-value="when_opened"`) || !strings.Contains(body, "Last 90 days") {
		t.Fatal("open dialog", response.Code, body)
	}
	// Each other level has the text its confirm dialog shows.
	if body := response.Body.String(); !strings.Contains(body, `data-keep-content-confirm-for="all"`) || !strings.Contains(body, "Gofer keeps") {
		t.Fatal("confirm texts", body)
	}
	// The default level, stored empty, starts chosen.
	if body := response.Body.String(); !regexp.MustCompile(`<input[^>]* checked [^>]*value="when_opened"|<input[^>]*value="when_opened"[^>]* checked`).MatchString(body) {
		t.Fatal("when opened not chosen", body)
	}

	form := url.Values{"level": {string(models.KeepContentDays(90))}}.Encode()
	response = f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content", form)
	if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, `data-saved-value="days:90"`) || strings.Contains(body, `role="alert"`) {
		t.Fatal("choose 90 days", response.Code, body)
	}
	if got := level("alice", alice); got != models.KeepContentDays(90) {
		t.Fatalf("level = %q, want 90 days", got)
	}
	response = f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content", url.Values{"level": {"when_opened"}}.Encode())
	if response.Code != http.StatusOK || level("alice", alice) != models.KeepContentWhenOpened {
		t.Fatal("back to when opened", response.Code, response.Body.String())
	}
	f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content", form)

	// A level Gofer doesn't offer says so and keeps the one chosen before.
	response = f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content", url.Values{"level": {"days:7"}}.Encode())
	if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `data-saved-value="days:90"`) {
		t.Fatal("unknown level", response.Code, body)
	}

	if response := f.request("alice", http.MethodGet, "/api/accounts/"+alice+"/keep-content/progress", ""); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "data-keep-content-progress") {
		t.Fatal("progress", response.Code, response.Body.String())
	}
	if response := f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content/retry", ""); response.Code != http.StatusOK {
		t.Fatal("try again", response.Code, response.Body.String())
	}

	// Another person's account is not found, and keeps its level.
	for _, request := range []struct{ method, path, form string }{
		{http.MethodGet, "/keep-content/manage", ""},
		{http.MethodGet, "/keep-content/progress", ""},
		{http.MethodPost, "/keep-content", form},
		{http.MethodPost, "/keep-content/retry", ""},
	} {
		if response := f.request("alice", request.method, "/api/accounts/"+bob+request.path, request.form); response.Code != http.StatusNotFound {
			t.Fatal("foreign account", request.method, request.path, response.Code)
		}
	}
	if got := level("bob", bob); got != models.KeepContentWhenOpened {
		t.Fatalf("bob's level = %q, want unchanged", got)
	}
}
