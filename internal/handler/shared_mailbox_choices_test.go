package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestSharedMailboxChoices(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "victim-account", []string{"support@example.com", "sales@example.com"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	as := func(user string, req *http.Request) *httptest.ResponseRecorder {
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: user, Username: user}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	rec := as("owner", httptest.NewRequest(http.MethodGet, "/api/accounts/victim-account/shared-mailboxes", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-shared-mailbox="sales@example.com"`) || !strings.Contains(rec.Body.String(), `data-shared-mailbox="support@example.com"`) {
		t.Fatalf("panel = %d\n%s", rec.Code, rec.Body.String())
	}
	if rec := as("attacker", httptest.NewRequest(http.MethodGet, "/api/accounts/victim-account/shared-mailboxes", nil)); rec.Code != http.StatusNotFound {
		t.Fatalf("another user's panel = %d", rec.Code)
	}

	turnOff := func(user, email string) *httptest.ResponseRecorder {
		form := url.Values{"email": {email}, "enabled": {"false"}}
		req := httptest.NewRequest(http.MethodPost, "/api/accounts/victim-account/shared-mailboxes/enabled", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return as(user, req)
	}
	if rec := turnOff("attacker", "support@example.com"); rec.Code != http.StatusNotFound {
		t.Fatalf("another user turned a shared mailbox off: %d", rec.Code)
	}
	if rec := turnOff("owner", "nobody@example.com"); rec.Code != http.StatusNotFound {
		t.Fatalf("an unknown shared mailbox = %d", rec.Code)
	}
	if rec := turnOff("owner", "support@example.com"); rec.Code != 200 || !strings.Contains(rec.Body.String(), `data-shared-mailbox-enabled="false"`) {
		t.Fatalf("turn off = %d\n%s", rec.Code, rec.Body.String())
	}
	off, err := db.DisabledSharedMailboxes(ctx, "victim-account")
	if err != nil || !off["support@example.com"] || off["sales@example.com"] {
		t.Fatalf("turned off = %v, %v", off, err)
	}
	// Its identity is no longer offered.
	identities, err := db.ListAccountIdentitiesInternal(ctx, "victim-account")
	if err != nil {
		t.Fatal(err)
	}
	for _, identity := range identities {
		if identity.Email == "support@example.com" && (identity.Usable() || identity.SharedState != "mailbox_off") {
			t.Fatalf("identity of a turned off mailbox = %+v", identity)
		}
	}

	// The account's menu opens the list in a dialog of its own. Each
	// mailbox's switch is labelled by the name it shows, so that it follows
	// a new name.
	rec = as("owner", httptest.NewRequest(http.MethodGet, "/api/accounts/victim-account/shared-mailboxes/manage", nil))
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `id="shared-mailboxes-dialog"`) || !strings.Contains(body, `data-shared-mailbox="support@example.com"`) ||
		!sharedMailboxSwitchLabelled(body, "support@example.com", "Support") {
		t.Fatalf("dialog = %d\n%s", rec.Code, body)
	}
	if rec := as("attacker", httptest.NewRequest(http.MethodGet, "/api/accounts/victim-account/shared-mailboxes/manage", nil)); rec.Code != http.StatusNotFound {
		t.Fatalf("another user's dialog = %d", rec.Code)
	}
	// On an IMAP account each mailbox in use opens its folder roles; one
	// turned off has no folders to give roles to. JMAP servers name them.
	if !strings.Contains(body, `data-shared-mailbox-folder-roles="sales@example.com"`) || !strings.Contains(body, `/folder-roles/manage?mailbox=sales%40example.com`) ||
		!strings.Contains(body, `aria-labelledby="shared-mailboxes-panel-victim-account-0-roles shared-mailboxes-panel-victim-account-0-name"`) || strings.Contains(body, `data-shared-mailbox-folder-roles="support@example.com"`) {
		t.Fatalf("folder roles buttons:\n%s", body)
	}
	if _, err := db.Write().Exec(`UPDATE accounts SET provider = 'jmap' WHERE id = 'victim-account'`); err != nil {
		t.Fatal(err)
	}
	if body := as("owner", httptest.NewRequest(http.MethodGet, "/api/accounts/victim-account/shared-mailboxes/manage", nil)).Body.String(); strings.Contains(body, "data-shared-mailbox-folder-roles") {
		t.Fatalf("JMAP account offers folder roles:\n%s", body)
	}
}

func TestSharedMailboxPanelSaysWhenNoneAreFound(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	get := func(url string) string {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner", Username: "owner"}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s = %d", url, rec.Code)
		}
		return rec.Body.String()
	}
	// Not looked for yet: it searches, then says none was looked for.
	if body := get("/api/accounts/victim-account/shared-mailboxes?poll=3"); !strings.Contains(body, "hx-trigger=\"load delay:2s\"") {
		t.Fatalf("panel before any look does not keep searching:\n%s", body)
	}
	if body := get("/api/accounts/victim-account/shared-mailboxes?poll=0"); strings.Contains(body, "hx-trigger") || !strings.Contains(body, "data-shared-mailboxes-empty") {
		t.Fatalf("panel after its polls:\n%s", body)
	}
	// Looked for, and none found: it says so at once.
	if _, _, err := db.ApplySharedMailboxDiscovery(t.Context(), "victim-account", nil, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if body := get("/api/accounts/victim-account/shared-mailboxes?poll=3"); strings.Contains(body, "hx-trigger=\"load delay:2s\"") {
		t.Fatalf("panel keeps searching after a look found none:\n%s", body)
	}
	// Asked to look again, it searches until a newer look.
	if body := get(fmt.Sprintf("/api/accounts/victim-account/shared-mailboxes?poll=3&since=%d", time.Now().Add(time.Minute).UnixNano())); !strings.Contains(body, "hx-trigger=\"load delay:2s\"") {
		t.Fatalf("panel does not wait for a newer look:\n%s", body)
	}
}

// sharedMailboxSwitchLabelled says whether the dialog's row for address has
// an on/off switch labelled by the name shown in the row.
func sharedMailboxSwitchLabelled(body, address, name string) bool {
	row, _, _ := strings.Cut(body[strings.Index(body, `data-shared-mailbox="`+address+`"`)+1:], `</li>`)
	nameID, _, found := strings.Cut(row[strings.Index(row, `<span id="`)+len(`<span id="`):], `"`)
	return found && strings.Contains(row, `role="switch"`) && strings.Contains(row, `aria-labelledby="`+nameID+`"`) &&
		strings.Contains(row, `id="`+nameID+`" class="block truncate text-sm font-medium text-foreground">`+name+`</span>`)
}

func TestOutlookSharedMailboxPanel(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	if _, err := db.Write().Exec(`UPDATE accounts SET provider='outlook' WHERE id='victim-account'`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/accounts/victim-account/shared-mailboxes/manage", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner", Username: "owner"}))
	req.SetPathValue("id", "victim-account")
	rec := httptest.NewRecorder()
	h.handleManageSharedMailboxes(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "Personal Microsoft accounts") {
		t.Error("missing consumer account limitation")
	}
	if rec.Code != 200 || strings.Contains(body, "data-shared-mailboxes-discover") || !strings.Contains(body, "data-outlook-shared") || strings.Contains(body, "hx-trigger=\"load delay:2s\"") {
		t.Fatalf("Outlook panel missing manual setup: %d", rec.Code)
	}
}

// Discovery can fail before the mailbox has a single folder in the sidebar.
// The existing settings panel must still show the warning, only to the owner.
func TestOutlookSharedFirstPollWarning(t *testing.T) {
	f := newUserOAuthFixture(t, nil)
	const box = "sales@example.com"
	for _, owner := range []string{"alice", "bob"} {
		assertOAuthSuccess(t, f.callback(owner, "outlook", f.start(t, owner, "outlook", "add"), owner+"-grant"))
		id := f.accounts(t, owner)[0].ID
		if err := f.h.userStorage.WithUser(t.Context(), owner, func(db *storage.DB) error {
			if _, err := db.SyncSharedMailboxes(t.Context(), id, []string{box, "help@example.com"}, false, time.Now()); err != nil {
				return err
			}
			if owner == "alice" {
				return db.MarkLabelSyncError(t.Context(), id, "outlook-shared", box, errors.New("private-fixture"))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		render := func(want bool) {
			t.Helper()
			req := f.request(owner, "GET", "/api/accounts/"+id+"/shared-mailboxes/manage", "")
			req.SetPathValue("id", id)
			rec := httptest.NewRecorder()
			req = req.WithContext(i18n.WithLocale(req.Context(), "de"))
			f.h.auth.Middleware(http.HandlerFunc(f.h.handleManageSharedMailboxes)).ServeHTTP(rec, req)
			html := rec.Body.String()
			if rec.Code != 200 || !strings.Contains(html, box) || strings.Contains(html, `data-shared-mailbox-stale="`+box+`"`) != want || strings.Contains(html, "data-shared-mailbox-stale=\"help@example.com\"") || strings.Contains(html, "private-fixture") {
				t.Errorf("owner %s, expected warning=%t, status=%d", owner, want, rec.Code)
			}
			if want && !strings.Contains(html, i18n.T(req.Context(), "mail.shared_mailboxes.stale")) {
				t.Error("missing translated warning")
			}
		}
		render(owner == "alice")
		if owner == "alice" {
			if err := f.h.userStorage.WithUser(t.Context(), owner, func(db *storage.DB) error { return db.SetSharedMailboxEnabled(t.Context(), id, box, false) }); err != nil {
				t.Fatal(err)
			}
			render(false)
		}
	}
}
