// Package e2e holds Gofer's end-to-end tests. Each one starts a whole Gofer
// for a few users, with handlers, per-user storage, sync and fake mail,
// calendar and contacts servers, and drives it through its HTTP API the way
// the browser does.
//
// The shared fixture lives in this file rather than in a test file so that
// other packages' tests can start the same Gofer: the notification tests
// build their service on top of it. Only tests import this package.
package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/handler"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// Fixture is a running Gofer with users alice and bob, each signed in and
// with one account.
type Fixture struct {
	auth         *auth.Manager
	system       *storage.DB
	routing      *storage.AccountRouting
	stores       *storage.UserStores
	http         http.Handler
	sessions     map[string]*auth.Session
	accounts     map[string]*models.Account
	accountStore *config.UserAccountStore
	base         *handler.Handler
	events       *mail.EventBus
	imap         *mail.UserIMAP
	blobs        *store.BlobStore
	stopIMAP     context.CancelFunc
	credentials  *mailauth.UserCredentials
}

func newUserStorageFixture(t *testing.T, hooks ...handler.UserAccountHooks) *Fixture {
	return newUserStorageFixtureMode(t, false, hooks...)
}
func newUserStorageFixtureMode(t *testing.T, enableIMAP bool, hooks ...handler.UserAccountHooks) *Fixture {
	return newUserStorageFixtureConfigured(t, enableIMAP, nil, hooks...)
}
func newUserStorageFixtureConfigured(t *testing.T, enableIMAP bool, oauth *mailauth.Config, hooks ...handler.UserAccountHooks) *Fixture {
	return newUserStorageFixtureContacts(t, enableIMAP, oauth, nil, hooks...)
}

