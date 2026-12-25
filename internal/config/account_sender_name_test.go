package config

import (
	"path/filepath"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The account wizard saves the sender name with a new account, so renaming
// the account later doesn't change the name its mail goes out under.
// Updating the account, as a reconnect does, leaves it alone.
func TestNewAccountsKeepTheWizardsSenderName(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().Exec(`INSERT INTO users(id,username,username_normalized) VALUES('alice','alice','alice')`); err != nil {
		t.Fatal(err)
	}
	accounts, err := NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	senderName := func(id string) string {
		t.Helper()
		var name string
		if err := db.Read().QueryRow(`SELECT sender_name FROM accounts WHERE id = ?`, id).Scan(&name); err != nil {
			t.Fatal(err)
		}
		return name
	}

	req := secureAccountStoreTestRequest("alex@example.com")
	req.SenderName = "  Alex\n Rivera "
	created, err := accounts.CreateAccount(t.Context(), "alice", req)
	if err != nil {
		t.Fatal(err)
	}
	if got := senderName(created.ID); got != "Alex Rivera" {
		t.Fatalf("new account sender name = %q, want Alex Rivera", got)
	}
	update := secureAccountStoreTestRequest("alex@example.com")
	update.DisplayName = "Alex (Work)"
	update.SenderName = "Someone else"
	if err := accounts.UpdateAccount(t.Context(), created.ID, update); err != nil {
		t.Fatal(err)
	}
	if got := senderName(created.ID); got != "Alex Rivera" {
		t.Fatalf("after an update, sender name = %q, want Alex Rivera", got)
	}

	// Without the wizard's choice the account sends under its name, as before.
	plain, err := accounts.CreateAccount(t.Context(), "alice", secureAccountStoreTestRequest("sam@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if got := senderName(plain.ID); got != "" {
		t.Fatalf("account without a chosen sender name has %q", got)
	}

	// An account with no mail sends nothing, so it keeps no sender name,
	// until mail is added to it.
	dav := davAccountTestRequest("alice")
	dav.SenderName = "Alex Rivera"
	home, err := accounts.CreateAccount(t.Context(), "alice", dav)
	if err != nil {
		t.Fatal(err)
	}
	if got := senderName(home.ID); got != "" {
		t.Fatalf("account with no mail has sender name %q", got)
	}
	mail := secureAccountStoreTestRequest("home@example.com")
	mail.SenderName = "Alex at home"
	if err := accounts.AddMail(t.Context(), "alice", home.ID, mail); err != nil {
		t.Fatal(err)
	}
	if got := senderName(home.ID); got != "Alex at home" {
		t.Fatalf("after adding mail, sender name = %q, want Alex at home", got)
	}
}

// Adding mail without a chosen sender name keeps the one the account has.
func TestAddMailWithoutASenderNameKeepsTheAccounts(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().Exec(`INSERT INTO users(id,username,username_normalized) VALUES('alice','alice','alice')`); err != nil {
		t.Fatal(err)
	}
	accounts, err := NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	home, err := accounts.CreateAccount(t.Context(), "alice", davAccountTestRequest("alice"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`UPDATE accounts SET sender_name = 'Alex Rivera' WHERE id = ?`, home.ID); err != nil {
		t.Fatal(err)
	}
	if err := accounts.AddMail(t.Context(), "alice", home.ID, secureAccountStoreTestRequest("home@example.com")); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.Read().QueryRow(`SELECT sender_name FROM accounts WHERE id = ?`, home.ID).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "Alex Rivera" {
		t.Fatalf("sender name = %q, want Alex Rivera", name)
	}
}
