package handler

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// Everything an account's menu offers has a route in open and personal mode,
// not only in managed mode.
func TestAccountMenuActionsHaveSharedRoutes(t *testing.T) {
	h, _ := newAccountOwnershipTestHandler(t)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	action := regexp.MustCompile(`hx-(get|post|put|patch|delete)="([^"]+)"`)
	for _, provider := range []string{providers.ProviderIMAP, providers.ProviderGmail, providers.ProviderOutlook, providers.ProviderJMAP, providers.ProviderDAV, providers.ProviderLocal} {
		var page strings.Builder
		if err := views.SettingsAccountActionsMenu(models.Account{ID: "acc_x", Name: "Juno", Email: "juno@example.test", Provider: provider}).Render(t.Context(), &page); err != nil {
			t.Fatal(err)
		}
		found := action.FindAllStringSubmatch(page.String(), -1)
		// An account with only contacts and calendar has nothing to do for its mail.
		if keeps := strings.Contains(page.String(), "/keep-content/manage"); keeps == (provider == providers.ProviderDAV || provider == providers.ProviderLocal) {
			t.Errorf("%s: offers to keep mail: %v", provider, keeps)
		}
		for _, match := range found {
			// "GET /" is the page for any other address, a 404 for this one.
			if _, pattern := mux.Handler(httptest.NewRequest(strings.ToUpper(match[1]), match[2], nil)); pattern == "" || pattern == "GET /" {
				t.Errorf("%s: %s %s has no route", provider, strings.ToUpper(match[1]), match[2])
			}
		}
	}
}

// sharedKeepMail is open mode with one IMAP account of the owner's, synced
// from a fake server, and mail kept in the background.
type sharedKeepMail struct {
	h       *Handler
	db      *storage.DB
	mux     *http.ServeMux
	account string
	client  *imapclient.Client
}

func newSharedKeepMail(t *testing.T) *sharedKeepMail {
	t.Helper()
	h, db := newAccountOwnershipTestHandler(t)
	mem := imapmemserver.New()
	mem.AddUser(imapmemserver.NewUser("robin@example.test", "mailbox-secret"))
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		InsecureAuth: true,
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	port := listener.Addr().(*net.TCPAddr).Port
	client, err := imapclient.DialInsecure(listener.Addr().String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if err := client.Login("robin@example.test", "mailbox-secret").Wait(); err != nil {
		t.Fatal(err)
	}
	for _, mailbox := range []string{"INBOX", "Projects", "Trash"} {
		if err := client.Create(mailbox, nil).Wait(); err != nil && mailbox != "INBOX" {
			t.Fatal(err)
		}
	}
	for protocol, port := range map[string]int{"imap": port, "smtp": 1} {
		if err := db.AddPrivateTargetException(t.Context(), protocol, "127.0.0.1", port, "administrator"); err != nil {
			t.Fatal(err)
		}
		if err := db.AddPlaintextTransportException(t.Context(), protocol, "127.0.0.1", port, "administrator"); err != nil {
			t.Fatal(err)
		}
	}
	created, err := h.accountStore.CreateAccount(t.Context(), "owner", &models.CreateAccountRequest{
		Provider: "imap", AuthMethod: "plain", EmailAddress: "robin@example.test", DisplayName: "Robin Example",
		IMAPHost: "127.0.0.1", IMAPPort: port, IMAPTLSMode: "plaintext",
		SMTPHost: "127.0.0.1", SMTPPort: 1, SMTPTLSMode: "plaintext",
		Username: "robin@example.test", Password: "mailbox-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	h.syncer = mail.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	h.StartKeepMail(ctx)
	h.auth = auth.NewManager(&auth.Config{Enabled: true, BaseURL: "https://gofer.example"}, db)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	return &sharedKeepMail{h: h, db: db, mux: mux, account: created.ID, client: client}
}

// deliver puts a message with an attachment on the server, received age ago.
func (f *sharedKeepMail) deliver(t *testing.T, mailbox, subject string, age time.Duration) {
	t.Helper()
	received := time.Now().Add(-age)
	raw := "From: Juno Tester <juno@example.test>\r\nTo: robin@example.test\r\nSubject: " + subject +
		"\r\nMessage-ID: <" + strings.ReplaceAll(strings.ToLower(subject), " ", "-") + "@example.test>\r\nDate: " + received.Format(time.RFC1123Z) +
		"\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=part\r\n\r\n--part\r\nContent-Type: text/plain\r\n\r\nAbout " + subject + ": bring the wheelbarrow" +
		"\r\n--part\r\nContent-Type: text/plain\r\nContent-Disposition: attachment; filename=list.txt\r\n\r\nTomatoes\r\n--part--\r\n"
	command := f.client.Append(mailbox, int64(len(raw)), &goimap.AppendOptions{Time: received})
	if _, err := command.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err := command.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := command.Wait(); err != nil {
		t.Fatal(err)
	}
}

// sync runs one background sync of the account and waits for it.
func (f *sharedKeepMail) sync(t *testing.T) {
	t.Helper()
	if !f.h.syncer.SyncAccount(t.Context(), f.account) {
		t.Fatal("the sync did not start")
	}
	f.waitFor(t, "the sync to end", func() bool { return !f.h.syncer.IsAccountSyncRunning(f.account) })
}

func (f *sharedKeepMail) waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited too long for %s", what)
		}
	}
}

