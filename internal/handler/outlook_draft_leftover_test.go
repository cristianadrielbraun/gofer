package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mailservice "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"golang.org/x/oauth2"
)

// outlookTokenTestDB is a database with one Outlook account, "acc", signed
// in without shared mail.
func outlookTokenTestDB(t *testing.T) *storage.DB {
	t.Helper()
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', ?, 'subject-id', 'alex@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	if err := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey).UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "token", "refresh-token", "Bearer", &expires, ""); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestOutlookDraftLeftoverIsRemovedLater(t *testing.T) {
	ctx := context.Background()
	db := outlookTokenTestDB(t)
	deletes := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/token" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/me/messages/old-draft" {
			_, _ = w.Write([]byte(`{"@odata.etag":"W/\"CQAAABYA\"","id":"old-draft","isDraft":true}`))
			return
		}
		if r.Method != http.MethodDelete || r.URL.Path != "/me/messages/old-draft" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		deletes++
		if deletes == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	previous := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previous })
	h := &Handler{db: db, mailboxAuth: mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)}

	h.retireOutlookDraft(ctx, "acc", "old-draft")
	h.runDueOutlookDraftLeftovers(ctx)
	if deletes != 1 {
		t.Fatalf("deletes before the retry time = %d", deletes)
	}
	due, err := db.DueOutlookDraftLeftovers(ctx, time.Now().Add(outlookDraftLeftoverRetry+time.Minute))
	if err != nil || len(due) != 1 || due[0].Since.IsZero() || due[0].Subject != "subject-id" {
		t.Fatalf("remembered leftover = %v, %v", due, err)
	}
	due[0].RetryAt = time.Now().Add(-time.Second)
	if err := db.SaveOutlookDraftLeftover(ctx, due[0]); err != nil {
		t.Fatal(err)
	}
	h.runDueOutlookDraftLeftovers(ctx)
	if deletes != 2 {
		t.Fatalf("deletes = %d", deletes)
	}
	if due, err := db.DueOutlookDraftLeftovers(ctx, time.Now().Add(24*time.Hour)); err != nil || len(due) != 0 {
		t.Fatalf("leftover kept after its removal: %v, %v", due, err)
	}
}

// Outlook's changeKey tells whether a draft whose removal failed was edited
// there before the next try, also when the two clocks disagree: one edited is
// left alone however soon that was, and one nobody touched is removed.
func TestOutlookDraftEditedAfterAFailedRemovalIsKept(t *testing.T) {
	for _, test := range []struct {
		name    string
		edited  bool
		clock   time.Duration
		deletes int
	}{
		{"edited, Outlook's clock behind", true, -time.Hour, 1},
		{"unchanged, Outlook's clock ahead", false, time.Hour, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			db := outlookTokenTestDB(t)
			key, tries, deletes := "first", 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/me/messages/old-draft" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if r.Method == http.MethodDelete {
					deletes++
					if deletes == 1 {
						http.Error(w, "busy", http.StatusServiceUnavailable)
						return
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				tries++
				if tries == 2 {
					// Outlook can't be read either, which must not lose
					// the version seen before the failed removal.
					http.Error(w, "busy", http.StatusServiceUnavailable)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": "old-draft", "changeKey": key, "isDraft": true, "lastModifiedDateTime": time.Now().Add(test.clock).UTC().Format(time.RFC3339)})
			}))
			defer server.Close()
			previous := outlookGraphBaseURL
			outlookGraphBaseURL = server.URL
			defer func() { outlookGraphBaseURL = previous }()
			h := &Handler{db: db, mailboxAuth: mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)}
			expires := time.Now().Add(time.Hour)
			scopes := mailauth.MicrosoftGrantScopes("https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite", false)
			if err := h.mailboxAuth.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "fixture", "", "Bearer", &expires, scopes); err != nil {
				t.Fatal(err)
			}

			h.retireOutlookDraft(ctx, "acc", "old-draft")
			if test.edited {
				key = "second"
			}
			for range 2 {
				due, err := db.DueOutlookDraftLeftovers(ctx, time.Now().Add(outlookDraftLeftoverRetry+time.Minute))
				if err != nil || len(due) != 1 || due[0].ChangeKey != "first" {
					t.Fatalf("remembered leftover = %+v, %v", due, err)
				}
				due[0].RetryAt = time.Now().Add(-time.Second)
				if err := db.SaveOutlookDraftLeftover(ctx, due[0]); err != nil {
					t.Fatal(err)
				}
				h.runDueOutlookDraftLeftovers(ctx)
			}
			if tries != 3 || deletes != test.deletes {
				t.Fatalf("read %d times, tried to delete %d times, want 3 and %d", tries, deletes, test.deletes)
			}
			if due, err := db.DueOutlookDraftLeftovers(ctx, time.Now().Add(24*time.Hour)); err != nil || len(due) != 0 {
				t.Fatalf("a settled leftover is still remembered: %v, %v", due, err)
			}
		})
	}
}

