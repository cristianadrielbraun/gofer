package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// People enter CalDAV and CardDAV servers themselves, so a server on the
// Gofer host's network is refused unless a mail security exception approves it.
func TestDAVRequestsRefuseUnapprovedPrivateServers(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"/>`))
	}))
	defer server.Close()
	u, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(u.Port())
	previous, previousPlaintext := davPrivateTargetPolicy.Load(), davPlaintextPolicy.Load()
	t.Cleanup(func() { davPrivateTargetPolicy.Store(previous); davPlaintextPolicy.Store(previousPlaintext) })
	cfg := models.ContactSyncConfig{BaseURL: server.URL + "/", AddressBookURL: server.URL + "/books/default/", Username: "lena@example.test"}

	// Plain HTTP needs its own approval, whatever the address.
	setDAVPrivateTargetPolicy(func(context.Context, string, string, int) bool { return true })
	setDAVPlaintextPolicy(nil)
	err := testCardDAVAddressBook(davTestContext(t), cfg, "secret")
	if err == nil || !strings.Contains(err.Error(), "HTTP plaintext exception") || hits.Load() != 0 {
		t.Fatalf("unapproved plain HTTP DAV server: err=%v hits=%d", err, hits.Load())
	}

	setDAVPlaintextPolicy(func(_ context.Context, host string, p int) bool { return host == "127.0.0.1" && p == port })
	setDAVPrivateTargetPolicy(nil)
	err = testCardDAVAddressBook(davTestContext(t), cfg, "secret")
	if err == nil || !strings.Contains(err.Error(), "private network") || hits.Load() != 0 {
		t.Fatalf("unapproved private DAV server: err=%v hits=%d", err, hits.Load())
	}

	setDAVPrivateTargetPolicy(func(_ context.Context, protocol, host string, p int) bool {
		return protocol == "http" && host == "127.0.0.1" && p == port
	})
	_ = testCardDAVAddressBook(davTestContext(t), cfg, "secret")
	if hits.Load() == 0 {
		t.Fatal("an approved private DAV server was not contacted")
	}
}

func TestPushSubscriptionsNeedAnHTTPSPushService(t *testing.T) {
	for endpoint, want := range map[string]bool{
		"https://push.example.test/send/abc":   true,
		"http://push.example.test/send/abc":    false,
		"https://user:pass@push.example.test":  false,
		"ftp://push.example.test/":             false,
		"not a url":                            false,
		"https://" + strings.Repeat("a", 2100): false,
	} {
		if got := validPushEndpoint(endpoint); got != want {
			t.Errorf("validPushEndpoint(%.40q) = %v, want %v", endpoint, got, want)
		}
	}
}

