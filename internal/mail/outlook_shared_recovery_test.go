package mail

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// Use the same mailbox and message IDs in the personal and shared stores.
// Only the failing mailbox should carry the warning after a partial poll.
func checkOutlookSharedWarning(t *testing.T, db *storage.DB, owner, stale string) {
	t.Helper()
	accounts, err := db.GetAccounts(t.Context(), owner)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("accounts for %s: %d %v", owner, len(accounts), err)
	}
	if accounts[0].EmailSyncError != "" {
		t.Errorf("shared failure became an account error for %s", owner)
	}
	var sidebar strings.Builder
	if err := views.SidebarAccountFolders(accounts[0], "", nil).Render(t.Context(), &sidebar); err != nil {
		t.Fatal(err)
	}
	html := sidebar.String()
	want := 0
	if stale != "" {
		want = 1
		if !strings.Contains(html, `data-shared-mailbox-stale="`+stale+`"`) || !strings.Contains(html, "Mail may be out of date") {
			t.Errorf("missing visible warning for %s in %s's sidebar", stale, owner)
		}
	}
	if strings.Count(html, "data-shared-mailbox-stale=") != want || strings.Contains(html, "private-fixture") {
		t.Errorf("unexpected shared status for %s, expected warning only on %q", owner, stale)
	}
}

