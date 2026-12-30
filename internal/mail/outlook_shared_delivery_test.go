package mail

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// All three Inboxes receive a new message on each of the two failed polls.
// Their raw Graph IDs and Internet Message-IDs deliberately overlap.
func TestOutlookSharedDeliveryDuringDiscoveryFailure(t *testing.T) {
	for _, mode := range []string{"single", "managed"} {
		for _, problem := range []string{"archive-403", "child-404", "child-page-403"} {
			t.Run(mode+"/"+problem, func(t *testing.T) {
				testOutlookSharedDelivery(t, mode, problem)
			})
		}
	}
}

func testOutlookSharedDelivery(t *testing.T, mode, problem string) {
	ctx := t.Context()
	const help, sales = "help@example.com", "sales@example.com"
	owner, account := "default", "acc"
	var withStore func(func(*storage.DB) error)
	var poll func() error
	if mode == "managed" {
		f := newUserOutlookFixture(t)
		owner, account = "alice", f.ids["alice"]
		expiry := time.Now().Add(time.Hour)
		if err := f.credentials.UpsertForUser(ctx, owner, account, "microsoft", "same-subject", "alice-access", "alice-refresh", "Bearer", &expiry, sharedOutlookTestScopes()); err != nil {
			t.Fatal(err)
		}
		withStore = func(fn func(*storage.DB) error) { f.local(t, owner, fn) }
		poll = func() error { return f.worker.Sync(ctx, owner, account) }
	} else {
		db := newLabelSyncTestDB(t)
		if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address)
            VALUES('acc','default','outlook','same-subject','alex@example.com')`); err != nil {
			t.Fatal(err)
		}
		o := NewSyncOrchestrator(db, nil, nil, &sharedGraphTokens{enabled: true})
		withStore = func(fn func(*storage.DB) error) {
			if err := fn(db); err != nil {
				t.Fatal(err)
			}
		}
		poll = func() error { return o.syncOutlookGraphAccount(ctx, account, true) }
	}
	withStore(func(db *storage.DB) error {
		for _, box := range []string{help, sales} {
			if err := db.AddOutlookMailbox(ctx, account, "same-subject", box); err != nil {
				return err
			}
		}
		return nil
	})
	stage, faults, verified := 0, 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if mode == "managed" && r.Header.Get("Authorization") != "Bearer alice-access" {
			t.Error("wrong Graph owner")
		}
		switch r.URL.Path {
		case "/me/outlook/masterCategories", "/users/" + help + "/outlook/masterCategories", "/users/" + sales + "/outlook/masterCategories":
			fmt.Fprint(w, `{"value":[]}`)
			return
		case "/$batch":
			fmt.Fprint(w, `{"responses":[]}`)
			return
		}
		root, path, _ := strings.Cut(r.URL.Path, "/mailFolders")
		if root != "/me" && root != "/users/"+help && root != "/users/"+sales {
			t.Errorf("unknown mailbox: %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		partial := root == "/users/"+help && (stage == 1 || stage == 2)
		n := min(stage+1, 3)
		reply := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Error(err)
			}
		}
		switch path {
		case "":
			if partial && problem == "child-page-403" {
				fmt.Fprint(w, `{"value":[{"id":"in","displayName":"Inbox"},{"id":"a","displayName":"Archive","childFolderCount":1}]}`)
				return
			}
			fmt.Fprintf(w, `{"value":[{"id":"in","displayName":"Inbox","totalItemCount":%d,"unreadItemCount":%d},{"id":"a","displayName":"Archive","childFolderCount":1}]}`, n, n)
		case "/a/childFolders":
			switch {
			case partial && problem == "child-404":
				faults++
				http.Error(w, "gone", 404)
			case partial && problem == "child-page-403":
				if r.URL.Query().Get("$skiptoken") != "" {
					faults++
					http.Error(w, "denied", 403)
				} else {
					reply(map[string]any{"value": []any{}, "@odata.nextLink": outlookGraphBaseURL + r.URL.Path + "?$skiptoken=second"})
				}
			case partial:
				// The incomplete result would hide Projects if reconciled.
				fmt.Fprint(w, `{"value":[]}`)
			default:
				fmt.Fprint(w, `{"value":[{"id":"p","parentFolderId":"a","displayName":"Projects","totalItemCount":1}]}`)
			}
		case "/archive":
			if partial && problem == "archive-403" {
				faults++
				http.Error(w, "denied", 403)
				return
			}
			fmt.Fprint(w, `{"id":"a","displayName":"Archive"}`)
		case "/inbox":
			if partial && faults == stage {
				verified = stage
			}
			// Exercise counts available only in the probe or only in the listing.
			if partial && problem == "child-page-403" {
				fmt.Fprintf(w, `{"id":"in","displayName":"Inbox","totalItemCount":%d,"unreadItemCount":%d}`, n, n)
				return
			}
			fmt.Fprint(w, `{"id":"in","displayName":"Inbox"}`)
		case "/in/messages/delta", "/a/messages/delta", "/p/messages/delta":
			if partial && (path != "/in/messages/delta" || verified != stage) {
				t.Errorf("poll %d: unexpected delta without a fresh Inbox check: %s", stage, r.URL.Path)
			}
			prior := stage
			if root == "/users/"+help && stage == 3 && path != "/in/messages/delta" {
				prior = 1
			}
			want := ""
			if prior > 0 {
				want = strconv.Itoa(prior)
			}
			got := r.URL.Query().Get("$deltatoken")
			if got != want {
				t.Errorf("poll %d %s: token=%q want %q", stage, r.URL.Path, got, want)
			}
			// Model a real delta. A late retry would also receive the backlog.
			last, _ := strconv.Atoi(got)
			var ids []string
			if path == "/in/messages/delta" {
				for i := last + 1; i <= n; i++ {
					ids = append(ids, "m"+strconv.Itoa(i))
				}
			} else if path == "/p/messages/delta" && last == 0 {
				ids = append(ids, "project")
			}
			items := []any{}
			for _, id := range ids {
				msg := routedOutlookMessage("alex", id, 0)
				msg["parentFolderId"] = strings.Split(path, "/")[1]
				msg["hasAttachments"] = false
				msg["conversationId"] = id
				msg["subject"] = root + "/" + id
				items = append(items, msg)
			}
			reply(map[string]any{"value": items, "@odata.deltaLink": outlookGraphBaseURL + r.URL.Path + "?$deltatoken=" + strconv.Itoa(stage+1)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	before := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = before }()
	for stage = 0; stage <= 3; stage++ {
		withStore(func(db *storage.DB) error { advanceSharedPoll(t, db); return nil })
		if err := poll(); err != nil {
			t.Fatal(err)
		}
		withStore(func(db *storage.DB) error {
			n := min(stage+1, 3)
			stale := ""
			if stage == 1 || stage == 2 {
				stale = help
			}
			checkOutlookSharedWarning(t, db, owner, stale)
			if sender, err := db.OutlookSenderMailbox(ctx, account, help); err != nil || sender != help {
				t.Errorf("poll %d: shared sender unavailable: %q, %v", stage, sender, err)
			}
			check := func(folder string, boxes ...string) {
				t.Helper()
				counts, err := db.GetAllFolderUnreadCounts(ctx, owner)
				if err != nil {
					t.Fatal(err)
				}
				page, err := db.GetEmailsRangeForUser(ctx, owner, folder, 0, 20)
				if err != nil {
					t.Fatal(err)
				}
				want := len(boxes) * n
				if len(page.Emails) != want || page.TotalCount != want || counts[folder] != want {
					t.Errorf("poll %d %s: rows=%d total=%d unread=%d want %d", stage, folder, len(page.Emails), page.TotalCount, counts[folder], want)
				}
				expected := map[string]string{}
				for _, box := range boxes {
					for i := 1; i <= n; i++ {
						expected[providers.GraphRoot(box)+"/m"+strconv.Itoa(i)] = storage.FolderIDForIdentity(account, "outlook", providers.GraphID(box, "in"))
					}
				}
				for _, email := range page.Emails {
					if expected[email.Subject] != email.FolderID {
						t.Errorf("duplicate or misrouted message %q in %q", email.Subject, email.FolderID)
					}
					delete(expected, email.Subject)
				}
				if len(expected) != 0 {
					t.Errorf("poll %d: missing %v", stage, expected)
				}
			}
			for _, box := range []string{"", help, sales} {
				check(storage.FolderIDForIdentity(account, "outlook", providers.GraphID(box, "in")), box)
			}
			if err := db.SetSetting(ctx, owner, "ui_settings", `{"shared_mailboxes_in_unified":"false"}`); err != nil {
				return err
			}
			check("inbox", "")
			if err := db.SetSetting(ctx, owner, "ui_settings", `{"shared_mailboxes_in_unified":"true"}`); err != nil {
				return err
			}
			check("inbox", "", help, sales)
			for _, id := range []string{"in", "a", "p"} {
				var name, remote, cursor string
				var copies int
				if err := db.Read().QueryRow(`SELECT f.name,f.remote_id,f.sync_cursor,(SELECT COUNT(*) FROM message_folder_state s WHERE s.folder_id=f.id AND s.is_deleted=0)
                    FROM folders f WHERE f.account_id=? AND f.shared_mailbox=? AND f.provider_remote_id=? AND f.selectable=1 AND f.discovery_state='active'`,
					account, help, providers.GraphID(help, id)).Scan(&name, &remote, &cursor, &copies); err != nil {
					return err
				}
				if id == "p" && (name != "Projects" || remote != help+"/Archive/Projects") {
					t.Errorf("poll %d: shared child name=%q remote=%q", stage, name, remote)
				}
				token := stage + 1
				if stale != "" && id != "in" {
					token = 1
				}
				want := server.URL + "/users/" + help + "/mailFolders/" + id + "/messages/delta?$deltatoken=" + strconv.Itoa(token)
				if cursor != want || copies != map[string]int{"in": n, "p": 1, "a": 0}[id] {
					t.Errorf("poll %d %s: cursor=%q copies=%d", stage, id, cursor, copies)
				}
			}
			return nil
		})
	}
	if faults != 2 || verified != 2 {
		t.Errorf("faults=%d last verified poll=%d", faults, verified)
	}
}

// An optional lookup failure is never authority to read a different folder.
// Inject changes while discovery is in flight as well as before the poll.
func TestOutlookSharedPartialDiscoveryGuards(t *testing.T) {
	const box = "team@example.com"
	const root = "/users/" + box + "/mailFolders"
	for _, problem := range []string{
		"revoked-403", "revoked-404", "probe-503", "wrong-id", "hidden", "unlisted", "no-id",
		"first-poll", "ambiguous", "foreign-folder", "foreign-cursor", "missing-grant", "disabled",
		"grant-lost", "disabled-during-probe", "subject-changed", "owner-changed",
		"throttled", "retry-after", "retry-after-404", "retry-after-delta", "service-pause",
		"root-page", "malformed-list", "conflicting-list",
	} {
		t.Run(problem, func(t *testing.T) {
			ctx := t.Context()
			db := newLabelSyncTestDB(t)
			if _, err := db.Write().Exec(`INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address)
                VALUES('acc','default','outlook','subject','alex@example.com')`); err != nil {
				t.Fatal(err)
			}
			if err := db.AddOutlookMailbox(ctx, "acc", "subject", box); err != nil {
				t.Fatal(err)
			}
			tokens := &sharedGraphTokens{enabled: problem != "missing-grant"}
			o := NewSyncOrchestrator(db, nil, nil, tokens)
			if problem == "disabled" {
				if err := db.SetSharedMailboxEnabled(ctx, "acc", box, false); err != nil {
					t.Fatal(err)
				}
			}
			if problem == "disabled-during-probe" {
				if err := db.AddOutlookMailbox(ctx, "acc", "subject", "z@example.com"); err != nil {
					t.Fatal(err)
				}
			}
			siblingChecked := false
			requests, fault, probes := 0, false, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				switch r.URL.Path {
				case "/users/z@example.com/mailFolders":
					siblingChecked = true
					http.Error(w, "unavailable", 503)
				case root:
					switch problem {
					case "root-page":
						if r.URL.Query().Get("$skiptoken") != "" {
							http.Error(w, "page denied", 403)
							return
						}
						fmt.Fprintf(w, `{"value":[{"id":"in","displayName":"Inbox"}],"@odata.nextLink":"%s%s?$skiptoken=second"}`, outlookGraphBaseURL, root)
						return
					case "conflicting-list":
						fmt.Fprint(w, `{"value":[{"id":"in","displayName":"Inbox","isHidden":true},{"id":"in","displayName":"Other"}]}`)
						return
					case "malformed-list":
						fmt.Fprint(w, `{"value":[{"id":"in","displayName":"Inbox"},{}]}`)
						return
					case "unlisted":
						fmt.Fprint(w, `{"value":[{"id":"a","displayName":"Archive"}]}`)
						return
					}
					fmt.Fprint(w, `{"value":[{"id":"in","displayName":"Inbox"},{"id":"a","displayName":"Archive"}]}`)
				case root + "/archive":
					fault = true
					switch problem {
					case "throttled":
						http.Error(w, "back off", 429)
						return
					case "retry-after-404":
						w.Header().Set("Retry-After", "300")
						http.Error(w, "deferred", 404)
						return
					case "retry-after":
						w.Header().Set("Retry-After", "300")
					case "service-pause":
						w.Header().Set("Retry-After", "300")
						http.Error(w, "maintenance", 503)
						return
					case "grant-lost":
						tokens.enabled = false
					}
					http.Error(w, "forbidden", 403)
				case root + "/in/messages/delta":
					if problem != "retry-after-delta" || probes != 1 {
						t.Errorf("unsafe delta request %s", r.URL)
					}
					w.Header().Set("Retry-After", "300")
					http.Error(w, "deferred", 403)
				case root + "/inbox":
					if fault {
						probes++
						switch problem {
						case "revoked-403":
							http.Error(w, "forbidden", 403)
							return
						case "revoked-404":
							http.Error(w, "gone", 404)
							return
						case "probe-503":
							http.Error(w, "unavailable", 503)
							return
						case "wrong-id":
							fmt.Fprint(w, `{"id":"a","displayName":"Inbox"}`)
							return
						case "hidden":
							fmt.Fprint(w, `{"id":"in","isHidden":true}`)
							return
						case "no-id":
							fmt.Fprint(w, `{"displayName":"Inbox"}`)
							return
						case "disabled-during-probe":
							if err := db.SetSharedMailboxEnabled(ctx, "acc", box, false); err != nil {
								t.Error(err)
							}
						case "subject-changed":
							if _, err := db.Write().Exec(`UPDATE accounts SET provider_account_id='another' WHERE id='acc'`); err != nil {
								t.Error(err)
							}
						case "owner-changed":
							if _, err := db.Write().Exec(`UPDATE accounts SET user_id=NULL WHERE id='acc'`); err != nil {
								t.Error(err)
							}
						}
					}
					fmt.Fprint(w, `{"id":"in","displayName":"Inbox"}`)
				default:
					if !strings.HasPrefix(r.URL.Path, root+"/") || strings.Contains(r.URL.Path, "/messages") {
						t.Errorf("unsafe request %s", r.URL.Path)
					}
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			before := outlookGraphBaseURL
			outlookGraphBaseURL = server.URL
			defer func() { outlookGraphBaseURL = before }()
			remote := providers.GraphID(box, "in")
			id := storage.FolderIDForIdentity("acc", "outlook", remote)
			cursor := server.URL + root + "/in/messages/delta?$deltatoken=previous"
			if problem == "foreign-cursor" {
				cursor = strings.Replace(cursor, box, "other@example.com", 1)
			}
			if problem != "first-poll" {
				if problem == "foreign-folder" {
					remote = "other@example.com:in"
				}
				folder := storage.UpsertFolderInput{ID: id, AccountID: "acc", Name: "Inbox", RemoteID: box + "/Inbox", ProviderRemoteID: remote, SharedMailbox: box, SharedRole: "inbox", Role: "custom", Selectable: true}
				folders := []storage.UpsertFolderInput{folder}
				if problem == "ambiguous" {
					folder.ID, folder.ProviderRemoteID, folder.RemoteID = "extra", box+":extra", box+"/Other"
					folders = append(folders, folder)
				}
				if err := db.UpsertFolders(ctx, folders); err != nil {
					t.Fatal(err)
				}
				if err := db.UpdateProviderFolderSyncState(ctx, id, cursor, 1, 1, true); err != nil {
					t.Fatal(err)
				}
			}
			o.syncOutlookShared(ctx, "acc", "fixture")
			boxes, err := db.ListSharedMailboxes(ctx, "acc")
			if problem == "disabled-during-probe" && !siblingChecked {
				t.Error("disabling a mailbox blocked its sibling")
			}
			if err != nil || len(boxes) == 0 || boxes[0].Email != box {
				t.Fatalf("mailboxes: %v", err)
			}
			revoked := strings.HasPrefix(problem, "revoked-")
			if (boxes[0].State == storage.SharedMailboxRemoved) != revoked {
				t.Errorf("mailbox state=%s, want revoked=%t", boxes[0].State, revoked)
			}
			if revoked {
				if _, err := db.OutlookSenderMailbox(ctx, "acc", box); err == nil {
					t.Error("sender survived confirmed revocation")
				}
			}
			switch problem {
			case "disabled", "missing-grant":
				if requests != 0 {
					t.Errorf("unexpected requests: %d", requests)
				}
			case "throttled", "retry-after", "retry-after-404", "service-pause", "grant-lost", "root-page", "malformed-list", "conflicting-list":
				if probes != 0 {
					t.Error("unexpected Inbox probe")
				}
			case "first-poll", "ambiguous", "foreign-folder", "foreign-cursor":
				// These can be rejected locally before even checking the Inbox.
			default:
				if probes != 1 {
					t.Errorf("expected a fresh Inbox check after the fault, got %d", probes)
				}
			}
			if strings.HasPrefix(problem, "retry-after") || problem == "throttled" || problem == "service-pause" {
				if !boxes[0].RetryAt.After(time.Now()) {
					t.Error("missing mailbox cooldown")
				}
				previous := requests
				o.syncOutlookShared(ctx, "acc", "fixture")
				if requests != previous {
					t.Error("retried the mailbox during its cooldown")
				}
			}
			var saved string
			if err := db.Read().QueryRow(`SELECT COALESCE(MAX(sync_cursor),'') FROM folders WHERE id=?`, id).Scan(&saved); err != nil {
				t.Fatal(err)
			}
			if problem == "first-poll" {
				cursor = ""
			}
			if saved != cursor {
				t.Errorf("checkpoint changed to %q", saved)
			}
		})
	}
}
