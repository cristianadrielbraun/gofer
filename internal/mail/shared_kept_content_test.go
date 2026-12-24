package mail

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// sharedKeep downloads mail to keep it, in open and personal mode's shared
// database.
type sharedKeep struct {
	db    *storage.DB
	store *config.AccountStore
	sync  *SyncOrchestrator
	blobs string
}

func newSharedKeep(t *testing.T) *sharedKeep {
	t.Helper()
	db := newLabelSyncTestDB(t)
	accounts, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	blobs := t.TempDir()
	return &sharedKeep{db: db, store: accounts, blobs: blobs, sync: NewSyncOrchestrator(db, accounts, store.NewBlobStore(blobs), labelSyncTestTokens{})}
}

// saved is what is on disk of a message: its original and its attachments.
func (f *sharedKeep) saved(t *testing.T, id int64) (raw string, attachments []string) {
	t.Helper()
	var path string
	if err := f.db.Read().QueryRow(`SELECT COALESCE(raw_path,'') FROM messages WHERE id=?`, id).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if path == "" {
		return "", nil
	}
	content, err := message.ReadSavedMessage(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := f.db.Read().Query(`SELECT filename, storage_path FROM attachments WHERE message_id=?`, id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, stored string
		if err := rows.Scan(&name, &stored); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(stored); err != nil {
			t.Fatal(err)
		}
		attachments = append(attachments, name)
	}
	return string(content), attachments
}

// files counts the message files on disk, whether a message uses them or not.
func (f *sharedKeep) files(t *testing.T) int {
	t.Helper()
	count := 0
	if err := filepath.WalkDir(f.blobs, func(_ string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			count++
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

// keepOnce keeps the message twice and checks that it was downloaded once,
// whole, and only for its owner.
func (f *sharedKeep) keepOnce(t *testing.T, id int64, downloads func() int) {
	t.Helper()
	if err := f.sync.KeepMessage(t.Context(), "someone-else", id); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another person's message = %v, want sql.ErrNoRows", err)
	}
	if n := downloads(); n != 0 {
		t.Fatalf("%d downloads for another person", n)
	}
	for range 2 {
		if err := f.sync.KeepMessage(t.Context(), "default", id); err != nil {
			t.Fatal(err)
		}
	}
	raw, attachments := f.saved(t, id)
	if raw != testJMAPRawMIME || len(attachments) != 1 || attachments[0] != "notes.txt" {
		t.Fatalf("saved %q with attachments %v", raw, attachments)
	}
	if n := downloads(); n != 1 {
		t.Fatalf("%d downloads, want 1", n)
	}
}

// Gmail and Outlook mail is kept from their own services, also for an account
// saved before Gofer kept the ID of its Google or Microsoft account.
func TestSharedKeepMessageFromGmailAndOutlook(t *testing.T) {
	for _, provider := range []string{providers.ProviderGmail, providers.ProviderOutlook} {
		for name, subject := range map[string]string{"signed in": "subject-1", "saved before the ID was kept": ""} {
			t.Run(provider+" "+name, func(t *testing.T) {
				f := newSharedKeep(t)
				id := seedLabelSyncMessage(t, f.db, provider, "<e1@example.test>", "remote-1")
				if _, err := f.db.Write().Exec(`UPDATE accounts SET auth_method='oauth2', provider_account_id=? WHERE id='acc'`, subject); err != nil {
					t.Fatal(err)
				}
				downloads := 0
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					downloads++
					switch {
					case r.URL.Path == "/users/me/messages/remote-1" && r.URL.Query().Get("format") == "raw" && r.Header.Get("Authorization") == "Bearer gmail-token":
						_ = json.NewEncoder(w).Encode(map[string]string{"id": "remote-1", "raw": base64.RawURLEncoding.EncodeToString([]byte(testJMAPRawMIME))})
					case r.URL.Path == "/me/messages/remote-1/$value" && r.Header.Get("Authorization") == "Bearer graph-token":
						_, _ = w.Write([]byte(testJMAPRawMIME))
					default:
						http.Error(w, "unexpected request", http.StatusBadRequest)
					}
				}))
				defer server.Close()
				gmail, graph := gmailAPIBaseURL, outlookGraphBaseURL
				gmailAPIBaseURL, outlookGraphBaseURL = server.URL, server.URL
				defer func() { gmailAPIBaseURL, outlookGraphBaseURL = gmail, graph }()
				f.keepOnce(t, id, func() int { return downloads })
			})
		}
	}
}