func TestOutlookSharedPartialPollRecovery(t *testing.T) {
	const sales, help = "sales@example.com", "help@example.com"
	for _, problem := range []string{
		"child-404", "archive-403", "root-page-403", "child-page-404", "child-incomplete", "incomplete-list", "incomplete-folder", "missing-inbox", "listing-503",
		"inbox-delta-403", "inbox-delta-404", "inbox-check-503", "delta-page-403", "missing-detail", "denied-detail", "attachment-403", "bad-link", "missing-page", "empty-message",
		"conflicting-links", "no-cursor", "archive-delta-503", "inbox-revoked", "mailbox-revoked", "mailbox-404", "revoked-during-delta",
	} {
		t.Run(problem, func(t *testing.T) {
			ctx := t.Context()
			db := newLabelSyncTestDB(t)
			if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address)
				VALUES('acc','default','outlook','subject','alex@example.com')`); err != nil {
				t.Fatal(err)
			}
			if err := db.SetSetting(ctx, "default", "ui_settings", `{"shared_mailboxes_auto_identities":"true"}`); err != nil {
				t.Fatal(err)
			}
			for _, box := range []string{help, sales} {
				if err := db.AddOutlookMailbox(ctx, "acc", "subject", box); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.SetSetting(ctx, "default", "ui_settings", `{"shared_mailboxes_in_unified":"true"}`); err != nil {
				t.Fatal(err)
			}
			stage := 0
			hits := 0
			confirm := false
			// Each folder advances its own cursor. A failed page must be read again.
			cursors := map[string]string{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				root, path, _ := strings.Cut(r.URL.Path, "/mailFolders")
				failure := ""
				if root == "/users/"+help && (stage == 1 || stage == 2) {
					failure = problem
				}
				fail := func(status int) { hits++; http.Error(w, "private-fixture", status) }
				next := outlookGraphBaseURL + r.URL.Path + "?$skiptoken=second"
				page := r.URL.Query().Get("$skiptoken") != ""
				reply := func(v any) {
					if err := json.NewEncoder(w).Encode(v); err != nil {
						t.Error(err)
					}
				}
				if r.URL.Path == "/me/outlook/masterCategories" {
					fmt.Fprint(w, `{"value":[]}`)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/messages/m1/attachments") {
					if r.URL.Path != "/users/"+help+"/messages/m1/attachments" {
						t.Errorf("wrong attachment path %s", r.URL.Path)
					}
					fail(403)
					return
				}
				if strings.HasSuffix(r.URL.Path, "/messages/m1") {
					if problem == "missing-detail" {
						fail(404)
					} else {
						fail(403)
					}
					return
				}
				switch path {
				case "":
					switch failure {
					case "listing-503":
						fail(503)
						return
					case "mailbox-404":
						fail(404)
						return
					case "mailbox-revoked":
						fail(403)
						return
					case "incomplete-list":
						hits++
						fmt.Fprint(w, `{}`)
						return
					case "missing-inbox":
						hits++
						fmt.Fprint(w, `{"value":[]}`)
						return
					case "incomplete-folder":
						hits++
						fmt.Fprint(w, `{"value":[{"displayName":"no id"}]}`)
						return
					case "root-page-403":
						if page {
							fail(403)
						} else {
							reply(map[string]any{"value": []any{}, "@odata.nextLink": next})
						}
						return
					}
					unread := 1
					if failure == "inbox-delta-403" {
						// Discovery can run ahead of the locally stored messages.
						unread = 0
					}
					fmt.Fprintf(w, `{"value":[{"id":"in","displayName":"Inbox","totalItemCount":1,"unreadItemCount":%d},{"id":"a","displayName":"Archive","childFolderCount":1}]}`, unread)
				case "/a/childFolders":
					if failure == "child-incomplete" {
						hits++
						fmt.Fprint(w, `{}`)
						return
					}
					if failure == "child-404" {
						fail(404)
						return
					}
					if failure == "child-page-404" {
						if page {
							fail(404)
						} else {
							reply(map[string]any{"value": []any{}, "@odata.nextLink": next})
						}
						return
					}
					fmt.Fprint(w, `{"value":[{"id":"p","displayName":"Projects","parentFolderId":"a","totalItemCount":1}]}`)
				case "/inbox":
					if failure == "inbox-check-503" && confirm {
						confirm = false
						http.Error(w, "private-fixture", http.StatusServiceUnavailable)
						return
					}
					if failure == "inbox-revoked" || (failure == "revoked-during-delta" && confirm) {
						fail(403)
						return
					}
					fmt.Fprint(w, `{"id":"in","displayName":"Inbox"}`)
				case "/archive":
					if failure == "archive-403" {
						fail(403)
						return
					}
					fmt.Fprint(w, `{"id":"a","displayName":"Archive"}`)
				case "/in/messages/delta", "/a/messages/delta", "/p/messages/delta":
					if !page && r.URL.Query().Get("$deltatoken") != cursors[r.URL.Path] {
						t.Errorf("wrong checkpoint on %s, want %q", r.URL, cursors[r.URL.Path])
					}
					token := fmt.Sprint(stage + 1)
					link := outlookGraphBaseURL + r.URL.Path + "?$deltatoken=" + token
					var items = []any{}
					if path == "/in/messages/delta" {
						switch failure {
						case "inbox-delta-403", "inbox-check-503", "revoked-during-delta":
							confirm = true
							fail(403)
							return
						case "inbox-delta-404":
							fail(404)
							return
						case "delta-page-403":
							if page {
								fail(403)
							} else {
								reply(map[string]any{"value": items, "@odata.nextLink": next})
							}
							return
						case "missing-detail", "denied-detail":
							reply(map[string]any{"value": []any{map[string]string{"id": "m1"}}, "@odata.deltaLink": link})
							return
						case "bad-link":
							hits++
							reply(map[string]any{"value": items, "@odata.deltaLink": strings.Replace(link, help, sales, 1)})
							return
						case "missing-page":
							hits++
							reply(map[string]any{"@odata.deltaLink": link})
							return
						case "empty-message":
							hits++
							reply(map[string]any{"value": []any{map[string]string{}}, "@odata.deltaLink": link})
							return
						case "conflicting-links":
							hits++
							reply(map[string]any{"value": items, "@odata.deltaLink": link, "@odata.nextLink": outlookGraphBaseURL + "/me/mailFolders/in/messages/delta"})
							return
						case "no-cursor":
							hits++
							reply(map[string]any{"value": items, "@odata.deltaLink": outlookGraphBaseURL + r.URL.Path})
							return
						}
					}
					if path == "/a/messages/delta" && failure == "archive-delta-503" {
						fail(503)
						return
					}
					if path != "/a/messages/delta" {
						id := "m1"
						if path == "/p/messages/delta" {
							id = "project"
						}
						msg := routedOutlookMessage("alex", id, 0)
						if failure == "attachment-403" && path == "/in/messages/delta" {
							msg["hasAttachments"] = true
							reply(map[string]any{"value": []any{msg}, "@odata.deltaLink": link})
							return
						}
						msg["hasAttachments"] = false
						msg["subject"] = root
						items = append(items, msg)
					}
					cursors[r.URL.Path] = token
					reply(map[string]any{"value": items, "@odata.deltaLink": link})
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			old := outlookGraphBaseURL
			outlookGraphBaseURL = server.URL
			defer func() { outlookGraphBaseURL = old }()
			o := NewSyncOrchestrator(db, nil, nil, &sharedGraphTokens{enabled: true})
			revoked := problem == "inbox-revoked" || problem == "mailbox-revoked" || problem == "mailbox-404" || problem == "revoked-during-delta"
			var identity string
			for stage = 0; stage <= 3; stage++ {
				advanceSharedPoll(t, db)
				events := o.Events().SubscribeFor(SubscribeOptions{All: true})
				if err := o.syncOutlookGraphAccount(ctx, "acc", true); err != nil {
					t.Fatal(err)
				}
				changed := false
				for _, e := range events.Take() {
					if e.Type == EventAccountSyncStatus && e.AccountID == "acc" && e.Payload["folders_changed"] == true {
						changed = true
					}
					if strings.Contains(fmt.Sprint(e), "private-fixture") || (e.Type == EventAccountSyncStatus && e.Payload["status"] == "error") {
						t.Error("shared failure leaked to account event")
					}
				}
				events.Close()
				if (stage == 1 || (stage == 3 && !revoked)) && !changed {
					t.Error("no sidebar refresh on mailbox status change")
				}
				if stage == 1 && hits == 0 {
					t.Fatal("failure was not exercised")
				}
				off := revoked && stage > 0
				want := 3
				if off {
					want = 2
				}
				page, err := db.GetEmailsRangeForUser(ctx, "default", "inbox", 0, 10)
				if err != nil || len(page.Emails) != want || page.TotalCount != want {
					t.Fatalf("poll %d: inbox rows %d/%d want %d: %v", stage, len(page.Emails), page.TotalCount, want, err)
				}
				counts, err := db.GetAllFolderUnreadCounts(ctx, "default")
				if err != nil || counts["inbox"] != want {
					t.Errorf("poll %d: unread %v want %d: %v", stage, counts, want, err)
				}
				ids, err := db.ListAccountIdentities(ctx, "default", "acc")
				if err != nil {
					t.Fatal(err)
				}
				active := false
				for _, id := range ids {
					if id.Email == help && id.Usable() {
						active = true
						if stage == 0 {
							identity = id.ID
						}
						if id.ID != identity {
							t.Fatal("sender was recreated")
						}
					}
				}
				if active == off {
					t.Errorf("poll %d: active sender %t", stage, active)
				}
				sender, err := db.OutlookSenderMailbox(ctx, "acc", help)
				if (off && err == nil) || (!off && (err != nil || sender != help)) {
					t.Fatalf("poll %d: unexpected sender %q, err=%v", stage, sender, err)
				}
				stale := ""
				if !off && (stage == 1 || stage == 2) {
					stale = help
				}
				checkOutlookSharedWarning(t, db, "default", stale)
				for _, root := range []string{"/me", "/users/" + sales} {
					if cursors[root+"/mailFolders/in/messages/delta"] != fmt.Sprint(stage+1) {
						t.Errorf("healthy mailbox %s missed poll %d", root, stage)
					}
				}
				if off {
					continue
				}
				for _, id := range []string{"p", "in", "a"} {
					var cursor string
					var unread int
					err := db.Read().QueryRow(`SELECT f.sync_cursor, f.unread_count FROM folders f WHERE f.provider_remote_id=? AND f.discovery_state='active' AND f.selectable=1
					 AND (f.shared_role='archive' OR EXISTS(SELECT 1 FROM message_folder_state s WHERE s.folder_id=f.id AND s.is_deleted=0))`, help+":"+id).Scan(&cursor, &unread)
					if id == "in" && unread != 1 {
						t.Errorf("poll %d: Inbox unread=%d, want last successful count", stage, unread)
					}
					path := "/users/" + help + "/mailFolders/" + id + "/messages/delta"
					if err != nil || cursor != server.URL+path+"?$deltatoken="+cursors[path] {
						t.Fatalf("poll %d: lost folder, message or cursor for %s: %q %v", stage, id, cursor, err)
					}
					if stage == 3 && cursors[path] != "4" {
						t.Errorf("poll did not recover %s", id)
					}
				}
			}
			if !revoked && hits != 2 {
				t.Errorf("failure count %d want 2", hits)
			}
		})
	}
}

// A broken initial listing has no local folder to carry a warning. A
// malformed first delta must not leave a page cursor behind. The next
// complete poll imports both pages, using the original sender throughout.
func TestOutlookSharedFirstSyncRecovery(t *testing.T) {
	ctx := t.Context()
	db := newLabelSyncTestDB(t)
	const box = "team@example.com"
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address)
        VALUES('acc','default','outlook','subject','alex@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := db.AddOutlookMailbox(ctx, "acc", "subject", box); err != nil {
		t.Fatal(err)
	}
	const root = "/users/" + box + "/mailFolders"
	stage := 0
	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case root:
			if stage == 0 {
				http.Error(w, "private-fixture", 503)
				return
			}
			fmt.Fprint(w, `{"value":[{"id":"f","displayName":"Inbox","totalItemCount":2,"unreadItemCount":2}]}`)
		case root + "/inbox":
			fmt.Fprint(w, `{"id":"f","displayName":"Inbox"}`)
		case root + "/f/messages/delta":
			second := r.URL.Query().Get("$skiptoken") == "second"
			if stage == 1 && second {
				t.Error("followed a malformed delta continuation")
				http.Error(w, "private-fixture", 503)
				return
			}
			if stage == 2 && (pages == 1) != second {
				t.Errorf("wrong page on retry: %s", r.URL)
			}
			if stage == 2 {
				pages++
			}
			link := outlookGraphBaseURL + r.URL.Path
			item := routedOutlookMessage("alex", "first", 0)
			item["internetMessageId"] = "<first@example.com>"
			page := map[string]any{"value": []any{item}, "@odata.nextLink": link + "?$skiptoken=second"}
			if stage == 1 {
				page["@odata.nextLink"] = link + "?$skiptoken=second&$deltatoken=invalid"
			} else if second {
				item["id"] = "second"
				item["internetMessageId"] = "<second@example.com>"
				delete(page, "@odata.nextLink")
				page["@odata.deltaLink"] = link + "?%24deltaToken=done"
			}
			if err := json.NewEncoder(w).Encode(page); err != nil {
				t.Error(err)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	before := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = before }()
	o := NewSyncOrchestrator(db, nil, nil, &sharedGraphTokens{enabled: true})
	for stage = 0; stage <= 2; stage++ {
		advanceSharedPoll(t, db)
		o.syncOutlookShared(ctx, "acc", "fixture")
		boxes, err := db.ListSharedMailboxes(ctx, "acc")
		if err != nil || len(boxes) != 1 || !boxes[0].Enabled || boxes[0].State != storage.SharedMailboxActive {
			t.Fatalf("poll %d: lost the mailbox: %v", stage, err)
		}
		state, err := db.GetLabelSyncState(ctx, "acc", "outlook-shared", box)
		if err != nil || (state.LastError != "") != (stage != 2) || strings.Contains(state.LastError, "private-fixture") {
			t.Errorf("poll %d: missing or unsafe mailbox status: %v", stage, err)
		}
		var rows, folders int
		var cursor string
		if err := db.Read().QueryRow(`SELECT COUNT(*), COALESCE(MAX(sync_cursor),'') FROM folders WHERE shared_mailbox=?`, box).Scan(&folders, &cursor); err != nil {
			t.Fatal(err)
		}
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM messages WHERE graph_mailbox=?`, box).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if stage == 0 && folders != 0 {
			t.Fatal("failed discovery created folders")
		}
		if stage < 2 && (cursor != "" || rows != 0) {
			t.Fatalf("invalid baseline committed %d messages and cursor %q", rows, cursor)
		}
		if stage == 2 && (pages != 2 || rows != 2 || cursor != server.URL+root+"/f/messages/delta?%24deltaToken=done") {
			t.Fatalf("recovery: pages=%d messages=%d cursor=%q", pages, rows, cursor)
		}
		if stage == 1 {
			checkOutlookSharedWarning(t, db, "default", box)
		} else if stage == 2 {
			checkOutlookSharedWarning(t, db, "default", "")
		}
	}
}

