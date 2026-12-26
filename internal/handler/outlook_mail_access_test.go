package handler

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const graphSMTPSend = "https://graph.microsoft.com/SMTP.Send"

var authorizeFormPattern = regexp.MustCompile(`(?s)<form[^>]*action="/api/accounts/oauth2/authorize"[^>]*>.*?</form>`)

// outlookConsentFixture is alice's Outlook account, connected through
// device sign-in. Its Microsoft grants what each device sign-in asked for.
type outlookConsentFixture struct {
	*userOAuthFixture
	id string

	mu sync.Mutex
	// asked is what the last device sign-in asked to allow.
	asked string
	// added is what the account's first device sign-in asked to allow.
	added string
}

func newOutlookConsentFixture(t *testing.T) *outlookConsentFixture {
	t.Helper()
	p := &outlookConsentFixture{}
	p.userOAuthFixture = newUserOAuthFixtureWithConfig(t, p.serveMicrosoft, func(cfg *mailauth.Config) {
		cfg.MicrosoftDeviceCode = true
		cfg.MicrosoftClient.Endpoint.DeviceAuthURL = strings.TrimSuffix(cfg.MicrosoftClient.Endpoint.TokenURL, "/token") + "/devicecode"
	})
	if result := p.devicePoll(t, "alice", p.start(t, "alice", "outlook", "add")); result["status"] != "done" {
		t.Fatalf("add: %v", result)
	}
	p.id, p.added = p.accounts(t, "alice")[0].ID, p.lastAsked()
	return p
}

func (p *outlookConsentFixture) serveMicrosoft(w http.ResponseWriter, r *http.Request) bool {
	_ = r.ParseForm()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.URL.Path == "/devicecode":
		p.mu.Lock()
		p.asked = r.FormValue("scope")
		p.mu.Unlock()
		_, _ = w.Write([]byte(`{"device_code":"device-secret","user_code":"WXYZ-9876","verification_uri":"https://microsoft.com/devicelogin","expires_in":900,"interval":5}`))
		return true
	case r.URL.Path == "/token" && r.FormValue("device_code") != "":
		claims, _ := json.Marshal(map[string]any{"sub": "same-subject", "tid": "2ed118eb-711b-44ed-b74e-783b72ab1bfc", "email": "shared@mail.test", "name": "Device Person", "aud": "client", "exp": time.Now().Add(time.Hour).Unix()})
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "device-access", "refresh_token": "device-refresh", "token_type": "Bearer", "expires_in": 3600, "scope": p.lastAsked(), "id_token": "header." + base64.RawURLEncoding.EncodeToString(claims) + ".signature"})
		return true
	}
	return false
}

func (p *outlookConsentFixture) lastAsked() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked
}

