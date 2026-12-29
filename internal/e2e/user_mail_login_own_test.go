package e2e

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

var hiddenField = regexp.MustCompile(`<input type="hidden" name="(_csrf|reference)" value="([^"]*)"`)

// mailSignInDialog opens the dialog at path as alice and returns it with what
// its form sends.
func (f *Fixture) mailSignInDialog(t *testing.T, path string) (body string, form url.Values) {
	t.Helper()
	response := f.request("alice", http.MethodGet, path, "")
	if response.Code != http.StatusOK {
		t.Fatalf("%s = %d %s", path, response.Code, response.Body)
	}
	form = url.Values{}
	for _, field := range hiddenField.FindAllStringSubmatch(response.Body.String(), -1) {
		form.Set(field[1], field[2])
	}
	return response.Body.String(), form
}

func (f *Fixture) verifyAlice(t *testing.T) {
	t.Helper()
	if verified, err := f.auth.RecordSessionStepUp(t.Context(), "alice", f.sessions["alice"].ID, auth.AuthenticationMethodPassword); err != nil || !verified {
		t.Fatalf("verify = %t, %v", verified, err)
	}
}

func (f *Fixture) aliceLoginAddress(t *testing.T) string {
	t.Helper()
	login, err := f.auth.MailLoginOf(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if login == nil {
		return ""
	}
	return login.Address
}

func wantAnswer(t *testing.T, name string, response *httptest.ResponseRecorder, want, never []string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s = %d %s", name, response.Code, response.Body)
	}
	for _, text := range want {
		if !strings.Contains(response.Body.String(), text) {
			t.Errorf("%s lacks %q", name, text)
		}
	}
	for _, text := range never {
		if strings.Contains(response.Body.String(), text) {
			t.Errorf("%s has %q", name, text)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func TestUserChoosesTheirOwnLoginAccount(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	server := newRoutedIMAPServer(t)
	f.useIMAPServer(t, server)
	on := "/api/accounts/" + f.accounts["alice"].ID + "/sign-in"
	off := on + "/off"
	useItem, stopItem := `hx-get="`+on+`"`, `hx-get="`+off+`"`
	accounts := func() *httptest.ResponseRecorder { return f.request("alice", http.MethodGet, "/settings/accounts", "") }

	// Without an approved server it isn't offered, nor possible.
	f.verifyAlice(t)
	wantAnswer(t, "accounts without an approved server", accounts(), nil, []string{useItem, stopItem})
	body, form := f.mailSignInDialog(t, on)
	if !strings.Contains(body, `data-account-mail-sign-in-problem="refusal"`) || strings.Contains(body, `type="submit"`) {
		t.Fatalf("dialog without an approved server = %s", body)
	}
	wantAnswer(t, "turning it on without an approved server", f.request("alice", http.MethodPost, on, form.Encode()), []string{"only an administrator can turn this on"}, nil)

	f.approveIMAPServer(t, server)
	wantAnswer(t, "accounts", accounts(), []string{useItem}, []string{stopItem, "data-account-mail-login="})
	body, form = f.mailSignInDialog(t, on)
	for _, text := range []string{"alice@example.com", server.listener.Addr().String(), "data-account-mail-sign-in-unencrypted", "data-account-mail-sign-in-two-factor", `type="submit"`} {
		if !strings.Contains(body, text) {
			t.Errorf("the dialog lacks %q", text)
		}
	}

	// Another page can't make her do it, and an open browser isn't enough.
	if response := f.request("alice", http.MethodPost, on, url.Values{"reference": form["reference"]}.Encode()); response.Code != http.StatusForbidden {
		t.Fatalf("without the form's proof = %d", response.Code)
	}
	if _, err := f.system.Write().ExecContext(t.Context(), `UPDATE sessions SET step_up_at = datetime('now', '-1 hour') WHERE user_id = 'alice'`); err != nil {
		t.Fatal(err)
	}
	asked := server.logins()
	wantAnswer(t, "turning it on without verifying", f.request("alice", http.MethodPost, on, form.Encode()),
		[]string{"/settings/security?return_to=%2Fsettings%2Faccounts", "data-account-mail-sign-in-verify"}, []string{`type="submit"`, "data-account-mail-sign-in-problem"})
	if f.aliceLoginAddress(t) != "" || server.logins() != asked {
		t.Fatal("she could turn it on without verifying it's her")
	}
	f.verifyAlice(t)

	// The server has the last word on the saved password.
	server.setLogin("changed-elsewhere", "")
	wantAnswer(t, "a refused password", f.request("alice", http.MethodPost, on, form.Encode()),
		[]string{`data-account-mail-sign-in-problem="error"`, "refuses the password saved for this account", `type="submit"`}, nil)
	server.setLogin("synthetic-only", "")
	stale := url.Values{"_csrf": form["_csrf"], "reference": {"another"}}
	wantAnswer(t, "a changed account", f.request("alice", http.MethodPost, on, stale.Encode()), []string{"changed in the meantime", form.Get("reference")}, nil)
	if f.aliceLoginAddress(t) != "" {
		t.Fatal("a refusal turned it on")
	}

	response := f.request("alice", http.MethodPost, on, form.Encode())
	if response.Code != http.StatusNoContent || response.Header().Get("HX-Trigger") != `{"account-mail-sign-in-changed":"on"}` {
		t.Fatalf("turn on = %d %v %s", response.Code, response.Header(), response.Body)
	}
	if response := f.postLogin(t, "alice@example.com", "synthetic-only"); response.Code != http.StatusSeeOther {
		t.Fatalf("sign-in = %d", response.Code)
	}
	wantAnswer(t, "accounts with a login account", accounts(), []string{stopItem, `data-account-mail-login="works"`}, []string{useItem})

	// It stays while it's her only way in.
	body, form = f.mailSignInDialog(t, off)
	if !strings.Contains(body, "data-account-mail-sign-in-only-way") || strings.Contains(body, `type="submit"`) {
		t.Fatalf("dialog for her only way in = %s", body)
	}
	wantAnswer(t, "turning her only way in off", f.request("alice", http.MethodPost, off, form.Encode()), []string{"data-account-mail-sign-in-only-way"}, nil)
	if f.aliceLoginAddress(t) == "" {
		t.Fatal("her only way in is off")
	}
	if _, err := f.system.Write().ExecContext(t.Context(), `INSERT INTO password_credentials (user_id, password_hash, created_at, changed_at) VALUES ('alice', 'hash', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	response = f.request("alice", http.MethodPost, off, form.Encode())
	if response.Code != http.StatusNoContent || response.Header().Get("HX-Trigger") != `{"account-mail-sign-in-changed":"off"}` {
		t.Fatalf("turn off = %d %v %s", response.Code, response.Header(), response.Body)
	}
	if _, err := f.auth.AuthenticateMailLogin(t.Context(), auth.MailLoginOptions{Address: "alice@example.com", Password: "synthetic-only", Source: "198.51.100.71"}); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("sign-in after turning it off = %v", err)
	}
	wantAnswer(t, "accounts afterwards", accounts(), []string{useItem}, []string{stopItem, "data-account-mail-login="})
	wantAnswer(t, "turning it off twice", f.request("alice", http.MethodPost, off, form.Encode()), []string{`data-account-mail-sign-in-problem="refusal"`}, nil)

	// Policies that leave mail accounts out leave nothing to choose.
	for _, statement := range []string{
		`INSERT OR IGNORE INTO policies (id, name, name_normalized) VALUES ('default', 'Default', 'default')`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('default', 'auth.sign_in_methods', '["passkey","password"]', CURRENT_TIMESTAMP)`,
	} {
		if _, err := f.system.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	wantAnswer(t, "accounts under a policy", accounts(), nil, []string{useItem, stopItem})
	_, form = f.mailSignInDialog(t, on)
	wantAnswer(t, "turning it on under a policy", f.request("alice", http.MethodPost, on, form.Encode()), []string{"allow you to sign in with a mail account"}, nil)
}

// Someone else's account is as good as none.
func TestUserCannotChooseSomeoneElsesAccountToSignInWith(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	server := newRoutedIMAPServer(t)
	f.useIMAPServer(t, server)
	f.approveIMAPServer(t, server)
	f.verifyAlice(t)
	body, form := f.mailSignInDialog(t, "/api/accounts/"+f.accounts["bob"].ID+"/sign-in")
	if strings.Contains(body, "bob@example.com") || strings.Contains(body, `type="submit"`) {
		t.Fatalf("dialog = %s", body)
	}
	asked := server.logins()
	response := f.request("alice", http.MethodPost, "/api/accounts/"+f.accounts["bob"].ID+"/sign-in", form.Encode())
	if response.Code == http.StatusNoContent || f.aliceLoginAddress(t) != "" || server.logins() != asked {
		t.Fatalf("turn on = %d", response.Code)
	}
}

// After her login account moved to another server, she can turn it on there
// when that server is the approved one for the address it has now.
func TestUserTurnsAChangedLoginAccountOnAgain(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	server := newRoutedIMAPServer(t)
	f.useIMAPServer(t, server)
	f.approveIMAPServer(t, server)
	f.makeLoginAccount(t, "alice@old.example")
	if _, err := f.system.Write().ExecContext(t.Context(), `UPDATE mail_logins SET imap_host = 'mail.old.example'`); err != nil {
		t.Fatal(err)
	}
	id := f.accounts["alice"].ID
	wantAnswer(t, "accounts", f.request("alice", http.MethodGet, "/settings/accounts", ""),
		[]string{`data-account-mail-login="changed"`, "You can turn it on again in its menu", `hx-get="/api/accounts/` + id + `/sign-in"`, `hx-get="/api/accounts/` + id + `/sign-in/off"`}, nil)
	f.verifyAlice(t)
	_, form := f.mailSignInDialog(t, "/api/accounts/"+id+"/sign-in")
	if response := f.request("alice", http.MethodPost, "/api/accounts/"+id+"/sign-in", form.Encode()); response.Code != http.StatusNoContent {
		t.Fatalf("turn on again = %d %s", response.Code, response.Body)
	}
	if address := f.aliceLoginAddress(t); address != "alice@example.com" || !f.auth.MailLoginWorks(t.Context(), "alice") {
		t.Fatalf("login account = %q", address)
	}
}

func TestUserChoosesTheirOwnJMAPLoginAccount(t *testing.T) {
	f, server := newJMAPDraftFixture(t)
	id := f.accounts["alice"].ID
	var account *models.EditAccountData
	if err := f.accountStore.WithAccountForUser(t.Context(), "alice", id, func(local *config.AccountStore, _ *storage.DB) (err error) {
		account, err = local.GetEditData(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	name, domain, _ := strings.Cut(account.EmailAddress, "@")
	format := "address"
	if account.Username == name {
		format = "local"
	}
	if _, err := f.system.Write().ExecContext(t.Context(), `INSERT INTO mail_login_servers (domain, provider, jmap_session_url, username_format)
		VALUES (?, 'jmap', ?, ?)`, domain, server.URL+"/.well-known/jmap", format); err != nil {
		t.Fatal(err)
	}
	f.verifyAlice(t)
	on := "/api/accounts/" + id + "/sign-in"
	wantAnswer(t, "accounts", f.request("alice", http.MethodGet, "/settings/accounts", ""), []string{`hx-get="` + on + `"`}, nil)
	_, form := f.mailSignInDialog(t, on)
	if response := f.request("alice", http.MethodPost, on, form.Encode()); response.Code != http.StatusNoContent {
		t.Fatalf("turn on = %d %s", response.Code, response.Body)
	}
	if response := f.postLogin(t, account.EmailAddress, f.aliceMailPassword(t)); response.Code != http.StatusSeeOther {
		t.Fatalf("sign-in = %d", response.Code)
	}
}