// Managed Graph requests can return a cached account error without any
// HTTP call. A previous 403 must never stand in for a live mailbox probe.
func TestUserOutlookSharedCachedDenial(t *testing.T) {
	ctx := t.Context()
	f := newUserOutlookFixture(t)
	account := f.ids["alice"]
	expiry := time.Now().Add(time.Hour)
	if err := f.credentials.UpsertForUser(ctx, "alice", account, "microsoft", "same-subject", "alice-access", "alice-refresh", "Bearer", &expiry, sharedOutlookTestScopes()); err != nil {
		t.Fatal(err)
	}
	const box = "sales@example.com"
	f.local(t, "alice", func(db *storage.DB) error { return db.AddOutlookMailbox(ctx, account, "same-subject", box) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/me/mailFolders/inbox-id/messages/delta":
			w.Header().Set("Retry-After", "300")
			http.Error(w, "personal request deferred", http.StatusForbidden)
		case strings.HasPrefix(r.URL.Path, "/users/"):
			t.Error("called shared mailbox during account cooldown")
			http.NotFound(w, r)
		default:
			f.api.ServeHTTP(w, r)
		}
	}))
	defer server.Close()
	before := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = before }()
	f.api.base = server.URL
	if err := f.worker.Sync(ctx, "alice", account); err == nil {
		t.Fatal("missing personal error")
	}
	f.local(t, "alice", func(db *storage.DB) error {
		sender, err := db.OutlookSenderMailbox(ctx, account, box)
		if err != nil || sender != box {
			t.Errorf("cached personal denial revoked a shared sender: %q, %v", sender, err)
		}
		return nil
	})
}

