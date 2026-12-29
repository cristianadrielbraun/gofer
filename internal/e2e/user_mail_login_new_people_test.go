package e2e

import (
	"net/http"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// letNewPeopleJoin turns the switch on for every approved server.
func (f *Fixture) letNewPeopleJoin(t *testing.T) {
	t.Helper()
	if _, err := f.system.Write().ExecContext(t.Context(), `UPDATE mail_login_servers SET new_people = 1`); err != nil {
		t.Fatal(err)
	}
}

// personNamed is the ID of who has username, "" for nobody.
func (f *Fixture) personNamed(t *testing.T, username string) (userID string) {
	t.Helper()
	if err := f.system.Read().QueryRowContext(t.Context(), `SELECT COALESCE(MAX(id), '') FROM users WHERE username = ?`, username).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	return userID
}

// newPeopleFixture has a server for example.com that takes new people, and
// knows one password for every mailbox.
func newPeopleFixture(t *testing.T) (*Fixture, *routedIMAPServer) {
	t.Helper()
	f := newUserStorageFixtureMode(t, true)
	server := newRoutedIMAPServer(t)
	f.useIMAPServer(t, server)
	f.approveIMAPServer(t, server)
	f.letNewPeopleJoin(t)
	server.setLogin("their mail password", "")
	return f, server
}

// Sam has a mailbox on the server and no Gofer: signing in makes one.
func TestSomeoneNewJoinsWithAnIMAPAccount(t *testing.T) {
	f, _ := newPeopleFixture(t)
	if response := f.postLogin(t, "sam@example.com", "a guess"); response.Code != http.StatusUnauthorized || f.personNamed(t, "sam") != "" {
		t.Fatalf("a wrong password = %d, and made %q", response.Code, f.personNamed(t, "sam"))
	}
	response := f.postLogin(t, "sam@example.com", "their mail password")
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/" || len(response.Result().Cookies()) == 0 {
		t.Fatalf("first sign-in = %d %v", response.Code, response.Header())
	}
	sam := f.personNamed(t, "sam")
	if sam == "" || f.statusOf(t, sam) != "active" || !f.auth.MailLoginWorks(t.Context(), sam) {
		t.Fatalf("sam = %q", sam)
	}
	configs, passwords := f.accountsOf(t, sam)
	if len(configs) != 1 || configs[0].Username != "sam" || passwords[0] != "their mail password" {
		t.Fatalf("%d accounts, passwords %q", len(configs), passwords)
	}
	// Their mail goes out under their address until they choose a name.
	if err := f.accountStore.WithUser(t.Context(), sam, func(_ *config.AccountStore, db *storage.DB) error {
		var name, sender string
		if err := db.Read().QueryRowContext(t.Context(), `SELECT display_name, COALESCE(sender_name, '') FROM accounts`).Scan(&name, &sender); err != nil {
			return err
		}
		if name != "sam@example.com" || sender != "" {
			t.Errorf("account name = %q, sender name = %q", name, sender)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if response := f.postLogin(t, "sam@example.com", "their mail password"); response.Code != http.StatusSeeOther || f.personNamed(t, "sam2") != "" {
		t.Fatalf("second sign-in = %d", response.Code)
	}
}

func TestSomeoneNewJoinsWithAJMAPAccount(t *testing.T) {
	f, server := newJMAPDraftFixture(t)
	if _, err := f.system.Write().ExecContext(t.Context(), `INSERT INTO mail_login_servers (domain, provider, jmap_session_url, username_format)
		VALUES ('example.test', 'jmap', ?, 'address')`, server.URL+"/.well-known/jmap"); err != nil {
		t.Fatal(err)
	}
	server.mu.Lock()
	server.login, server.password, server.identity = "sam@example.test", "their mail password", "sam@example.test"
	server.mu.Unlock()
	// Off until it's switched on.
	if response := f.postLogin(t, "sam@example.test", "their mail password"); response.Code != http.StatusUnauthorized || f.personNamed(t, "sam") != "" {
		t.Fatalf("with the switch off = %d", response.Code)
	}
	f.letNewPeopleJoin(t)
	if response := f.postLogin(t, "sam@example.test", "their mail password"); response.Code != http.StatusSeeOther {
		t.Fatalf("first sign-in = %d", response.Code)
	}
	configs, passwords := f.accountsOf(t, f.personNamed(t, "sam"))
	if len(configs) != 1 || configs[0].Provider != "jmap" || configs[0].Username != "sam@example.test" || passwords[0] != "their mail password" {
		t.Fatalf("accounts = %+v, passwords %q", configs, passwords)
	}
}

// Bob has the mailbox as an ordinary account, whether or not he can sign in.
// Signing in with it doesn't make him a second Gofer.
func TestSomeoneWithTheMailboxIsNotNew(t *testing.T) {
	for _, status := range []string{"active", "disabled"} {
		t.Run(status, func(t *testing.T) {
			f, _ := newPeopleFixture(t)
			if _, err := f.system.Write().ExecContext(t.Context(), `UPDATE users SET status = ? WHERE id = 'bob'`, status); err != nil {
				t.Fatal(err)
			}
			if response := f.postLogin(t, "Bob@example.com", "their mail password"); response.Code != http.StatusUnauthorized {
				t.Fatalf("sign-in = %d", response.Code)
			}
			var person, reason string
			if err := f.system.Read().QueryRowContext(t.Context(), `SELECT subject_user_id, reason FROM auth_events WHERE event_type = 'login_failed' ORDER BY rowid DESC LIMIT 1`).Scan(&person, &reason); err != nil {
				t.Fatal(err)
			}
			if person != "bob" || reason != string(auth.AuthEventReasonMailAccountInUse) || f.personNamed(t, "bob2") != "" {
				t.Fatalf("refused with %s for %s", reason, person)
			}
		})
	}
}

// Someone whose deletion has started can't come back as someone new, with any
// address they had.
func TestSomeoneDeletedDoesNotJoinAgain(t *testing.T) {
	f, _ := newPeopleFixture(t)
	session := f.consoleSession(t)
	if _, err := f.accountStore.CreateAccount(t.Context(), "bob", &models.CreateAccountRequest{Provider: "imap", AuthMethod: "plain",
		EmailAddress: "robert@example.com", DisplayName: "robert@example.com", Username: "robert", Password: "synthetic-only",
		IMAPHost: "imap.example.net", IMAPPort: 993, IMAPTLSMode: "tls", SMTPHost: "smtp.example.net", SMTPPort: 465, SMTPTLSMode: "tls"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.system.Write().ExecContext(t.Context(), `UPDATE users SET status = 'disabled' WHERE id = 'bob'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.auth.PrepareAdministratorUserDeletion(t.Context(), auth.PrepareAdministratorUserDeletionOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, TargetUserID: "bob", Confirmation: "bob",
	}); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"bob@example.com", "robert@example.com"} {
		if response := f.postLogin(t, address, "their mail password"); response.Code != http.StatusUnauthorized {
			t.Fatalf("%s = %d", address, response.Code)
		}
		var reason string
		if err := f.system.Read().QueryRowContext(t.Context(), `SELECT reason FROM auth_events WHERE event_type = 'login_failed' ORDER BY rowid DESC LIMIT 1`).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		if reason != string(auth.AuthEventReasonMailAddressKeptOut) || f.personNamed(t, "robert") != "" {
			t.Fatalf("%s was refused with %s", address, reason)
		}
	}
}
