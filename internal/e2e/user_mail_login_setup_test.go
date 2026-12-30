package e2e

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// consoleSession is a verified administrator's session.
func (f *Fixture) consoleSession(t *testing.T) *auth.Session {
	t.Helper()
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
	return session
}

// inviteDana sets dana up to join by signing in with address.
func (f *Fixture) inviteDana(t *testing.T, address string) (userID string) {
	t.Helper()
	session := f.consoleSession(t)
	invitation, err := f.auth.CreateAdministratorUserInvitation(t.Context(), auth.CreateAdministratorUserInvitationOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, Name: "Dana Ruiz", Username: "dana", WithMailAccount: true, MailAddress: address,
	})
	if err != nil {
		t.Fatal(err)
	}
	return invitation.User.ID
}

// approveIMAPServer approves server for addresses at example.com, with the
// part before the @ as the username.
func (f *Fixture) approveIMAPServer(t *testing.T, server *routedIMAPServer) {
	t.Helper()
	host, port, _ := net.SplitHostPort(server.listener.Addr().String())
	if _, err := f.system.Write().ExecContext(t.Context(), `INSERT INTO mail_login_servers (domain, provider, imap_host, imap_port, imap_tls_mode, smtp_host, smtp_port, smtp_tls_mode, username_format)
		VALUES ('example.com', 'imap', ?, ?, 'plaintext', 'smtp.example.com', 465, 'tls', 'local')`, host, port); err != nil {
		t.Fatal(err)
	}
}