func advanceSharedPoll(t *testing.T, db *storage.DB) {
	t.Helper()
	if _, err := db.Write().Exec("DELETE FROM label_sync_state WHERE provider_type='outlook-poll'"); err != nil {
		t.Fatal(err)
	}
}

func TestOutlookSharedImportAndRecheck(t *testing.T) {
	ctx := t.Context()
	db := newLabelSyncTestDB(t)
	const box = "sales@example.com"
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address)
 VALUES('acc','default','outlook','subject','alex@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := db.PresetSharedMailboxes(ctx, "acc", map[string]bool{box: true, "off@example.com": false}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.OutlookSenderMailbox(ctx, "acc", box); err == nil {
		t.Fatal("unverified import can send")
	}
	var calls int
	denied := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if !strings.HasPrefix(r.URL.Path, "/users/"+box+"/") {
			t.Errorf("foreign request %s", r.URL.Path)
		}
		if denied {
			http.Error(w, "denied", 403)
			return
		}
		switch strings.TrimPrefix(r.URL.Path, "/users/"+box) {
		case "/mailFolders/inbox":
			fmt.Fprint(w, `{"id":"f","displayName":"Inbox"}`)
		case "/mailFolders":
			fmt.Fprint(w, `{"value":[{"id":"f","displayName":"Inbox"}]}`)
		case "/mailFolders/f/messages/delta":
			fmt.Fprintf(w, `{"value":[],"@odata.deltaLink":"%s%s?$deltatoken=end"}`, outlookGraphBaseURL, r.URL.Path)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	before := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = before }()
	o := NewSyncOrchestrator(db, nil, nil, &sharedGraphTokens{enabled: true})
	poll := func() { o.syncOutlookShared(ctx, "acc", "fixture") }
	poll()
	if sender, err := db.OutlookSenderMailbox(ctx, "acc", box); err != nil || sender != box {
		t.Errorf("import not verified: %v", err)
	}
	if err := db.AddOutlookMailbox(ctx, "acc", "subject", box); err != nil {
		t.Fatal(err)
	}
	if ids, err := db.ListAccountIdentitiesInternal(ctx, "acc"); err != nil || len(ids) != 0 {
		t.Errorf("created sender despite disabled setting: %v", err)
	}
	poll()
	n := calls
	poll()
	if calls != n {
		t.Error("personal wake polled shared box twice")
	}
	denied = true
	advanceSharedPoll(t, db)
	poll()
	if _, err := db.OutlookSenderMailbox(ctx, "acc", box); err == nil {
		t.Error("denied mailbox can send")
	}
	denied = false
	advanceSharedPoll(t, db)
	poll()
	if sender, err := db.OutlookSenderMailbox(ctx, "acc", box); err != nil || sender != box {
		t.Errorf("temporary denial required re-adding mailbox: %v", err)
	}
}