// A contacts or calendar setup that signs in with a saved password, the
// mailbox's or the saved CardDAV or CalDAV one, only reaches the servers the
// account already uses. Another server is refused before it gets a request,
// and a typed password reaches it.
func TestDAVSetupSendsASavedPasswordOnlyToTheAccountsServers(t *testing.T) {
	var hits atomic.Int32
	// The fixture's server under another name stands in for one the account
	// doesn't use; only requests under that name count.
	f := newUserContactPushFixture(t, "carddav", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Host, "localhost:") {
			hits.Add(1)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	alice := f.accounts["alice"]
	post := func(path string, form url.Values, handle http.HandlerFunc) *httptest.ResponseRecorder {
		r := davAccountRequest("/api/accounts/"+alice.ID+path, form)
		r.SetPathValue("id", alice.ID)
		rec := httptest.NewRecorder()
		handle(rec, r)
		return rec
	}
	other := strings.Replace(f.server.URL, "127.0.0.1", "localhost", 1) + "/dav/"
	contacts := url.Values{"use_account_credentials": {"1"}, "base_url": {other}, "addressbook_url": {other + "books/alice/"}}
	calendar := url.Values{"use_account_credentials": {"1"}, "caldav_url": {other}}
	requests := map[string]func(url.Values) *httptest.ResponseRecorder{
		"contacts discover": func(form url.Values) *httptest.ResponseRecorder {
			return post("/contacts/sync/discover", form, f.h.handleUserDiscoverAccountContactSync)
		},
		"contacts test": func(form url.Values) *httptest.ResponseRecorder {
			return post("/contacts/sync/test", form, f.h.handleUserTestAccountContactSync)
		},
		"contacts save": func(form url.Values) *httptest.ResponseRecorder {
			return post("/contacts/sync", form, f.h.handleUserSaveAccountContactSync)
		},
		"calendar discover": func(form url.Values) *httptest.ResponseRecorder {
			return post("/calendar/discover", form, f.h.handleUserDiscoverCalendars)
		},
	}
	formFor := func(name string) url.Values {
		if strings.HasPrefix(name, "calendar") {
			return calendar
		}
		return contacts
	}

	for name, request := range requests {
		rec := request(formFor(name))
		if !strings.Contains(rec.Body.String(), "Enter the password again") {
			t.Errorf("%s with the mailbox password on another server: %d %s, want it refused", name, rec.Code, rec.Body.String())
		}
	}
	// Nor can a save name it as the server while the address books are still
	// on the account's own.
	ownBook := url.Values{"use_account_credentials": {"1"}, "base_url": {other}, "addressbook_url": {f.server.URL + "/books/alice/"}}
	if rec := post("/contacts/sync", ownBook, f.h.handleUserSaveAccountContactSync); !strings.Contains(rec.Body.String(), "Enter the password again") {
		t.Errorf("contacts save with only the server moved: %d %s, want it refused", rec.Code, rec.Body.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("the other server got %d requests with the saved password", hits.Load())
	}

	// A typed password may go anywhere.
	for name, request := range requests {
		form := url.Values{"username": {"alice"}, "password": {"typed"}}
		for key, values := range formFor(name) {
			if key != "use_account_credentials" {
				form[key] = values
			}
		}
		before := hits.Load()
		if rec := request(form); hits.Load() == before {
			t.Errorf("%s with a typed password: %d %s, want it to reach the server", name, rec.Code, rec.Body.String())
		}
	}

	// The account's own mail server is one it already uses.
	if err := f.h.userAccounts.UpdateAccount(t.Context(), "alice", alice.ID, &models.CreateAccountRequest{Provider: "imap", IMAPHost: "localhost", Password: "synthetic"}); err != nil {
		t.Fatal(err)
	}
	for name, request := range requests {
		before := hits.Load()
		if rec := request(formFor(name)); hits.Load() == before {
			t.Errorf("%s with the mailbox password on its own server: %d %s, want it to reach the server", name, rec.Code, rec.Body.String())
		}
	}
}

// The same holds with one shared store: contacts and calendar setup with the
// mailbox password left blank don't reach a server the account doesn't use.
func TestSharedDAVSetupSendsASavedPasswordOnlyToTheAccountsServers(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	h, _ := newAccountOwnershipTestHandler(t)
	allowLocalDAVServers(t)
	account, err := h.accountStore.CreateAccount(t.Context(), "owner", &models.CreateAccountRequest{
		Provider: "imap", AuthMethod: "plain", EmailAddress: "alex@example.com", DisplayName: "Alex",
		IMAPHost: "imap.example.com", IMAPPort: 993, IMAPTLSMode: "tls", SMTPHost: "smtp.example.com", SMTPPort: 465, SMTPTLSMode: "tls",
		Username: "alex@example.com", Password: "saved-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	post := func(path string, form url.Values, handle http.HandlerFunc) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/accounts/"+account.ID+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.SetPathValue("id", account.ID)
		rec := httptest.NewRecorder()
		handle(rec, ownerRequest(r))
		return rec
	}
	other := server.URL + "/dav/"
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"contacts discover": post("/contacts/sync/discover", url.Values{"use_account_credentials": {"1"}, "base_url": {other}}, h.handleDiscoverAccountContactSync),
		"contacts test":     post("/contacts/sync/test", url.Values{"use_account_credentials": {"1"}, "addressbook_url": {other + "books/alex/"}}, h.handleTestAccountContactSync),
		"contacts save":     post("/contacts/sync", url.Values{"use_account_credentials": {"1"}, "addressbook_url": {other + "books/alex/"}}, h.handleSaveAccountContactSync),
		"calendar discover": post("/calendar/discover", url.Values{"use_account_credentials": {"1"}, "caldav_url": {other}}, h.handleDiscoverAccountCalendars),
	} {
		if !strings.Contains(rec.Body.String(), "Enter the password again") {
			t.Errorf("%s with the mailbox password on another server: %d %s, want it refused", name, rec.Code, rec.Body.String())
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("the other server got %d requests with the saved password", hits.Load())
	}
	if rec := post("/contacts/sync/test", url.Values{"username": {"alex"}, "password": {"typed"}, "addressbook_url": {other + "books/alex/"}}, h.handleTestAccountContactSync); hits.Load() == 0 {
		t.Fatalf("a typed password didn't reach the server: %d %s", rec.Code, rec.Body.String())
	}
}

// Saving contacts settings only connects to the address books, but the server's
// own address needs the password typed again as well when it is a new one: it
// would count as one of the account's servers from then on.
func TestSavingContactsWithANewServerNeedsThePassword(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = w.Write([]byte(`<?xml version="1.0"?><d:multistatus xmlns:d="DAV:"/>`))
	}))
	t.Cleanup(server.Close)
	h, _ := newAccountOwnershipTestHandler(t)
	allowLocalDAVServers(t)
	account, err := h.accountStore.CreateAccount(t.Context(), "owner", &models.CreateAccountRequest{
		Provider: "imap", AuthMethod: "plain", EmailAddress: "alex@example.com", DisplayName: "Alex",
		IMAPHost: "127.0.0.1", IMAPPort: 993, IMAPTLSMode: "tls", SMTPHost: "smtp.example.com", SMTPPort: 465, SMTPTLSMode: "tls",
		Username: "alex@example.com", Password: "saved-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	save := func(form url.Values) (string, string) {
		t.Helper()
		form.Set("addressbook_url", server.URL+"/books/alex/")
		r := httptest.NewRequest(http.MethodPost, "/api/accounts/"+account.ID+"/contacts/sync", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.SetPathValue("id", account.ID)
		rec := httptest.NewRecorder()
		h.handleSaveAccountContactSync(rec, ownerRequest(r))
		data, err := h.accountStore.GetEditData(t.Context(), account.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Body.String(), data.ContactSync.BaseURL
	}
	other := strings.Replace(server.URL, "127.0.0.1", "localhost", 1) + "/dav/"

	if body, saved := save(url.Values{"use_account_credentials": {"1"}, "base_url": {other}}); !strings.Contains(body, "Enter the password again") || saved != "" {
		t.Fatalf("new server without the password: saved %q, %s", saved, body)
	}
	if body, saved := save(url.Values{"use_account_credentials": {"1"}, "base_url": {server.URL}}); saved != server.URL {
		t.Fatalf("the account's own server: saved %q, %s", saved, body)
	}
	if body, saved := save(url.Values{"username": {"alex"}, "password": {"typed"}, "base_url": {other}}); saved != other {
		t.Fatalf("new server with the password typed: saved %q, %s", saved, body)
	}
}

// A saved password goes to the listed hosts by name, and an iCloud account's
// to Apple's servers under icloud.com, where each person's are.
func TestSavedPasswordHostMatching(t *testing.T) {
	icloud := withSavedPasswordHosts(t.Context(), accountServerHosts(models.EditAccountData{Provider: "imap", AuthMethod: "plain", IMAPHost: "imap.mail.me.com", SMTPHost: "smtp.mail.me.com"}))
	other := withSavedPasswordHosts(t.Context(), accountServerHosts(models.EditAccountData{Provider: "imap", AuthMethod: "plain", IMAPHost: "imap.example.com", SMTPHost: "smtp.example.com",
		ContactSync: models.ContactSyncConfig{BaseURL: "https://dav.example.com/carddav/"}}))
	jmap := withSavedPasswordHosts(t.Context(), accountServerHosts(models.EditAccountData{Provider: "jmap", AuthMethod: "plain", JMAPSessionURL: "https://jmap.example.com/session",
		ContactSync:  models.ContactSyncConfig{Provider: "jmap", AddressBooks: []models.ContactAddressBook{{URL: "book.example"}}},
		CalendarSync: models.CalendarSyncConfig{Protocol: "jmap", Sources: []models.CalendarSource{{RemoteID: "https://calendar.example/1"}}}}))
	for _, tt := range []struct {
		ctx     context.Context
		host    string
		allowed bool
	}{
		{icloud, "p63-caldav.icloud.com", true},
		{icloud, "contacts.icloud.com", true},
		{icloud, "evilicloud.com", false},
		{icloud, "icloud.com.example", false},
		{other, "IMAP.example.com.", true},
		{other, "dav.example.com", true},
		{other, "carddav.example.com", false},
		{other, "p63-caldav.icloud.com", false},
		{jmap, "jmap.example.com", true},
		// JMAP address books and calendars have IDs, whatever they look like.
		{jmap, "book.example", false},
		{jmap, "calendar.example", false},
		{t.Context(), "anywhere.example", true},
	} {
		if err := checkSavedPasswordHost(tt.ctx, tt.host); (err == nil) != tt.allowed {
			t.Errorf("%s: error = %v, allowed %t", tt.host, err, tt.allowed)
		}
	}
}

// A CardDAV server can name addresses anywhere, and Gofer sends the account's
// login with every request to them: one on another server is ignored when
// found and refused when a contact stored with one is changed or deleted.
// Another server of the same provider, as iCloud uses for each person, counts
// as the same.
func TestCardDAVStaysOnItsServer(t *testing.T) {
	for _, tt := range []struct {
		base, href string
		want       string
		ok         bool
	}{
		{"https://dav.example.com/books/alex/", "/books/alex/1.vcf", "https://dav.example.com/books/alex/1.vcf", true},
		{"https://contacts.icloud.com/", "https://p63-contacts.icloud.com:443/1234/carddavhome/", "https://p63-contacts.icloud.com:443/1234/carddavhome/", true},
		{"https://dav.example.com/books/alex/", "https://collector.example.net/1.vcf", "", false},
		{"https://dav.example.com/books/alex/", "http://dav.example.com/books/alex/1.vcf", "", false},
		{"https://dav.example.com/books/alex/", "", "", true},
	} {
		if got, ok := cardDAVHref(tt.base, tt.href); got != tt.want || ok != tt.ok {
			t.Errorf("cardDAVHref(%q, %q) = %q, %t, want %q, %t", tt.base, tt.href, got, ok, tt.want, tt.ok)
		}
	}

	allowLocalDAVServers(t)
	ctx := davTestContext(t)
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		w.WriteHeader(http.StatusMultiStatus)
	}))
	t.Cleanup(other.Close)
	book := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusMultiStatus)
		// The principal is said to be on the other server.
		_, _ = fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:href>%s</d:href><d:propstat><d:prop><d:current-user-principal><d:href>%s/principal/</d:href></d:current-user-principal></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, r.URL.Path, other.URL)
	}))
	t.Cleanup(book.Close)
	if _, err := discoverCardDAVAddressBooks(ctx, book.URL+"/dav/", "alex", "secret"); !errors.Is(err, errCardDAVOtherServer) {
		t.Errorf("discovery that leads to another server = %v", err)
	}
	cfg := models.ContactSyncConfig{AddressBookURL: book.URL + "/books/alex/", Username: "alex"}
	if _, err := cardDAVPut(ctx, cfg, "secret", other.URL+"/1.vcf", "", []byte("BEGIN:VCARD\r\nEND:VCARD\r\n")); !errors.Is(err, errCardDAVOtherServer) {
		t.Errorf("change of a contact stored on another server = %v", err)
	}
	if err := cardDAVDelete(ctx, cfg, "secret", other.URL+"/1.vcf", ""); !errors.Is(err, errCardDAVOtherServer) {
		t.Errorf("delete of a contact stored on another server = %v", err)
	}
	if err := userContactDAVDelete(ctx, cfg, "secret", other.URL+"/1.vcf", ""); !errors.Is(err, errCardDAVOtherServer) {
		t.Errorf("delete of a contact stored on another server = %v", err)
	}
	if elsewhere.Load() != 0 {
		t.Fatalf("the other server got %d requests with the login", elsewhere.Load())
	}
}
