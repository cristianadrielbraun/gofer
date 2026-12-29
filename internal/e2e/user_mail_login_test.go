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
