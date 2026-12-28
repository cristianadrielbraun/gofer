package mail

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"slices"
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

// cuttingProxy stands between Gofer and a mail server and closes connections
// in the middle of a download.
type cuttingProxy struct {
	// cuts is how many more connections end at their second batch of mail.
	cuts atomic.Int32
	// sent counts the messages whose headers were handed over.
	sent atomic.Int32
}

func (p *cuttingProxy) serve(t *testing.T, server string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			down, err := listener.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", server)
			if err != nil {
				_ = down.Close()
				return
			}
			go func() {
				defer down.Close()
				reader := bufio.NewReader(up)
				for {
					line, err := reader.ReadString('\n')
					if strings.HasPrefix(line, "* ") && strings.Contains(line, "BODY[HEADER.FIELDS") {
						p.sent.Add(1)
					}
					if _, writeErr := io.WriteString(down, line); err != nil || writeErr != nil {
						return
					}
				}
			}()
			go func() {
				defer up.Close()
				defer down.Close()
				reader := bufio.NewReader(down)
				batches := 0
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					if strings.Contains(line, "UID FETCH") && strings.Contains(line, "BODY.PEEK[HEADER.FIELDS") {
						if batches++; batches == 2 && p.cuts.Add(-1) >= 0 {
							return
						}
					}
					if _, err := io.WriteString(up, line); err != nil {
						return
					}
				}
			}()
		}
	}()
	return listener.Addr().String()
}

// resumeTest is an account with a folder too large to download in one batch,
// on a server whose connections can be cut.
type resumeTest struct {
	t       *testing.T
	db      *storage.DB
	sync    *SyncOrchestrator
	proxy   *cuttingProxy
	direct  string
	account string
	folder  string
	// arrivals has the announcements of new mail.
	arrivals *Subscription
}

const resumeTestMessages = 1600

