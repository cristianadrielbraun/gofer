package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Exercise the same completed baseline through the ordinary active poll in
// each storage mode. A delegated check must work between account receives.
type sharedInboxFixture struct {
	owner, id string
	store     func(func(*storage.DB) error)
	receive   func()
	active    func()
	subscribe func()
	events    *EventBus
}

func newSharedInboxFixture(t *testing.T, mode string) *sharedInboxFixture {
	t.Helper()
	ctx := t.Context()
	f := &sharedInboxFixture{owner: "default", id: "acc"}
	sub := newOutlookSubscriptions(testOutlookWebhookURL, testOutlookWebhookKey)
	if mode == "managed" {
		u := newUserOutlookFixture(t)
		f.owner, f.id = "alice", u.ids["alice"]
		f.events = u.worker.Events()
		f.subscribe = func() { u.worker.outlookSubs = sub }
		expiry := time.Now().Add(time.Hour)
		if err := u.credentials.UpsertForUser(ctx, f.owner, f.id, "microsoft", "same-subject", "alice-access", "alice-refresh", "Bearer", &expiry, sharedOutlookTestScopes()); err != nil {
			t.Fatal(err)
		}
		f.store = func(fn func(*storage.DB) error) { u.local(t, f.owner, fn) }
		f.receive = func() {
			if err := u.worker.Sync(ctx, f.owner, f.id); err != nil {
				t.Fatal(err)
			}
		}
		session := &userActivePollSession{ctx: ctx, since: time.Now()}
		f.active = func() {
			if err := u.routing.ResetActivePolling(ctx, f.owner, f.id); err != nil {
				t.Fatal(err)
			}
			if err := u.worker.pollActiveGmailAccount(userActivePollJob{f.owner, f.id, session}); err != nil {
				t.Fatal(err)
			}
		}
	} else {
		db := newLabelSyncTestDB(t)
		if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address,auth_method)
			VALUES('acc','default','outlook','same-subject','alex@example.com','oauth2')`); err != nil {
			t.Fatal(err)
		}
		o := NewSyncOrchestrator(db, nil, nil, &sharedGraphTokens{enabled: true})
		f.events = o.Events()
		f.subscribe = func() {
			o.outlookSubs = sub
			f.active = func() { o.pollGmailAPIForUsers(ctx, []string{f.owner}, true) }
		}
		f.store = func(fn func(*storage.DB) error) {
			if err := fn(db); err != nil {
				t.Fatal(err)
			}
		}
		f.receive = func() {
			if err := o.syncOutlookGraphAccount(ctx, f.id, false); err != nil {
				t.Fatal(err)
			}
		}
		f.active = func() {
			o.pollAccountIfDue(ctx, activePollAccount{id: f.id, provider: providers.ProviderOutlook}, true)
		}
	}
	sub.accounts[mailSubscription(f.id)] = &outlookSubscriptionState{id: "personal", expires: time.Now().Add(time.Hour)}
	return f
}

func (f *sharedInboxFixture) add(t *testing.T, boxes ...string) {
	t.Helper()
	ctx := t.Context()
	f.store(func(db *storage.DB) error {
		for _, box := range boxes {
			if err := db.AddOutlookMailbox(ctx, f.id, "same-subject", box); err != nil {
				return err
			}
			if err := db.SaveLabelSyncCursor(ctx, f.id, "outlook-poll", box, time.Now().Add(4*time.Minute).UTC().Format(time.RFC3339Nano)); err != nil {
				return err
			}
			if err := seedSharedInbox(ctx, db, f.id, box); err != nil {
				return err
			}
		}
		return db.MergeUISettings(ctx, f.owner, map[string]string{sharedmailbox.KeyInUnified: "true"})
	})
}

func seedSharedInbox(ctx context.Context, db *storage.DB, account, box string) error {
	remote := providers.GraphID(box, "in")
	id := storage.FolderIDForIdentity(account, "outlook", remote)
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: id, AccountID: account, ProviderRemoteID: remote, RemoteID: box + "/Inbox", Role: "custom", Name: "Inbox", SharedMailbox: box, SharedRole: "inbox", Selectable: true}}); err != nil {
		return err
	}
	return db.UpdateProviderFolderSyncState(ctx, id, outlookGraphBaseURL+providers.GraphFolderPath(remote)+"/messages/delta?$deltatoken=first", 0, 0, true)
}

func sharedInboxServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewServer(handler)
	before := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { server.Close(); outlookGraphBaseURL = before })
}

func TestOutlookSharedFromAfterOptIn(t *testing.T) {
	for _, mode := range []string{"single", "managed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newSharedInboxFixture(t, mode)
			sharedInboxServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/me/mailFolders" {
					fmt.Fprint(w, `{"value":[]}`)
					return
				}
				if !strings.HasPrefix(r.URL.Path, "/me/mailFolders/") {
					t.Errorf("unexpected request %s", r.URL.Path)
				}
				http.NotFound(w, r)
			})
			const help, sales, off, lost, stale = "help@example.com", "sales@example.com", "off@example.com", "lost@example.com", "stale@example.com"
			f.add(t, help, sales, off, lost, stale)
			f.receive()
			f.store(func(db *storage.DB) error {
				if links, err := db.ListSharedMailboxIdentities(ctx, f.id); err != nil || len(links) != 0 {
					t.Fatal("created while off", links, err)
				}
				if _, err := db.Write().Exec(`INSERT INTO account_identities(id,account_id,name,email,source) VALUES('mine',?,'My team','Sales@example.com','manual'),('personal',?,'Alex','alex@example.com','manual')`, f.id, f.id); err != nil {
					return err
				}
				if _, err := db.Write().Exec(`UPDATE accounts SET default_identity_id='personal' WHERE id=?`, f.id); err != nil {
					return err
				}
				if err := db.SetSharedMailboxEnabled(ctx, f.id, off, false); err != nil {
					return err
				}
				if err := db.RevokeOutlookMailbox(ctx, f.id, lost); err != nil {
					return err
				}
				if err := db.SetOutlookMailboxStale(ctx, f.id, stale, true, time.Time{}); err != nil {
					return err
				}
				if err := db.PresetSharedMailboxes(ctx, f.id, map[string]bool{"pending@example.com": true}); err != nil {
					return err
				}
				if err := db.SaveLabelSyncCursor(ctx, f.id, "outlook-poll", "pending@example.com", time.Now().Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
					return err
				}
				return db.MergeUISettings(ctx, f.owner, map[string]string{sharedmailbox.KeyAutoIdentities: "true"})
			})
			f.receive()
			f.receive()
			f.store(func(db *storage.DB) error {
				links, err := db.ListSharedMailboxIdentities(ctx, f.id)
				if err != nil || len(links) != 1 || links[0].MailboxEmail != help {
					t.Fatalf("after enabling automatic From: %v, %v", links, err)
				}
				var name, def string
				if err := db.Read().QueryRow("SELECT i.name,a.default_identity_id FROM accounts a JOIN account_identities i ON i.account_id=a.id WHERE a.id=? AND i.id='mine'", f.id).Scan(&name, &def); err != nil {
					return err
				}
				if name != "My team" || def != "personal" {
					t.Errorf("changed manual identity or default: %s %s", name, def)
				}
				if err := db.DeleteAccountIdentityGuarded(ctx, f.owner, f.id, links[0].IdentityID, nil); err != nil {
					return err
				}
				return db.DeleteAccountIdentityGuarded(ctx, f.owner, f.id, "mine", nil)
			})
			f.receive()
			f.store(func(db *storage.DB) error {
				var n int
				if err := db.Read().QueryRow("SELECT COUNT(*) FROM account_identities WHERE account_id=? AND email IN (?,?)", f.id, help, sales).Scan(&n); err != nil {
					return err
				}
				if n != 0 {
					t.Error("restored a deleted From address")
				}
				return nil
			})
		})
	}
}

func TestOutlookSharedInboxPersonalFolderMissing(t *testing.T) {
	for _, mode := range []string{"single", "managed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newSharedInboxFixture(t, mode)
			const box = "help@example.com"
			var personal, shared atomic.Int32
			sharedInboxServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/me/mailFolders/personal/messages/delta":
					personal.Add(1)
					http.NotFound(w, r)
				case "/users/" + box + "/mailFolders/in/messages/delta":
					shared.Add(1)
					msg := routedOutlookMessage("alex", "shared-1", 0)
					msg["parentFolderId"], msg["hasAttachments"], msg["isRead"] = "in", false, false
					if err := json.NewEncoder(w).Encode(map[string]any{
						"value":            []any{msg},
						"@odata.deltaLink": outlookGraphBaseURL + r.URL.Path + "?$deltatoken=next",
					}); err != nil {
						t.Error(err)
					}
				case "/users/" + box + "/mailFolders/inbox":
					fmt.Fprint(w, `{"id":"in","displayName":"Inbox","totalItemCount":1,"unreadItemCount":1}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			})
			f.add(t, box)
			f.store(func(db *storage.DB) error {
				id := storage.FolderIDForIdentity(f.id, "outlook", "personal")
				if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: id, AccountID: f.id, RemoteID: "Inbox", ProviderRemoteID: "personal", Name: "Inbox", Role: "inbox", Selectable: true}}); err != nil {
					return err
				}
				return db.UpdateProviderFolderSyncState(ctx, id, outlookGraphBaseURL+"/me/mailFolders/personal/messages/delta?$deltatoken=first", 0, 0, true)
			})
			f.active()
			if personal.Load() != 1 || shared.Load() != 1 {
				t.Fatalf("delta requests: personal=%d shared=%d", personal.Load(), shared.Load())
			}
			f.store(func(db *storage.DB) error {
				counts, err := db.GetAllFolderUnreadCounts(ctx, f.owner)
				if err != nil {
					return err
				}
				id := storage.FolderIDForIdentity(f.id, "outlook", providers.GraphID(box, "in"))
				for _, folder := range []string{id, "inbox"} {
					page, err := db.GetEmailsRangeForUser(ctx, f.owner, folder, 0, 20)
					if err != nil || len(page.Emails) != 1 || counts[folder] != 1 {
						t.Fatalf("missing shared delivery in %s: unread=%d err=%v", folder, counts[folder], err)
					}
				}
				return nil
			})
		})
	}
}

