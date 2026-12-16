package mail

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// otherUsersSession is the memory server's session for user@example.com,
// with the "other users" namespace a server offers shared mailboxes in.
type otherUsersSession struct {
	*imapmemserver.UserSession
}

func (s *otherUsersSession) Login(username, password string) error {
	if username != "user@example.com" || password != "secret" {
		return imapserver.ErrAuthFailed
	}
	return nil
}

func (s *otherUsersSession) Namespace() (*goimap.NamespaceData, error) {
	return &goimap.NamespaceData{
		Personal: []goimap.NamespaceDescriptor{{Delim: '/'}},
		Other:    []goimap.NamespaceDescriptor{{Prefix: "Other Users/", Delim: '/'}},
	}, nil
}

// sharedSenderSync is an IMAP account with shared mailboxes at addresses,
// and an SMTP server that answers sender checks and notes, for each address
// it is asked about, whether the account's Inbox mail was already synced.
type sharedSenderSync struct {
	db           *storage.DB
	orchestrator *SyncOrchestrator
	accountID    string

	mu sync.Mutex
	// asked holds each address asked about, in order, and mailFirst
	// whether the Inbox's mail was in Gofer by then.
	asked     []string
	mailFirst []bool
}

func newSharedSenderSync(t *testing.T, addresses []string, verify bool) *sharedSenderSync {
	t.Helper()
	ctx := context.Background()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser("user@example.com", "secret")
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		if err := user.Create("Other Users/"+address+"/INBOX", nil); err != nil {
			t.Fatal(err)
		}
	}
	mem.AddUser(user)
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return &otherUsersSession{imapmemserver.NewUserSession(user)}, nil, nil
		},
		InsecureAuth: true,
		Caps:         goimap.CapSet{goimap.CapIMAP4rev1: {}, goimap.CapIMAP4rev2: {}},
	})
	imapListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(imapListener) }()
	t.Cleanup(func() { _ = server.Close() })
	imapPort := imapListener.Addr().(*net.TCPAddr).Port
	seed, err := imap.NewClient(ctx, &models.AccountConfig{
		AccountID: "seed", IMAPHost: "127.0.0.1", IMAPPort: imapPort,
		IMAPTLSMode: "plaintext", IMAPAllowPlaintext: true, IMAPAllowPrivate: true,
		AuthMethod: "plain", Username: "user@example.com",
	}, "secret")
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte("From: alex@example.com\r\nMessage-ID: <lunch@example.com>\r\nSubject: Lunch on Friday?\r\n\r\nShall we?")
	if _, err := seed.AppendMessage(ctx, "INBOX", raw, nil, time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	seed.Close()

	f := &sharedSenderSync{db: newLabelSyncTestDB(t)}
	smtpPort := f.serveSMTP(t)
	for _, target := range []struct {
		protocol string
		port     int
	}{{"imap", imapPort}, {"smtp", smtpPort}} {
		if err := f.db.AddPlaintextTransportException(ctx, target.protocol, "127.0.0.1", target.port, "default"); err != nil {
			t.Fatal(err)
		}
		if err := f.db.AddPrivateTargetException(ctx, target.protocol, "127.0.0.1", target.port, "default"); err != nil {
			t.Fatal(err)
		}
	}
	f.setVerify(t, verify)
	accounts, err := config.NewAccountStore(f.db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	account, err := accounts.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		EmailAddress: "user@example.com", Username: "user@example.com", Password: "secret",
		IMAPHost: "127.0.0.1", IMAPPort: imapPort, IMAPTLSMode: "plaintext",
		SMTPHost: "127.0.0.1", SMTPPort: smtpPort, SMTPTLSMode: "plaintext",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.accountID = account.ID
	f.orchestrator = NewSyncOrchestrator(f.db, accounts, nil, nil)
	return f
}

// setVerify turns the shared mailbox identities on, and the sender check on
// or off.
func (f *sharedSenderSync) setVerify(t *testing.T, verify bool) {
	t.Helper()
	if err := f.db.MergeUISettings(context.Background(), "default", map[string]string{
		sharedmailbox.KeyAutoIdentities: "true", sharedmailbox.KeyVerifySender: strconv.FormatBool(verify),
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *sharedSenderSync) serveSMTP(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
				r := textproto.NewReader(bufio.NewReader(conn))
				write := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
				write("220 fixture ready")
				for {
					line, err := r.ReadLine()
					if err != nil {
						return
					}
					switch {
					case strings.HasPrefix(line, "EHLO "):
						write("250-fixture\r\n250 AUTH PLAIN")
					case strings.HasPrefix(line, "AUTH PLAIN"):
						write("235 authenticated")
					case strings.HasPrefix(line, "MAIL FROM:<"):
						address := strings.TrimSuffix(strings.TrimPrefix(line, "MAIL FROM:<"), ">")
						var stored int
						_ = f.db.Read().QueryRow(`SELECT COUNT(*) FROM messages WHERE subject = 'Lunch on Friday?'`).Scan(&stored)
						f.mu.Lock()
						f.asked = append(f.asked, address)
						f.mailFirst = append(f.mailFirst, stored > 0)
						f.mu.Unlock()
						write("250 sender ok")
					case strings.HasPrefix(line, "RCPT TO:"):
						write("250 recipient ok")
					case line == "RSET":
						write("250 reset")
					case line == "QUIT":
						write("221 bye")
						return
					default:
						write("500 unexpected")
					}
				}
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func (f *sharedSenderSync) sync(t *testing.T) []string {
	t.Helper()
	f.mu.Lock()
	before := len(f.asked)
	f.mu.Unlock()
	if err := f.orchestrator.syncAccount(context.Background(), f.accountID, true); err != nil {
		t.Fatalf("syncAccount() error = %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.asked[before:]...)
}

var fiveSharedMailboxes = []string{"billing@example.com", "events@example.com", "press@example.com", "sales@example.com", "support@example.com"}

// A sync asks the SMTP server about a few shared mailbox addresses, and only
// once the account's mail is in: the rest wait for the next syncs.
func TestSyncChecksSharedSendersAfterTheMailAFewAtATime(t *testing.T) {
	f := newSharedSenderSync(t, fiveSharedMailboxes, true)

	first := f.sync(t)
	second := f.sync(t)
	third := f.sync(t)

	if len(first) != 3 || len(second) != 2 || len(third) != 0 {
		t.Fatalf("asked %v, then %v, then %v; want 3, then 2, then none", first, second, third)
	}
	if asked := strings.Join(append(first, second...), " "); asked != strings.Join(fiveSharedMailboxes, " ") {
		t.Fatalf("asked about %s, want each of %v once", asked, fiveSharedMailboxes)
	}
	for i, ready := range f.mailFirst {
		if !ready {
			t.Errorf("asked about %s before the Inbox's mail was in", f.asked[i])
		}
	}
	links, err := f.db.ListSharedMailboxIdentities(context.Background(), f.accountID)
	if err != nil {
		t.Fatal(err)
	}
	for _, link := range links {
		if link.SenderCheck != storage.SenderCheckAccepted {
			t.Errorf("%s: sender check %q", link.MailboxEmail, link.SenderCheck)
		}
	}
}

// Identities made while the sender check was off are checked once it is
// turned on.
func TestSyncChecksSharedSendersMadeBeforeTheCheckWasOn(t *testing.T) {
	f := newSharedSenderSync(t, fiveSharedMailboxes[:2], false)

	if asked := f.sync(t); len(asked) != 0 {
		t.Fatalf("asked %v with the check off", asked)
	}
	links, err := f.db.ListSharedMailboxIdentities(context.Background(), f.accountID)
	if err != nil || len(links) != 2 {
		t.Fatalf("identities = %+v, %v", links, err)
	}
	f.setVerify(t, true)

	if asked := f.sync(t); fmt.Sprint(asked) != fmt.Sprint(fiveSharedMailboxes[:2]) {
		t.Fatalf("asked %v once the check is on, want %v", asked, fiveSharedMailboxes[:2])
	}
}