// authorize posts the reconnect form of alice's account, as the mail access
// button does when mailAccess is set, and returns the flow's state and what
// Microsoft was asked to allow.
func (p *outlookConsentFixture) authorize(t *testing.T, form url.Values) (state, asked string) {
	t.Helper()
	path := "/api/accounts/oauth2/authorize"
	form.Set(auth.CSRFFormFieldName, csrfProofForSession(t, p.h.auth, p.sessions["alice"].Token, path))
	rec := httptest.NewRecorder()
	p.h.auth.Middleware(http.HandlerFunc(p.h.handleUserAccountOAuthAuthorize)).ServeHTTP(rec, p.request("alice", "POST", path, form.Encode()))
	location, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || err != nil || location.Path != microsoftDeviceSignInPath {
		t.Fatalf("authorize: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	return location.Query().Get("state"), p.lastAsked()
}

func (p *outlookConsentFixture) reconnect(t *testing.T, mailAccess bool) (state, asked string) {
	t.Helper()
	form := url.Values{"provider": {"outlook"}, "flow_action": {"reconnect"}, "account_id": {p.id}, "email_address": {"shared@mail.test"}}
	if mailAccess {
		form.Set("mail_access", "1")
	}
	return p.authorize(t, form)
}

func (p *outlookConsentFixture) finish(t *testing.T, state string) {
	t.Helper()
	if result := p.devicePoll(t, "alice", state); result["redirect"] != "/settings/accounts?account_reconnected=1" {
		t.Fatalf("reconnect: %v", result)
	}
}

func (p *outlookConsentFixture) needsConsent(t *testing.T) bool {
	t.Helper()
	needs, err := p.h.userCredentials.MicrosoftNeedsSMTPConsentForUser(t.Context(), "alice", p.id)
	if err != nil {
		t.Fatal(err)
	}
	return needs
}

// A plain reconnect asks what a new sign-in asks, since a tenant may need an
// administrator to approve a new permission. The mail access button adds
// SMTP sending, which a plain reconnect then keeps asking for, since the
// saved grant records only Microsoft's answer.
func TestOutlookReconnectAsksForSMTPOnlyFromTheMailAccessButton(t *testing.T) {
	p := newOutlookConsentFixture(t)
	if strings.Contains(p.added, "SMTP.Send") || !p.needsConsent(t) {
		t.Fatalf("a new sign-in asked %q", p.added)
	}

	state, asked := p.reconnect(t, false)
	if asked != p.added {
		t.Fatalf("plain reconnect asks %q, want %q", asked, p.added)
	}
	p.finish(t, state)
	if !p.needsConsent(t) {
		t.Fatal("a plain reconnect allowed SMTP sending")
	}

	state, asked = p.reconnect(t, true)
	if asked != p.added+" "+graphSMTPSend {
		t.Fatalf("mail access asks %q, want %q and SMTP.Send", asked, p.added)
	}
	for _, scope := range strings.Fields(asked) {
		if strings.Contains(scope, "://") && !strings.HasPrefix(scope, "https://graph.microsoft.com/") {
			t.Errorf("mail access names another service's scope %q", scope)
		}
	}
	p.finish(t, state)
	if p.needsConsent(t) {
		t.Fatal("the grant does not allow SMTP sending after the consent")
	}

	state, asked = p.reconnect(t, false)
	if !strings.Contains(asked, graphSMTPSend) {
		t.Fatalf("plain reconnect of a grant allowing SMTP asks %q", asked)
	}
	p.finish(t, state)
	if p.needsConsent(t) {
		t.Fatal("a plain reconnect dropped SMTP sending")
	}
	if accounts := p.accounts(t, "alice"); len(accounts) != 1 || accounts[0].ID != p.id {
		t.Fatalf("accounts after the reconnects: %+v", accounts)
	}
}

// mail_access widens a reconnect of the account it names, and nothing else.
func TestOutlookMailAccessOnANewSignInAsksNothingMore(t *testing.T) {
	p := newOutlookConsentFixture(t)
	_, asked := p.authorize(t, url.Values{"provider": {"outlook"}, "email_address": {"other@mail.test"}, "flow_action": {"add"}, "mail_access": {"1"}})
	if asked != p.added {
		t.Fatalf("new sign-in with mail_access asks %q, want %q", asked, p.added)
	}
}

// settingsAccounts is the accounts tab of alice's settings.
func settingsAccounts(t *testing.T, f *userOAuthFixture) string {
	t.Helper()
	rec := httptest.NewRecorder()
	f.h.auth.Middleware(http.HandlerFunc(f.h.handleUserAccountSettings)).ServeHTTP(rec, f.request("alice", "GET", "/settings/accounts", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("settings: %d %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// The settings page notes an account whose grant does not allow SMTP
// sending, with a button that runs the reconnect asking for it, and the card
// a service toggle swaps in keeps the note. The note goes once the grant
// allows it.
func TestOutlookMailAccessNoteOnTheSettingsPage(t *testing.T) {
	p := newOutlookConsentFixture(t)
	page := settingsAccounts(t, p.userOAuthFixture)
	if !strings.Contains(page, "data-mail-access-needed") {
		t.Fatalf("settings page has no mail access note:\n%s", page)
	}
	var button string
	for _, form := range authorizeFormPattern.FindAllString(page, -1) {
		if strings.Contains(form, `data-mail-access="`+p.id+`"`) {
			button = form
		} else if strings.Contains(form, "mail_access") {
			t.Errorf("another sign-in form asks for mail access: %s", form)
		}
	}
	for _, field := range []string{`name="provider" value="outlook"`, `name="flow_action" value="reconnect"`, `name="account_id" value="` + p.id + `"`, `name="mail_access" value="1"`} {
		if !strings.Contains(button, field) {
			t.Fatalf("mail access button lacks %s: %s", field, button)
		}
	}

	path := "/api/accounts/" + p.id + "/services"
	form := url.Values{"service": {"contacts"}, "enabled": {"false"}, auth.CSRFFormFieldName: {csrfProofForSession(t, p.h.auth, p.sessions["alice"].Token, path)}}
	req := p.request("alice", "POST", path, form.Encode())
	req.Header.Set("HX-Request", "true")
	req.SetPathValue("id", p.id)
	rec := httptest.NewRecorder()
	p.h.auth.Middleware(http.HandlerFunc(p.h.handleUserEmailService)).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "data-mail-access-needed") {
		t.Fatalf("swapped card: %d\n%s", rec.Code, rec.Body.String())
	}

	state, _ := p.reconnect(t, true)
	p.finish(t, state)
	if page := settingsAccounts(t, p.userOAuthFixture); strings.Contains(page, "data-mail-access") {
		t.Fatal("an account whose grant allows SMTP sending is still noted")
	}
}

// A grant that cannot be read shows no note, whose button would fail on the
// same read.
func TestOutlookMailAccessNoteNeedsAReadableGrant(t *testing.T) {
	p := newOutlookConsentFixture(t)
	if _, err := p.h.userCredentials.MicrosoftNeedsSMTPConsentForUser(t.Context(), "bob", p.id); err == nil {
		t.Fatal("bob read alice's grant")
	}
	accounts := p.accounts(t, "alice")
	p.h.markOutlookMailAccess(t.Context(), "bob", accounts)
	if accounts[0].NeedsMailAccess {
		t.Fatal("a grant that cannot be read is noted")
	}
}

// Without device sign-in the button cannot ask for SMTP sending, so no
// Outlook account is noted.
func TestOutlookMailAccessNoteOnlyWithDeviceSignIn(t *testing.T) {
	f := newUserOAuthFixture(t, nil)
	assertOAuthSuccess(t, f.callback("alice", "outlook", f.start(t, "alice", "outlook", "add"), "alice-grant"))
	if page := settingsAccounts(t, f); strings.Contains(page, "data-mail-access") {
		t.Fatalf("redirect sign-in shows the mail access note:\n%s", page)
	}
}

func TestOutlookSharedReconnectPreservesSeparateConsent(t *testing.T) {
	p := newOutlookConsentFixture(t)
	if strings.Contains(p.added, ".Shared") {
		t.Fatal("shared scopes on account creation")
	}
	state, asked := p.authorize(t, url.Values{"provider": {"outlook"}, "flow_action": {"reconnect"}, "account_id": {p.id}, "email_address": {"shared@mail.test"}, "shared_mail": {"true"}})
	if !strings.Contains(asked, "Mail.ReadWrite.Shared") || !strings.Contains(asked, "Mail.Send.Shared") || strings.Contains(asked, "SMTP.Send") {
		t.Fatalf("shared opt-in: %s", asked)
	}
	p.finish(t, state)
	state, asked = p.reconnect(t, true)
	if !strings.Contains(asked, "Mail.ReadWrite.Shared") || !strings.Contains(asked, "Mail.Send.Shared") || !strings.Contains(asked, "SMTP.Send") {
		t.Fatalf("lost shared consent on SMTP upgrade: %s", asked)
	}
	p.finish(t, state)
	if p.needsConsent(t) {
		t.Fatal("lost SMTP grant")
	}
	const box = "sales@example.com"
	if err := p.h.userStorage.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		return db.AddOutlookMailbox(t.Context(), p.id, "same-subject", box)
	}); err != nil {
		t.Fatal(err)
	}
	state, asked = p.authorize(t, url.Values{"provider": {"outlook"}, "flow_action": {"reconnect"}, "account_id": {p.id}, "email_address": {"shared@mail.test"}, "shared_mail": {"false"}})
	if strings.Contains(asked, ".Shared") {
		t.Fatal("personal reconnect still asks for shared permission")
	}
	p.finish(t, state)
	_, asked = p.reconnect(t, false)
	if strings.Contains(asked, ".Shared") {
		t.Fatal("opt-out was not saved")
	}
	if err := p.h.userStorage.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		if _, err := db.OutlookSenderMailbox(t.Context(), p.id, box); err != storage.ErrOutlookConsent {
			t.Errorf("opt-out did not stop the sender immediately: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