// accountsOf are a person's accounts with their saved passwords. Someone who
// hasn't joined has nowhere to keep any.
func (f *Fixture) accountsOf(t *testing.T, userID string) (configs []*models.AccountConfig, passwords []string) {
	t.Helper()
	if err := f.accountStore.WithUser(t.Context(), userID, func(local *config.AccountStore, db *storage.DB) error {
		rows, err := db.Read().QueryContext(t.Context(), `SELECT id FROM accounts ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, id := range ids {
			cfg, err := local.GetConfig(t.Context(), id)
			if err != nil {
				return err
			}
			password, err := local.DecryptPassword(t.Context(), id)
			if err != nil {
				return err
			}
			configs, passwords = append(configs, cfg), append(passwords, password)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return configs, passwords
}

func (f *Fixture) statusOf(t *testing.T, userID string) (status string) {
	t.Helper()
	if err := f.system.Read().QueryRowContext(t.Context(), `SELECT status FROM users WHERE id = ?`, userID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

// Dana's first sign-in with her mail password adds the account, on the server
// approved for her address.
func TestUserJoinsBySigningInWithAnIMAPAccount(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	server := newRoutedIMAPServer(t)
	f.useIMAPServer(t, server)
	f.approveIMAPServer(t, server)
	dana := f.inviteDana(t, "Dana@Example.com")
	server.setLogin("her mail password", "")

	if response := f.postLogin(t, "dana@example.com", "a guess"); response.Code != http.StatusUnauthorized || f.statusOf(t, dana) != "pending" {
		t.Fatalf("a wrong password = %d, dana is %s", response.Code, f.statusOf(t, dana))
	}
	response := f.postLogin(t, "dana@example.com", "her mail password")
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/" || len(response.Result().Cookies()) == 0 {
		t.Fatalf("first sign-in = %d %v", response.Code, response.Header())
	}
	host, port, _ := net.SplitHostPort(server.listener.Addr().String())
	configs, passwords := f.accountsOf(t, dana)
	if len(configs) != 1 || passwords[0] != "her mail password" {
		t.Fatalf("%d accounts, passwords %q", len(configs), passwords)
	}
	if cfg := configs[0]; cfg.IMAPHost != host || strconv.Itoa(cfg.IMAPPort) != port || cfg.IMAPTLSMode != "plaintext" || cfg.Username != "Dana" ||
		cfg.SMTPHost != "smtp.example.com" || cfg.SMTPPort != 465 {
		t.Fatalf("account = %+v", cfg)
	}
	if !f.auth.MailLoginWorks(t.Context(), dana) || f.statusOf(t, dana) != "active" {
		t.Fatalf("dana is %s", f.statusOf(t, dana))
	}
	// The next sign-in is an ordinary one, and adds nothing.
	if response := f.postLogin(t, "dana@example.com", "her mail password"); response.Code != http.StatusSeeOther {
		t.Fatalf("second sign-in = %d", response.Code)
	}
	if configs, _ := f.accountsOf(t, dana); len(configs) != 1 {
		t.Fatalf("%d accounts after the second sign-in", len(configs))
	}
}

func TestUserJoinsBySigningInWithAJMAPAccount(t *testing.T) {
	f, server := newJMAPDraftFixture(t)
	if _, err := f.system.Write().ExecContext(t.Context(), `INSERT INTO mail_login_servers (domain, provider, jmap_session_url, username_format)
		VALUES ('example.test', 'jmap', ?, 'address')`, server.URL+"/.well-known/jmap"); err != nil {
		t.Fatal(err)
	}
	// Alice has the server's only mailbox; dana's gets a name of its own.
	server.mu.Lock()
	server.login, server.password, server.identity = "dana@example.test", "her mail password", "dana@example.test"
	server.mu.Unlock()
	dana := f.inviteDana(t, "dana@example.test")
	if response := f.postLogin(t, "dana@example.test", "a guess"); response.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong password = %d", response.Code)
	}
	if response := f.postLogin(t, "dana@example.test", "her mail password"); response.Code != http.StatusSeeOther {
		t.Fatalf("first sign-in = %d", response.Code)
	}
	configs, passwords := f.accountsOf(t, dana)
	if len(configs) != 1 || configs[0].Provider != "jmap" || configs[0].Username != "dana@example.test" || passwords[0] != "her mail password" {
		t.Fatalf("accounts = %+v, passwords %q", configs, passwords)
	}
	if !f.auth.MailLoginWorks(t.Context(), dana) {
		t.Fatal("dana's login account doesn't work")
	}
}

// withoutException takes the test server off the exceptions of kind.
func withoutException(kind string) func(*testing.T, *Fixture, *routedIMAPServer) {
	return func(t *testing.T, f *Fixture, server *routedIMAPServer) {
		host, portText, _ := net.SplitHostPort(server.listener.Addr().String())
		port, _ := strconv.Atoi(portText)
		if err := f.system.RemoveServerException(t.Context(), kind, storage.ServerExceptionEntry("imap", host, port), "alice"); err != nil {
			t.Fatal(err)
		}
	}
}

// Someone who can't be let in stays as they were, with no account, and the
// activity says why.
func TestUserDoesNotJoinWhenTheServerCannotBeAsked(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*testing.T, *Fixture, *routedIMAPServer)
		reason string
	}{
		"server down": {func(_ *testing.T, _ *Fixture, server *routedIMAPServer) { _ = server.listener.Close() }, "mail_server_unavailable"},
		"server busy": {func(_ *testing.T, _ *Fixture, server *routedIMAPServer) {
			server.setLogin("her mail password", "NO [UNAVAILABLE] try again later")
		}, "mail_server_unavailable"},
		"private network": {withoutException(models.MailSecurityExceptionPrivateTarget), "mail_server_unavailable"},
		"unencrypted":     {withoutException(models.MailSecurityExceptionPlaintextTransport), "mail_server_unavailable"},
		"not approved": {func(t *testing.T, f *Fixture, _ *routedIMAPServer) {
			if _, err := f.system.Write().ExecContext(t.Context(), `DELETE FROM mail_login_servers`); err != nil {
				t.Fatal(err)
			}
		}, "mail_server_not_approved"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUserStorageFixtureMode(t, true)
			server := newRoutedIMAPServer(t)
			f.useIMAPServer(t, server)
			f.approveIMAPServer(t, server)
			dana := f.inviteDana(t, "dana@example.com")
			server.setLogin("her mail password", "")
			test.change(t, f, server)
			// The answer isn't waited out: whoever asked has left.
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, err := f.auth.AuthenticateMailLogin(ctx, auth.MailLoginOptions{Address: "dana@example.com", Password: "her mail password", Source: "198.51.100.70"}); err == nil {
				t.Fatal("dana signed in")
			}
			var reason string
			if err := f.system.Read().QueryRowContext(t.Context(), `SELECT reason FROM auth_events
				WHERE event_type = 'login_failed' AND subject_user_id = ? ORDER BY rowid DESC LIMIT 1`, dana).Scan(&reason); err != nil {
				t.Fatal(err)
			}
			if reason != test.reason || f.statusOf(t, dana) != "pending" {
				t.Fatalf("reason = %s, dana is %s", reason, f.statusOf(t, dana))
			}
		})
	}
}

// Gofer may stop after it added the account and before dana is signed in. The
// next sign-in takes that account up, also one that was only half added.
func TestUserFinishesJoiningWithTheAccountAlreadyThere(t *testing.T) {
	for name, half := range map[string]bool{"added": false, "half added": true} {
		t.Run(name, func(t *testing.T) {
			f := newUserStorageFixtureMode(t, true)
			server := newRoutedIMAPServer(t)
			f.useIMAPServer(t, server)
			f.approveIMAPServer(t, server)
			dana := f.inviteDana(t, "dana@example.com")
			server.setLogin("her mail password", "")
			if _, err := f.system.Write().ExecContext(t.Context(), `UPDATE users SET status = 'active' WHERE id = ?`, dana); err != nil {
				t.Fatal(err)
			}
			host, portText, _ := net.SplitHostPort(server.listener.Addr().String())
			port, _ := strconv.Atoi(portText)
			account, err := f.accountStore.CreateAccount(t.Context(), dana, &models.CreateAccountRequest{Provider: "imap", AuthMethod: "plain",
				EmailAddress: "dana@example.com", DisplayName: "dana@example.com", Username: "dana", Password: "her mail password",
				IMAPHost: host, IMAPPort: port, IMAPTLSMode: "plaintext", SMTPHost: "smtp.example.com", SMTPPort: 465, SMTPTLSMode: "tls"})
			if err != nil {
				t.Fatal(err)
			}
			if half {
				if _, err := f.system.Write().ExecContext(t.Context(), `UPDATE gofer_account_directory SET state = 'creating' WHERE account_id = ?`, account.ID); err != nil {
					t.Fatal(err)
				}
			}
			if response := f.postLogin(t, "dana@example.com", "her mail password"); response.Code != http.StatusSeeOther {
				t.Fatalf("sign-in = %d", response.Code)
			}
			if login, err := f.auth.MailLoginOf(t.Context(), dana); err != nil || login == nil || login.AccountID != account.ID {
				t.Fatalf("login account = %+v, %v", login, err)
			}
			if configs, _ := f.accountsOf(t, dana); len(configs) != 1 {
				t.Fatalf("%d accounts", len(configs))
			}
		})
	}
}

// Where two-factor sign-in is required, the first sign-in leads to setting it
// up before anything else.
func TestUserJoiningWithAMailAccountSetsUpTheSecondStep(t *testing.T) {
	f := newUserStorageFixtureMode(t, true)
	server := newRoutedIMAPServer(t)
	f.useIMAPServer(t, server)
	f.approveIMAPServer(t, server)
	dana := f.inviteDana(t, "dana@example.com")
	server.setLogin("her mail password", "")
	if _, err := f.system.Write().ExecContext(t.Context(), `UPDATE users SET mfa_required = 1 WHERE id = ?`, dana); err != nil {
		t.Fatal(err)
	}
	response := f.postLogin(t, "dana@example.com", "her mail password")
	location, err := url.Parse(response.Header().Get("Location"))
	if response.Code != http.StatusSeeOther || err != nil || !strings.HasPrefix(location.Path, "/login/") {
		t.Fatalf("first sign-in = %d to %q", response.Code, response.Header().Get("Location"))
	}
}