func newUserStorageFixtureContacts(t *testing.T, enableIMAP bool, oauth *mailauth.Config, contacts *handler.UserContactSyncOptions, hooks ...handler.UserAccountHooks) *Fixture {
	return newUserStorageFixtureServices(t, enableIMAP, oauth, contacts, nil, hooks...)
}
func newUserStorageFixtureServices(t *testing.T, enableIMAP bool, oauth *mailauth.Config, contacts *handler.UserContactSyncOptions, calendar *handler.UserCalendarSyncOptions, hooks ...handler.UserAccountHooks) *Fixture {
	t.Helper()
	system, err := storage.New(filepath.Join(t.TempDir(), "system.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := system.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, owner := range []string{"alice", "bob"} {
		if _, err := system.Write().Exec(`INSERT INTO users(id, username, username_normalized) VALUES (?, ?, ?)`, owner, owner, owner); err != nil {
			t.Fatal(err)
		}
	}
	stores, err := storage.NewUserStores(system, storage.UserStoreOptions{MaxOpen: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := stores.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	routing, err := storage.NewAccountRouting(stores)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef0123456789abcdef")
	manager := auth.NewManager(&auth.Config{Enabled: true, Mode: auth.ModeManaged, BaseURL: "http://localhost:8090"}, system, auth.Dependencies{BucketHashKey: key})
	accountStore, err := config.NewUserAccountStore(routing, key)
	if err != nil {
		t.Fatal(err)
	}
	f := &Fixture{system: system, routing: routing, stores: stores, sessions: make(map[string]*auth.Session), accounts: make(map[string]*models.Account)}
	f.auth = manager
	f.accountStore = accountStore
	for _, owner := range []string{"alice", "bob"} {
		f.sessions[owner], err = manager.CreateSession(t.Context(), owner, "integration test")
		if err != nil {
			t.Fatal(err)
		}
		f.accounts[owner], err = accountStore.CreateAccount(t.Context(), owner, &models.CreateAccountRequest{
			Provider: "imap", EmailAddress: owner + "@example.com", DisplayName: owner,
			IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com", Username: owner, Password: "synthetic-only"})
		if err != nil {
			t.Fatal(err)
		}
		if err := routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
			if err := db.SetUISettings(t.Context(), owner, map[string]string{"theme": owner, "contacts_auto_create_observed": "false", "desktop_notifications": "true", "notification_mode": "web_push"}); err != nil {
				return err
			}
			if _, err := db.SaveContact(t.Context(), owner, models.Contact{ID: "same-contact-id", Name: owner + " private contact", Email: owner + "-contact@example.com"}); err != nil {
				return err
			}
			return db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{ID: owner + "-inbox", AccountID: f.accounts[owner].ID, Name: "Inbox", Role: "inbox", Selectable: true}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	syncer := mail.NewSyncOrchestrator(system, nil, nil, nil)
	f.events = syncer.Events()
	base := handler.New(system, nil, syncer, nil, manager, "test-vapid-public")
	f.base = base
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	mux := http.NewServeMux()
	var options []handler.UserStorageOptions
	if len(hooks) > 0 {
		options = append(options, handler.UserStorageOptions{Accounts: accountStore, Hooks: hooks[0]})
	}
	if enableIMAP {
		f.blobs = store.NewBlobStore(t.TempDir())
		f.stopIMAP = cancel
		f.imap, err = mail.NewUserIMAP(ctx, accountStore, f.blobs, f.events)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cancel(); f.imap.Wait() })
		options = []handler.UserStorageOptions{{Accounts: accountStore, IMAP: f.imap, ContactSync: contacts, CalendarSync: calendar}}
		if oauth != nil {
			f.credentials, err = mailauth.NewUserCredentials(ctx, oauth, routing, key)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cancel(); f.imap.Wait(); f.credentials.Wait() })
			options[0].Credentials = f.credentials
		}
	}
	if err := base.RegisterUserStorageRoutes(ctx, mux, routing, options...); err != nil {
		t.Fatal(err)
	}
	base.RegisterAuthenticationRoutes(mux)
	f.http = manager.Middleware(mux)
	return f
}

func (f *Fixture) request(owner, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if body != "" && !strings.HasPrefix(body, "{") {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if session := f.sessions[owner]; session != nil {
		req.AddCookie(&http.Cookie{Name: "gofer_session", Value: session.Token})
	}
	rec := httptest.NewRecorder()
	f.http.ServeHTTP(rec, req)
	return rec
}

func (f *Fixture) subscribe(t *testing.T, owner, endpoint string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"endpoint": endpoint, "keys": map[string]string{"p256dh": "synthetic-public", "auth": "synthetic-auth"}})
	if rec := f.request(owner, http.MethodPost, "/api/push/subscription", string(body)); rec.Code != http.StatusOK {
		t.Fatalf("subscribe %s: %d %s", owner, rec.Code, rec.Body.String())
	}
}

func (f *Fixture) event(owner string) mail.Event {
	return mail.Event{Type: mail.EventNewMail, AccountID: f.accounts[owner].ID, UserID: owner, FolderID: owner + "-inbox", FolderRole: "inbox", Payload: map[string]any{"unread_count": 1}}
}

// New starts a Gofer with users alice and bob, each signed in and with one
// account, and stops it when the test ends.
func New(t *testing.T) *Fixture {
	return newUserStorageFixture(t)
}

// Request sends a request to Gofer as owner, signed in, and returns the
// answer. A body that isn't JSON is sent as a form.
func (f *Fixture) Request(owner, method, path, body string) *httptest.ResponseRecorder {
	return f.request(owner, method, path, body)
}

// Subscribe registers a browser for owner's push notifications at endpoint,
// through the same route the browser uses.
func (f *Fixture) Subscribe(t *testing.T, owner, endpoint string) {
	t.Helper()
	f.subscribe(t, owner, endpoint)
}

// Event is new, unread mail in owner's inbox.
func (f *Fixture) Event(owner string) mail.Event { return f.event(owner) }

// System is the database shared by every user.
func (f *Fixture) System() *storage.DB { return f.system }

// Routing opens each user's own database.
func (f *Fixture) Routing() *storage.AccountRouting { return f.routing }

// Events is the event bus that sync and the handlers publish to.
func (f *Fixture) Events() *mail.EventBus { return f.events }