// waitKept waits until the background work ends, and checks that exactly the
// messages with these subjects have their original and attachment on disk.
func (f *sharedKeepMail) waitKept(t *testing.T, want ...string) {
	t.Helper()
	kept := func() string {
		rows, err := f.db.Read().Query(`SELECT m.subject, COALESCE(m.raw_path, ''), (SELECT COUNT(*) FROM attachments a WHERE a.message_id = m.id)
			FROM messages m WHERE m.account_id = ? ORDER BY m.subject`, f.account)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var subjects []string
		for rows.Next() {
			var subject, raw string
			var attachments int
			if err := rows.Scan(&subject, &raw, &attachments); err != nil {
				t.Fatal(err)
			}
			if raw == "" {
				continue
			}
			if _, err := os.Stat(raw); err != nil || attachments != 1 {
				t.Fatalf("%s: original %v, %d attachments; want both on disk", subject, err, attachments)
			}
			subjects = append(subjects, subject)
		}
		return strings.Join(subjects, ", ")
	}
	expected := strings.Join(want, ", ")
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got := kept()
		if got == expected && !f.h.contentKeeper().KeptContentRunning("owner", f.account) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("kept %q, want %q", got, expected)
		}
	}
}

func (f *sharedKeepMail) id(t *testing.T, subject string) int64 {
	t.Helper()
	var id int64
	if err := f.db.Read().QueryRow(`SELECT id FROM messages WHERE account_id = ? AND subject = ?`, f.account, subject).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *sharedKeepMail) folder(t *testing.T, remote string) string {
	t.Helper()
	var id string
	if err := f.db.Read().QueryRow(`SELECT id FROM folders WHERE account_id = ? AND remote_id = ?`, f.account, remote).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *sharedKeepMail) request(user, method, path string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: user, Username: user}))
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func (f *sharedKeepMail) setLevel(t *testing.T, level string) {
	t.Helper()
	w := f.request("owner", http.MethodPost, "/api/accounts/"+f.account+"/keep-content", url.Values{"level": {level}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `data-saved-value="`+level+`"`) {
		t.Fatalf("keep %s: %d %s", level, w.Code, w.Body.String())
	}
}

// Open and personal mode keep mail as managed mode does: the level chosen in
// the dialog downloads mail with its attachments, new mail follows with each
// sync, and lowering the level removes only what Gofer downloaded itself.
func TestSharedModeKeepsMail(t *testing.T) {
	f := newSharedKeepMail(t)
	day := 24 * time.Hour
	f.deliver(t, "INBOX", "Garden plans", 2*day)
	f.deliver(t, "INBOX", "Lunch on Friday", 60*day)
	f.deliver(t, "Trash", "Thrown away", day)
	f.sync(t)
	f.waitKept(t)

	manage := "/api/accounts/" + f.account + "/keep-content/manage"
	if w := f.request("owner", http.MethodGet, manage, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "data-keep-content-form") {
		t.Fatalf("dialog: %d %s", w.Code, w.Body.String())
	}
	if w := f.request("attacker", http.MethodGet, manage, nil); w.Code != http.StatusNotFound {
		t.Fatalf("another person's dialog: %d, want 404", w.Code)
	}
	if w := f.request("attacker", http.MethodPost, "/api/accounts/"+f.account+"/keep-content", url.Values{"level": {"all"}}); w.Code != http.StatusNotFound {
		t.Fatalf("another person's level: %d, want 404", w.Code)
	}

	events := f.h.syncer.Events().SubscribeFor(mail.SubscribeOptions{UserID: "owner", Types: []mail.EventType{mail.EventKeptContentDone}})
	defer events.Close()
	f.setLevel(t, "days:30")
	f.waitKept(t, "Garden plans")
	select {
	case <-events.Ready():
		if done := events.Take(); done[0].AccountID != f.account || done[0].Payload["kept"] != 1 || done[0].Payload["failed"] != false {
			t.Fatalf("done event %+v", done[0])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event told the pages that the download ended")
	}
	if found, err := f.db.SearchMessages(t.Context(), "owner", "wheelbarrow", 10); err != nil || len(found) != 1 || found[0].Subject != "Garden plans" {
		t.Fatalf("search inside kept mail = %+v, %v", found, err)
	}
	f.setLevel(t, "all")
	f.waitKept(t, "Garden plans", "Lunch on Friday")
	if w := f.request("owner", http.MethodGet, "/api/accounts/"+f.account+"/keep-content/progress", nil); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "data-running") {
		t.Fatalf("progress: %d %s", w.Code, w.Body.String())
	}

	f.deliver(t, "INBOX", "New seeds", time.Minute)
	f.sync(t)
	f.waitKept(t, "Garden plans", "Lunch on Friday", "New seeds")

	// Read one that was already on disk: it is the person's from now on.
	if w := f.request("owner", http.MethodGet, fmt.Sprintf("/email/%d/body", f.id(t, "Lunch on Friday")), nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "About Lunch on Friday") {
		t.Fatalf("read: %d %s", w.Code, w.Body.String())
	}
	f.setLevel(t, views.KeepContentWhenOpenedValue)
	f.waitKept(t, "Lunch on Friday")
	// What was removed downloads again when it is opened.
	if w := f.request("owner", http.MethodGet, fmt.Sprintf("/email/%d/body", f.id(t, "New seeds")), nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "About New seeds") {
		t.Fatalf("read again: %d %s", w.Code, w.Body.String())
	}
	f.waitKept(t, "Lunch on Friday", "New seeds")
}

// A folder's switch in the Folders dialog works in open and personal mode.
func TestSharedModeKeepsMailByFolder(t *testing.T) {
	f := newSharedKeepMail(t)
	f.deliver(t, "INBOX", "Garden plans", time.Hour)
	f.deliver(t, "Projects", "Fence repair", time.Hour)
	f.deliver(t, "Trash", "Thrown away", time.Hour)
	f.sync(t)
	f.setLevel(t, "all")
	f.waitKept(t, "Fence repair", "Garden plans")

	keep := func(remote string, form url.Values) {
		t.Helper()
		if w := f.request("owner", http.MethodPost, "/api/accounts/"+f.account+"/folders/"+f.folder(t, remote)+"/keep-content", form); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", remote, w.Code, w.Body.String())
		}
	}
	keep("Projects", nil)
	f.waitKept(t, "Garden plans")
	keep("Trash", url.Values{"keep": {"on"}})
	f.waitKept(t, "Garden plans", "Thrown away")
	if w := f.request("attacker", http.MethodPost, "/api/accounts/"+f.account+"/folders/"+f.folder(t, "Projects")+"/keep-content", url.Values{"keep": {"on"}}); w.Code == http.StatusOK {
		t.Fatal("another person switched a folder")
	}
	f.waitKept(t, "Garden plans", "Thrown away")
}

