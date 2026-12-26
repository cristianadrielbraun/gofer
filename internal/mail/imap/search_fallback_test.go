package imap

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// startInboxServer serves an INBOX holding count messages and returns their
// UIDs. With emptySearch, the proxy answers UID SEARCH ALL with an empty
// result while passing every other command through, as some servers do.
func startInboxServer(t *testing.T, count int, emptySearch bool) (*models.AccountConfig, []uint32, *commandRecorder) {
	t.Helper()
	return startInboxServerWith(t, count, func(tag, command string) (string, bool) {
		if emptySearch && strings.EqualFold(command, "UID SEARCH ALL") {
			return "* SEARCH\r\n" + tag + " OK SEARCH completed.\r\n", true
		}
		return "", false
	})
}

// startInboxServerWith is startInboxServer with the proxy answering any
// command intercept handles instead of passing it through.
func startInboxServerWith(t *testing.T, count int, intercept func(tag, command string) (string, bool)) (*models.AccountConfig, []uint32, *commandRecorder) {
	t.Helper()
	return startInboxProxy(t, count, intercept, nil)
}

// startInboxProxy is startInboxServerWith with the proxy also leaving out
// every line of the server's replies that drop matches.
func startInboxProxy(t *testing.T, count int, intercept func(tag, command string) (string, bool), drop func(line string) bool) (*models.AccountConfig, []uint32, *commandRecorder) {
	t.Helper()
	return startInboxRewritingProxy(t, count, intercept, func(line string) string {
		if drop != nil && drop(line) {
			return ""
		}
		return line
	})
}

