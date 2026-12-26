package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// setTestPolicyValue sets one of the Default policy's settings to raw.
func setTestPolicyValue(t *testing.T, db *storage.DB, setting *policy.Setting, raw string) {
	t.Helper()
	inTestPolicyTx(t, db, func(ctx context.Context, tx *sql.Tx) error {
		current, err := policy.Get(ctx, tx, policy.DefaultID)
		if err != nil {
			return err
		}
		_, err = policy.SetValues(ctx, tx, policy.DefaultID, current.Version, []policy.ValueChange{{Key: setting.Key, JSON: json.RawMessage(raw)}}, "", time.Now())
		return err
	})
}

// ownerAccountsTab is the owner's Accounts tab, as Settings swaps it in.
func ownerAccountsTab(t *testing.T, h *Handler) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/settings/accounts", nil)
	req.SetPathValue("tab", "accounts")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "settings-content")
	rec := httptest.NewRecorder()
	h.handleSettingsTab(rec, ownerRequest(req))
	if rec.Code != http.StatusOK {
		t.Fatalf("Accounts tab = %d %q", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// The Accounts tab offers only the types of account the person's policies
// allow, and says so when they have as many accounts as they may.
func TestAccountsTabOffersOnlyWhatPoliciesAllow(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	if _, err := db.Write().Exec(`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username) VALUES ('owner-calendar', 'owner', 'dav', '', 'Family calendar', 'owner')`); err != nil {
		t.Fatal(err)
	}
	offers := map[string]string{
		"IMAP":           `data-on-click='["openAddAccountWizard",""]'`,
		"iCloud":         `data-on-click='["openAddAccountWizard","icloud"]'`,
		"JMAP":           `data-on-click='["openAddAccountWizard","jmap"]'`,
		"Gmail":          `"gmail-account-dialog"]'`,
		"Outlook":        `"outlook-account-dialog"]'`,
		"calendars":      `data-on-click="[&#34;openDAVAccountDialog&#34;,&#34;calendar&#34;]"`,
		"contacts":       `data-on-click="[&#34;openDAVAccountDialog&#34;,&#34;contacts&#34;]"`,
		"Add email":      `data-account-primary-action="add-mail"`,
		"IMAP for mail":  `data-on-click="[&#34;startAddMail&#34;,&#34;&#34;]"`,
		"JMAP for mail":  `data-on-click="[&#34;startAddMail&#34;,&#34;jmap&#34;]"`,
		"the type menu":  `data-templ-controls="choose-account-type-dialog"`,
		"the limit note": `data-policy-note data-account-limit`,
		"a full button":  `data-account-add-full`,
	}
	expect := func(when string, offered ...string) {
		t.Helper()
		tab := ownerAccountsTab(t, h)
		for name, marker := range offers {
			want := false
			for _, wanted := range offered {
				want = want || wanted == name
			}
			if got := strings.Contains(tab, marker); got != want {
				t.Errorf("%s: %s offered = %v, want %v", when, name, got, want)
			}
		}
	}
	expect("with every type", "IMAP", "iCloud", "JMAP", "Gmail", "Outlook", "calendars", "contacts", "Add email", "IMAP for mail", "JMAP for mail", "the type menu")

	setTestMailList(t, db, policy.MailAccountTypes, "dav", "gmail")
	expect("with Gmail and calendars or contacts", "Gmail", "calendars", "contacts", "the type menu")

	// Only accounts with calendars or contacts: the button opens their menu.
	setTestMailList(t, db, policy.MailAccountTypes, "dav")
	expect("with calendars or contacts only", "calendars", "contacts")

	setTestMailList(t, db, policy.MailAccountTypes, "imap", "outlook")
	expect("with IMAP and Outlook", "IMAP", "iCloud", "Outlook", "Add email", "IMAP for mail", "the type menu")

	// The mailbox and the calendar account count, not Local folders or an
	// account being deleted; at two, nothing can be added, and the tab says
	// why.
	for _, statement := range []string{
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username) VALUES ('owner-local', 'owner', 'local', '', 'Local folders', '')`,
		`INSERT INTO accounts (id, user_id, provider, email_address, display_name, username, is_deleting) VALUES ('owner-leaving', 'owner', 'imap', 'old@example.com', 'Old mailbox', 'old@example.com', 1)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	setTestMailList(t, db, policy.MailAccountTypes, "dav", "gmail", "imap", "jmap", "outlook")
	setTestPolicyValue(t, db, policy.MailMaxAccounts, `2`)
	expect("at the most accounts", "IMAP", "iCloud", "JMAP", "Gmail", "Outlook", "Add email", "IMAP for mail", "JMAP for mail", "the limit note", "a full button")
	if tab := ownerAccountsTab(t, h); !strings.Contains(tab, "You have the most accounts your Gofer administrator allows (2). Remove one to add another.") {
		t.Fatal("the tab doesn't say why nothing can be added")
	}
	setTestPolicyValue(t, db, policy.MailMaxAccounts, `3`)
	expect("under the most accounts", "IMAP", "iCloud", "JMAP", "Gmail", "Outlook", "calendars", "contacts", "Add email", "IMAP for mail", "JMAP for mail", "the type menu")

	// The calendar account's own dialog offers to add email only when IMAP
	// or JMAP is allowed.
	edit := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/accounts/owner-calendar/edit", nil)
		req.SetPathValue("id", "owner-calendar")
		rec := httptest.NewRecorder()
		h.handleGetEditAccount(rec, ownerRequest(req))
		if rec.Code != http.StatusOK {
			t.Fatalf("calendar account dialog = %d %q", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	addMail := `data-on-click="[&#34;openAddMailChooser&#34;`
	if !strings.Contains(edit(), addMail) {
		t.Fatal("the calendar account's dialog doesn't offer to add email")
	}
	setTestMailList(t, db, policy.MailAccountTypes, "dav", "gmail")
	if strings.Contains(edit(), addMail) {
		t.Fatal("the calendar account's dialog offers email of a type not allowed")
	}
}

// Adding an account of a type left out, or past the most accounts, is
// refused before anything is looked up or tested.
func TestAddingAnAccountKeepsToTypesAndMaximum(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	post := func(handler http.HandlerFunc, path string, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		handler(rec, ownerRequest(req))
		return rec
	}
	mailbox := url.Values{
		"provider": {"imap"}, "email_address": {"owner.work@example.com"}, "username": {"owner.work@example.com"}, "password": {"secret"},
		"imap_host": {"imap.example.invalid"}, "imap_port": {"993"}, "imap_tls_mode": {"tls"},
		"smtp_host": {"smtp.example.invalid"}, "smtp_port": {"465"}, "smtp_tls_mode": {"tls"},
	}
	// The JMAP server can't be reached: refusing first keeps it so.
	jmap := url.Values{"mail_service": {"jmap"}, "email_address": {"owner.jmap@example.com"}, "password": {"secret"}, "jmap_server": {"https://jmap.example.invalid"}}
	calendar := url.Values{"service": {"calendar"}, "server_url": {"https://dav.example.invalid/"}, "username": {"owner"}, "password": {"secret"}}

	setTestMailList(t, db, policy.MailAccountTypes, "gmail")
	if body := post(h.handleCreateAccount, "/api/accounts", mailbox).Body.String(); !strings.Contains(body, "Your Gofer administrator doesn&#39;t allow IMAP accounts.") {
		t.Fatal("IMAP account of a type not allowed:", body)
	}
	if body := post(h.handleCreateAccount, "/api/accounts", jmap).Body.String(); !strings.Contains(body, "Your Gofer administrator doesn&#39;t allow JMAP accounts.") {
		t.Fatal("JMAP account of a type not allowed:", body)
	}
	if rec := post(h.handleTestNewAccount, "/api/accounts/test", mailbox); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "doesn't allow IMAP accounts") {
		t.Fatal("tested an account of a type not allowed:", rec.Code, rec.Body.String())
	}
	if rec := post(h.handleFindDAVItems, "/api/accounts/dav/items", calendar); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "doesn't allow accounts with only calendars or contacts") {
		t.Fatal("looked up calendars for an account not allowed:", rec.Code, rec.Body.String())
	}

	// The owner has one account; with a maximum of one, nothing more.
	setTestMailList(t, db, policy.MailAccountTypes, "dav", "gmail", "imap", "jmap", "outlook")
	setTestPolicyValue(t, db, policy.MailMaxAccounts, `1`)
	limit := "You already have the most accounts your Gofer administrator allows (1)."
	if body := post(h.handleCreateAccount, "/api/accounts", mailbox).Body.String(); !strings.Contains(body, limit) {
		t.Fatal("account past the most accounts:", body)
	}
	if body := post(h.handleCreateAccount, "/api/accounts", jmap).Body.String(); !strings.Contains(body, limit) {
		t.Fatal("JMAP account past the most accounts:", body)
	}
	if rec := post(h.handleFindDAVItems, "/api/accounts/dav/items", calendar); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), limit) {
		t.Fatal("looked up calendars for an account past the most accounts:", rec.Code, rec.Body.String())
	}
	var count int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM accounts WHERE user_id = 'owner'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("the owner has %d accounts, %v", count, err)
	}
}