// Someone opening a message and Gofer keeping it don't download it at the
// same time: whoever comes second waits, and takes what the first saved.
func TestSharedModeKeepsMailBehindTheReader(t *testing.T) {
	f := newSharedKeepMail(t)
	f.deliver(t, "INBOX", "Garden plans", time.Hour)
	f.sync(t)
	id := f.id(t, "Garden plans")
	release, err := f.h.claimBodyFetch(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	f.setLevel(t, "all")
	time.Sleep(150 * time.Millisecond)
	if !f.h.contentKeeper().KeptContentRunning("owner", f.account) {
		t.Fatal("didn't wait for whoever was downloading it")
	}
	waiting, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.h.claimBodyFetch(waiting, id); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait = %v", err)
	}
	release()
	f.waitKept(t, "Garden plans")
}

// An assistant keeps mail in open and personal mode too.
func TestSharedModeMCPKeepsMail(t *testing.T) {
	f := newSharedKeepMail(t)
	f.deliver(t, "INBOX", "Garden plans", time.Hour)
	f.deliver(t, "Trash", "Thrown away", time.Hour)
	f.sync(t)
	f.h.SetMCPDispatch(f.mux)
	srv := httptest.NewServer(f.mux)
	t.Cleanup(srv.Close)
	_, secret, err := f.db.CreateMCPToken(t.Context(), storage.MCPTokenInput{UserID: "owner", Scopes: []string{MCPScopeMailRead, MCPScopeAccounts}})
	if err != nil {
		t.Fatal(err)
	}
	session := mcpConnect(t, srv, secret)
	account := map[string]any{"account_id": f.account}
	if status, result := mcpCall[mcpKeepMailOut](t, session, "get_keep_mail_locally", account); result.IsError || status.Level != "when_opened" {
		t.Fatalf("get_keep_mail_locally = %+v (%s)", status, mcpResultText(result))
	}
	if status, result := mcpCall[mcpKeepMailOut](t, session, "set_keep_mail_locally", map[string]any{"account_id": f.account, "level": "days:90"}); result.IsError || status.Level != "days:90" {
		t.Fatalf("set_keep_mail_locally = %+v (%s)", status, mcpResultText(result))
	}
	f.waitKept(t, "Garden plans")
	if folder, result := mcpCall[mcpFolder](t, session, "set_folder_kept_locally", map[string]any{"folder_id": f.folder(t, "Trash"), "included": true}); result.IsError || folder.KeptLocally == nil || !folder.KeptLocally.Included {
		t.Fatalf("set_folder_kept_locally = %+v (%s)", folder, mcpResultText(result))
	}
	f.waitKept(t, "Garden plans", "Thrown away")
	for _, tool := range []string{"retry_keep_mail_locally", "download_keep_mail_over_limit"} {
		if _, result := mcpCall[mcpKeepMailOut](t, session, tool, account); result.IsError {
			t.Fatalf("%s: %s", tool, mcpResultText(result))
		}
	}
	if status, result := mcpCall[mcpKeepMailOut](t, session, "get_keep_mail_locally", account); result.IsError || status.Kept != 2 || status.Wanted != 2 {
		t.Fatalf("get_keep_mail_locally = %+v (%s)", status, mcpResultText(result))
	}
	f.waitKept(t, "Garden plans", "Thrown away")
}