// A draft left behind is checked again before each try, and only removed when
// it is still the one Gofer left, in a mailbox Gofer may still change.
func TestOutlookDraftLeftoverIsCheckedBeforeRemoval(t *testing.T) {
	const box = "sales@example.com"
	for _, tc := range []struct {
		name            string
		reads, removals int32
	}{
		{"unchanged", 1, 1},
		{"no longer a draft", 1, 0},
		{"edited in Outlook since", 1, 0},
		{"gone", 1, 0},
		{"access denied", 1, 0},
		{"mailbox turned off while reading", 1, 0},
		{"permission withdrawn while reading", 1, 0},
		{"mailbox turned off", 0, 0},
		{"permission withdrawn", 0, 0},
		{"another Microsoft account", 0, 0},
		{"left more than a week ago", 0, 0},
		{"unreadable", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			db := outlookTokenTestDB(t)
			h := &Handler{db: db, mailboxAuth: mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)}
			expires := time.Now().Add(time.Hour)
			scopes := mailauth.MicrosoftGrantScopes("https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite Mail.ReadWrite.Shared Mail.Send.Shared", true)
			if err := h.mailboxAuth.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "fixture", "", "Bearer", &expires, scopes); err != nil {
				t.Fatal(err)
			}
			if err := db.AddOutlookMailbox(ctx, "acc", "subject-id", box); err != nil {
				t.Fatal(err)
			}
			turnOff := func() {
				if err := db.SetSharedMailboxEnabled(ctx, "acc", box, false); err != nil {
					t.Error(err)
				}
			}
			withdraw := func() {
				if _, err := db.MarkOutlookConsentMissing(ctx, "acc"); err != nil {
					t.Error(err)
				}
			}
			left := time.Now().Add(-time.Hour)
			var reads, removals atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/users/"+box+"/messages/old" || r.Header.Get("Prefer") != `IdType="ImmutableId"` {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if r.Method == http.MethodDelete {
					removals.Add(1)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				reads.Add(1)
				item := map[string]any{"@odata.etag": `W/"CQAAABYA"`, "id": "old", "isDraft": true, "lastModifiedDateTime": left.UTC().Format(time.RFC3339)}
				switch tc.name {
				case "gone":
					http.NotFound(w, r)
					return
				case "access denied":
					http.Error(w, "denied", http.StatusForbidden)
					return
				case "no longer a draft":
					item["isDraft"] = false
				case "edited in Outlook since":
					item["lastModifiedDateTime"] = left.Add(30 * time.Second).UTC().Format(time.RFC3339)
				case "mailbox turned off while reading":
					turnOff()
				case "permission withdrawn while reading":
					withdraw()
				}
				_ = json.NewEncoder(w).Encode(item)
			}))
			defer server.Close()
			previous := outlookGraphBaseURL
			outlookGraphBaseURL = server.URL
			defer func() { outlookGraphBaseURL = previous }()

			since := left
			switch tc.name {
			case "mailbox turned off":
				turnOff()
			case "permission withdrawn":
				withdraw()
			case "another Microsoft account":
				if _, err := db.Write().Exec("UPDATE accounts SET provider_account_id='another' WHERE id='acc'"); err != nil {
					t.Fatal(err)
				}
			case "left more than a week ago":
				since = time.Now().Add(-8 * 24 * time.Hour)
			}
			// Load it from the database, as after a restart.
			if err := db.SaveOutlookDraftLeftover(ctx, storage.OutlookDraftLeftover{
				AccountID: "acc", ProviderMessageID: providers.GraphID(box, "old"), Subject: "subject-id",
				Since: since, RetryAt: time.Now().Add(-time.Second),
			}); err != nil {
				t.Fatal(err)
			}
			if tc.name == "unreadable" {
				if _, err := db.Write().Exec("UPDATE label_sync_state SET cursor='{' WHERE provider_type='outlook-draft-leftover'"); err != nil {
					t.Fatal(err)
				}
			}
			h.runDueOutlookDraftLeftovers(ctx)
			h.runDueOutlookDraftLeftovers(ctx)
			if reads.Load() != tc.reads || removals.Load() != tc.removals {
				t.Fatalf("reads %d, removals %d, want %d and %d", reads.Load(), removals.Load(), tc.reads, tc.removals)
			}
			if due, err := db.DueOutlookDraftLeftovers(ctx, time.Now().Add(24*time.Hour)); err != nil || len(due) != 0 {
				t.Fatalf("a settled leftover is still remembered: %v, %v", due, err)
			}
		})
	}
}

