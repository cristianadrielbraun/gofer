package imap

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/emersion/go-imap/v2/imapclient"
)

// renamedSentList is the folder list of a server whose Sent folder is called
// "Sent", as Outlook.com calls it over IMAP, and which knows no "Sent Items".
var renamedSentList = []string{
	`(\HasNoChildren) "/" Inbox`,
	`(\HasNoChildren \Sent) "/" Sent`,
	`(\HasNoChildren \Trash) "/" Deleted`,
}

// serveRenamedFolderServer is a server that lists list and can select only
// known. Each SELECT's folder goes to selected.
func serveRenamedFolderServer(conn net.Conn, selected chan<- string, known string, list []string) {
	defer conn.Close()
	writer := bufio.NewWriter(conn)
	fmt.Fprint(writer, "* PREAUTH [CAPABILITY IMAP4rev1 IDLE SPECIAL-USE] ready\r\n")
	writer.Flush()
	reader := bufio.NewReader(conn)
	idleTag := ""
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		if strings.EqualFold(line, "DONE") && idleTag != "" {
			fmt.Fprintf(writer, "%s OK IDLE complete\r\n", idleTag)
			writer.Flush()
			idleTag = ""
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			return
		}
		tag := parts[0]
		switch strings.ToUpper(parts[1]) {
		case "SELECT":
			mailbox := strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, parts[0]+" "+parts[1])), `"`)
			selected <- mailbox
			if mailbox != known {
				fmt.Fprintf(writer, "%s NO [NONEXISTENT] no such folder\r\n", tag)
				break
			}
			fmt.Fprintf(writer, "* FLAGS (\\Seen)\r\n* 0 EXISTS\r\n* OK [UIDVALIDITY 1] valid\r\n* OK [UIDNEXT 1] next\r\n%s OK [READ-WRITE] selected\r\n", tag)
		case "LIST":
			for _, line := range list {
				fmt.Fprintf(writer, "* LIST %s\r\n", line)
			}
			fmt.Fprintf(writer, "%s OK list\r\n", tag)
		case "IDLE":
			idleTag = tag
			fmt.Fprint(writer, "+ idling\r\n")
		case "LOGOUT":
			fmt.Fprintf(writer, "* BYE closing\r\n%s OK logout\r\n", tag)
			writer.Flush()
			return
		default:
			fmt.Fprintf(writer, "%s BAD unexpected\r\n", tag)
		}
		writer.Flush()
	}
}

func renamedSentClient(t *testing.T, selected chan<- string) *imapclient.Client {
	t.Helper()
	return renamedFolderClient(t, selected, "Sent", renamedSentList)
}

func renamedFolderClient(t *testing.T, selected chan<- string, known string, list []string) *imapclient.Client {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	go serveRenamedFolderServer(serverConn, selected, known, list)
	raw := imapclient.New(clientConn, nil)
	if err := raw.WaitGreeting(); err != nil {
		t.Fatalf("WaitGreeting() error = %v", err)
	}
	t.Cleanup(func() {
		_ = raw.Close()
		_ = serverConn.Close()
	})
	return raw
}

// A watch whose folder the server names differently finds it by its role,
// the way Outlook.com calls Graph's "Sent Items" "Sent" over IMAP.
func TestIdleWatcherFindsASpecialFolderByItsRole(t *testing.T) {
	selected := make(chan string, 4)
	raw := renamedSentClient(t, selected)
	watchUntilHealthy(t, NewIdleWatcher(nil, "", "Sent Items", nil, nil).WithRole("sent"), raw)
	if first, second := <-selected, <-selected; first != "Sent Items" || second != "Sent" {
		t.Fatalf("selected %q then %q, want Sent Items then Sent", first, second)
	}
}

// Gmail marks All Mail \All, not \Archive, and lists it in the account's
// language, so a watch on Gofer's archive folder finds it by that attribute.
func TestIdleWatcherFindsGmailAllMailForTheArchiveRole(t *testing.T) {
	selected := make(chan string, 4)
	raw := renamedFolderClient(t, selected, "[Gmail]/Alle Nachrichten", []string{
		`(\HasNoChildren) "/" INBOX`,
		`(\HasChildren \Noselect) "/" "[Gmail]"`,
		`(\All \HasNoChildren) "/" "[Gmail]/Alle Nachrichten"`,
		`(\HasNoChildren \Sent) "/" "[Gmail]/Gesendet"`,
	})
	watchUntilHealthy(t, NewIdleWatcher(nil, "", "[Gmail]/All Mail", nil, nil).WithRole("archive"), raw)
	if first, second := <-selected, <-selected; first != "[Gmail]/All Mail" || second != "[Gmail]/Alle Nachrichten" {
		t.Fatalf("selected %q then %q, want [Gmail]/All Mail then [Gmail]/Alle Nachrichten", first, second)
	}
}

// watchUntilHealthy runs watcher on raw until it watches a folder, then stops it.
func watchUntilHealthy(t *testing.T, watcher *IdleWatcher, raw *imapclient.Client) {
	t.Helper()
	watcher.connect = func(*models.AccountConfig, string, *imapclient.Options) (*imapclient.Client, error) {
		return raw, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	healthy := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- watcher.run(ctx, nil, nil, func() {
			select {
			case healthy <- struct{}{}:
			default:
			}
		})
	}()
	select {
	case <-healthy:
	case err := <-done:
		t.Fatalf("run() ended with %v before watching", err)
	case <-time.After(time.Second):
		t.Fatal("the watch never started")
	}
	cancel()
	<-done
}

// Without a role, a folder the server doesn't know stays an error: an
// ordinary folder has no attribute to find it by.
func TestIdleWatcherWithoutARoleDoesNotLookFurther(t *testing.T) {
	selected := make(chan string, 4)
	raw := renamedSentClient(t, selected)
	watcher := NewIdleWatcher(nil, "", "Sent Items", nil, nil)
	watcher.connect = func(*models.AccountConfig, string, *imapclient.Options) (*imapclient.Client, error) {
		return raw, nil
	}
	err := watcher.run(context.Background(), nil, nil, func() {
		t.Fatal("watched a folder the server doesn't have")
	})
	var runErr *idleRunError
	if !errors.As(err, &runErr) || runErr.code != "select_error" {
		t.Fatalf("run() error = %#v, want a select error", err)
	}
	if got := len(selected); got != 1 {
		t.Fatalf("selected %d folders, want only the one asked for", got)
	}
}