// Someone sent to Gmail or Outlook to sign in has an account they may add:
// a type allowed, under their most accounts. One that stops being allowed
// meanwhile is refused when they come back, saying why.
func TestUserOAuthKeepsToAccountTypesAndMaximum(t *testing.T) {
	f := newUserOAuthFixture(t, nil)
	db := f.h.mailAllowlistDB()
	failure := func(rec *httptest.ResponseRecorder) string {
		t.Helper()
		if outsideAddress(t, rec) != nil {
			return ""
		}
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("answered %d %q", rec.Code, rec.Body.String())
		}
		location, err := url.Parse(rec.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return location.Query().Get("error")
	}

	setTestMailList(t, db, policy.MailAccountTypes, "imap", "outlook")
	if code := failure(f.postStart(t, "alice", "gmail", "add", "")); code != "account_type" {
		t.Fatalf("Gmail sign-in started while Gmail isn't allowed: %q", code)
	}
	outlook := f.start(t, "alice", "outlook", "add")
	setTestMailList(t, db, policy.MailAccountTypes, "gmail", "imap")
	if code := failure(f.callback("alice", "outlook", outlook, "alice-grant")); code != "account_type" {
		t.Fatalf("Outlook account added after Outlook stopped being allowed: %q", code)
	}
	if accounts := f.accounts(t, "alice"); len(accounts) != 0 {
		t.Fatalf("alice has %d accounts", len(accounts))
	}

	// Bob may have one account: both sign-ins start, and the second one
	// to come back is refused.
	setTestMailList(t, db, policy.MailAccountTypes, "dav", "gmail", "imap", "jmap", "outlook")
	setTestPolicyValue(t, db, policy.MailMaxAccounts, `1`)
	first, second := f.start(t, "bob", "gmail", "add"), f.start(t, "bob", "outlook", "add")
	assertOAuthSuccess(t, f.callback("bob", "gmail", first, "bob-grant"))
	if code := failure(f.callback("bob", "outlook", second, "bob-other")); code != "account_limit" {
		t.Fatalf("second account added past the most accounts: %q", code)
	}
	if code := failure(f.postStart(t, "bob", "outlook", "add", "")); code != "account_limit" {
		t.Fatalf("sign-in started for an account past the most accounts: %q", code)
	}
	// Signing in again isn't adding one.
	accounts := f.accounts(t, "bob")
	if len(accounts) != 1 {
		t.Fatalf("bob has %d accounts", len(accounts))
	}
	if rec := f.postStart(t, "bob", "gmail", "reconnect", accounts[0].ID); failure(rec) != "" {
		t.Fatal("reconnecting refused at the most accounts:", rec.Header().Get("Location"))
	}
}

