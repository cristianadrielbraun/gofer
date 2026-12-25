package e2e

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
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
	if body := response.Body.String(); !regexp.MustCompile(`role="option"[^>]*data-templ-value="when_opened"[^>]* data-selected`).MatchString(body) {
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
	if response := f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content/over-limit", ""); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "data-keep-content-progress") {
		t.Fatal("download over the limit", response.Code, response.Body.String())
	}

	// How long opened mail stays is chosen in the same dialog, and saved
	// beside the level.
	opened := func(owner, account string) models.KeepOpened {
		t.Helper()
		var got models.KeepOpened
		if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
			var err error
			got, err = db.AccountKeepOpened(t.Context(), owner, account)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	body := f.request("alice", http.MethodGet, "/api/accounts/"+alice+"/keep-content/manage", "").Body.String()
	for _, want := range []string{`data-saved-opened="always"`, `data-keep-opened-choice`, `data-keep-opened-confirm-for="days:30"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("dialog without %s: %s", want, body)
		}
	}
	form = url.Values{"level": {"days:90"}, "opened": {"days:30"}}.Encode()
	response = f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content", form)
	if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, `data-saved-opened="days:30"`) || !strings.Contains(body, `data-saved-value="days:90"`) || strings.Contains(body, `role="alert"`) {
		t.Fatal("choose 30 days for opened mail", response.Code, body)
	}
	if got := opened("alice", alice); got != models.KeepOpenedDays(30) || level("alice", alice) != models.KeepContentDays(90) {
		t.Fatalf("saved %q and %q, want 30 days and the level unchanged", got, level("alice", alice))
	}

	// Another person's account is not found, and keeps its level.
	for _, request := range []struct{ method, path, form string }{
		{http.MethodGet, "/keep-content/manage", ""},
		{http.MethodGet, "/keep-content/progress", ""},
		{http.MethodPost, "/keep-content", form},
		{http.MethodPost, "/keep-content/retry", ""},
		{http.MethodPost, "/keep-content/over-limit", ""},
	} {
		if response := f.request("alice", request.method, "/api/accounts/"+bob+request.path, request.form); response.Code != http.StatusNotFound {
			t.Fatal("foreign account", request.method, request.path, response.Code)
		}
	}
	if got := level("bob", bob); got != models.KeepContentWhenOpened || opened("bob", bob) != models.KeepOpenedAlways {
		t.Fatalf("bob's level = %q, opened = %q, want both unchanged", got, opened("bob", bob))
	}
}

// Reading a message records that it was opened, whether it was on disk
// already or not; resting the pointer on it doesn't.
func TestUserReadingMailRecordsThatItWasOpened(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	f.useIMAPServer(t, newRoutedIMAPServer(t))
	opened := func(owner string) (dates int) {
		t.Helper()
		if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
			return db.Read().QueryRow(`SELECT COUNT(*) FROM opened_messages WHERE message_id = 1 AND found = 0`).Scan(&dates)
		}); err != nil {
			t.Fatal(err)
		}
		return dates
	}
	for _, owner := range []string{"alice", "bob"} {
		if err := f.imap.Sync(t.Context(), owner, f.accounts[owner].ID); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if r := f.request("alice", http.MethodPost, "/api/messages/1/prefetch-body", ""); r.Code != http.StatusNoContent {
			t.Fatal("prefetch", r.Code, r.Body.String())
		}
	}
	if opened("alice") != 0 {
		t.Fatal("resting the pointer on a message counted as opening it")
	}
	for _, owner := range []string{"alice", "bob"} { // Bob's isn't on disk yet.
		if r := f.request(owner, http.MethodGet, "/email/1/body", ""); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), owner+"bodyuniquetoken") {
			t.Fatal("read", owner, r.Code, r.Body.String())
		}
		if opened(owner) != 1 {
			t.Fatalf("%s read a message and it isn't recorded", owner)
		}
	}
}

func TestUserFolderKeepContent(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	alice, bob := f.accounts["alice"].ID, f.accounts["bob"].ID
	for owner, account := range map[string]string{"alice": alice, "bob": bob} {
		if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
			for _, folder := range [][2]string{{"inbox", "Inbox"}, {"trash", "Trash"}} {
				if _, err := db.Write().Exec(`INSERT INTO folders(id, account_id, remote_id, name, role) VALUES (?, ?, ?, ?, ?)`, account+"-"+folder[0], account, folder[1], folder[1], folder[0]); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	choice := func(folder string) models.FolderKeepContent {
		t.Helper()
		var got models.FolderKeepContent
		if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
			var err error
			got, err = db.FolderKeepContent(t.Context(), "alice", folder)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// A switch turned off sends no value at all.
	keep := func(folder, value string) *httptest.ResponseRecorder {
		form := ""
		if value == "on" {
			form = url.Values{"keep": {value}}.Encode()
		}
		return f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/folders/"+folder+"/keep-content", form)
	}

	// Keeping only what's opened, the dialog says nothing about it.
	if body := f.request("alice", http.MethodGet, "/api/accounts/"+alice+"/folders/manage", "").Body.String(); strings.Contains(body, "data-folders-keep-content") || strings.Contains(body, "data-folder-kept") {
		t.Fatal("kept mail shown while keeping only what's opened", body)
	}
	f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content", url.Values{"level": {"days:90"}}.Encode())
	body := f.request("alice", http.MethodGet, "/api/accounts/"+alice+"/folders/manage", "").Body.String()
	if !strings.Contains(body, "data-folders-keep-content") || !strings.Contains(body, "the last 90 days") || !strings.Contains(body, "Not kept locally") || !strings.Contains(body, "All kept locally") || !strings.Contains(body, `data-folder-keep-content="`+alice+`-trash"`) {
		t.Fatal("kept mail not shown", body)
	}
	// Every folder's row says what is kept (the fixture's own Inbox too),
	// and only Trash is left out.
	if n := strings.Count(body, "data-folder-kept-row"); n != 3 {
		t.Fatalf("%d rows say what is kept, want 3", n)
	}
	if n := strings.Count(body, "data-folder-not-kept"); n != 1 {
		t.Fatalf("%d rows marked not kept, want only Trash", n)
	}

	inbox, trash := alice+"-inbox", alice+"-trash"
	for _, step := range []struct {
		folder, keep string
		want         models.FolderKeepContent
	}{
		{trash, "on", models.FolderKeepContentOn},
		{trash, "off", models.FolderKeepContentAccount},
		{inbox, "off", models.FolderKeepContentOff},
		{inbox, "on", models.FolderKeepContentAccount},
	} {
		if response := keep(step.folder, step.keep); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `id="folders-panel"`) {
			t.Fatal("keep", step.folder, step.keep, response.Code, response.Body.String())
		}
		if got := choice(step.folder); got != step.want {
			t.Fatalf("%s %s: stored %q, want %q", step.folder, step.keep, got, step.want)
		}
	}

	// Another person's folder isn't found, under either account.
	for _, path := range []string{"/api/accounts/" + alice + "/folders/" + bob + "-inbox/keep-content", "/api/accounts/" + bob + "/folders/" + bob + "-inbox/keep-content"} {
		if response := f.request("alice", http.MethodPost, path, "keep=off"); response.Code != http.StatusNotFound {
			t.Fatal("foreign folder", path, response.Code)
		}
	}
}

// An administrator's policy shows in the Keep mail dialog, as levels that
// can't be chosen and a note, and the routes refuse what it doesn't allow.
// Someone without the policy isn't limited.
func TestUserKeepContentFollowsPolicies(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	alice, bob := f.accounts["alice"].ID, f.accounts["bob"].ID
	for _, statement := range []string{
		`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-keep', 'Keep', 'keep', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-keep', 'mail.max_keep_content', '"days:30"', CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-keep', 'mail.keep_content_over_limit', 'false', CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-keep', 'user', 'alice', CURRENT_TIMESTAMP)`,
		`INSERT INTO admin_revisions (name, revision) VALUES ('policy', 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`,
	} {
		if _, err := f.system.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}

	response := f.request("alice", http.MethodGet, "/api/accounts/"+alice+"/keep-content/manage", "")
	body := response.Body.String()
	if response.Code != http.StatusOK || !strings.Contains(body, "data-keep-content-limit") || !strings.Contains(body, "Your administrator allows keeping up to “Last 30 days”.") {
		t.Fatal("alice's dialog has no limit note", response.Code, body)
	}
	if got := strings.Count(body, "data-keep-content-not-allowed"); got != 3 {
		t.Fatalf("%d levels can't be chosen, want 90 days, 365 days and everything", got)
	}

	response = f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content", url.Values{"level": {"days:90"}}.Encode())
	if body := response.Body.String(); response.Code != http.StatusOK || !strings.Contains(body, "Your administrator doesn&#39;t allow keeping this much mail.") || !strings.Contains(body, `data-saved-value="when_opened"`) {
		t.Fatal("choosing more than allowed", response.Code, body)
	}
	if response := f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content", url.Values{"level": {"days:30"}}.Encode()); !strings.Contains(response.Body.String(), `data-saved-value="days:30"`) {
		t.Fatal("choosing the limit", response.Code, response.Body.String())
	}
	if response := f.request("alice", http.MethodPost, "/api/accounts/"+alice+"/keep-content/over-limit", ""); response.Code != http.StatusForbidden {
		t.Fatal("download over the limit when not allowed", response.Code, response.Body.String())
	}

	response = f.request("bob", http.MethodGet, "/api/accounts/"+bob+"/keep-content/manage", "")
	if body := response.Body.String(); response.Code != http.StatusOK || strings.Contains(body, "data-keep-content-limit") || strings.Contains(body, "data-keep-content-not-allowed") {
		t.Fatal("bob's dialog is limited", response.Code, body)
	}
}

// Local folders keep all their mail and contacts-and-calendar accounts have
// none, so neither opens the Keep mail dialog or takes a level.
func TestUserKeepContentLeavesOutAccountsWithoutAChoice(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	if err := f.routing.EnsureLocalFolders(t.Context(), "alice"); err != nil {
		t.Fatal(err)
	}
	dav, err := f.accountStore.CreateAccount(t.Context(), "alice", &models.CreateAccountRequest{Provider: providers.ProviderDAV, DisplayName: "Calendars", Username: "alice-dav", Password: "synthetic-only"})
	if err != nil {
		t.Fatal(err)
	}
	var local string
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		var err error
		local, err = db.LocalFoldersAccountIDForUser(t.Context(), "alice")
		return err
	}); err != nil || local == "" {
		t.Fatalf("Local folders = %q (%v)", local, err)
	}
	for _, account := range []string{local, dav.ID} {
		if response := f.request("alice", http.MethodGet, "/api/accounts/"+account+"/keep-content/manage", ""); response.Code != http.StatusNotFound {
			t.Errorf("%s dialog = %d, want not found", account, response.Code)
		}
		if response := f.request("alice", http.MethodPost, "/api/accounts/"+account+"/keep-content", url.Values{"level": {"all"}}.Encode()); response.Code != http.StatusNotFound {
			t.Errorf("%s level = %d, want not found", account, response.Code)
		}
		var level string
		if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
			return db.Read().QueryRow(`SELECT COALESCE(keep_content, '') FROM accounts WHERE id = ?`, account).Scan(&level)
		}); err != nil || level != "" {
			t.Errorf("%s stored %q (%v), want nothing", account, level, err)
		}
	}
}