func TestOutlookSharedActiveInbox(t *testing.T) {
	for _, mode := range []string{"single", "managed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newSharedInboxFixture(t, mode)
			const help, sales = "help@example.com", "sales@example.com"
			hits := map[string]int{}
			status := 0
			read := false
			sharedInboxServer(t, func(w http.ResponseWriter, r *http.Request) {
				root, path, _ := strings.Cut(r.URL.Path, "/mailFolders")
				box := strings.TrimPrefix(root, "/users/")
				if root == "/me" {
					if path == "" {
						fmt.Fprint(w, `{"value":[]}`)
					} else {
						http.NotFound(w, r)
					}
					return
				}
				if mode == "managed" && r.Header.Get("Authorization") != "Bearer alice-access" {
					t.Error("wrong Graph token")
				}
				if box != help && box != sales {
					t.Errorf("wrong target %s", r.URL.Path)
				}
				switch path {
				case "/in/messages/delta":
					hits[box]++
					if box == help && status != 0 {
						if status == 429 || status == 503 {
							w.Header().Set("Retry-After", "180")
						}
						http.Error(w, "unavailable", status)
						return
					}
					if r.URL.Query().Get("$deltatoken") == "" {
						t.Error("started a baseline")
					}
					items := []any{}
					if box == help {
						msg := routedOutlookMessage("alex", "m1", 0)
						msg["parentFolderId"] = "in"
						msg["hasAttachments"] = false
						msg["isRead"] = read
						items = append(items, msg, msg)
					}
					if err := json.NewEncoder(w).Encode(map[string]any{"value": items, "@odata.deltaLink": outlookGraphBaseURL + r.URL.Path + "?$deltatoken=next"}); err != nil {
						t.Error(err)
					}
				case "/inbox":
					if box != help {
						t.Error("extra metadata lookup for an unchanged mailbox")
					}
					if status == 403 {
						http.Error(w, "denied", 403)
						return
					}
					if read {
						// The well-known lookup can omit counts. The applied
						// delta must still update this mailbox and Unified Inbox.
						fmt.Fprint(w, `{"id":"in","displayName":"Inbox"}`)
						return
					}
					fmt.Fprint(w, `{"id":"in","displayName":"Inbox","totalItemCount":1,"unreadItemCount":1}`)
				default:
					t.Errorf("unexpected discovery or unrelated path %s", r.URL.Path)
					http.NotFound(w, r)
				}
			})
			f.add(t, help, sales)
			f.receive()
			if len(hits) != 0 {
				t.Fatal("personal sync polled a delegated Inbox")
			}
			var next time.Time
			f.store(func(db *storage.DB) error {
				boxes, err := db.ListSharedMailboxes(ctx, f.id)
				if err != nil {
					return err
				}
				next = boxes[0].NextPoll
				return db.SetOutlookMailboxStale(ctx, f.id, help, true, time.Time{})
			})
			events := f.events.Subscribe()
			defer f.events.Unsubscribe(events)
			f.active()
			if hits[help] != 1 || hits[sales] != 1 {
				t.Fatalf("first active check: %v", hits)
			}
			f.active()
			arrivals := 0
			for len(events) > 0 {
				if e := <-events; e.Type == EventNewMail {
					arrivals += e.Payload["count"].(int)
				}
			}
			if arrivals != 1 {
				t.Errorf("announced %d arrivals for one message", arrivals)
			}
			f.store(func(db *storage.DB) error {
				boxes, err := db.ListSharedMailboxes(ctx, f.id)
				if err != nil {
					return err
				}
				if !boxes[0].SyncStale || !boxes[0].NextPoll.Equal(next) {
					t.Error("Inbox check cleared the full poll warning or moved its deadline")
				}
				counts, err := db.GetAllFolderUnreadCounts(ctx, f.owner)
				if err != nil {
					return err
				}
				id := storage.FolderIDForIdentity(f.id, "outlook", providers.GraphID(help, "in"))
				for _, folder := range []string{"inbox", id} {
					page, err := db.GetEmailsRangeForUser(ctx, f.owner, folder, 0, 20)
					if err != nil || len(page.Emails) != 1 || page.TotalCount != 1 || counts[folder] != 1 {
						t.Errorf("folder %s rows=%d total=%d counts=%v err=%v", folder, len(page.Emails), page.TotalCount, counts, err)
					}
				}
				return nil
			})
			read = true
			f.active()
			f.store(func(db *storage.DB) error {
				var total, unread int
				if err := db.Read().QueryRow("SELECT total_count,unread_count FROM folders WHERE shared_mailbox=?", help).Scan(&total, &unread); err != nil {
					return err
				}
				counts, err := db.GetAllFolderUnreadCounts(ctx, f.owner)
				if err != nil {
					return err
				}
				if total != 1 || unread != 0 || counts["inbox"] != 0 {
					t.Errorf("after read: total %d unread %d unified %v", total, unread, counts)
				}
				return nil
			})
			for _, status = range []int{429, 503} {
				before, other := hits[help], hits[sales]
				f.active()
				f.active()
				if hits[help] != before+1 || hits[sales] != other+2 {
					t.Fatalf("status %d not isolated: %v", status, hits)
				}
				f.store(func(db *storage.DB) error {
					boxes, err := db.ListSharedMailboxes(ctx, f.id)
					if err != nil {
						return err
					}
					if time.Until(boxes[0].RetryAt) < 170*time.Second || boxes[1].SyncStale {
						t.Errorf("status %d: %+v", status, boxes)
					}
					return db.SetOutlookMailboxStale(ctx, f.id, help, true, time.Time{})
				})
			}
			status = 403
			f.active()
			before := hits[help]
			f.active()
			f.store(func(db *storage.DB) error {
				boxes, err := db.ListSharedMailboxes(ctx, f.id)
				if err != nil {
					return err
				}
				if boxes[0].State != storage.SharedMailboxRemoved || !boxes[0].Enabled || hits[help] != before {
					t.Errorf("lost suspension grace period: %+v, %v", boxes, hits)
				}
				return nil
			})
		})
	}
}

