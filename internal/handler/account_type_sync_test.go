package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// allowOnlyAccountTypesFor gives owner a policy that allows only types,
// and returns a function that takes it away again.
func allowOnlyAccountTypesFor(t *testing.T, db *storage.DB, owner string, types string) func() {
	t.Helper()
	var id string
	inTestPolicyTx(t, db, func(ctx context.Context, tx *sql.Tx) error {
		created, err := policy.Create(ctx, tx, policy.NewPolicy{ID: "p-only-" + owner, Name: "Only " + types, At: time.Now()})
		if err != nil {
			return err
		}
		id = created.ID
		if _, err := policy.SetValues(ctx, tx, id, created.Version, []policy.ValueChange{{Key: policy.MailAccountTypes.Key, JSON: json.RawMessage(types)}}, "", time.Now()); err != nil {
			return err
		}
		_, err = policy.Assign(ctx, tx, id, []policy.Target{{Kind: policy.TargetUser, ID: owner}}, "", time.Now())
		return err
	})
	return func() {
		t.Helper()
		inTestPolicyTx(t, db, func(ctx context.Context, tx *sql.Tx) error {
			_, err := policy.Unassign(ctx, tx, id, []policy.Target{{Kind: policy.TargetUser, ID: owner}})
			return err
		})
	}
}

// An account of a type its owner's policies stop allowing stops syncing
// its calendars, and syncs them again once it's allowed; other people's
// accounts carry on.
func TestCalendarsOfABlockedAccountTypeStopSyncing(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "-")[0]
		mu.Lock()
		calls[owner]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{}})
	})
	f := ownedCalendarWorkerFixture(t, api, "alice", "bob")
	allow := allowOnlyAccountTypesFor(t, f.system, "alice", `["gmail","imap"]`)
	alice := userCalendarJob{owner: "alice", account: f.accounts["alice"].ID}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := f.h.StartUserCalendarSync(ctx, UserCalendarSyncOptions{ScanInterval: 20 * time.Millisecond, RecoveryInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	waitUserContactWorkers(t, func() bool {
		var reserved int
		if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM gofer_account_service_schedule WHERE service='calendar' AND account_id=? AND next_due_ms>?`, alice.account, time.Now().Add(time.Minute).UnixMilli()).Scan(&reserved); err != nil {
			t.Fatal(err)
		}
		f.h.userCalendarWorkers.mu.Lock()
		pending := f.h.userCalendarWorkers.pending[alice]
		f.h.userCalendarWorkers.mu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		return reserved == 1 && !pending && calls["bob"] == 1
	})
	mu.Lock()
	if calls["alice"] != 0 {
		t.Fatal("calendars of an Outlook account fetched while Outlook isn't allowed", calls)
	}
	mu.Unlock()
	allow()
	if err := f.h.WakeUserCalendarAccount(t.Context(), "alice", alice.account); err != nil {
		t.Fatal(err)
	}
	waitUserContactWorkers(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return calls["alice"] == 1
	})
}

// An account of a type its owner's policies stop allowing stops syncing
// its contacts, both ways: nothing is fetched, and a change waiting to go
// out fails, saying why.
func TestContactsOfABlockedAccountTypeStopSyncing(t *testing.T) {
	var mu sync.Mutex
	counts := map[string]int{}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "-")[0]
		kind := "write"
		if r.Method == "GET" {
			kind = "preflight"
			if r.URL.Query().Get("$filter") == "" {
				kind = "pull"
			}
		}
		mu.Lock()
		counts[owner+"|"+kind]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" {
			_, _ = w.Write([]byte(`{"value":[]}`))
		} else {
			_ = json.NewEncoder(w).Encode(map[string]string{"id": "created-" + owner, "changeKey": "v1"})
		}
	})
	f := newUserContactPushFixture(t, "outlook", api)
	for _, owner := range []string{"alice", "bob"} {
		seedUserContactPush(t, f, owner, "outlook")
	}
	allowOnlyAccountTypesFor(t, f.system, "alice", `["dav","imap"]`)
	alice := f.accounts["alice"].ID
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	if err := f.h.StartUserContactSync(ctx, UserContactSyncOptions{ScanInterval: 20 * time.Millisecond, RecoveryInterval: time.Hour}); err != nil {
		t.Fatal(err)
	}
	refusal := ""
	waitUserContactWorkers(t, func() bool {
		var reserved int
		if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM gofer_account_service_schedule WHERE service='contacts' AND account_id=? AND next_due_ms>?`, alice, time.Now().Add(time.Minute).UnixMilli()).Scan(&reserved); err != nil {
			t.Fatal(err)
		}
		if err := f.h.userAccounts.WithUser(t.Context(), "alice", func(_ *config.AccountStore, db *storage.DB) error {
			return db.Read().QueryRow(`SELECT last_error FROM contact_sync_operations`).Scan(&refusal)
		}); err != nil {
			t.Fatal(err)
		}
		f.h.userContactWorkers.mu.Lock()
		pending := f.h.userContactWorkers.pending[userContactJob{owner: "alice", account: alice}]
		f.h.userContactWorkers.mu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		return reserved == 1 && !pending && refusal != "" && counts["bob|pull"] == 1 && counts["bob|write"] == 1
	})
	mu.Lock()
	defer mu.Unlock()
	if counts["alice|pull"] != 0 || counts["alice|write"] != 0 || counts["alice|preflight"] != 0 {
		t.Fatal("contacts of an Outlook account synced while Outlook isn't allowed", counts)
	}
	if refusal != "Your Gofer administrator doesn't allow Outlook accounts." {
		t.Fatalf("the change waiting to go out failed with %q", refusal)
	}
}

// The refusal worker stops the mailboxes of a type a policy leaves out,
// and connects them again once it's allowed.
func TestMailRefusalsStopBlockedAccountTypes(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`UPDATE users SET status='active' WHERE id='bob'`); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"alice", "bob"} {
		if err := f.h.withUserDB(davTestContext(t), owner, func(db *storage.DB) error {
			_, err := db.Write().Exec(`UPDATE accounts SET provider='imap',email_address=?,imap_host='imap.example.com',imap_port=993,imap_tls_mode='tls',smtp_host='smtp.example.com',smtp_port=465,smtp_tls_mode='tls'`, owner+"@example.com")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	var stopped, restarted []string
	f.admin.mailRefusals.stop = func(id string) { stopped = append(stopped, id) }
	f.admin.mailRefusals.restart = func(_ context.Context, id string) error { restarted = append(restarted, id); return nil }
	check := func(wantStopped, wantRestarted []string) {
		t.Helper()
		stopped, restarted = nil, nil
		f.admin.checkMailRefusalsIfChanged(davTestContext(t))
		slices.Sort(stopped)
		slices.Sort(restarted)
		if !slices.Equal(stopped, wantStopped) || !slices.Equal(restarted, wantRestarted) {
			t.Fatalf("stopped %v and reconnected %v, want %v and %v", stopped, restarted, wantStopped, wantRestarted)
		}
	}
	alice, bob := f.accounts["alice"].ID, f.accounts["bob"].ID
	both := []string{alice, bob}
	slices.Sort(both)
	check(nil, nil)
	setTestMailList(t, f.system, policy.MailAccountTypes, "gmail", "outlook")
	check(both, nil)
	// Alice may have IMAP again through her own policy.
	allow := allowOnlyAccountTypesFor(t, f.system, "alice", `["imap"]`)
	check(nil, []string{alice})
	allow()
	check([]string{alice}, nil)
	setTestMailList(t, f.system, policy.MailAccountTypes, "dav", "gmail", "imap", "jmap", "outlook")
	check(nil, both)
}