// Outlook answers with a weak @odata.etag in the body and no ETag header, as
// in Microsoft's examples. A draft of an ordinary Outlook account must not
// leave copies there when it is saved again, discarded, deleted or sent.
func TestOutlookDraftsLeaveNoCopies(t *testing.T) {
	const account = "victim-account"
	for _, end := range []string{"discard", "delete", "send", "sent from Outlook meanwhile"} {
		t.Run(end, func(t *testing.T) {
			ctx := t.Context()
			panel, db := newAccountOwnershipTestHandler(t)
			if _, err := db.Write().Exec(`UPDATE accounts SET provider='outlook',provider_account_id='subject',auth_method='oauth2' WHERE id='victim-account'`); err != nil {
				t.Fatal(err)
			}
			if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "drafts", AccountID: account, RemoteID: "Drafts", ProviderRemoteID: "graph-drafts", Name: "Drafts", Role: "drafts", Selectable: true}}); err != nil {
				t.Fatal(err)
			}
			auth := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
			expires := time.Now().Add(time.Hour)
			scopes := mailauth.MicrosoftGrantScopes("https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite", false)
			if err := auth.UpsertOAuthAccount(ctx, account, providers.OAuthMicrosoft, "subject", "fixture", "", "Bearer", &expires, scopes); err != nil {
				t.Fatal(err)
			}
			h := New(db, panel.accountStore, mailservice.NewSyncOrchestrator(db, panel.accountStore, panel.blobStore, auth), panel.blobStore, nil, "", auth)

			// "written" was started in Outlook, and Gofer opened it from there.
			var mu sync.Mutex
			subjects, drafts, created, sent := map[string]string{"written": "Lunch"}, map[string]bool{"written": true}, 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				id := strings.TrimPrefix(r.URL.Path, "/me/messages/")
				_, known := subjects[id]
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/me/sendMail":
					sent++
					w.WriteHeader(http.StatusAccepted)
					return
				case r.Method == http.MethodGet && r.URL.Path == "/me/messages":
					_, _ = io.WriteString(w, `{"value":[]}`)
					return
				case r.Method == http.MethodPost && r.URL.Path == "/me/messages":
					m, err := mail.ReadMessage(base64.NewDecoder(base64.StdEncoding, r.Body))
					if err != nil {
						t.Error(err)
						http.Error(w, "bad MIME", http.StatusBadRequest)
						return
					}
					created++
					id = fmt.Sprintf("draft-%d", created)
					subjects[id], drafts[id] = m.Header.Get("Subject"), true
					w.WriteHeader(http.StatusCreated)
				case r.Method == http.MethodDelete && known:
					delete(subjects, id)
					delete(drafts, id)
					w.WriteHeader(http.StatusNoContent)
					return
				case r.Method != http.MethodGet || !known:
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"@odata.etag": `W/"` + id + `"`, "changeKey": id, "id": id, "isDraft": drafts[id], "lastModifiedDateTime": time.Now().UTC().Format(time.RFC3339)})
			}))
			defer server.Close()
			previous := outlookGraphBaseURL
			outlookGraphBaseURL = server.URL
			defer func() { outlookGraphBaseURL = previous }()
			held := func() []string {
				mu.Lock()
				defer mu.Unlock()
				list := []string{}
				for id, subject := range subjects {
					list = append(list, id+" "+subject)
				}
				slices.Sort(list)
				return list
			}

			const draft = "<lunch@example.com>"
			local, err := db.UpsertProviderSyncMessages(ctx, []storage.ProviderSyncMessage{{AccountID: account, FolderID: "drafts", ProviderMessageID: "written", IsDraft: true, InternetMessageID: draft, Subject: "Lunch", FromEmail: "owner@example.com"}})
			if err != nil {
				t.Fatal(err)
			}
			form := url.Values{"account_id": {account}, "draft_id": {draft}, "to": {"alex@example.com"}, "body": {"Noon?"}}
			post := func(handler http.HandlerFunc, want int) {
				t.Helper()
				r := ownerRequest(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode())))
				r.SetPathValue("id", fmt.Sprint(local["written"]))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				w := httptest.NewRecorder()
				handler(w, r)
				if w.Code != want {
					t.Fatalf("answered %d, want %d: %s", w.Code, want, w.Body)
				}
			}
			for _, subject := range []string{"Lunch on Friday", "Lunch on Friday?", "Lunch on Monday?"} {
				form.Set("subject", subject)
				post(h.handleComposeDraft, http.StatusOK)
				if list := held(); len(list) != 1 || !strings.HasSuffix(list[0], " "+subject) {
					t.Fatalf("after saving %q Outlook has %q", subject, list)
				}
			}
			switch end {
			case "discard":
				post(h.handleDiscardComposeDraft, http.StatusOK)
			case "delete":
				post(h.handleDeleteDraft, http.StatusOK)
			case "send":
				post(h.handleCompose, http.StatusAccepted)
				if _, err := db.Write().Exec(`UPDATE outgoing_sends SET next_attempt_at=datetime('now','-1 minute')`); err != nil {
					t.Fatal(err)
				}
				h.runDueOutgoingSends(ctx)
				if sent != 1 {
					t.Fatalf("sent %d messages", sent)
				}
			case "sent from Outlook meanwhile":
				mu.Lock()
				drafts["draft-3"] = false
				mu.Unlock()
				post(h.handleDiscardComposeDraft, http.StatusOK)
				if list := held(); len(list) != 1 {
					t.Fatalf("removed a message already sent from Outlook: %q", list)
				}
				return
			}
			if list := held(); len(list) != 0 {
				t.Fatalf("Outlook still has %q", list)
			}
		})
	}
}