func newResumeTest(t *testing.T) *resumeTest {
	t.Helper()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser("user@example.com", "secret")
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	for n := range resumeTestMessages {
		if _, err := user.Append("INBOX", benchLiteral{bytes.NewReader(firstSyncBenchMessage(n))}, &goimap.AppendOptions{}); err != nil {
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
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	f := &resumeTest{t: t, db: newLabelSyncTestDB(t), proxy: &cuttingProxy{}, direct: listener.Addr().String()}
	host, portString, _ := net.SplitHostPort(f.proxy.serve(t, f.direct))
	port, _ := strconv.Atoi(portString)
	if err := f.db.AddPlaintextTransportException(t.Context(), "imap", host, port, "default"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddPrivateTargetException(t.Context(), "imap", host, port, "default"); err != nil {
		t.Fatal(err)
	}
	accounts, err := config.NewAccountStore(f.db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	account, err := accounts.CreateAccount(t.Context(), "default", &models.CreateAccountRequest{
		EmailAddress: "user@example.com", IMAPHost: host, IMAPPort: port, IMAPTLSMode: "plaintext",
		SMTPHost: "smtp.example.com", Username: "user@example.com", Password: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.account = account.ID
	f.folder = storage.FolderIDForIdentity(account.ID, "imap", "INBOX")
	f.sync = NewSyncOrchestrator(f.db, accounts, nil, nil)
	f.arrivals = f.sync.Events().SubscribeFor(SubscribeOptions{All: true, Types: []EventType{EventNewMail}})
	t.Cleanup(f.arrivals.Close)
	return f
}

// interrupt syncs while the server cuts the connection, and again when Gofer
// connects once more, which ends the sync.
func (f *resumeTest) interrupt() {
	f.t.Helper()
	f.proxy.cuts.Store(2)
	if err := f.sync.syncAccount(f.t.Context(), f.account, true); err == nil {
		f.t.Fatal("the sync didn't fail with its connections cut")
	}
	f.proxy.cuts.Store(0)
}

func (f *resumeTest) poll() {
	f.t.Helper()
	if err := f.sync.syncAccount(f.t.Context(), f.account, true); err != nil {
		f.t.Fatalf("sync: %v", err)
	}
}

// deleteOldest removes the n oldest messages with another mail app.
func (f *resumeTest) deleteOldest(n uint32) { f.deleteMessages(1, n) }

// deleteNewest removes the n newest messages, which a first sync downloads
// before the others.
func (f *resumeTest) deleteNewest(n uint32) {
	f.deleteMessages(resumeTestMessages-n+1, resumeTestMessages)
}

func (f *resumeTest) deleteMessages(first, last uint32) {
	f.t.Helper()
	other := mailboxClient(f.t, f.direct)
	if _, err := other.Select("INBOX", nil).Wait(); err != nil {
		f.t.Fatal(err)
	}
	var messages goimap.SeqSet
	messages.AddRange(first, last)
	if err := other.Store(messages, &goimap.StoreFlags{Op: goimap.StoreFlagsAdd, Silent: true, Flags: []goimap.Flag{goimap.FlagDeleted}}, nil).Close(); err != nil {
		f.t.Fatal(err)
	}
	if err := other.Expunge().Close(); err != nil {
		f.t.Fatal(err)
	}
}

func (f *resumeTest) announced() int {
	count := 0
	for _, event := range f.arrivals.Take() {
		n, _ := event.Payload["count"].(int)
		count += n
	}
	return count
}

func (f *resumeTest) check(messages int) {
	f.t.Helper()
	var listed int
	var synced bool
	if err := f.db.Read().QueryRow(`SELECT (SELECT COUNT(*) FROM message_folder_state WHERE folder_id = folders.id AND is_deleted = 0), last_full_sync_at IS NOT NULL FROM folders WHERE id = ?`, f.folder).Scan(&listed, &synced); err != nil {
		f.t.Fatal(err)
	}
	if listed != messages || !synced {
		f.t.Errorf("listed %d messages, first sync finished = %v, want %d and true", listed, synced, messages)
	}
	if n := f.announced(); n != 0 {
		f.t.Errorf("announced %d old messages as new", n)
	}
}

// A first download that is interrupted goes on where it stopped. Its mail
// isn't new, and what was deleted meanwhile goes too (#305).
func TestInterruptedFirstSyncGoesOnWhereItStopped(t *testing.T) {
	f := newResumeTest(t)
	f.interrupt()
	f.deleteNewest(10)
	f.poll()
	f.check(resumeTestMessages - 10)
	if sent := f.proxy.sent.Load(); sent != resumeTestMessages {
		t.Errorf("downloaded %d messages, want each of the %d once", sent, resumeTestMessages)
	}

	appendTestMessage(t, mailboxClient(t, f.direct), "INBOX", 1)
	f.poll()
	if n := f.announced(); n != 1 {
		t.Errorf("announced %d new messages afterwards, want 1", n)
	}
}

// IDLE watches start after the first sync even when it failed, so a change
// in the folder can be what continues it.
func TestIDLEFinishesAnInterruptedFirstSync(t *testing.T) {
	f := newResumeTest(t)
	f.interrupt()
	f.deleteNewest(10)
	f.sync.syncIncremental(context.Background(), f.account, f.folder, "INBOX")
	f.check(resumeTestMessages - 10)
}

// Older versions could leave a folder with all of its mail, but its first
// sync never counted as finished, so deleted mail stayed listed.
func TestFolderWithoutAFinishedFirstSyncDropsDeletedMail(t *testing.T) {
	f := newResumeTest(t)
	f.poll()
	if _, err := f.db.Write().Exec(`UPDATE folders SET last_full_sync_at = NULL, last_incremental_sync_at = CURRENT_TIMESTAMP WHERE id = ?`, f.folder); err != nil {
		t.Fatal(err)
	}
	f.announced()
	f.deleteOldest(10)
	appendTestMessage(t, mailboxClient(t, f.direct), "INBOX", 1)
	f.poll()
	var listed int
	if err := f.db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE folder_id = ? AND is_deleted = 0`, f.folder).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	if want := resumeTestMessages - 10 + 1; listed != want {
		t.Errorf("listed %d messages, want %d", listed, want)
	}
	if n := f.announced(); n != 1 {
		t.Errorf("announced %d new messages, want 1", n)
	}
}

// A first sync that stopped early has the newest mail, and once it finished
// the conversations split between its batches are whole.
func TestFirstSyncDownloadsTheNewestMailFirst(t *testing.T) {
	f := newResumeTest(t)
	f.interrupt()
	saved := func(n int) (found bool) {
		t.Helper()
		if err := f.db.Read().QueryRow(`SELECT EXISTS(SELECT 1 FROM messages WHERE message_id_normalized = ?)`, fmt.Sprintf("bench-%d@example.test", n)).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if !saved(resumeTestMessages-1) || saved(0) {
		t.Errorf("after an interrupted first sync: newest saved = %v, oldest saved = %v, want true and false", saved(resumeTestMessages-1), saved(0))
	}
	f.poll()
	f.check(resumeTestMessages)
	// Every three messages are a conversation, and one is left over.
	var conversations, split int
	if err := f.db.Read().QueryRow(`SELECT COUNT(DISTINCT thread_id) FROM messages`).Scan(&conversations); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Read().QueryRow(`SELECT COUNT(*) FROM (SELECT 1 FROM messages GROUP BY thread_id HAVING COUNT(DISTINCT REPLACE(subject, 'Re: ', '')) > 1)`).Scan(&split); err != nil {
		t.Fatal(err)
	}
	if want := (resumeTestMessages + 2) / 3; conversations != want || split != 0 {
		t.Errorf("%d conversations, %d of them mixed, want %d and 0", conversations, split, want)
	}
}

// The Inbox doesn't wait for folders the server lists before it.
func TestInboxSyncsBeforeTheOtherFolders(t *testing.T) {
	f := newResumeTest(t)
	other := mailboxClient(t, f.direct)
	for _, name := range []string{"Archive", "Clients", "Travel"} {
		if err := other.Create(name, nil).Wait(); err != nil {
			t.Fatal(err)
		}
	}
	complete := f.sync.Events().SubscribeFor(SubscribeOptions{All: true, Types: []EventType{EventSyncComplete}})
	t.Cleanup(complete.Close)
	f.poll()
	var order []string
	for _, event := range complete.Take() {
		var name string
		if err := f.db.Read().QueryRow(`SELECT remote_id FROM folders WHERE id = ?`, event.FolderID).Scan(&name); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(order, name) {
			order = append(order, name)
		}
	}
	if got, want := strings.Join(order, " "), "INBOX Archive Clients Travel"; got != want {
		t.Errorf("folders synced in the order %s, want %s", got, want)
	}
}
