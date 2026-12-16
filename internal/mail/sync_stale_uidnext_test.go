package mail

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// inboxFreeze holds the INBOX numbers a server keeps reporting while it
// lags behind, the way some servers do for a few minutes after mail arrives.
type inboxFreeze struct {
	on                        atomic.Bool
	messages, uidNext, unseen atomic.Uint32
}

var (
	statusInbox  = regexp.MustCompile(`^\* STATUS "?INBOX"? `)
	statusCounts = regexp.MustCompile(`(MESSAGES|UIDNEXT|UNSEEN) \d+`)
	selectExists = regexp.MustCompile(`^\* \d+ EXISTS`)
	selectNext   = regexp.MustCompile(`\[UIDNEXT \d+\]`)
)

func (f *inboxFreeze) rewrite(line string, inboxSelected bool) string {
	if !f.on.Load() {
		return line
	}
	if statusInbox.MatchString(line) {
		return statusCounts.ReplaceAllStringFunc(line, func(item string) string {
			name, _, _ := strings.Cut(item, " ")
			value := map[string]uint32{"MESSAGES": f.messages.Load(), "UIDNEXT": f.uidNext.Load(), "UNSEEN": f.unseen.Load()}[name]
			return fmt.Sprintf("%s %d", name, value)
		})
	}
	if inboxSelected {
		line = selectExists.ReplaceAllString(line, fmt.Sprintf("* %d EXISTS", f.messages.Load()))
		line = selectNext.ReplaceAllString(line, fmt.Sprintf("[UIDNEXT %d]", f.uidNext.Load()))
	}
	return line
}

// startLaggingIMAPServer serves an in-memory mailbox through a proxy that,
// while frozen, reports INBOX's old counts and UIDNEXT in STATUS and SELECT.
func startLaggingIMAPServer(t *testing.T) (proxy, direct string, freeze *inboxFreeze) {
	t.Helper()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser("user@example.com", "secret")
	for _, folder := range []string{"INBOX", "Archive"} {
		if err := user.Create(folder, nil); err != nil {
			t.Fatal(err)
		}
	}
	mem.AddUser(user)
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		InsecureAuth: true,
		Caps:         goimap.CapSet{goimap.CapIMAP4rev1: {}},
	})
	serverListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(serverListener) }()
	t.Cleanup(func() { _ = server.Close() })

	freeze = &inboxFreeze{}
	proxyListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxyListener.Close() })
	go func() {
		for {
			down, err := proxyListener.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", serverListener.Addr().String())
			if err != nil {
				_ = down.Close()
				return
			}
			var inboxSelected atomic.Bool
			go func() {
				defer down.Close()
				reader := bufio.NewReader(up)
				for {
					line, err := reader.ReadString('\n')
					if _, writeErr := io.WriteString(down, freeze.rewrite(line, inboxSelected.Load())); err != nil || writeErr != nil {
						return
					}
				}
			}()
			go func() {
				defer up.Close()
				reader := bufio.NewReader(down)
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					if fields := strings.Fields(line); len(fields) >= 3 && (strings.EqualFold(fields[1], "SELECT") || strings.EqualFold(fields[1], "EXAMINE")) {
						inboxSelected.Store(strings.EqualFold(strings.Trim(fields[2], `"`), "INBOX"))
					}
					if _, err := io.WriteString(up, line); err != nil {
						return
					}
				}
			}()
		}
	}()
	return proxyListener.Addr().String(), serverListener.Addr().String(), freeze
}

// A server that keeps reporting an old UIDNEXT hides new mail from STATUS.
// Once Gofer catches it at that, also after a restart, every poll checks
// that account's folders for new mail instead of trusting STATUS.
func TestIMAPPollFindsMailOnServersCaughtWithAStaleUIDNext(t *testing.T) {
	ctx := context.Background()
	proxy, direct, freeze := startLaggingIMAPServer(t)
	other := mailboxClient(t, direct)
	appendTestMessage(t, other, "INBOX", 1)
	appendTestMessage(t, other, "Archive", 2)

	host, portString, _ := net.SplitHostPort(proxy)
	port, _ := strconv.Atoi(portString)
	db := newLabelSyncTestDB(t)
	if err := db.AddPlaintextTransportException(ctx, "imap", host, port, "default"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPrivateTargetException(ctx, "imap", host, port, "default"); err != nil {
		t.Fatal(err)
	}
	accounts, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	account, err := accounts.CreateAccount(ctx, "default", &models.CreateAccountRequest{
		EmailAddress: "user@example.com", IMAPHost: host, IMAPPort: port, IMAPTLSMode: "plaintext",
		SMTPHost: "smtp.example.com", Username: "user@example.com", Password: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { imapStaleUIDNext.Delete(account.ID) })
	orchestrator := NewSyncOrchestrator(db, accounts, nil, nil)
	poll := func() {
		t.Helper()
		if err := orchestrator.syncAccount(ctx, account.ID, true); err != nil {
			t.Fatalf("poll: %v", err)
		}
	}
	inbox := storage.FolderIDForIdentity(account.ID, "imap", "INBOX")
	downloaded := func(subject string) bool {
		t.Helper()
		var n int
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state mfs JOIN messages m ON m.id = mfs.message_id
			WHERE mfs.folder_id = ? AND m.subject = ? AND mfs.is_deleted = 0`, inbox, subject).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	caught := func() bool {
		t.Helper()
		caught, err := db.HasStaleUIDNext(ctx, account.ID)
		if err != nil {
			t.Fatal(err)
		}
		return caught
	}
	freezeInbox := func() {
		t.Helper()
		status, err := other.Status("INBOX", &goimap.StatusOptions{NumMessages: true, UIDNext: true, NumUnseen: true}).Wait()
		if err != nil {
			t.Fatal(err)
		}
		freeze.messages.Store(*status.NumMessages)
		freeze.uidNext.Store(uint32(status.UIDNext))
		freeze.unseen.Store(*status.NumUnseen)
		freeze.on.Store(true)
	}

	poll() // Download everything.
	poll() // Without CONDSTORE every flag is read once per process.

	freezeInbox()
	appendTestMessage(t, other, "INBOX", 3)
	poll()
	if downloaded("Message 3") || caught() {
		t.Fatal("a server never caught lagging had its STATUS doubted")
	}

	// The flag sweep, or a Sync, opens INBOX while the server still lags.
	imapFlagSweeps.Delete(inbox)
	poll()
	if !downloaded("Message 3") {
		t.Fatal("mail above the server's stale UIDNEXT was not downloaded")
	}
	if !caught() {
		t.Fatal("the server's stale UIDNEXT was not remembered")
	}

	// The server catches up, then Gofer restarts.
	freeze.on.Store(false)
	poll()
	imapStaleUIDNext.Delete(account.ID)
	orchestrator = NewSyncOrchestrator(db, accounts, nil, nil)

	freezeInbox()
	appendTestMessage(t, other, "INBOX", 4)
	poll()
	if !downloaded("Message 4") {
		t.Fatal("new mail hidden from STATUS was not downloaded on an account caught before")
	}
}
