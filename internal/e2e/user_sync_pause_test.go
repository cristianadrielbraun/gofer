package e2e

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A paused account gets no new mail by itself or from a sync of all accounts,
// only from a sync of its own. What the person does with its mail still
// reaches the server, and resuming brings in what waited.
func TestUserPausedAccountWaitsForThePerson(t *testing.T) {
	f, server := newUserMutationFixture(t)
	path := "/api/accounts/" + f.accounts["alice"].ID + "/sync-paused"
	if rec := f.request("bob", http.MethodPost, path, "paused=true"); rec.Code != http.StatusNotFound {
		t.Fatalf("bob paused alice's account: %d", rec.Code)
	}
	if rec := f.request("alice", http.MethodPost, path, "paused=maybe"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid choice: %d", rec.Code)
	}
	events := openUserEventStream(t, f, "alice")
	pause := func(value, status string) {
		t.Helper()
		rec := f.request("alice", http.MethodPost, path, "paused="+value)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "Sync is paused") != (value == "true") || !strings.Contains(rec.Body.String(), `id="account-card-`+f.accounts["alice"].ID+`"`) {
			t.Fatalf("%s: %d %s", status, rec.Code, rec.Body.String())
		}
		awaitUserEvent(t, events, func(event map[string]any) bool {
			return event["type"] == string(mail.EventAccountSyncStatus) && event["account_id"] == f.accounts["alice"].ID && event["status"] == status
		})
	}
	arrives := func(uid uint32) {
		server.mu.Lock()
		defer server.mu.Unlock()
		for _, owner := range []string{"alice", "bob"} {
			inbox := server.mutationMailboxLocked(owner, "INBOX")
			inbox.uids = append(inbox.uids, uid)
		}
	}
	before := f.messageCount(t, "alice")
	pause("true", "paused")
	arrives(1000001)
	if err := f.imap.Start(mail.UserIMAPBackgroundOptions{PollInterval: 50 * time.Millisecond, DisableIDLE: true}); err != nil {
		t.Fatal(err)
	}
	waitUserIMAP(t, func() bool { return f.messageCount(t, "bob") == before+1 })
	time.Sleep(200 * time.Millisecond)
	if got := f.messageCount(t, "alice"); got != before {
		t.Fatalf("the paused account has %d messages, want %d", got, before)
	}

	rec := f.request("alice", http.MethodPost, "/api/mail/sync", "")
	if rec.Header().Get("X-Gofer-Sync-Paused") != "true" || rec.Header().Get("X-Gofer-Mail-Sync-Run-ID") != "" || !strings.Contains(rec.Body.String(), "Nothing was synced because sync is paused.") {
		t.Fatalf("a sync of all accounts: %v %s", rec.Header(), rec.Body.String())
	}

	archive := f.remoteFolderID(t, "alice", "Archive")
	if rec := f.request("alice", http.MethodPost, "/api/messages/1/move", url.Values{"folder_id": {archive}}.Encode()); rec.Code != http.StatusOK {
		t.Fatalf("move: %d %s", rec.Code, rec.Body.String())
	}
	waitUserIMAP(t, func() bool { return f.pendingMutations(t, "alice") == 0 })
	server.mu.Lock()
	archived := len(server.mutationMailboxLocked("alice", "Archive").uids)
	server.mu.Unlock()
	if archived == 0 {
		t.Fatal("the move didn't reach the server")
	}
	if got := f.messageCount(t, "alice"); got != before {
		t.Fatalf("moving mail fetched new mail: %d messages, want %d", got, before)
	}

	if rec := f.request("alice", http.MethodPost, "/api/mail/sync/accounts/"+f.accounts["alice"].ID, ""); rec.Code != http.StatusOK || rec.Header().Get("X-Gofer-Mail-Sync-Run-ID") == "" {
		t.Fatalf("a sync of the account: %d %s", rec.Code, rec.Body.String())
	}
	waitUserIMAP(t, func() bool { return f.messageCount(t, "alice") == before+1 })

	arrives(1000002)
	waitUserIMAP(t, func() bool { return f.messageCount(t, "bob") == before+2 })
	pause("false", "resumed")
	waitUserIMAP(t, func() bool { return f.messageCount(t, "alice") == before+2 })
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		paused, err := db.AccountSyncPaused(t.Context(), f.accounts["alice"].ID)
		if err == nil && paused {
			t.Fatal("resuming wasn't saved")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