type sharedWatchTokens struct{ sharedGraphTokens }

func (*sharedWatchTokens) GetMicrosoftIMAPTokenForAccount(context.Context, string) (string, error) {
	return "imap-only", nil
}

func TestOutlookSharedInboxWatch(t *testing.T) {
	s := newOutlookRealtimeSetup(t)
	ctx := t.Context()
	o := s.orchestrator
	tokens := &sharedWatchTokens{sharedGraphTokens{enabled: true}}
	o.tokenProvider = tokens
	if _, err := s.db.Write().Exec("UPDATE accounts SET provider_account_id='same-subject' WHERE id='acc'"); err != nil {
		t.Fatal(err)
	}
	hits := make(chan string, 8)
	sharedInboxServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits <- r.URL.Path
		fmt.Fprintf(w, `{"value":[],"@odata.deltaLink":%q}`, outlookGraphBaseURL+r.URL.Path+"?$deltatoken=next")
	})
	var selected []string
	for _, box := range []string{"help@example.com", "sales@example.com", "support@example.com"} {
		if err := s.db.AddOutlookMailbox(ctx, "acc", "same-subject", box); err != nil {
			t.Fatal(err)
		}
		if err := seedSharedInbox(ctx, s.db, "acc", box); err != nil {
			t.Fatal(err)
		}
		selected = append(selected, storage.FolderIDForIdentity("acc", "outlook", providers.GraphID(box, "in")))
	}
	if err := s.db.SetIdleFoldersAll(ctx, "default", map[string][]string{"acc": selected}); err != nil {
		t.Fatal(err)
	}
	o.startIDLEWatchers(ctx, "acc")
	remotes, configs, notify := s.watched()
	if len(remotes) != 2 {
		t.Fatalf("expected two bounded shared watches, got %v", remotes)
	}
	for i, cfg := range configs {
		if cfg.Username == "alex@example.com" || cfg.Username == "" || cfg.IMAPHost != outlookIMAPHost || cfg.IMAPTLSMode != "tls" || cfg.AuthMethod != "oauth2" || remotes[i] != "INBOX" {
			t.Fatalf("wrong delegated watch: %+v %v", cfg, remotes)
		}
	}
	// A temporary Graph cooldown must not tear down the IMAP connection.
	o.mu.Lock()
	watch := o.idleWatchers["acc"].watchers[0].(*outlookSharedWatch)
	o.mu.Unlock()
	if err := s.db.SetOutlookMailboxStale(ctx, "acc", configs[0].Username, true, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !watch.allowed(ctx) {
		t.Error("Graph Retry-After stopped a valid IMAP watch")
	}
	if err := s.db.SetOutlookMailboxStale(ctx, "acc", configs[0].Username, false, time.Time{}); err != nil {
		t.Fatal(err)
	}
	for range 40 {
		notify[0]()
	}
	select {
	case path := <-hits:
		if path != "/users/"+configs[0].Username+"/mailFolders/in/messages/delta" {
			t.Errorf("wrong target %s", path)
		}
	case <-s.syncs:
		t.Fatal("delegated IDLE started a full account sync")
	case <-time.After(4 * time.Second):
		t.Fatal("shared wake did not read the Inbox")
	}
	o.stopIDLEWatchers("acc")
	notify[0]()
	if len(hits) != 0 || len(s.syncs) != 0 {
		t.Fatal("burst was not coalesced")
	}
	tokens.enabled = false
	o.startIDLEWatchers(ctx, "acc")
	if remotes, _, _ := s.watched(); len(remotes) != 0 {
		t.Error("shared watch without consent")
	}
}