// Another mail program can remove a draft that is scheduled here. Discarding
// it in Gofer must still stop it from being sent.
func TestDiscardStopsScheduledMessageOutsideDrafts(t *testing.T) {
	ctx := t.Context()
	panel, db := newAccountOwnershipTestHandler(t)
	h := New(db, panel.accountStore, mailservice.NewSyncOrchestrator(db, panel.accountStore, panel.blobStore, nil), panel.blobStore, nil, "")
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true}}); err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"account_id": {"victim-account"}, "to": {"alex@example.com"}, "subject": {"Lunch on Friday?"}, "body": {"Noon?"},
		"schedule_at": {time.Now().UTC().Add(time.Hour).Truncate(5 * time.Minute).Format(time.RFC3339)},
	}
	post := func(handler http.HandlerFunc) map[string]any {
		t.Helper()
		r := ownerRequest(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(form.Encode())))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler(w, r)
		var answer map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || w.Code != http.StatusOK {
			t.Fatalf("answered %d: %s", w.Code, w.Body)
		}
		return answer
	}
	id, _ := post(h.handleComposeDraft)["draft_id"].(string)
	form.Set("draft_id", id)
	post(h.handleComposeSchedule)
	if _, err := db.Write().Exec(`DELETE FROM message_folder_state`); err != nil {
		t.Fatal(err)
	}
	waiting := func() (n int) {
		if err := db.Read().QueryRow(`SELECT COUNT(*) FROM outgoing_sends WHERE status='pending'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if waiting() != 1 {
		t.Fatalf("%d messages scheduled", waiting())
	}
	post(h.handleDiscardComposeDraft)
	if waiting() != 0 {
		t.Fatal("a discarded message is still going to be sent")
	}
}
