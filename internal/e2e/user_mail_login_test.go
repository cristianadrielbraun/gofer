package e2e

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// makeLoginAccount makes alice's account the one she signs in with, as
// address.
func (f *Fixture) makeLoginAccount(t *testing.T, address string) {
	t.Helper()
	id := f.accounts["alice"].ID
	var cfg *models.AccountConfig
	if err := f.accountStore.WithAccountForUser(t.Context(), "alice", id, func(local *config.AccountStore, _ *storage.DB) (err error) {
		cfg, err = local.GetConfig(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.system.Write().ExecContext(t.Context(), `
		INSERT INTO mail_logins (user_id, account_id, address, address_normalized, provider, username, imap_host, imap_port, imap_tls_mode, jmap_session_url)
		VALUES ('alice', ?, ?, ?, ?, ?, ?, ?, ?, ?)`, id, address, strings.ToLower(address), cfg.Provider, cfg.Username,
		cfg.IMAPHost, cfg.IMAPPort, cfg.IMAPTLSMode, cfg.JMAPSessionURL); err != nil {
		t.Fatal(err)
	}
}

func (f *Fixture) postLogin(t *testing.T, identifier, password string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(url.Values{"identifier": {identifier}, "password": {password}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://localhost:8090")
	response := httptest.NewRecorder()
	f.http.ServeHTTP(response, req)
	return response
}

// refusedMailLogin tries to sign in and returns the reason alice's activity
// has for the refusal. The answer isn't waited out: whoever asked has left.
func (f *Fixture) refusedMailLogin(t *testing.T, address, password string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.auth.AuthenticateMailLogin(ctx, auth.MailLoginOptions{Address: address, Password: password, Source: "198.51.100.70"}); !errors.Is(err, auth.ErrInvalidCredentials) {
		t.Fatalf("sign-in = %v", err)
	}
	var reason string
	if err := f.system.Read().QueryRowContext(t.Context(), `SELECT reason FROM auth_events
		WHERE event_type = 'login_failed' AND subject_user_id = 'alice' ORDER BY rowid DESC LIMIT 1`).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	return reason
}

func (f *Fixture) aliceMailPassword(t *testing.T) string {
	t.Helper()
	id, password := f.accounts["alice"].ID, ""
	if err := f.accountStore.WithAccountForUser(t.Context(), "alice", id, func(local *config.AccountStore, _ *storage.DB) (err error) {
		password, err = local.DecryptPassword(t.Context(), id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return password
}

// logins counts the sign-ins the server was asked for.
func (s *routedIMAPServer) logins() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, command := range s.commands {
		if strings.Contains(strings.ToUpper(command), " AUTHENTICATE ") {
			count++
		}
	}
	return count
}

func (s *routedIMAPServer) setLogin(password, refusal string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.password, s.refusal = password, refusal
}

func TestUserMailLoginWithIMAPAccount(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	server := newRoutedIMAPServer(t)
	f.useIMAPServer(t, server)
	id := f.accounts["alice"].ID
	if err := f.accountStore.UpdateAccount(t.Context(), "alice", id, &models.CreateAccountRequest{Provider: "imap", SmtpUsername: "alice-sends", SmtpPassword: "sending-only"}); err != nil {
		t.Fatal(err)
	}
	f.makeLoginAccount(t, "Alice@Example.com")

	// The mailbox has another password than the one Gofer saved. The saved
	// one doesn't sign her in, and an address nobody has gets the same page.
	server.setLogin("changed-elsewhere", "")
	started := time.Now()
	wrong := f.postLogin(t, "alice@example.com", "synthetic-only")
	if wrong.Code != http.StatusUnauthorized || len(wrong.Result().Cookies()) != 0 {
		t.Fatalf("password the server no longer takes = %d, cookies %v", wrong.Code, wrong.Result().Cookies())
	}
	if took := time.Since(started); took < 2*time.Second {
		t.Fatalf("a refusal took only %v", took)
	}
	asked := server.logins()
	unknown := f.postLogin(t, "nobody@example.com", "synthetic-only")
	if unknown.Code != wrong.Code || strings.ReplaceAll(unknown.Body.String(), "nobody@", "alice@") != wrong.Body.String() {
		t.Fatalf("an unknown address is told apart: %d and %d", unknown.Code, wrong.Code)
	}
	if server.logins() != asked {
		t.Fatal("an unknown address reached a mail server")
	}

	response := f.postLogin(t, "ALICE@example.com", "changed-elsewhere")
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/" {
		t.Fatalf("sign-in = %d %v", response.Code, response.Header())
	}
	cookies := response.Result().Cookies()
	index := slices.IndexFunc(cookies, func(cookie *http.Cookie) bool { return cookie.Name == "gofer_session" && cookie.MaxAge > 0 })
	if index < 0 {
		t.Fatalf("no session cookie: %v", cookies)
	}
	session, err := f.auth.GetSessionByToken(t.Context(), cookies[index].Value)
	if err != nil || session == nil || session.UserID != "alice" || session.AuthenticationMethod != auth.AuthenticationMethodMailPassword {
		t.Fatalf("session = %#v, %v", session, err)
	}
	// Her account has the new password now and syncs with it, and sending
	// keeps its own.
	if saved := f.aliceMailPassword(t); saved != "changed-elsewhere" {
		t.Fatalf("saved password = %q", saved)
	}
	if err := f.accountStore.WithAccountForUser(t.Context(), "alice", id, func(local *config.AccountStore, _ *storage.DB) error {
		sending, err := local.DecryptSmtpPassword(t.Context(), id)
		if err != nil || sending != "sending-only" {
			t.Errorf("sending password = %q, %v", sending, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	waitUserIMAP(t, func() bool { return f.messageCount(t, "alice") == 2 })

	// A server that limits logins says nothing about the password, and isn't
	// asked again until it has had its rest.
	server.setLogin("changed-elsewhere", "NO [UNAVAILABLE] try again later")
	if reason := f.refusedMailLogin(t, "alice@example.com", "changed-elsewhere"); reason != "mail_server_unavailable" {
		t.Fatalf("reason for a server that limits logins = %s", reason)
	}
	asked = server.logins()
	if reason := f.refusedMailLogin(t, "alice@example.com", "changed-elsewhere"); reason != "mail_server_unavailable" || server.logins() != asked {
		t.Fatalf("reason during the rest = %s, after %d more sign-ins at the server", reason, server.logins()-asked)
	}
}

// The password goes only to the server the login account was turned on for.
func TestUserMailLoginStopsWhenTheAccountChanges(t *testing.T) {
	for name, change := range map[string]models.CreateAccountRequest{
		"server":   {Provider: "imap", IMAPHost: "elsewhere.example.com", IMAPPort: 993, IMAPTLSMode: "tls", Password: "another"},
		"port":     {Provider: "imap", IMAPPort: 1},
		"username": {Provider: "imap", Username: "mallory"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUserStorageFixtureMode(t, true)
			server := newRoutedIMAPServer(t)
			f.useIMAPServer(t, server)
			f.makeLoginAccount(t, "alice@example.com")
			if name == "port" {
				host, _, _ := net.SplitHostPort(server.listener.Addr().String())
				for _, add := range []func(context.Context, string, string, int, string) error{f.system.AddPlaintextTransportException, f.system.AddPrivateTargetException} {
					if err := add(t.Context(), "imap", host, change.IMAPPort, "alice"); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := f.aliceMailPassword(t)
			if change.Password != "" {
				before = change.Password
			}
			if err := f.accountStore.UpdateAccount(t.Context(), "alice", f.accounts["alice"].ID, &change); err != nil {
				t.Fatal(err)
			}
			if reason := f.refusedMailLogin(t, "alice@example.com", "synthetic-only"); reason != "mail_account_changed" {
				t.Fatalf("reason = %s", reason)
			}
			if server.logins() != 0 || f.aliceMailPassword(t) != before {
				t.Fatalf("%d sign-ins at the server, saved password %q", server.logins(), f.aliceMailPassword(t))
			}
		})
	}
	t.Run("deleted", func(t *testing.T) {
		f := newUserStorageFixtureMode(t, true)
		f.makeLoginAccount(t, "alice@example.com")
		if err := f.accountStore.DeleteAccount(t.Context(), "alice", f.accounts["alice"].ID, f.imap.Cleanup); err != nil {
			t.Fatal(err)
		}
		if reason := f.refusedMailLogin(t, "alice@example.com", "synthetic-only"); reason != "mail_account_changed" {
			t.Fatalf("reason = %s", reason)
		}
	})
	t.Run("server down", func(t *testing.T) {
		f := newUserStorageFixtureMode(t, true)
		server := newRoutedIMAPServer(t)
		f.useIMAPServer(t, server)
		f.makeLoginAccount(t, "alice@example.com")
		_ = server.listener.Close()
		if reason := f.refusedMailLogin(t, "alice@example.com", "synthetic-only"); reason != "mail_server_unavailable" {
			t.Fatalf("reason = %s", reason)
		}
	})
}

func TestUserMailLoginWithJMAPAccount(t *testing.T) {
	f, server := newJMAPDraftFixture(t)
	f.makeLoginAccount(t, "robin@example.test")
	server.mu.Lock()
	server.password = "changed-elsewhere"
	server.mu.Unlock()
	if reason := f.refusedMailLogin(t, "robin@example.test", "secret"); reason != "invalid_credentials" {
		t.Fatalf("reason for a wrong password = %s", reason)
	}
	if response := f.postLogin(t, "robin@example.test", "changed-elsewhere"); response.Code != http.StatusSeeOther {
		t.Fatalf("sign-in = %d", response.Code)
	}
	if saved := f.aliceMailPassword(t); saved != "changed-elsewhere" {
		t.Fatalf("saved password = %q", saved)
	}

	// A page that answers anyone, whatever the password, signs nobody in.
	open := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"capabilities": {"urn:ietf:params:jmap:core": {}}, "accounts": {}, "primaryAccounts": {}, "apiUrl": "/jmap/"}`))
	}))
	defer open.Close()
	target, err := url.Parse(open.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(target.Port())
	if err != nil {
		t.Fatal(err)
	}
	for _, add := range []func(context.Context, string, string, int, string) error{f.system.AddPlaintextTransportException, f.system.AddPrivateTargetException} {
		if err := add(t.Context(), "http", target.Hostname(), port, "administrator"); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.accountStore.UpdateAccount(t.Context(), "alice", f.accounts["alice"].ID, &models.CreateAccountRequest{Provider: "jmap", JMAPSessionURL: open.URL + "/session", Password: "secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.system.Write().ExecContext(t.Context(), `UPDATE mail_logins SET jmap_session_url = ?`, open.URL+"/session"); err != nil {
		t.Fatal(err)
	}
	if reason := f.refusedMailLogin(t, "robin@example.test", "anything"); reason != "mail_server_unavailable" {
		t.Fatalf("reason for a server without mail = %s", reason)
	}
}

// An administrator turns a login account on only when the server takes the
// password Gofer has for it, and is shown the server it goes to.
func TestUserMailLoginIsTurnedOnWithTheSavedPassword(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	server := newRoutedIMAPServer(t)
	f.useIMAPServer(t, server)
	id := f.accounts["alice"].ID
	for _, statement := range []string{
		`INSERT INTO users(id, username, username_normalized, user_type, is_admin) VALUES('administrator', 'administrator', 'administrator', 'management', 1)`,
		`INSERT INTO admin_role_assignments(user_id, role, scope, updated_at) VALUES('administrator', 'super_admin', 'everyone', CURRENT_TIMESTAMP)`,
	} {
		if _, err := f.system.Write().ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	session, err := f.auth.CreateAuthenticatedSession(t.Context(), "administrator", "console", auth.AuthenticationMethodPassword, auth.AssuranceLevelMultiFactor)
	if err != nil {
		t.Fatal(err)
	}
	if verified, err := f.auth.RecordSessionStepUp(t.Context(), "administrator", session.ID, auth.AuthenticationMethodTOTP); err != nil || !verified {
		t.Fatalf("verify = %t, %v", verified, err)
	}
	login, err := f.auth.MailLoginAccount(t.Context(), "alice", id)
	if err != nil {
		t.Fatal(err)
	}
	if host, port, _ := net.SplitHostPort(server.listener.Addr().String()); login.IMAPHost != host || strconv.Itoa(login.IMAPPort) != port || login.Address != "alice@example.com" {
		t.Fatalf("login = %+v", login)
	}
	options := auth.AdministratorMailLoginOptions{ActorUserID: "administrator", ActorSessionID: session.ID, TargetUserID: "alice", AccountID: id, Reference: login.Reference()}

	server.setLogin("changed-elsewhere", "")
	if _, err := f.auth.SetAdministratorUserMailLogin(t.Context(), options); !errors.Is(err, auth.ErrMailLoginRejected) {
		t.Fatalf("turn on with an old password = %v", err)
	}
	if err := f.accountStore.UpdateAccount(t.Context(), "alice", id, &models.CreateAccountRequest{Provider: "imap", Password: "changed-elsewhere"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.SetAdministratorUserMailLogin(t.Context(), options); err != nil {
		t.Fatalf("turn on = %v", err)
	}
	if !f.auth.MailLoginWorks(t.Context(), "alice") {
		t.Fatal("the login account doesn't work")
	}
	if response := f.postLogin(t, "alice@example.com", "changed-elsewhere"); response.Code != http.StatusSeeOther {
		t.Fatalf("sign-in = %d", response.Code)
	}
	if err := f.accountStore.UpdateAccount(t.Context(), "alice", id, &models.CreateAccountRequest{Provider: "imap", Username: "someone"}); err != nil {
		t.Fatal(err)
	}
	if f.auth.MailLoginWorks(t.Context(), "alice") {
		t.Fatal("an account with another username still works")
	}

	// Accounts without a username and password of their own sign nobody in.
	for _, statement := range []string{`UPDATE accounts SET auth_method = 'oauth2'`, `UPDATE accounts SET auth_method = 'plain', encrypted_password = NULL`, `UPDATE accounts SET provider = 'dav'`} {
		if err := f.accountStore.WithAccountForUser(t.Context(), "alice", id, func(_ *config.AccountStore, db *storage.DB) error {
			_, err := db.Write().ExecContext(t.Context(), statement)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.auth.MailLoginAccount(t.Context(), "alice", id); !errors.Is(err, auth.ErrMailLoginAccountUnsuitable) {
			t.Fatalf("after %s = %v", statement, err)
		}
	}
	if _, err := f.auth.MailLoginAccount(t.Context(), "bob", id); !errors.Is(err, auth.ErrMailLoginAccountChanged) {
		t.Fatalf("alice's account for bob = %v", err)
	}
}

// In her own settings, alice sees that the account signs her in, and can't
// delete or move it while that is her only way in.
func TestUserMailLoginInHerOwnSettings(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	server := newRoutedIMAPServer(t)
	f.useIMAPServer(t, server)
	id := f.accounts["alice"].ID
	path := "/api/accounts/" + id
	host, port, _ := net.SplitHostPort(server.listener.Addr().String())
	form := func(change ...string) string {
		values := url.Values{"provider": {"imap"}, "email_address": {"alice@example.com"}, "display_name": {"alice"}, "auth_method": {"plain"},
			"imap_host": {host}, "imap_port": {port}, "imap_tls_mode": {"plaintext"}, "username": {"alice"},
			"smtp_host": {"smtp.example.com"}, "smtp_port": {"465"}, "smtp_tls_mode": {"tls"}}
		for i := 0; i < len(change); i += 2 {
			values.Set(change[i], change[i+1])
		}
		return values.Encode()
	}
	see := func(name, page string, want, never []string) {
		t.Helper()
		response := f.request("alice", http.MethodGet, page, "")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %s = %d %s", name, page, response.Code, response.Body)
		}
		for _, text := range want {
			if !strings.Contains(response.Body.String(), text) {
				t.Errorf("%s: %s lacks %q", name, page, text)
			}
		}
		for _, text := range never {
			if strings.Contains(response.Body.String(), text) {
				t.Errorf("%s: %s has %q", name, page, text)
			}
		}
	}
	// The Security page opens for someone who just verified who they are.
	if verified, err := f.auth.RecordSessionStepUp(t.Context(), "alice", f.sessions["alice"].ID, auth.AuthenticationMethodPassword); err != nil || !verified {
		t.Fatalf("verify = %t, %v", verified, err)
	}
	marks := []string{"data-account-mail-login=", "data-account-delete-mail-login", "data-edit-account-mail-login", "data-local-login-mail"}
	for _, page := range []string{"/settings/accounts", path + "/edit", "/settings/security"} {
		see("no login account", page, nil, marks)
	}

	f.makeLoginAccount(t, "Alice.Login@example.com")
	see("only way in", "/settings/accounts", []string{`data-account-mail-login="works"`, "Alice.Login@example.com", "your only way to sign in to Gofer, so you can&#39;t delete it yet"}, nil)
	see("only way in", path+"/edit", []string{"encryption and username can&#39;t change yet"}, nil)
	see("only way in", "/settings/security", []string{"data-local-login-mail", "Alice.Login@example.com"}, nil)
	for name, body := range map[string]string{
		"username": form("username", "someone"), "port": form("imap_port", "1"), "encryption": form("imap_tls_mode", "starttls"),
		"server": form("imap_host", "elsewhere.example.com", "imap_port", "993", "imap_tls_mode", "tls", "password", "another"),
	} {
		if response := f.request("alice", http.MethodPost, path+"/edit", body); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "your only way to sign in") {
			t.Fatalf("change the %s = %d %s", name, response.Code, response.Body)
		}
	}
	if response := f.request("alice", http.MethodPost, path+"/edit", form("email_address", "alice.new@example.com", "display_name", "Alice", "password", "new-password")); response.Code != http.StatusOK {
		t.Fatalf("change what doesn't matter = %d %s", response.Code, response.Body)
	}
	if !f.auth.MailLoginWorks(t.Context(), "alice") || f.aliceMailPassword(t) != "new-password" {
		t.Fatal("a new password or address ended signing in")
	}
	if response := f.request("alice", http.MethodDelete, path, ""); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "your only way to sign in") {
		t.Fatalf("delete her only way in = %d %s", response.Code, response.Body)
	}
	if state, err := f.routing.AccountStateForUser(t.Context(), "alice", id); err != nil || state != storage.AccountActive {
		t.Fatalf("account = %s, %v", state, err)
	}

	// With a Gofer password too, she may, and is told what ends.
	if _, err := f.system.Write().ExecContext(t.Context(), `INSERT INTO password_credentials (user_id, password_hash, created_at, changed_at) VALUES ('alice', 'hash', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	see("another way in", "/settings/accounts", []string{`data-account-mail-login="works"`, "no longer be able to sign in to Gofer with Alice.Login@example.com"}, []string{"your only way"})
	see("another way in", path+"/edit", []string{"until an administrator turns it on again"}, []string{"your only way"})
	if response := f.request("alice", http.MethodPost, path+"/edit", form("username", "someone")); response.Code != http.StatusOK {
		t.Fatalf("change the username = %d %s", response.Code, response.Body)
	}
	see("changed", "/settings/accounts", []string{`data-account-mail-login="changed"`}, []string{"data-account-delete-mail-login"})
	see("changed", path+"/edit", nil, marks)
	see("changed", "/settings/security", nil, marks)
	if response := f.request("alice", http.MethodDelete, path, ""); response.Code != http.StatusAccepted {
		t.Fatalf("delete = %d %s", response.Code, response.Body)
	}
	if login, err := f.auth.MailLoginOf(t.Context(), "alice"); err != nil || login != nil {
		t.Fatalf("login account left = %+v, %v", login, err)
	}
}

// A login account that moves to the server approved for its address goes on
// signing alice in, though it's her only way in, and any other move doesn't.
func TestUserMailLoginMovesToTheApprovedServer(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	f.useIMAPServer(t, newRoutedIMAPServer(t))
	f.makeLoginAccount(t, "alice@example.com")
	next := newRoutedIMAPServer(t)
	host, portText, _ := net.SplitHostPort(next.listener.Addr().String())
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	for _, add := range []func(context.Context, string, string, int, string) error{f.system.AddPlaintextTransportException, f.system.AddPrivateTargetException} {
		if err := add(t.Context(), "imap", host, port, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/accounts/" + f.accounts["alice"].ID + "/edit"
	form := func(change ...string) string {
		values := url.Values{"provider": {"imap"}, "email_address": {"alice@example.com"}, "display_name": {"alice"}, "auth_method": {"plain"},
			"imap_host": {host}, "imap_port": {portText}, "imap_tls_mode": {"plaintext"}, "username": {"alice"}, "password": {"synthetic-only"},
			"smtp_host": {"smtp.example.com"}, "smtp_port": {"465"}, "smtp_tls_mode": {"tls"}}
		for i := 0; i < len(change); i += 2 {
			values.Set(change[i], change[i+1])
		}
		return values.Encode()
	}
	if response := f.request("alice", http.MethodPost, path, form()); response.Code != http.StatusConflict {
		t.Fatalf("move to a server that isn't approved = %d %s", response.Code, response.Body)
	}
	if body := f.request("alice", http.MethodGet, path, "").Body.String(); strings.Contains(body, "data-account-mail-sign-in-approved") {
		t.Fatal("a server is offered before one is approved")
	}
	if _, err := f.system.Write().ExecContext(t.Context(), `INSERT INTO mail_login_servers (domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username_format)
		VALUES ('example.com', 'imap', ?, ?, 'plaintext', 'smtp.example.com', 465, 'tls', 'local')`, host, port); err != nil {
		t.Fatal(err)
	}
	if body := f.request("alice", http.MethodGet, path, "").Body.String(); !strings.Contains(body, "data-account-mail-sign-in-approved") || !strings.Contains(body, "Your administrator approved "+host+":"+portText) {
		t.Fatal("alice isn't told where her account can move")
	}
	if response := f.request("alice", http.MethodPost, path, form("username", "someone")); response.Code != http.StatusConflict {
		t.Fatalf("move to someone else's mailbox = %d %s", response.Code, response.Body)
	}
	if response := f.request("alice", http.MethodPost, path, form()); response.Code != http.StatusOK {
		t.Fatalf("move to the approved server = %d %s", response.Code, response.Body)
	}
	if !f.auth.MailLoginWorks(t.Context(), "alice") {
		t.Fatal("the move ended signing in")
	}
	if body := f.request("alice", http.MethodGet, path, "").Body.String(); strings.Contains(body, "data-account-mail-sign-in-approved") {
		t.Fatal("she's told to move to the server she's on")
	}
	next.setLogin("synthetic-only", "")
	asked := next.logins()
	if response := f.postLogin(t, "alice@example.com", "synthetic-only"); response.Code != http.StatusSeeOther || next.logins() <= asked {
		t.Fatalf("sign-in = %d, %d sign-ins at the approved server", response.Code, next.logins()-asked)
	}
	// From here on that's the server it was turned on for.
	if _, err := f.system.Write().ExecContext(t.Context(), `DELETE FROM mail_login_servers`); err != nil {
		t.Fatal(err)
	}
	if !f.auth.MailLoginWorks(t.Context(), "alice") {
		t.Fatal("removing the approved server ended signing in")
	}
}