// The fixture denies the existing IMAP grant at its local token endpoint.
// Graph must still check this Inbox when the optional connection cannot start.
func TestUserOutlookSharedInboxDeniedIMAP(t *testing.T) {
	ctx := t.Context()
	u := newUserOutlookFixture(t)
	const owner, box = "alice", "help@example.com"
	id := u.ids[owner]
	expiry := time.Now().Add(time.Hour)
	if err := u.credentials.UpsertForUser(ctx, owner, id, "microsoft", "same-subject", "alice-access", "alice-refresh", "Bearer", &expiry, sharedOutlookTestScopes()); err != nil {
		t.Fatal(err)
	}
	hits := make(chan string, 4)
	sharedInboxServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits <- r.URL.Path
		fmt.Fprintf(w, `{"value":[],"@odata.deltaLink":%q}`, outlookGraphBaseURL+r.URL.Path+"?$deltatoken=next")
	})
	folder := storage.FolderIDForIdentity(id, "outlook", providers.GraphID(box, "in"))
	u.local(t, owner, func(db *storage.DB) error {
		if err := db.AddOutlookMailbox(ctx, id, "same-subject", box); err != nil {
			return err
		}
		if err := seedSharedInbox(ctx, db, id, box); err != nil {
			return err
		}
		return db.SetIdleFoldersAll(ctx, owner, map[string][]string{id: {folder}})
	})
	s := u.worker
	// Enable only the watch lifecycle. No discovery, timer or queue should
	// have to start a full receive for a delegated notification.
	s.mu.Lock()
	s.background = true
	s.backgroundOptions.MaxIdleWatchers = 2
	s.onlineUsers[owner] = 1
	s.mu.Unlock()
	defer s.StopAccount(id)
	scope, err := s.snapshotAccount(ctx, owner, id, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.reconcileWatches(ctx, scope, false); err != nil {
		t.Fatal(err)
	}
	key := userIMAPWatchKey{id, folder}
	waitForLifecycleCondition(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		w := s.watches[key]
		return w != nil && w.status.ReasonCode == "sign_in_required"
	}, "delegated IMAP refused by the token endpoint")
	if u.api.count(owner, "/token") != 1 {
		t.Error("delegated watch did not use the owner's IMAP grant")
	}
	session := &userActivePollSession{ctx: ctx, since: time.Now()}
	if err := s.pollActiveGmailAccount(userActivePollJob{owner, id, session}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-hits:
		if got != "/users/"+box+"/mailFolders/in/messages/delta" {
			t.Errorf("wrong Graph fallback %q", got)
		}
	default:
		t.Fatal("missing Graph fallback")
	}
	s.mu.Lock()
	watch := s.watches[key].watcher.(*outlookSharedWatch)
	s.mu.Unlock()
	watch.notify()
	select {
	case got := <-hits:
		if got != "/users/"+box+"/mailFolders/in/messages/delta" {
			t.Errorf("wrong Graph wake %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("managed wake did not run")
	}
	s.StopAccount(id)
	s.watchRuns.Wait()
	if len(hits) != 0 || u.api.count(owner, "/me/mailFolders") != 0 {
		t.Error("ran a full sync for the shared wake")
	}
}

func TestOutlookSharedInboxDeltaGuards(t *testing.T) {
	for _, mode := range []string{"single", "managed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newSharedInboxFixture(t, mode)
			const box = "help@example.com"
			stage := 0
			hits := 0
			sharedInboxServer(t, func(w http.ResponseWriter, r *http.Request) {
				hits++
				switch r.URL.Path {
				case "/users/" + box + "/mailFolders/in/messages/delta":
					if r.URL.Query().Get("$deltatoken") != "first" {
						t.Error("failed delta advanced or reset the cursor")
					}
					switch stage {
					case 0:
						http.Error(w, "expired", 410)
					case 1:
						http.Error(w, "missing page", 404)
					case 2:
						fmt.Fprintf(w, `{"value":[],"@odata.deltaLink":%q}`, outlookGraphBaseURL+"/me/mailFolders/in/messages/delta?$deltatoken=other")
					case 3:
						fmt.Fprintf(w, `{"value":[{"id":"m1","@removed":{"reason":"deleted"}}],"@odata.deltaLink":%q}`, outlookGraphBaseURL+r.URL.Path+"?$deltatoken=next")
					default:
						t.Error("read an ineligible Inbox")
					}
				case "/users/" + box + "/mailFolders/inbox":
					fmt.Fprint(w, `{"id":"other","totalItemCount":0,"unreadItemCount":0}`)
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			})
			f.add(t, box)
			for stage = 0; stage < 4; stage++ {
				f.active()
			}
			if hits != 6 {
				t.Fatalf("expected four delta requests and two Inbox checks, got %d", hits)
			}
			f.store(func(db *storage.DB) error {
				boxes, err := db.ListSharedMailboxes(ctx, f.id)
				if err != nil {
					return err
				}
				if !boxes[0].SyncStale || boxes[0].State != storage.SharedMailboxActive {
					t.Errorf("wrong state after a failed page: %+v", boxes)
				}
				var cursor string
				if err := db.Read().QueryRow("SELECT sync_cursor FROM folders WHERE shared_mailbox=?", box).Scan(&cursor); err != nil {
					return err
				}
				if !strings.HasSuffix(cursor, "=first") {
					t.Errorf("advanced to %q", cursor)
				}
				return db.SetSharedMailboxEnabled(ctx, f.id, box, false)
			})
			f.active()
			if hits != 6 {
				t.Fatal("polled a disabled mailbox")
			}
		})
	}
}