// A subfolder the user can't open doesn't keep a new shared mailbox from
// being confirmed once its Inbox checks out. Its warning stays, since not
// every folder could be read.
func TestOutlookSharedImportWithAPrivateFolder(t *testing.T) {
	ctx := t.Context()
	db := newLabelSyncTestDB(t)
	const box = "sales@example.com"
	if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address)
 VALUES('acc','default','outlook','subject','alex@example.com')`); err != nil {
		t.Fatal(err)
	}
	if err := db.PresetSharedMailboxes(ctx, "acc", map[string]bool{box: true}); err != nil {
		t.Fatal(err)
	}
	inboxDenied := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.TrimPrefix(r.URL.Path, "/users/"+box) {
		case "/mailFolders/inbox":
			if inboxDenied {
				http.Error(w, "denied", 403)
				return
			}
			fmt.Fprint(w, `{"id":"f","displayName":"Inbox"}`)
		case "/mailFolders":
			fmt.Fprint(w, `{"value":[{"id":"f","displayName":"Inbox"},{"id":"p","displayName":"Private","childFolderCount":1}]}`)
		case "/mailFolders/p/childFolders":
			http.Error(w, "denied", 403)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	before := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = before }()
	o := NewSyncOrchestrator(db, nil, nil, &sharedGraphTokens{enabled: true})

	inboxDenied = true
	o.syncOutlookShared(ctx, "acc", "fixture")
	if _, err := db.OutlookSenderMailbox(ctx, "acc", box); err == nil {
		t.Fatal("mailbox with a denied Inbox confirmed")
	}
	inboxDenied = false
	advanceSharedPoll(t, db)
	o.syncOutlookShared(ctx, "acc", "fixture")
	if sender, err := db.OutlookSenderMailbox(ctx, "acc", box); err != nil || sender != box {
		t.Fatalf("mailbox not confirmed: %q, %v", sender, err)
	}
}
