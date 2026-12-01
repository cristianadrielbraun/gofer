package config

import (
	"context"
	"errors"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func outlookAccountTestRequest(subject, email string) *models.CreateAccountRequest {
	return &models.CreateAccountRequest{Provider: "outlook", ProviderAccountID: subject, EmailAddress: email, DisplayName: "Lena at Microsoft", AuthMethod: "oauth2"}
}

func gmailAccountTestRequest(subject, email string) *models.CreateAccountRequest {
	return &models.CreateAccountRequest{
		Provider: "gmail", ProviderAccountID: subject, EmailAddress: email, DisplayName: "Lena at Google", AuthMethod: "oauth2",
		IMAPHost: "imap.gmail.com", IMAPPort: 993, IMAPTLSMode: "tls", SMTPHost: "smtp.gmail.com", SMTPPort: 465, SMTPTLSMode: "tls", Username: email,
	}
}

func imapAccountTestRequest(host, login string) *models.CreateAccountRequest {
	req := secureAccountStoreTestRequest(login)
	req.IMAPHost = host
	return req
}

// aliasAccountTestRequest signs in as login to send from another address.
func aliasAccountTestRequest(host, login, address string) *models.CreateAccountRequest {
	req := imapAccountTestRequest(host, login)
	req.EmailAddress = address
	return req
}

func jmapAccountTestRequest(sessionURL, login string) *models.CreateAccountRequest {
	return &models.CreateAccountRequest{Provider: "jmap", EmailAddress: login, DisplayName: "Lena over JMAP", JMAPSessionURL: sessionURL, Username: login, Password: "secret"}
}

// checkMailboxesSharingAnAddress connects one address in several ways. Only a
// mailbox connected the same way a second time is refused: an address alone
// never makes two accounts the same mailbox, and one login can have an
// account for each address it sends from.
func checkMailboxesSharingAnAddress(t *testing.T, create func(*models.CreateAccountRequest) (string, error)) {
	t.Helper()
	ids := map[string]bool{}
	for _, step := range []struct {
		name string
		req  *models.CreateAccountRequest
		same bool
	}{
		{"Microsoft account", outlookAccountTestRequest("ms-lena", "lena@example.com"), false},
		{"the server hosting the address", imapAccountTestRequest("mail.example.com", "lena@example.com"), false},
		{"that server again", imapAccountTestRequest("MAIL.example.com ", "LENA@example.com"), true},
		{"that login for an alias", aliasAccountTestRequest("mail.example.com", "lena@example.com", "sales@example.com"), false},
		{"the Microsoft account again", outlookAccountTestRequest("ms-lena", "lena@example.com"), true},
		{"another Microsoft account with the address", outlookAccountTestRequest("ms-other", "lena@example.com"), false},
		{"Google account", gmailAccountTestRequest("google-lena", "lena@example.com"), false},
		{"Google's IMAP server with a password", imapAccountTestRequest("imap.gmail.com", "lena@example.com"), false},
		{"JMAP", jmapAccountTestRequest("https://jmap.example.com/.well-known/jmap", "lena@example.com"), false},
		{"JMAP again", jmapAccountTestRequest("https://jmap.example.com/.well-known/jmap", "Lena@example.com"), true},
	} {
		id, err := create(step.req)
		if step.same {
			if !errors.Is(err, ErrMailboxExists) {
				t.Fatalf("%s: error = %v, want ErrMailboxExists", step.name, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: error = %v", step.name, err)
		}
		if ids[id] {
			t.Fatalf("%s: got the ID %q of another account", step.name, id)
		}
		ids[id] = true
	}
}

func TestSharedStoreKeepsMailboxesSharingAnAddress(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	checkMailboxesSharingAnAddress(t, func(req *models.CreateAccountRequest) (string, error) {
		account, err := store.CreateAccount(ctx, "default", req)
		if err != nil {
			return "", err
		}
		return account.ID, nil
	})
}

func TestUserStoreKeepsMailboxesSharingAnAddress(t *testing.T) {
	_, _, accounts := newUserAccountTestStore(t)
	checkMailboxesSharingAnAddress(t, func(req *models.CreateAccountRequest) (string, error) {
		account, err := accounts.CreateAccount(t.Context(), "alice", req)
		if err != nil {
			return "", err
		}
		return account.ID, nil
	})
}

// An edit can't make an account connect to a mailbox another account
// already connects to the same way, but it can give it another's address.
func TestEditingAnAccountChecksItsMailboxNotItsAddress(t *testing.T) {
	_, _, accounts := newUserAccountTestStore(t)
	if _, err := accounts.CreateAccount(t.Context(), "alice", imapAccountTestRequest("mail.example.com", "lena@example.com")); err != nil {
		t.Fatal(err)
	}
	other, err := accounts.CreateAccount(t.Context(), "alice", imapAccountTestRequest("backup.example.com", "lena@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	edit := imapAccountTestRequest("mail.example.com", "lena@example.com")
	edit.Password = ""
	if err := accounts.UpdateAccount(t.Context(), "alice", other.ID, edit); !errors.Is(err, ErrMailboxExists) {
		t.Fatalf("moving to a connected mailbox: error = %v, want ErrMailboxExists", err)
	}
	if err := accounts.WithAccountForUser(t.Context(), "alice", other.ID, func(_ *AccountStore, db *storage.DB) error {
		var host string
		if err := db.Read().QueryRow(`SELECT imap_host FROM accounts WHERE id = ?`, other.ID).Scan(&host); err != nil {
			return err
		}
		if host != "backup.example.com" {
			t.Fatalf("refused edit was saved: IMAP server %q", host)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	edit = imapAccountTestRequest("backup.example.com", "lena@example.com")
	edit.Password, edit.EmailAddress = "", "lena@example.com"
	if err := accounts.UpdateAccount(t.Context(), "alice", other.ID, edit); err != nil {
		t.Fatalf("keeping the shared address: %v", err)
	}
}

// Signing in to Microsoft or Google finds only the account signed in to that
// same Microsoft or Google account, never another one with its address.
func TestOAuthLookupsMatchTheProviderAccountNotTheAddress(t *testing.T) {
	_, _, accounts := newUserAccountTestStore(t)
	if _, err := accounts.CreateAccount(t.Context(), "alice", imapAccountTestRequest("mail.example.com", "lena@example.com")); err != nil {
		t.Fatal(err)
	}
	if id, err := accounts.FindOAuthAccount(t.Context(), "alice", "outlook", "ms-lena", "lena@example.com"); err != nil || id != "" {
		t.Fatalf("FindOAuthAccount() beside an IMAP account = %q, %v; want none", id, err)
	}
	outlook, err := accounts.CreateAccount(t.Context(), "alice", outlookAccountTestRequest("ms-lena", "lena@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if id, err := accounts.FindOAuthAccount(t.Context(), "alice", "outlook", "ms-lena", "lena@example.com"); err != nil || id != outlook.ID {
		t.Fatalf("FindOAuthAccount() = %q, %v; want %q", id, err, outlook.ID)
	}
	if id, err := accounts.FindOAuthAccount(t.Context(), "alice", "outlook", "ms-other", "lena@example.com"); err != nil || id != "" {
		t.Fatalf("FindOAuthAccount() for another Microsoft account = %q, %v; want none", id, err)
	}

	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	shared, err := store.CreateAccount(ctx, "default", outlookAccountTestRequest("ms-lena", "lena@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if id, err := store.FindProviderAccountID(ctx, "default", "outlook", "ms-lena", "lena@example.com"); err != nil || id != shared.ID {
		t.Fatalf("FindProviderAccountID() = %q, %v; want %q", id, err, shared.ID)
	}
	if id, err := store.FindProviderAccountID(ctx, "default", "outlook", "ms-other", "lena@example.com"); err != nil || id != "" {
		t.Fatalf("FindProviderAccountID() for another Microsoft account = %q, %v; want none", id, err)
	}
	// Accounts saved before Gofer kept the Microsoft account ID still match
	// by their address, so signing in again keeps them.
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address, auth_method) VALUES ('acc_older', 'default', 'outlook', '', 'robin@example.com', 'oauth2')`); err != nil {
		t.Fatal(err)
	}
	if id, err := store.FindProviderAccountID(ctx, "default", "outlook", "ms-robin", "Robin@example.com"); err != nil || id != "acc_older" {
		t.Fatalf("FindProviderAccountID() for an older account = %q, %v; want acc_older", id, err)
	}
}

// Mail added to a calendars and contacts account can have an address another
// account has, as long as it is another mailbox.
func TestAddMailAllowsAnAddressAnotherMailboxHas(t *testing.T) {
	_, _, accounts := newUserAccountTestStore(t)
	if _, err := accounts.CreateAccount(t.Context(), "alice", outlookAccountTestRequest("ms-alice", "alice@example.com")); err != nil {
		t.Fatal(err)
	}
	account, err := accounts.CreateAccount(t.Context(), "alice", davAccountTestRequest("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if err := accounts.AddMail(t.Context(), "alice", account.ID, secureAccountStoreTestRequest("alice@example.com")); err != nil {
		t.Fatalf("AddMail() beside the Microsoft account = %v", err)
	}
}