// A personal subscription cannot deliver changes for /users. The active
// check must still use that mailbox's own delta, and a switch turned off
// during pagination must take effect before the next page is committed.
func TestOutlookSharedInboxWithPersonalSubscription(t *testing.T) {
	for _, mode := range []string{"single", "managed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := newSharedInboxFixture(t, mode)
			const box = "help@example.com"
			const delta = "/users/" + box + "/mailFolders/in/messages/delta"
			f.subscribe()
			next := make(chan struct{})
			resume := make(chan struct{})
			sharedInboxServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case delta:
					if r.URL.Query().Get("$skiptoken") == "" {
						fmt.Fprintf(w, `{"value":[],"@odata.nextLink":%q}`, outlookGraphBaseURL+delta+"?$skiptoken=two")
						return
					}
					close(next)
					select {
					case <-resume:
					case <-r.Context().Done():
						return
					}
					fmt.Fprintf(w, `{"value":[],"@odata.deltaLink":%q}`, outlookGraphBaseURL+delta+"?$deltatoken=advanced")
				case "/users/" + box + "/mailFolders/inbox":
					fmt.Fprint(w, `{"id":"in","totalItemCount":0,"unreadItemCount":0}`)
				default:
					t.Errorf("personal subscription should cover %s", r.URL.Path)
					http.NotFound(w, r)
				}
			})
			f.add(t, box)
			f.store(func(db *storage.DB) error {
				if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "personal", AccountID: f.id, Role: "inbox", RemoteID: "Inbox", ProviderRemoteID: "me", Selectable: true}}); err != nil {
					return err
				}
				return db.UpdateProviderFolderSyncState(ctx, "personal", outlookGraphBaseURL+"/me/mailFolders/me/messages/delta?$deltatoken=personal", 0, 0, true)
			})
			done := make(chan struct{})
			go func() { defer close(done); f.active() }()
			select {
			case <-done:
				t.Fatal("personal subscription suppressed the shared Inbox check")
			case <-next:
			case <-time.After(5 * time.Second):
				close(resume)
				t.Fatal("no second page")
			}
			func() {
				defer close(resume)
				f.store(func(db *storage.DB) error { return db.SetSharedMailboxEnabled(ctx, f.id, box, false) })
			}()
			<-done
			f.store(func(db *storage.DB) error {
				var cursor string
				if err := db.Read().QueryRow("SELECT sync_cursor FROM folders WHERE shared_mailbox=?", box).Scan(&cursor); err != nil {
					return err
				}
				if !strings.HasSuffix(cursor, "=first") {
					t.Errorf("applied a page after disabling the mailbox: %s", cursor)
				}
				return nil
			})
		})
	}
}