// A message that changes on the server while it downloads isn't saved under
// what it was, and its files don't stay behind.
func TestSharedKeepMessageDiscardsAChangedMessage(t *testing.T) {
	f := newSharedKeep(t)
	id := seedLabelSyncMessage(t, f.db, providers.ProviderGmail, "<e1@example.test>", "remote-1")
	if _, err := f.db.Write().Exec(`UPDATE accounts SET auth_method='oauth2', provider_account_id='subject-1' WHERE id='acc'`); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := f.db.SetMessageProviderMessageID(context.Background(), id, "remote-2"); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"id": "remote-1", "raw": base64.RawURLEncoding.EncodeToString([]byte(testJMAPRawMIME))})
	}))
	defer server.Close()
	previous := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	defer func() { gmailAPIBaseURL = previous }()
	if err := f.sync.KeepMessage(t.Context(), "default", id); err == nil {
		t.Fatal("saved a message that changed while it downloaded")
	}
	if raw, _ := f.saved(t, id); raw != "" || f.files(t) != 0 {
		t.Fatalf("saved %q, %d files on disk", raw, f.files(t))
	}
}

func TestSharedKeepMessageFromJMAP(t *testing.T) {
	f := newSharedKeep(t)
	server := newFakeJMAPServer(t)
	server.setMailboxes(jmap.Mailbox{ID: "mb-in", Name: "Inbox", Role: "inbox", MyRights: readable()})
	server.emails = []jmap.Email{testJMAPEmail("e1", "Project notes", 1, "mb-in")}
	server.blobs["blob-e1"] = testJMAPRawMIME
	session := server.URL + "/.well-known/jmap"
	endpoint, err := jmap.ParseEndpoint(session)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddPlaintextTransportException(t.Context(), "http", endpoint.Host, endpoint.Port, "administrator"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddPrivateTargetException(t.Context(), "http", endpoint.Host, endpoint.Port, "administrator"); err != nil {
		t.Fatal(err)
	}
	account, err := f.store.CreateAccount(t.Context(), "default", &models.CreateAccountRequest{
		Provider: "jmap", EmailAddress: "robin@example.test", JMAPSessionURL: session, Username: "robin@example.test", Password: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.sync.syncAccount(t.Context(), account.ID, true); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := f.db.Read().QueryRow(`SELECT id FROM messages WHERE account_id=?`, account.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	f.keepOnce(t, id, func() int { return jmapRawDownloads(server) })
}

func newSharedKeepIMAP(t *testing.T) (*sharedKeep, *models.Account, func(id, subject string)) {
	t.Helper()
	f := newSharedKeep(t)
	host, port, seed := startRulesIMAPServer(t)
	if err := f.db.AddPlaintextTransportException(t.Context(), "imap", host, port, "default"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddPrivateTargetException(t.Context(), "imap", host, port, "default"); err != nil {
		t.Fatal(err)
	}
	account, err := f.store.CreateAccount(t.Context(), "default", &models.CreateAccountRequest{
		EmailAddress: "user@example.com", IMAPHost: host, IMAPPort: port, IMAPTLSMode: "plaintext",
		SMTPHost: "smtp.example.com", Username: "user@example.com", Password: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	return f, account, func(id, subject string) {
		t.Helper()
		appendRulesTestMail(t, seed, id, "Corner Shop <orders@corner-shop.example>", subject, "")
	}
}

// A folder rebuilt on the server gives its numbers to other messages, so a
// message isn't kept from it until a sync has read the folder again, and
// nothing of the attempt stays on disk.
func TestSharedKeepMessageRefusesARebuiltIMAPFolder(t *testing.T) {
	f, account, deliver := newSharedKeepIMAP(t)
	deliver("order", "Your order is ready")
	if err := f.sync.syncAccount(t.Context(), account.ID, true); err != nil {
		t.Fatal(err)
	}
	var id int64
	var validity uint32
	if err := f.db.Read().QueryRow(`SELECT m.id, f.uid_validity FROM messages m JOIN message_folder_state s ON s.message_id=m.id JOIN folders f ON f.id=s.folder_id`).Scan(&id, &validity); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Write().Exec(`UPDATE folders SET uid_validity=? WHERE account_id=?`, validity+1, account.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.sync.KeepMessage(t.Context(), "default", id); err == nil {
		t.Fatal("kept a message from a rebuilt folder")
	}
	if raw, _ := f.saved(t, id); raw != "" || f.files(t) != 0 {
		t.Fatalf("saved %q, %d files on disk", raw, f.files(t))
	}
	if _, err := f.db.Write().Exec(`UPDATE folders SET uid_validity=? WHERE account_id=?`, validity, account.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.sync.KeepMessage(t.Context(), "default", id); err != nil {
		t.Fatal(err)
	}
	if raw, _ := f.saved(t, id); !strings.Contains(raw, "Subject: Your order is ready") {
		t.Fatalf("saved %q", raw)
	}
}

// Mail that arrives through a push is passed on to be kept once the account's
// rules have moved it, so it is looked for where it is.
func TestPushedMailIsKeptAfterTheRules(t *testing.T) {
	f, account, deliver := newSharedKeepIMAP(t)
	if _, err := f.db.SaveMailRuleGuarded(t.Context(), "default", models.MailRule{Name: "Orders", Enabled: true,
		Conditions: []models.MailRuleCondition{{Field: models.MailRuleFieldSubject, Operator: models.MailRuleOpContains, Value: "order"}},
		Actions:    []models.MailRuleAction{{Kind: models.MailRuleActionTrash}}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.sync.syncAccount(t.Context(), account.ID, true); err != nil {
		t.Fatal(err)
	}
	var synced []string
	f.sync.OnAccountSynced(func(accountID string) {
		var role string
		if err := f.db.Read().QueryRow(`SELECT f.role FROM messages m JOIN message_folder_state s ON s.message_id=m.id JOIN folders f ON f.id=s.folder_id WHERE s.is_deleted=0`).Scan(&role); err != nil {
			t.Error(err)
		}
		synced = append(synced, accountID+" "+role)
	})
	var inbox string
	if err := f.db.Read().QueryRow(`SELECT id FROM folders WHERE account_id=? AND role='inbox'`, account.ID).Scan(&inbox); err != nil {
		t.Fatal(err)
	}
	deliver("order", "Your order is ready")
	if !f.sync.trySyncIncremental(t.Context(), account.ID, inbox, "INBOX") {
		t.Fatal("the sync did not start")
	}
	if len(synced) != 1 || synced[0] != account.ID+" trash" {
		t.Fatalf("passed on %q, want the account once, with the message in Trash", synced)
	}
}

// Only a sync that went well is passed on.
func TestOnAccountSyncedSkipsFailedSyncs(t *testing.T) {
	f, account, _ := newSharedKeepIMAP(t)
	var result error
	f.sync.syncAccountOverride = func(context.Context, string, bool) error { return result }
	var synced []string
	f.sync.OnAccountSynced(func(accountID string) { synced = append(synced, accountID) })
	result = errors.New("the server is down")
	f.sync.syncAfterPush(t.Context(), account.ID)
	if len(synced) != 0 {
		t.Fatalf("a failed sync was passed on: %q", synced)
	}
	result = nil
	f.sync.syncAfterPush(t.Context(), account.ID)
	if len(synced) != 1 || synced[0] != account.ID {
		t.Fatalf("passed on %q, want the account once", synced)
	}
	cancelled, cancel := context.WithDeadline(t.Context(), time.Now())
	defer cancel()
	f.sync.accountSyncSucceeded(cancelled, account.ID)
	if len(synced) != 1 {
		t.Fatal("a cancelled sync was passed on")
	}
}