// startInboxRewritingProxy is startInboxProxy with each server line passed
// through rewrite first; an empty result drops the line.
func startInboxRewritingProxy(t *testing.T, count int, intercept func(tag, command string) (string, bool), rewrite func(line string) string) (*models.AccountConfig, []uint32, *commandRecorder) {
	t.Helper()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser("user@example.com", "secret")
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatalf("create INBOX: %v", err)
	}
	mem.AddUser(user)
	listen := func(caps goimap.CapSet) string {
		server := imapserver.New(&imapserver.Options{
			NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
				return mem.NewSession(), nil, nil
			},
			InsecureAuth: true,
			Caps:         caps,
		})
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		go func() { _ = server.Serve(listener) }()
		t.Cleanup(func() { _ = server.Close() })
		return listener.Addr().String()
	}
	config := func(addr string) *models.AccountConfig {
		host, portString, _ := net.SplitHostPort(addr)
		port, _ := strconv.Atoi(portString)
		return &models.AccountConfig{
			AccountID: "acc", IMAPHost: host, IMAPAllowPrivate: true, IMAPPort: port,
			IMAPTLSMode: "plaintext", IMAPAllowPlaintext: true,
			AuthMethod: "plain", Username: "user@example.com",
		}
	}

	seed, err := NewClient(context.Background(), config(listen(goimap.CapSet{goimap.CapIMAP4rev1: {}, goimap.CapIMAP4rev2: {}})), "secret")
	if err != nil {
		t.Fatalf("seed client: %v", err)
	}
	var uids []uint32
	for i := range count {
		raw := []byte(fmt.Sprintf("From: sender@example.com\r\nMessage-ID: <inbox-%d@example.com>\r\nSubject: Message %d\r\n\r\nBody", i, i))
		result, err := seed.AppendMessage(context.Background(), "INBOX", raw, nil, time.Date(2026, 10, 9, 9, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatalf("seed message %d: %v", i, err)
		}
		uids = append(uids, result.UID)
	}
	seed.Close()

	upstream := listen(goimap.CapSet{goimap.CapIMAP4rev1: {}})
	recorder := &commandRecorder{}
	proxyListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	t.Cleanup(func() { _ = proxyListener.Close() })
	go func() {
		for {
			down, err := proxyListener.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", upstream)
			if err != nil {
				_ = down.Close()
				return
			}
			var writeMu sync.Mutex
			go func() {
				defer down.Close()
				reader := bufio.NewReader(up)
				for {
					line, err := reader.ReadString('\n')
					var writeErr error
					if line = rewrite(line); line != "" {
						writeMu.Lock()
						_, writeErr = io.WriteString(down, line)
						writeMu.Unlock()
					}
					if err != nil || writeErr != nil {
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
					_, _ = recorder.write([]byte(line))
					if fields := strings.Fields(line); len(fields) > 1 {
						if reply, ok := intercept(fields[0], strings.Join(fields[1:], " ")); ok {
							writeMu.Lock()
							_, _ = io.WriteString(down, reply)
							writeMu.Unlock()
							continue
						}
					}
					if _, err := io.WriteString(up, line); err != nil {
						return
					}
				}
			}()
		}
	}()
	return config(proxyListener.Addr().String()), uids, recorder
}

func TestClientListsAllUIDsWhenServerSearchIsIncomplete(t *testing.T) {
	tests := []struct {
		name         string
		emptySearch  bool
		wantFallback bool
	}{
		{name: "compliant server", emptySearch: false, wantFallback: false},
		{name: "server answers SEARCH ALL with nothing", emptySearch: true, wantFallback: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, want, recorder := startInboxServer(t, 3, tt.emptySearch)
			client, err := NewClient(context.Background(), cfg, "secret")
			if err != nil {
				t.Fatalf("NewClient() error = %v", err)
			}
			defer client.Close()

			var synced []uint32
			result, err := client.SyncFolder(context.Background(), "acc_inbox", "INBOX", FolderSyncOptions{ChunkSize: 500}, func(msgs []storage.SyncMessage) error {
				for _, msg := range msgs {
					synced = append(synced, msg.RemoteUID)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("SyncFolder() error = %v", err)
			}
			slices.Sort(synced)
			if !slices.Equal(synced, want) || result.NumMessages != uint32(len(want)) {
				t.Fatalf("SyncFolder() synced UIDs %v (NumMessages %d), want %v", synced, result.NumMessages, want)
			}

			// Reconcile must see the same messages, or it would remove the
			// ones just synced as expunged.
			snapshot, err := client.FetchUIDSnapshot(context.Background(), "INBOX", result.UIDValidity)
			reconciled := snapshot.UIDs
			if err != nil {
				t.Fatalf("FetchUIDSnapshot() error = %v", err)
			}
			if !slices.Equal(reconciled, want) {
				t.Fatalf("FetchUIDSnapshot() = %v, want %v", reconciled, want)
			}

			fellBack := strings.Contains(strings.ToUpper(recorder.String()), "UID FETCH 1:* (UID)")
			if fellBack != tt.wantFallback {
				t.Fatalf("fell back to UID FETCH = %v, want %v; client sent:\n%s", fellBack, tt.wantFallback, recorder.String())
			}
		})
	}
}

func TestClientListsNoUIDsInEmptyMailboxWithoutFallback(t *testing.T) {
	cfg, _, recorder := startInboxServer(t, 0, true)
	client, err := NewClient(context.Background(), cfg, "secret")
	if err != nil {
		t.Fatalf("NewClient() error = %v", err)
	}
	defer client.Close()

	snapshot, err := client.FetchUIDSnapshot(context.Background(), "INBOX", 0)
	uids := snapshot.UIDs
	if err != nil {
		t.Fatalf("FetchUIDSnapshot() error = %v", err)
	}
	if len(uids) != 0 {
		t.Fatalf("FetchUIDSnapshot() = %v, want none", uids)
	}
	if strings.Contains(strings.ToUpper(recorder.String()), "UID FETCH") {
		t.Fatalf("empty mailbox fell back to UID FETCH; client sent:\n%s", recorder.String())
	}
}

func TestClientFindsHeaderWhenServerRefusesHeaderSearch(t *testing.T) {
	tests := []struct {
		name         string
		refuse       bool
		wantFallback bool
	}{
		{name: "compliant server", refuse: false, wantFallback: false},
		{name: "server refuses SEARCH HEADER", refuse: true, wantFallback: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, uids, recorder := startInboxServerWith(t, 3, func(tag, command string) (string, bool) {
				if tt.refuse && strings.HasPrefix(strings.ToUpper(command), "UID SEARCH HEADER") {
					return tag + " BAD [CANNOT] UID SEARCH The given search command is not supported right now\r\n", true
				}
				return "", false
			})
			client, err := NewClient(context.Background(), cfg, "secret")
			if err != nil {
				t.Fatalf("NewClient() error = %v", err)
			}
			defer client.Close()

			uid, validity, err := client.FindUIDByMessageIDWithValidity(context.Background(), "INBOX", "<inbox-1@example.com>")
			if err != nil {
				t.Fatalf("FindUIDByMessageIDWithValidity() error = %v", err)
			}
			if uid != uids[1] || validity == 0 {
				t.Fatalf("FindUIDByMessageIDWithValidity() = %d, %d; want %d with a UIDVALIDITY", uid, validity, uids[1])
			}
			fellBack := strings.Contains(strings.ToUpper(recorder.String()), "HEADER.FIELDS (")
			if fellBack != tt.wantFallback {
				t.Fatalf("read headers = %v, want %v; client sent:\n%s", fellBack, tt.wantFallback, recorder.String())
			}
			uid, _, err = client.FindUIDByMessageIDWithValidity(context.Background(), "INBOX", "<missing@example.com>")
			if err != nil || uid != 0 {
				t.Fatalf("FindUIDByMessageIDWithValidity(missing) = %d, %v; want 0, nil", uid, err)
			}
		})
	}
}

func emptyHeaderSearch(tag, command string) (string, bool) {
	if strings.HasPrefix(strings.ToUpper(command), "UID SEARCH HEADER") {
		return "* SEARCH\r\n" + tag + " OK SEARCH completed.\r\n", true
	}
	return "", false
}

func TestEmptyHeaderSearchReadsOnlyRecentMessageIDs(t *testing.T) {
	cfg, uids, recorder := startInboxServerWith(t, headerFetchWindow+1, emptyHeaderSearch)
	client, err := NewClient(t.Context(), cfg, "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	uid, _, err := client.FindUIDByHeaderWithValidity(t.Context(), "INBOX", "X-Draft-Revision", "missing")
	if err != nil || uid != 0 || strings.Contains(recorder.String(), "FETCH") {
		t.Fatalf("draft lookup = %d, %v; commands = %s", uid, err, recorder.String())
	}
	for id, want := range map[string]uint32{"<inbox-0@example.com>": 0, "<inbox-1@example.com>": uids[1], "<missing@example.com>": 0} {
		uid, validity, err := client.FindUIDByMessageIDWithValidity(t.Context(), "INBOX", id)
		if err != nil || uid != want || validity == 0 {
			t.Errorf("lookup %s = %d, %d, %v; want %d with UIDVALIDITY", id, uid, validity, err, want)
		}
	}
}

func TestEmptyHeaderSearchFindsTheSubmittedMessageID(t *testing.T) {
	ctx := t.Context()
	cfg, uids, _ := startInboxServerWith(t, 1, emptyHeaderSearch)
	client, err := NewClient(ctx, cfg, "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	validity := inboxUIDValidity(t, client)
	raw := []byte("Message-ID: <tencent_example@qq.com>\r\nX-OQ-MSGID: <sent-1@gofer>\r\n\r\nBody")
	if _, err := client.AppendMessage(ctx, "INBOX", raw, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	var msgs []storage.SyncMessage
	_, err = client.SyncFolderIncremental(ctx, "inbox", "INBOX", uids[0], validity, func(batch []storage.SyncMessage) error {
		msgs = append(msgs, batch...)
		return nil
	})
	if err != nil || len(msgs) != 1 {
		t.Fatalf("incremental sync = %#v, %v", msgs, err)
	}
	if msgs[0].OriginalMessageID != "<sent-1@gofer>" || msgs[0].MessageID != "tencent_example@qq.com" {
		t.Errorf("synced IDs = %q, %q", msgs[0].OriginalMessageID, msgs[0].MessageID)
	}
	uid, epoch, err := client.FindUniqueUIDByMessageIDWithValidity(ctx, "INBOX", "sent-1@gofer")
	if err != nil || uid != msgs[0].RemoteUID || epoch != validity {
		t.Errorf("submitted ID lookup = %d, %d, %v", uid, epoch, err)
	}
	if _, err := client.AppendMessage(ctx, "INBOX", []byte("Message-ID: <sent-1@gofer>\r\n\r\nBody"), nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	uid, _, err = client.FindUniqueUIDByMessageIDWithValidity(ctx, "INBOX", "<sent-1@gofer>")
	if err == nil || !strings.Contains(err.Error(), "ambiguous") || uid != 0 {
		t.Fatalf("ambiguous lookup = %d, %v", uid, err)
	}
}
