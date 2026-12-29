package handler

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/views"
)

var mailSignInReference = regexp.MustCompile(`name="reference" value="([0-9a-f]{64})"`)

var pageTags = regexp.MustCompile(`(?s)<(script|style|svg).*?</(script|style|svg)>|<[^>]*>`)

// adminMailSignInFixture is the console over alice's and bob's own stores,
// with the mail accounts signing in reaches them through.
func adminMailSignInFixture(t *testing.T) *ownedAdminDiagnosticFixture {
	t.Helper()
	f := verifiedOwnedStatusFixture(t)
	if err := f.manager.SetMailLoginAccounts(mailLoginAccounts{h: f.h}); err != nil {
		t.Fatal(err)
	}
	return f
}

// turnOnForTest makes person's account their login account as it is now,
// without asking its server.
func turnMailSignInOnForTest(t *testing.T, f *ownedAdminDiagnosticFixture, person string) {
	t.Helper()
	login, err := f.manager.MailLoginAccount(t.Context(), person, f.accounts[person].ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.system.Write().Exec(`INSERT INTO mail_logins (user_id, account_id, address, address_normalized, provider, username, imap_host, imap_port, imap_tls_mode)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, person, login.AccountID, login.Address, strings.ToLower(login.Address), login.Provider, login.Username, login.IMAPHost, login.IMAPPort, login.IMAPTLSMode); err != nil {
		t.Fatal(err)
	}
}

func wantInPage(t *testing.T, name, body string, want, never []string) {
	t.Helper()
	for _, text := range want {
		if !strings.Contains(body, text) {
			t.Errorf("%s lacks %q", name, text)
		}
	}
	for _, text := range never {
		if strings.Contains(body, text) {
			t.Errorf("%s has %q", name, text)
		}
	}
	if t.Failed() {
		if _, main, ok := strings.Cut(body, "<main"); ok {
			body = main
		}
		t.Fatalf("%s says %q", name, strings.Join(strings.Fields(pageTags.ReplaceAllString(body, " ")), " "))
	}
}

func TestAdminMailSignInDialogShowsWhereThePasswordGoes(t *testing.T) {
	f := adminMailSignInFixture(t)
	path := views.AdminMailSignInPath("alice", f.accounts["alice"].ID, false)
	wantInPage(t, "Mailboxes tab", f.request("/admin/users/alice/mailboxes").Body.String(),
		[]string{"Not used to sign in", "Use to sign in", path}, []string{"Stop using to sign in"})
	response := f.request(path)
	if response.Code != http.StatusOK {
		t.Fatalf("dialog = %d", response.Code)
	}
	wantInPage(t, "dialog", response.Body.String(),
		[]string{"Let Alice.Current sign in with this mail account?", "alice@example.com", "imap.example.com:993 · TLS", "data-admin-mail-sign-in-two-factor", "data-step-up"},
		[]string{"data-admin-mail-sign-in-unencrypted", "data-admin-mail-sign-in-refusal", "synthetic"})

	// Nobody else can have the address, and an account that isn't theirs
	// can't be used.
	turnMailSignInOnForTest(t, f, "alice")
	if _, err := f.system.Write().Exec(`UPDATE mail_logins SET address = 'bob@example.com', address_normalized = 'bob@example.com'; UPDATE users SET status = 'active' WHERE id = 'bob'`); err != nil {
		t.Fatal(err)
	}
	wantInPage(t, "taken address", f.request(views.AdminMailSignInPath("bob", f.accounts["bob"].ID, false)).Body.String(),
		[]string{"Someone else already signs in with this address."}, []string{`type="submit" data-admin-mail`})
	wantInPage(t, "someone else's account", f.request(views.AdminMailSignInPath("bob", f.accounts["alice"].ID, false)).Body.String(),
		[]string{"This account can&#39;t be used to sign in."}, []string{"alice@example.com", "imap.example.com:993 · TLS</p>"})
}

func TestAdminTurnsMailSignInOff(t *testing.T) {
	f := adminMailSignInFixture(t)
	turnMailSignInOnForTest(t, f, "alice")
	path := views.AdminMailSignInPath("alice", "", true)
	wantInPage(t, "Mailboxes tab", f.request("/admin/users/alice/mailboxes").Body.String(),
		[]string{`data-admin-user-mail-sign-in="works"`, "Stop using to sign in", path}, []string{"Use to sign in"})
	wantInPage(t, "Sign-in methods tab", f.request("/admin/users/alice/sign-in").Body.String(),
		[]string{`data-admin-user-mail-sign-in="works"`, "imap.example.com:993", "Stop using to sign in"}, nil)
	dialog := f.request(path + "?list=" + url.QueryEscape("/admin/users/alice/sign-in")).Body.String()
	wantInPage(t, "dialog", dialog, []string{"data-admin-mail-sign-in-only-way", `name="list" value="/admin/users/alice/sign-in"`}, []string{"data-admin-mail-sign-in-again"})
	// With an approved server for her address she could turn it on again.
	if _, err := f.system.Write().Exec(`INSERT INTO mail_login_servers (domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username_format)
		VALUES ('example.com', 'imap', 'imap.example.com', 993, 'tls', 'smtp.example.com', 465, 'tls', 'local')`); err != nil {
		t.Fatal(err)
	}
	wantInPage(t, "dialog with an approved server", f.request(path).Body.String(), []string{"data-admin-mail-sign-in-again", "leave Mail account out"}, nil)
	if _, err := f.system.Write().Exec(`DELETE FROM mail_login_servers`); err != nil {
		t.Fatal(err)
	}

	// The account changed: it no longer signs her in, and can be turned on
	// again as it is now.
	if _, err := f.system.Write().Exec(`UPDATE mail_logins SET imap_port = 994`); err != nil {
		t.Fatal(err)
	}
	wantInPage(t, "changed account", f.request("/admin/users/alice/mailboxes").Body.String(),
		[]string{`data-admin-user-mail-sign-in="changed"`, "Turn on again", "Stop using to sign in"}, nil)

	response := ownedSecurityPost(t, f, dialog, path, url.Values{"list": {"/admin/users/alice/sign-in"}})
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/admin/users/alice/sign-in" {
		t.Fatalf("turn off = %d %v %s", response.Code, response.Header(), response.Body)
	}
	var left int
	if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM mail_logins`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("login accounts left = %d, %v", left, err)
	}
	if again := f.request(path); again.Code != http.StatusSeeOther || again.Header().Get("Location") != "/admin/users/alice/mailboxes" {
		t.Fatalf("dialog for a login account that's off = %d %v", again.Code, again.Header())
	}
	f.verifyActivity(t, "alice", "Stopped Alice.Current signing in with the mail account alice@example.com (imap.example.com:994)", "Sign-in with a mail account turned off")
}

func (f *ownedAdminDiagnosticFixture) verifyActivity(t *testing.T, person string, want ...string) {
	t.Helper()
	wantInPage(t, "activity", f.request("/admin/users/"+person+"/activity").Body.String(), want, nil)
}

// What the account is comes from the account: the form only says which one
// was shown.
func TestAdminMailSignInRefusesAnAccountThatChanged(t *testing.T) {
	f := adminMailSignInFixture(t)
	path := views.AdminMailSignInPath("alice", f.accounts["alice"].ID, false)
	dialog := f.request(path).Body.String()
	if mailSignInReference.FindStringSubmatch(dialog) == nil {
		t.Fatalf("dialog = %s", dialog)
	}
	response := ownedSecurityPost(t, f, dialog, path, url.Values{"reference": {strings.Repeat("0", 64)}, "server": {"imap.elsewhere.example"}})
	if response.Code != http.StatusConflict {
		t.Fatalf("turn on = %d", response.Code)
	}
	wantInPage(t, "answer", response.Body.String(), []string{"The account was changed in the meantime.", `id="admin-user-mail-sign-in"`, "imap.example.com:993 · TLS"}, []string{"imap.elsewhere.example"})
}

func TestAdminMailSignInFollowsTheRole(t *testing.T) {
	f := adminMailSignInFixture(t)
	on, off := views.AdminMailSignInPath("alice", f.accounts["alice"].ID, false), views.AdminMailSignInPath("alice", "", true)
	if _, err := f.system.Write().Exec(`UPDATE admin_role_assignments SET role = 'help_desk' WHERE user_id = 'administrator'`); err != nil {
		t.Fatal(err)
	}
	wantInPage(t, "Mailboxes tab", f.request("/admin/users/alice/mailboxes").Body.String(), []string{"Not used to sign in"}, []string{"Use to sign in"})
	wantInPage(t, "dialog", f.request(on).Body.String(), []string{"only an administrator who can change mail security can turn this on", "data-admin-mail-sign-in-refusal"}, []string{"data-admin-mail-sign-in-approved"})

	// On the approved server of its address, they may turn it on.
	approveAliceServer(t, f)
	wantInPage(t, "Mailboxes tab with an approved server", f.request("/admin/users/alice/mailboxes").Body.String(), []string{"Use to sign in"}, nil)
	wantInPage(t, "dialog with an approved server", f.request(on).Body.String(),
		[]string{`name="reference"`, "data-admin-mail-sign-in-approved", "The approved server for example.com"}, []string{"data-admin-mail-sign-in-refusal", "data-admin-mail-sign-in-other-server"})
	if _, err := f.system.Write().Exec(`DELETE FROM mail_login_servers`); err != nil {
		t.Fatal(err)
	}
	turnMailSignInOnForTest(t, f, "alice")
	wantInPage(t, "Mailboxes tab", f.request("/admin/users/alice/mailboxes").Body.String(), []string{"Stop using to sign in"}, []string{"Turn on again"})
	if response := f.request(off); response.Code != http.StatusOK {
		t.Fatalf("help desk turns it off = %d", response.Code)
	}
}

// The sign-in pages ask for an address only where one can be used.
func TestSignInPagesAskForAnAddressOnceItsOfUse(t *testing.T) {
	f := adminMailSignInFixture(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		f.admin.renderLoginPage(w, r, http.StatusOK, "", "")
	})
	mux.HandleFunc("GET /account/recover", f.admin.handlePasswordResetRequest)
	f.http = mux
	for _, page := range []string{"/login", "/account/recover"} {
		wantInPage(t, page, f.request(page).Body.String(), []string{"Username"}, []string{"Username or email address"})
	}
	turnMailSignInOnForTest(t, f, "alice")
	for _, page := range []string{"/login", "/account/recover"} {
		wantInPage(t, page, f.request(page).Body.String(), []string{"Username or email address"}, nil)
	}
}

func TestMailSignInDialogAddressesAreFollowed(t *testing.T) {
	for address, want := range map[string]bool{
		"/admin/users/alice/mailboxes/acc-1/sign-in":       true,
		"/admin/users/alice/mailboxes/sign-in-off":         true,
		"/admin/users/alice/mailboxes/acc-1/sign-in/more":  false,
		"/admin/users/alice/mailboxes/acc 1/sign-in":       false,
		"/admin/users/alice/mailboxes//sign-in":            false,
		"/admin/users/alice/mailboxes/acc-1/sign-in?x=1":   false,
		"//elsewhere.example/admin/users/a/mailboxes/b/si": false,
	} {
		if got := adminSecurityVerificationReturnTo(address); (got == address) != want {
			t.Errorf("return to %q = %q", address, got)
		}
	}
}
