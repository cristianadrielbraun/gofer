package mail

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type sharedGraphTokens struct {
	labelSyncTestTokens
	enabled bool
}

func (s *sharedGraphTokens) MicrosoftSharedEnabled(context.Context, string) bool { return s.enabled }

// Graph IDs, conversation IDs and even the RFC Message-ID can coincide across
// mailboxes. The three copies must still have independent state and actions.
func TestOutlookSharedUnifiedInbox(t *testing.T) {
	ctx := t.Context()
	db := newLabelSyncTestDB(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id,user_id,provider,email_address) VALUES ('acc','default','outlook','alex@example.com')`); err != nil {
		t.Fatal(err)
	}
	const sales, help = "sales@example.com", "help@example.com"
	if _, _, err := db.ApplySharedMailboxDiscovery(ctx, "acc", []string{sales, help}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A malformed stored address must not become a Graph path or
	// prevent the valid mailboxes from syncing.
	if _, err := db.SyncSharedMailboxes(ctx, "acc", []string{"../me@example.com"}, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	hits := map[string]int{}
	details := 0
	revoked, incremental, deniedDelta, hidden, removed := false, false, false, false, false
	confirmLoss := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		box := "personal"
		prefix := "/me"
		for _, address := range []string{sales, help} {
			if strings.HasPrefix(path, "/users/"+address+"/") {
				box = address
				prefix = "/users/" + address
			}
		}
		hits[box]++
		if revoked && box == help {
			http.Error(w, "access revoked", 403)
			return
		}
		folder := map[string]any{"id": "f", "displayName": "Inbox", "totalItemCount": 1, "unreadItemCount": 1, "isHidden": hidden && box == help}
		if box == sales && incremental {
			folder["unreadItemCount"] = 0
		}
		if box == sales && removed {
			folder["totalItemCount"] = 0
		}
		switch strings.TrimPrefix(path, prefix) {
		case "/outlook/masterCategories":
			preset := map[string]string{"personal": "preset0", sales: "preset4", help: "preset7"}[box]
			fmt.Fprintf(w, `{"value":[{"displayName":"Travel","color":"%s"}]}`, preset)
		case "/mailFolders":
			json.NewEncoder(w).Encode(map[string]any{"value": []any{folder}})
		case "/mailFolders/inbox":
			if box == help && confirmLoss {
				http.Error(w, "Inbox permission withdrawn", 403)
				return
			}
			json.NewEncoder(w).Encode(folder)
		case "/messages/m":
			if box != sales || !incremental {
				t.Errorf("retrieved sparse update from the wrong mailbox: %s", path)
			}
			details++
			fmt.Fprint(w, `{"id":"m","internetMessageId":"<same@example.com>","conversationId":"c","subject":"sales@example.com","isRead":true,"flag":{"flagStatus":"flagged"},"receivedDateTime":"2026-03-02T12:00:00Z","from":{"emailAddress":{"address":"sender@example.com"}}}`)
		case "/mailFolders/f/messages/delta":
			if deniedDelta && box == help {
				confirmLoss = true
				http.Error(w, "forbidden", 403)
				return
			}
			if removed && box == sales {
				json.NewEncoder(w).Encode(map[string]any{"value": []any{map[string]any{"id": "m", "@removed": map[string]string{"reason": "deleted"}}}, "@odata.deltaLink": outlookGraphBaseURL + path + "?$deltatoken=" + box})
				return
			}
			if (r.URL.Query().Get("$deltatoken") != "") != incremental || (incremental && r.URL.Query().Get("$deltatoken") != box) {
				t.Errorf("wrong checkpoint %s", r.URL)
			}
			read := incremental && box == sales
			msg := map[string]any{"id": "m", "internetMessageId": "<same@example.com>", "conversationId": "c", "subject": box, "isRead": read, "flag": map[string]string{"flagStatus": "flagged"}, "receivedDateTime": "2026-03-02T12:00:00Z", "from": map[string]any{"emailAddress": map[string]string{"address": "sender@example.com"}}, "toRecipients": []any{map[string]any{"emailAddress": map[string]string{"address": "alex@example.com"}}}}
			msg["categories"] = []string{"Travel"}
			if read {
				msg = map[string]any{"id": "m", "isRead": true}
			}
			json.NewEncoder(w).Encode(map[string]any{"value": []any{msg}, "@odata.deltaLink": outlookGraphBaseURL + path + "?$deltatoken=" + box})
		default:
			if !strings.HasPrefix(path, prefix+"/mailFolders/") {
				t.Errorf("unexpected Graph request %s", path)
			}
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	old := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = old }()
	tokens := &sharedGraphTokens{enabled: true}
	o := NewSyncOrchestrator(db, nil, nil, tokens)
	syncMail := func() {
		t.Helper()
		advanceSharedPoll(t, db)
		if err := o.syncOutlookGraphAccount(ctx, "acc", true); err != nil {
			t.Fatal(err)
		}
		incremental = true
	}
	check := func(enabled, visible bool, unread int, want ...string) {
		t.Helper()
		if err := db.SetSetting(ctx, "default", "ui_settings", fmt.Sprintf(`{"unified_folder_all_enabled":"true","shared_mailboxes_in_unified":"%t","unified_folder_inbox_account_acc_enabled":"%t"}`, enabled, visible)); err != nil {
			t.Fatal(err)
		}
		page, err := db.GetEmailsRangeForUser(ctx, "default", "inbox", 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		if page.TotalCount != len(want) || len(page.Emails) != len(want) {
			t.Fatalf("shared=%t visible=%t rows=%d total=%d want %v", enabled, visible, len(page.Emails), page.TotalCount, want)
		}
		seen := map[string]bool{}
		for _, email := range page.Emails {
			box, err := db.FolderSharedMailbox(ctx, email.FolderID)
			if err != nil {
				t.Fatal(err)
			}
			if box == "" {
				box = "personal"
			}
			if seen[box] || email.Subject != box {
				t.Fatalf("duplicate or mislabelled row: %s in %s", email.Subject, box)
			}
			seen[box] = true
		}
		for _, box := range want {
			if !seen[box] {
				t.Fatalf("missing %s from %v", box, seen)
			}
		}
		counts, err := db.GetAllFolderUnreadCounts(ctx, "default")
		if err != nil || counts["inbox"] != unread {
			t.Fatalf("unread %v, %v want %d", counts, err, unread)
		}
		if visible {
			all, err := db.GetEmailsRangeForUser(ctx, "default", "all", 0, 20)
			if err != nil || len(all.Emails) != len(want) || all.TotalCount != len(want) || counts["all"] != unread {
				t.Fatalf("all shared=%t: rows=%d counts=%v %v", enabled, len(all.Emails), counts, err)
			}
			starred, err := db.GetEmailsRangeForUser(ctx, "default", "starred", 0, 20)
			if err != nil || len(starred.Emails) != len(want) || counts["starred"] != unread {
				t.Fatalf("starred shared=%t: rows=%d counts=%v %v", enabled, len(starred.Emails), counts, err)
			}
		}
		own, err := db.GetEmailsRangeForUser(ctx, "default", outlookGraphTestFolderID("f"), 0, 20)
		if err != nil || len(own.Emails) != 1 || own.Emails[0].Subject != "personal" {
			t.Fatalf("personal Inbox changed: %+v %v", own, err)
		}
	}
	syncMail()
	for box, want := range map[string]string{sales: "green", help: "blue"} {
		var mid int64
		if err := db.Read().QueryRow("SELECT id FROM messages WHERE graph_mailbox=?", box).Scan(&mid); err != nil {
			t.Fatal(err)
		}
		opened, err := db.GetEmailByIDForUser(ctx, fmt.Sprint(mid), "default")
		if err != nil || opened == nil || len(opened.Labels) != 1 || !strings.Contains(opened.Labels[0].Color, want) {
			t.Errorf("wrong opened message color in %s: %v", box, err)
		}
		labels, err := db.GetMessageLabels(ctx, []int64{mid})
		if err != nil || len(labels[mid]) != 1 || !strings.Contains(labels[mid][0].Color, want) {
			t.Errorf("wrong shared color %s: %v %v", box, labels, err)
		}
	}
	check(false, true, 1, "personal")
	check(true, true, 3, "personal", sales, help)
	check(true, false, 0)
	for _, hide := range []bool{true, false} {
		if _, err := db.Write().Exec(`UPDATE accounts SET hidden=? WHERE id='acc'`, hide); err != nil {
			t.Fatal(err)
		}
		if hide {
			check(true, true, 0)
		}
	}
	syncMail()
	if details != 1 {
		t.Fatalf("got %d requests for a sparse Graph update, want 1", details)
	}
	check(true, true, 2, "personal", sales, help)
	if err := db.SetSharedMailboxEnabled(ctx, "acc", sales, false); err != nil {
		t.Fatal(err)
	}
	before := hits[sales]
	syncMail()
	if hits[sales] != before {
		t.Fatal("disabled mailbox was polled")
	}
	check(true, true, 2, "personal", help)
	if err := db.SetSharedMailboxEnabled(ctx, "acc", sales, true); err != nil {
		t.Fatal(err)
	}
	tokens.enabled = false
	before = hits[sales]
	syncMail()
	if hits[sales] != before {
		t.Error("polled a shared address without delegated consent")
	}
	check(true, true, 2, "personal", sales, help)
	checkConsent := func(want bool) {
		t.Helper()
		boxes, err := db.ListSharedMailboxes(ctx, "acc")
		if err != nil {
			t.Fatal(err)
		}
		for _, box := range boxes {
			if (box.Email == sales || box.Email == help) && box.SyncStale == want {
				t.Errorf("consent=%v: stale status for %s is %v", want, box.Email, box.SyncStale)
			}
		}
		if address, err := db.OutlookSenderMailbox(ctx, "acc", sales); (err == nil && address == sales) != want {
			t.Errorf("consent=%v: sender availability mismatch", want)
		}
	}
	checkConsent(false)
	tokens.enabled = true
	syncMail()
	checkConsent(true)
	hidden = true
	syncMail()
	check(true, true, 1, "personal", sales)
	hidden = false
	syncMail()
	check(true, true, 2, "personal", sales, help)
	deniedDelta = true
	syncMail()
	check(true, true, 1, "personal", sales)
	deniedDelta, confirmLoss = false, false
	if _, err := db.SyncSharedMailboxes(ctx, "acc", []string{help}, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.SetSharedMailboxEnabled(ctx, "acc", help, true); err != nil {
		t.Fatal(err)
	}
	revoked = true
	before = hits[sales]
	syncMail()
	if hits[sales] == before {
		t.Fatal("revocation stopped a sibling sync")
	}
	check(true, true, 1, "personal", sales)
	check(false, true, 1, "personal")
	removed = true
	syncMail()
	check(true, true, 1, "personal")
}

func TestOutlookSharedBatches(t *testing.T) {
	boxes := []string{"", "sales@example.com", "help@example.com"}
	var messages []ProviderBatchMessage
	for _, box := range boxes {
		id := "same"
		if box != "" {
			id = box + ":" + id
		}
		messages = append(messages, ProviderBatchMessage{IDs: []string{id}})
	}
	for _, kind := range []string{storage.MessageMutationRead, storage.MessageMutationStarred, storage.MessageMutationDelete} {
		request := func(method, endpoint string, body, out any) error {
			reqs := body.(map[string]any)["requests"].([]graphBatchRequest)
			if len(reqs) != 3 || method != "POST" || endpoint != "/$batch" {
				return fmt.Errorf("unexpected batch %v", reqs)
			}
			var responses []map[string]any
			for i, req := range reqs {
				root := "/me"
				if i > 0 {
					root = "/users/" + boxes[i]
				}
				if req.URL != root+"/messages/same" || (req.Method == "DELETE") != (kind == storage.MessageMutationDelete) {
					return fmt.Errorf("wrong target %v", req)
				}
				responses = append(responses, map[string]any{"id": req.ID, "status": 204})
			}
			raw, err := json.Marshal(map[string]any{"responses": responses})
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, out)
		}
		var failures []error
		if kind == storage.MessageMutationDelete {
			failures, _ = SendOutlookDeleteBatch(request, "", messages)
		} else {
			failures = SendOutlookFlagBatch(request, "", kind, true, messages)
		}
		for _, err := range failures {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestOutlookSharedContinuation(t *testing.T) {
	base := outlookGraphBaseURL + "/users/sales@example.com/mailFolders/F/messages/delta"
	if err := validateGraphContinuation(strings.Replace(base, "mailFolders", "mailfolders", 1)+"?$deltaToken=next", base); err != nil {
		t.Fatal(err)
	}
	if err := validateGraphContinuation(strings.Replace(base, "mailFolders/F/", "mailFolders('F')/", 1)+"?$skiptoken=next", base); err != nil {
		t.Errorf("valid OData continuation: %v", err)
	}
	for _, other := range []string{strings.Replace(base, "sales", "help", 1), strings.Replace(base, "/F/", "/f/", 1), outlookGraphBaseURL + "/me/mailFolders/F/messages/delta", "https://elsewhere.example.com/users/sales@example.com/mailFolders/F/messages/delta"} {
		if err := validateGraphContinuation(other, base); err == nil {
			t.Fatalf("accepted %s", other)
		}
	}
}

func TestUserOutlookSharedDraftAndSend(t *testing.T) {
	f := newUserOutlookFixture(t)
	smtp := startFakeOutlookSMTP(t, outlookSMTPAccepted, "")
	const box = "sales@mail.test"
	const root = "/users/" + box
	ctx := t.Context()
	id := f.ids["alice"]
	f.local(t, "alice", func(db *storage.DB) error {
		if _, err := db.SyncSharedMailboxes(ctx, id, []string{box}, false, time.Now()); err != nil {
			return err
		}
		return db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "sales", AccountID: id, RemoteID: box + "/Drafts", ProviderRemoteID: box + ":d", Name: "Drafts", Role: "custom", SharedMailbox: box, SharedRole: "drafts", Selectable: true}})
	})
	var sent, deleted int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer alice-access" {
			t.Error("wrong Graph credential")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET " + root + "/mailFolders/drafts/messages":
			fmt.Fprint(w, `{"value":[{"id":"draft"}]}`)
		case "POST " + root + "/messages", "GET " + root + "/messages/draft":
			fmt.Fprint(w, `{"id":"draft","internetMessageId":"<same-draft@mail.test>","isDraft":true,"internetMessageHeaders":[{"name":"X-Gofer-Draft-Revision","value":"rev"}]}`)
		case "DELETE " + root + "/messages/draft":
			deleted++
			w.WriteHeader(204)
		case "POST " + root + "/sendMail":
			sent++
			http.Error(w, `{"error":{"code":"ErrorSendAsDenied"}}`, 403)
		default:
			t.Errorf("unexpected Graph target %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	prior := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = prior }()
	fixture := userDraftFixture{worker: f.worker, ids: f.ids}
	mime := draftMIME(t, "sales", "rev")
	if err := fixture.run(t, "alice", func(ctx context.Context, p *UserProviderMail) error {
		// During a long sync a 401 can replace the original token with
		// a refreshed token that now only permits personal mail.
		o := NewSyncOrchestrator(nil, nil, nil, p.scope.tokens)
		o.imapScope, o.userGraphToken = p.scope, "alice-access"
		if err := o.outlookJSON(ctx, http.MethodGet, outlookGraphBaseURL+root+"/mailFolders", "old", nil, nil, nil); err != errSharedGraphAccess {
			t.Errorf("retried shared sync after losing consent: %v", err)
		}
		if _, err := p.ForOutlookDraft(ctx, "sales"); err == nil {
			t.Error("opened a shared draft without consent")
		}
		if result := p.Send(ctx, box, outlookSMTPRecipients, mime); result.Error == nil || sent != 0 {
			t.Error("attempted shared send without consent")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour)
	if err := f.credentials.UpsertForUser(ctx, "alice", id, "microsoft", "same-subject", "alice-access", "alice-refresh", "Bearer", &expiry, sharedOutlookTestScopes()+" https://graph.microsoft.com/SMTP.Send"); err != nil {
		t.Fatal(err)
	}
	if err := fixture.run(t, "alice", func(ctx context.Context, p *UserProviderMail) error {
		if _, err := p.ForOutlookDraft(ctx, "missing"); err == nil {
			t.Error("missing draft folder selected the personal mailbox")
		}
		scoped, err := p.ForOutlookDraft(ctx, "sales")
		if err != nil {
			return err
		}
		if _, err := scoped.SaveDraft(ctx, "", draftMIME(t, "alice", "rev")); err == nil {
			t.Error("accepted a different From")
		}
		created, err := scoped.SaveDraft(ctx, "", mime)
		if err != nil {
			return err
		}
		if created.ID != box+":draft" {
			return fmt.Errorf("unscoped draft %v", created)
		}
		found, err := scoped.FindDrafts(ctx, created.InternetMessageID, time.Time{})
		if err != nil || len(found) != 1 || found[0].ID != created.ID {
			return fmt.Errorf("draft recovery %v: %v", found, err)
		}
		if err := scoped.DeleteDraft(ctx, created); err != nil {
			return err
		}
		if result := p.Send(ctx, "alice@mail.test", outlookSMTPRecipients, mime); result.Error == nil || sent != 0 || smtp.connectionCount() != 0 {
			t.Fatal("mismatched envelope sent")
		}
		if result := p.Send(ctx, box, outlookSMTPRecipients, mime); result.Error == nil || smtp.connectionCount() != 0 || result.Retryable || sent != 1 || deleted != 1 {
			return fmt.Errorf("Send As refusal %v, sent=%d deleted=%d", result, sent, deleted)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUserOutlookSharedCategory(t *testing.T) {
	const box = "sales@example.com"
	const id = box + ":opaque"
	var patched bool
	err := userOutlookMessageCategory(id, "Travel", true, func(method, endpoint string, body, out any) error {
		if !strings.HasPrefix(endpoint, outlookGraphBaseURL+"/users/"+box+"/messages/opaque") {
			return fmt.Errorf("wrong endpoint %s", endpoint)
		}
		if method == http.MethodGet {
			out.(*outlookMessageState).ID = "opaque"
		} else if method == http.MethodPatch {
			patched = true
		}
		return nil
	})
	if err != nil || !patched {
		t.Fatalf("shared category: %v", err)
	}
}

func TestOutlookSharedMailboxDiscoveryRequiresUniqueInbox(t *testing.T) {
	for _, problem := range []string{"missing", "empty", "conflict"} {
		t.Run(problem, func(t *testing.T) {
			request := func(_ context.Context, _, endpoint, _ string, _ map[string]string, _, out any) error {
				path, _, _ := strings.Cut(endpoint, "?")
				switch {
				case strings.HasSuffix(path, "/mailFolders"):
					out.(*outlookGraphFoldersResponse).Value = []outlookGraphFolder{{ID: "f", DisplayName: "Inbox"}}
				case strings.HasSuffix(path, "/inbox") && problem == "empty":
				case strings.HasSuffix(path, "/inbox") && problem == "conflict", strings.HasSuffix(path, "/drafts"):
					out.(*outlookGraphFolder).ID = "f"
				default:
					return &providerAPIError{StatusCode: http.StatusNotFound}
				}
				return nil
			}
			if _, err := listOutlookMailboxFolders(t.Context(), "fixture", "sales@example.com", request); err == nil {
				t.Fatal("accepted ambiguous folder roles")
			}
		})
	}
}

func sharedOutlookTestScopes() string {
	return mailauth.MicrosoftGrantScopes(userOutlookScopes+" Mail.ReadWrite.Shared Mail.Send.Shared", true)
}

// Both stores use overlapping local IDs, provider IDs and Microsoft subjects.
// Only Alice opted in. Her personal and shared copies even have the same RFC ID.
func TestUserOutlookSharedMailboxIsolation(t *testing.T) {
	ctx := t.Context()
	f := newUserOutlookFixture(t)
	const box = "sales@mail.test"
	const root = "/users/" + box
	expiry := time.Now().Add(time.Hour)
	account := f.ids["alice"]
	if err := f.credentials.UpsertForUser(ctx, "alice", account, "microsoft", "same-subject", "alice-access", "alice-refresh", "Bearer", &expiry, sharedOutlookTestScopes()); err != nil {
		t.Fatal(err)
	}
	if f.credentials.MicrosoftSharedEnabled(ctx, "bob", account) {
		t.Fatal("granted access across owners")
	}
	for _, owner := range []string{"alice", "bob"} {
		f.local(t, owner, func(db *storage.DB) error {
			if err := db.SetSetting(ctx, owner, "ui_settings", `{"shared_mailboxes_in_unified":"true"}`); err != nil {
				return err
			}
			return db.AddOutlookMailbox(ctx, f.ids[owner], "same-subject", box)
		})
	}
	var downloads int
	var unavailable, retryAfter bool
	var deferredHits int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/$batch" {
			var batch struct {
				Requests []providerBatchRequest `json:"requests"`
			}
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Error(err)
			}
			for _, req := range batch.Requests {
				if strings.Contains(req.URL, "/users/") && (!strings.HasPrefix(req.URL, root+"/messages/m1?") || r.Header.Get("Authorization") != "Bearer alice-access") {
					t.Errorf("foreign size lookup %s", req.URL)
				}
			}
			fmt.Fprint(w, `{"responses":[]}`)
			return
		}
		if !strings.HasPrefix(r.URL.Path, root+"/") {
			if strings.Contains(r.URL.Path, "/attachments/") || r.URL.Path == "/me/messages" {
				t.Errorf("wrong attachment lookup %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			f.api.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer alice-access" {
			t.Error("wrong owner on shared request")
		}
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, root) {
		case "/mailFolders":
			if unavailable {
				if retryAfter {
					deferredHits++
					w.Header().Set("Retry-After", "300")
				}
				if retryAfter {
					http.Error(w, "busy", http.StatusTooManyRequests)
				} else {
					http.Error(w, "private-fixture", http.StatusServiceUnavailable)
				}
				return
			}
			fmt.Fprint(w, `{"value":[{"id":"inbox-id","displayName":"Inbox","totalItemCount":1,"unreadItemCount":1}]}`)
		case "/mailFolders/inbox":
			fmt.Fprint(w, `{"id":"inbox-id","displayName":"Inbox"}`)
		case "/mailFolders/inbox-id/messages/delta":
			msg := routedOutlookMessage("alice", "m1", 0)
			msg["subject"] = "Sales"
			json.NewEncoder(w).Encode(map[string]any{"value": []any{msg}, "@odata.deltaLink": outlookGraphBaseURL + r.URL.Path + "?%24deltatoken=sales"})
		case "/messages/m1/attachments/att/$value":
			downloads++
			fmt.Fprint(w, "Sales")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	before := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = before }()
	f.api.base = server.URL
	for _, owner := range []string{"alice", "bob"} {
		if err := f.worker.Sync(ctx, owner, f.ids[owner]); err != nil {
			t.Fatal(err)
		}
		f.local(t, owner, func(db *storage.DB) error {
			page, err := db.GetEmailsRangeForUser(ctx, owner, "inbox", 0, 10)
			if err != nil {
				return err
			}
			counts, err := db.GetAllFolderUnreadCounts(ctx, owner)
			want := map[string]int{"alice": 2, "bob": 1}[owner]
			if err != nil || page.TotalCount != want || len(page.Emails) != want || counts["inbox"] != want {
				return fmt.Errorf("owner %s: rows=%d counts=%v %v", owner, page.TotalCount, counts, err)
			}
			return nil
		})
	}
	// A repeated discovery failure is local to Alice's mailbox, even
	// when Bob has the same address registered in a separate store.
	for _, failed := range []bool{true, true, false} {
		unavailable = failed
		f.local(t, "alice", func(db *storage.DB) error { advanceSharedPoll(t, db); return nil })
		if err := f.worker.Sync(ctx, "alice", account); err != nil {
			t.Fatal(err)
		}
		for _, owner := range []string{"alice", "bob"} {
			f.local(t, owner, func(db *storage.DB) error {
				stale := ""
				if failed && owner == "alice" {
					stale = box
				}
				checkOutlookSharedWarning(t, db, owner, stale)
				return nil
			})
		}
	}
	// A mailbox-specific maintenance window must not defer the whole
	// account. The next poll still reads personal mail and skips this box.
	unavailable, retryAfter = true, true
	f.local(t, "alice", func(db *storage.DB) error { advanceSharedPoll(t, db); return nil })
	beforePersonal := f.api.count("alice", "/me/mailFolders")
	for range 2 {
		if err := f.worker.Sync(ctx, "alice", account); err != nil {
			t.Fatalf("shared Retry-After stopped personal sync: %v", err)
		}
		f.local(t, "alice", func(db *storage.DB) error {
			checkOutlookSharedWarning(t, db, "alice", box)
			return nil
		})
	}
	if deferredHits != 1 || f.api.count("alice", "/me/mailFolders") != beforePersonal+2 {
		t.Error("mailbox retry was not isolated")
	}
	unavailable, retryAfter = false, false
	f.local(t, "alice", func(db *storage.DB) error {
		// Expire the simulated maintenance window without sleeping.
		advanceSharedPoll(t, db)
		return db.SaveLabelSyncCursor(ctx, account, "outlook-shared", box, "")
	})
	if err := f.worker.Sync(ctx, "alice", account); err != nil {
		t.Fatal(err)
	}
	f.local(t, "alice", func(db *storage.DB) error {
		checkOutlookSharedWarning(t, db, "alice", "")
		return nil
	})
	id := f.messageID(t, "alice", box+":m1")
	if id == f.messageID(t, "alice", "m1") {
		t.Fatal("shared message coalesced with personal copy")
	}
	var att int64
	f.local(t, "alice", func(db *storage.DB) error {
		res, err := db.Write().Exec(`INSERT INTO attachments(message_id,filename,content_type,size_bytes,storage_path,provider_remote_id) VALUES(?,'quote.txt','text/plain',5,'','att')`, id)
		if err != nil {
			return err
		}
		att, err = res.LastInsertId()
		return err
	})
	info, err := f.worker.EnsureAttachment(ctx, "alice", att)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(info.StoragePath); err != nil || string(data) != "Sales" {
		t.Fatalf("shared file: %q %v", data, err)
	}
	f.local(t, "alice", func(db *storage.DB) error {
		if _, err := db.Write().Exec(`UPDATE attachments SET storage_path='' WHERE id=?`, att); err != nil {
			return err
		}
		return db.RevokeOutlookMailbox(ctx, account, box)
	})
	if _, err := f.worker.EnsureAttachment(ctx, "alice", att); err == nil || downloads != 1 {
		t.Errorf("fetched a revoked mailbox: %d %v", downloads, err)
	}
	f.local(t, "alice", func(db *storage.DB) error {
		if _, err := db.Write().Exec(`UPDATE message_folder_state SET remote_message_id=NULL WHERE message_id=?`, id); err != nil {
			return err
		}
		return db.AddOutlookMailbox(ctx, account, "same-subject", box)
	})
	if _, err := f.worker.EnsureAttachment(ctx, "alice", att); err == nil {
		t.Error("fetched a message without its mailbox identity")
	}
}

// A background batch may mix personal mail with several shared mailboxes.
// A denial in one subrequest must not pause the other lookups.
func TestOutlookSharedBackgroundAccess(t *testing.T) {
	ctx := t.Context()
	db := newLabelSyncTestDB(t)
	seedLabelSyncMessage(t, db, "outlook", "<mail@example.com>", "m")
	const sales, help = "sales@example.com", "help@example.com"
	tokens := &sharedGraphTokens{}
	o := NewSyncOrchestrator(db, nil, nil, tokens)
	var queued storage.LabelMutationQueueEntry
	for _, box := range []string{sales, help} {
		if _, err := db.SyncSharedMailboxes(ctx, "acc", []string{box}, false, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: box, AccountID: "acc", RemoteID: box + "/Inbox", ProviderRemoteID: box + ":f", Name: "Inbox", Role: "custom", SharedRole: "inbox", SharedMailbox: box, Selectable: true}}); err != nil {
			t.Fatal(err)
		}
		ids, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{AccountID: "acc", FolderID: box, ProviderMessageID: box + ":m", InternetMessageID: "<mail@example.com>"}})
		if err != nil {
			t.Fatal(err)
		}
		queued = storage.LabelMutationQueueEntry{MessageID: ids[box+":m"], FolderID: box, AccountID: "acc", Operation: storage.LabelMutationAdd, LabelName: "Travel"}
	}
	hits := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/me/outlook/masterCategories":
			fmt.Fprint(w, `{"value":[]}`)
		case "/$batch":
			var batch struct{ Requests []providerBatchRequest }
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Error(err)
			}
			var responses []providerBatchResponse
			for _, req := range batch.Requests {
				root, _, _ := strings.Cut(req.URL, "/messages/")
				hits[root]++
				status := 200
				if root == "/users/"+help {
					status = 403
				}
				responses = append(responses, providerBatchResponse{ID: req.ID, Status: status, Body: json.RawMessage(`{"id":"m","categories":["Travel"],"singleValueExtendedProperties":[{"value":"42"}]}`)})
			}
			json.NewEncoder(w).Encode(providerBatchResponseEnvelope{Responses: responses})
		default:
			t.Errorf("unexpected label replay %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	old := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	defer func() { outlookGraphBaseURL = old; sizeLookupsPausedUntil.Delete("acc") }()
	if err := o.applyQueuedOutlookLabelMutation(ctx, "token", queued); err != errSharedGraphAccess {
		t.Errorf("shared label replay with personal grant: %v", err)
	}
	// Without its Graph ID, the queued change waits for the sync instead of
	// looking the message up in the account's own mailbox.
	tokens.enabled = true
	if _, err := db.Write().Exec("UPDATE message_folder_state SET remote_message_id='' WHERE message_id=?", queued.MessageID); err != nil {
		t.Fatal(err)
	}
	if err := o.applyQueuedOutlookLabelMutation(ctx, "token", queued); err != ErrOutlookCopyUnclear {
		t.Errorf("shared label replay without a Graph ID: %v", err)
	}
	if _, err := db.Write().Exec("UPDATE message_folder_state SET remote_message_id=? WHERE message_id=?", help+":m", queued.MessageID); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		tokens.enabled = enabled
		hits = map[string]int{}
		if _, err := db.Write().Exec("UPDATE messages SET size_bytes=0"); err != nil {
			t.Fatal(err)
		}
		if err := o.syncOutlookCategories(ctx, "acc"); err != nil {
			t.Errorf("category sync: %v", err)
		}
		o.backfillOutlookMessageSizes(ctx, "acc")
		wantSharedRequests, wantSizes := 0, 1
		if enabled {
			wantSharedRequests, wantSizes = 2, 2
		}
		if hits["/me"] != 2 || hits["/users/"+sales] != wantSharedRequests || hits["/users/"+help] != wantSharedRequests || sizeLookupsPaused("acc") {
			t.Errorf("shared=%t lookups=%v paused=%t", enabled, hits, sizeLookupsPaused("acc"))
		}
		var n int
		if err := db.Read().QueryRow("SELECT COUNT(*) FROM messages WHERE size_bytes=42 AND graph_mailbox IN ('',?)", sales).Scan(&n); err != nil || n != wantSizes {
			t.Errorf("wrong sizes for accessible mailboxes: %d %v", n, err)
		}
	}
}