func TestOutlookSharedInboxReconnect(t *testing.T) {
	s := newOutlookRealtimeSetup(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o := s.orchestrator
	o.tokenProvider = &sharedWatchTokens{sharedGraphTokens{enabled: true}}
	const box = "help@example.com"
	if _, err := s.db.Write().Exec("UPDATE accounts SET provider_account_id='same-subject' WHERE id='acc'"); err != nil {
		t.Fatal(err)
	}
	if err := s.db.AddOutlookMailbox(ctx, "acc", "same-subject", box); err != nil {
		t.Fatal(err)
	}
	account, _, err := o.outlookSharedMailboxes(ctx, "acc")
	if err != nil {
		t.Fatal(err)
	}
	idle := newLifecycleIdleWatcher()
	o.idleWatcherFactory = func(_ *models.AccountConfig, _, _ string, _ func(), status func(imap.IdleWatcherStatus)) idleWatcher {
		idle.onStatus = status
		return idle
	}
	reads := make(chan struct{})
	complete := make(chan struct{})
	w := o.newOutlookSharedWatch(&models.AccountConfig{}, account, box, func(ctx context.Context) error {
		select {
		case reads <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-complete:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, func(imap.IdleWatcherStatus) {}).(*outlookSharedWatch)
	done := make(chan struct{})
	go func() { defer close(done); w.Run(ctx) }()
	wait := func() {
		t.Helper()
		select {
		case <-reads:
		case <-time.After(5 * time.Second):
			t.Fatal("missing delegated check")
		}
	}
	wait()
	// The IMAP reader delivers status callbacks serially. Wait for its
	// initial callback to return before simulating the next one here.
	<-idle.started
	for range 40 {
		w.notify()
	}
	complete <- struct{}{}
	wait()
	if len(w.wake) != 0 {
		t.Error("queued more than one follow-up during a read")
	}
	idle.onStatus(imap.IdleWatcherStatus{Healthy: true})
	if len(w.wake) != 0 {
		t.Error("a healthy IDLE refresh triggered an extra request")
	}
	idle.onStatus(imap.IdleWatcherStatus{ReasonCode: "connection_lost"})
	idle.onStatus(imap.IdleWatcherStatus{Healthy: true})
	complete <- struct{}{}
	wait()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not join the reader and interrupted Graph check")
	}
	select {
	case <-idle.stopped:
	default:
		t.Fatal("IMAP reader still running")
	}
}

// The single store fetches attachment metadata during an incremental
// read. A Retry-After on that request also belongs to this mailbox.
func TestOutlookSharedInboxAttachmentCooldown(t *testing.T) {
	f := newSharedInboxFixture(t, "single")
	const box = "team@example.com"
	hits := 0
	sharedInboxServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/" + box + "/mailFolders/in/messages/delta":
			hits++
			msg := routedOutlookMessage("sam", "m1", 0)
			msg["parentFolderId"] = "in"
			if err := json.NewEncoder(w).Encode(map[string]any{"value": []any{msg}, "@odata.deltaLink": outlookGraphBaseURL + r.URL.Path + "?$deltatoken=after"}); err != nil {
				t.Error(err)
			}
		case "/users/" + box + "/mailFolders/inbox":
			fmt.Fprint(w, `{"id":"in","totalItemCount":1,"unreadItemCount":1}`)
		case "/users/" + box + "/messages/m1/attachments":
			w.Header().Set("Retry-After", "180")
			http.Error(w, "unavailable", 503)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	f.add(t, box)
	f.active()
	f.active()
	if hits != 1 {
		t.Errorf("retried delegated delta during attachment cooldown, %d requests", hits)
	}
}

// A single-store worker starts its watches once after the initial sync.
// Without another settings save, a mailbox that is re-enabled later must
// resume watching. No IMAP connection may stay open in the meantime.
func TestOutlookSharedInboxWatchResumesAfterVerification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var allowed, healthy atomic.Bool
		var n atomic.Int32
		allowed.Store(true)
		idle := newLifecycleIdleWatcher()
		o := &SyncOrchestrator{}
		o.idleWatcherFactory = func(_ *models.AccountConfig, _, _ string, _ func(), status func(imap.IdleWatcherStatus)) idleWatcher {
			idle.onStatus = status
			return idle
		}
		w := o.newOutlookSharedWatch(&models.AccountConfig{}, outlookSharedAccount{}, "team@example.com",
			func(context.Context) error { n.Add(1); return nil },
			func(status imap.IdleWatcherStatus) { healthy.Store(status.Healthy) }).(*outlookSharedWatch)
		w.allowed = func(context.Context) bool { return allowed.Load() }
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go w.Run(ctx)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if !healthy.Load() || n.Load() != 1 {
			t.Fatal("first watch did not connect")
		}
		allowed.Store(false)
		time.Sleep(31 * time.Second)
		synctest.Wait()
		select {
		case <-idle.stopped:
		default:
			t.Fatal("IMAP connection remained open")
		}
		if healthy.Load() {
			t.Error("disabled watch still reports healthy")
		}
		allowed.Store(true)
		time.Sleep(31 * time.Second)
		synctest.Wait()
		if !healthy.Load() || n.Load() != 2 {
			t.Errorf("watch did not recover after renewed access: healthy=%v checks=%d", healthy.Load(), n.Load())
		}
	})
}