// The refusals people see are in their language.
func TestAccountRefusalsAreTranslated(t *testing.T) {
	spanish := i18n.WithLocale(context.Background(), "es")
	for english, want := range map[string]string{
		"Your Gofer administrator doesn't allow Outlook accounts.":                         "El administrador de Gofer no permite cuentas Outlook.",
		"Your Gofer administrator doesn't allow accounts with only calendars or contacts.": "El administrador de Gofer no permite cuentas con solo calendarios o contactos.",
		"You already have the most accounts your Gofer administrator allows (12).":         "Ya tienes el máximo de cuentas que permite el administrador de Gofer (12).",
	} {
		if got := serverText(spanish, english); got != want {
			t.Errorf("%q in Spanish = %q", english, got)
		}
	}
	for value, want := range map[string]string{"jmap": "Las cuentas JMAP no están permitidas", "dav": "Las cuentas con solo calendarios o contactos no están permitidas"} {
		if got := mailAllowlistRefusalReason(spanish, &storage.MailAllowlistError{Rule: storage.MailAllowlistType, Value: value}); got != want {
			t.Errorf("the reason for refusing %s in Spanish = %q", value, got)
		}
	}
}

// With an account store for each person, the add-account wizard and adding
// email to an account with only calendars refuse a type left out, or an
// account past the most accounts, before a JMAP server is looked up.
func TestUserWizardKeepsToAccountTypesAndMaximum(t *testing.T) {
	f := newUserOAuthFixture(t, nil)
	db := f.h.mailAllowlistDB()
	post := func(owner, path string, handler http.HandlerFunc, form url.Values) *httptest.ResponseRecorder {
		t.Helper()
		form.Set(auth.CSRFFormFieldName, csrfProofForSession(t, f.h.auth, f.sessions[owner].Token, path))
		req := f.request(owner, http.MethodPost, path, form.Encode())
		if id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/accounts/"), "/mail"); id != path && id != "" {
			req.SetPathValue("id", id)
		}
		rec := httptest.NewRecorder()
		f.h.auth.Middleware(handler).ServeHTTP(rec, req)
		return rec
	}
	// The JMAP server can't be reached: refusing first keeps it so.
	jmap := func() url.Values {
		return url.Values{"mail_service": {"jmap"}, "email_address": {"alice@example.com"}, "password": {"secret"}, "jmap_server": {"https://jmap.example.invalid"}}
	}
	calendar, err := f.h.userAccounts.CreateAccount(t.Context(), "alice", &models.CreateAccountRequest{
		Provider: providers.ProviderDAV, DisplayName: "Family calendar", Username: "alice", Password: "secret", AuthMethod: "plain", EmailSyncDisabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	setTestMailList(t, db, policy.MailAccountTypes, "dav", "gmail")
	if rec := post("alice", "/api/accounts", f.h.handleUserCreateAccount, jmap()); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "doesn't allow JMAP accounts") {
		t.Fatal("JMAP account of a type not allowed:", rec.Code, rec.Body.String())
	}
	if rec := post("alice", "/api/accounts/"+calendar.ID+"/mail", f.h.handleAddAccountMail, jmap()); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "doesn't allow JMAP accounts") {
		t.Fatal("JMAP email added to a calendar account while JMAP isn't allowed:", rec.Code, rec.Body.String())
	}

	setTestMailList(t, db, policy.MailAccountTypes, "dav", "gmail", "imap", "jmap", "outlook")
	setTestPolicyValue(t, db, policy.MailMaxAccounts, `1`)
	if rec := post("alice", "/api/accounts", f.h.handleUserCreateAccount, jmap()); rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Body.String(), "You already have the most accounts your Gofer administrator allows (1).") {
		t.Fatal("JMAP account past the most accounts:", rec.Code, rec.Body.String())
	}
	if accounts := f.accounts(t, "alice"); len(accounts) != 1 {
		t.Fatalf("alice has %d accounts", len(accounts))
	}
}
