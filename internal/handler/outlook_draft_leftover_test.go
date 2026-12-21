package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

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
			w.Header().Set("ETag", `"original"`)
			_, _ = w.Write([]byte(`{"id":"old-draft","isDraft":true,"internetMessageId":"<plan@example.com>","changeKey":"original"}`))
			return
		}
		if r.Method != http.MethodDelete || r.URL.Path != "/me/messages/old-draft" || r.Header.Get("If-Match") != `"original"` {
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

	version := storage.OutlookDraftVersion{Subject: "subject-id", ID: "old-draft", InternetMessageID: "<plan@example.com>", ChangeKey: "original", ETag: `"original"`}
	if err := db.RememberOutlookDraftVersion(ctx, "acc", version); err != nil {
		t.Fatal(err)
	}
	h.retireOutlookDraft(ctx, "acc", "old-draft", version.InternetMessageID)
	if due, err := db.DueOutlookDraftLeftovers(ctx, time.Now()); err != nil || len(due) != 0 {
		t.Fatalf("retried at once: %v, %v", due, err)
	}
	h.runDueOutlookDraftLeftovers(ctx)
	if deletes != 1 {
		t.Fatalf("deletes before the retry time = %d", deletes)
	}
	due, err := db.DueOutlookDraftLeftovers(ctx, time.Now().Add(outlookDraftLeftoverRetry+time.Minute))
	if err != nil || len(due) != 1 || due[0].Since.IsZero() {
		t.Fatalf("remembered leftover = %v, %v", due, err)
	}
	h.removeOutlookDraftLeftover(ctx, due[0])
	if deletes != 2 {
		t.Fatalf("deletes = %d", deletes)
	}
	if due, err := db.DueOutlookDraftLeftovers(ctx, time.Now().Add(time.Hour)); err != nil || len(due) != 0 {
		t.Fatalf("leftover kept after its removal: %v, %v", due, err)
	}
}

// A legacy job knows only a remote ID. An expired job must not even
// contact Outlook, regardless of what the ID might point to now.
func TestOutlookDraftLeftoverWithoutEvidence(t *testing.T) {
	for _, reason := range []string{"legacy", "expired", "disabled", "revoked"} {
		t.Run(reason, func(t *testing.T) {
			ctx := t.Context()
			db := outlookTokenTestDB(t)
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			previous := outlookGraphBaseURL
			outlookGraphBaseURL = server.URL
			defer func() { outlookGraphBaseURL = previous }()
			h := &Handler{db: db, mailboxAuth: mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)}
			box := "sales@example.com"
			expires := time.Now().Add(time.Hour)
			scopes := mailauth.MicrosoftGrantScopes("https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite Mail.ReadWrite.Shared Mail.Send.Shared", true)
			if err := h.mailboxAuth.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "fixture", "", "Bearer", &expires, scopes); err != nil {
				t.Fatal(err)
			}
			if err := db.AddOutlookMailbox(ctx, "acc", "subject-id", box); err != nil {
				t.Fatal(err)
			}
			if reason == "disabled" {
				if err := db.SetSharedMailboxEnabled(ctx, "acc", box, false); err != nil {
					t.Fatal(err)
				}
			}
			if reason == "revoked" {
				if _, err := db.MarkOutlookConsentMissing(ctx, "acc"); err != nil {
					t.Fatal(err)
				}
			}
			job := storage.OutlookDraftLeftover{AccountID: "acc", ProviderMessageID: providers.GraphID(box, "old"), Since: time.Now().Add(-time.Hour)}
			if reason != "legacy" {
				job.Version = storage.OutlookDraftVersion{Subject: "subject-id", Mailbox: box, ID: "old", InternetMessageID: "<plan@example.com>", ChangeKey: "original", ETag: `"original"`}
			}
			if reason == "expired" {
				job.Since = time.Now().Add(-8 * 24 * time.Hour)
			}
			if err := db.SaveOutlookDraftLeftover(ctx, job); err != nil {
				t.Fatal(err)
			}
			h.runDueOutlookDraftLeftovers(ctx)
			if requests.Load() != 0 {
				t.Fatalf("unsafe remote work: %d requests", requests.Load())
			}
		})
	}
}

// A strong HTTP validator is required for the conditional operation.
// A changeKey or a weak OData annotation alone cannot protect DELETE.
func TestOutlookDraftLeftoverChecksRevision(t *testing.T) {
	for _, change := range []string{"unchanged", "changed", "sent", "wrong id", "wrong key", "missing version", "weak", "gone", "race", "disabled during read", "revoked during read", "reconnected", "expired"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			db := outlookTokenTestDB(t)
			const box = "sales@example.com"
			const key = "<plan@example.com>"
			const tag = `"original"`
			h := &Handler{db: db, mailboxAuth: mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)}
			expires := time.Now().Add(time.Hour)
			scopes := mailauth.MicrosoftGrantScopes("https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite Mail.ReadWrite.Shared Mail.Send.Shared", true)
			if err := h.mailboxAuth.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "fixture", "", "Bearer", &expires, scopes); err != nil {
				t.Fatal(err)
			}
			if err := db.AddOutlookMailbox(ctx, "acc", "subject-id", box); err != nil {
				t.Fatal(err)
			}
			var reads, attempts, deletes atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/users/"+box+"/messages/old" || r.Header.Get("Prefer") != `IdType="ImmutableId"` {
					t.Error("wrong Graph identity")
					http.NotFound(w, r)
					return
				}
				if r.Method == http.MethodDelete {
					attempts.Add(1)
					if r.Header.Get("If-Match") != tag {
						t.Error("unconditional draft deletion")
						w.WriteHeader(400)
						return
					}
					if change == "race" {
						w.WriteHeader(http.StatusPreconditionFailed)
						return
					}
					deletes.Add(1)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if r.Method != http.MethodGet {
					t.Error("unexpected Graph method")
					w.WriteHeader(400)
					return
				}
				reads.Add(1)
				version := tag
				item := map[string]any{"id": "old", "isDraft": true, "internetMessageId": key, "changeKey": "original"}
				switch change {
				case "gone":
					http.NotFound(w, r)
					return
				case "sent":
					item["isDraft"] = false
				case "wrong id":
					item["id"] = "other"
				case "wrong key":
					item["internetMessageId"] = "<other@example.com>"
				case "missing version":
					delete(item, "changeKey")
				case "changed":
					item["changeKey"] = "another"
				case "weak":
					version = "W/" + tag
				case "disabled during read":
					if err := db.SetSharedMailboxEnabled(ctx, "acc", box, false); err != nil {
						t.Error(err)
					}
				case "revoked during read":
					if _, err := db.MarkOutlookConsentMissing(ctx, "acc"); err != nil {
						t.Error(err)
					}
				}
				w.Header().Set("ETag", version)
				_ = json.NewEncoder(w).Encode(item)
			}))
			defer server.Close()
			previous := outlookGraphBaseURL
			outlookGraphBaseURL = server.URL
			defer func() { outlookGraphBaseURL = previous }()
			since := time.Now().Add(-time.Hour)
			if change == "expired" {
				since = time.Now().Add(-8 * 24 * time.Hour)
			}
			if change == "reconnected" {
				if _, err := db.Write().Exec("UPDATE accounts SET provider_account_id='another' WHERE id='acc'"); err != nil {
					t.Fatal(err)
				}
			}
			// Load the job from durable storage, as after a restart.
			raw, err := json.Marshal(map[string]any{"since": since, "version": map[string]string{
				"Subject": "subject-id", "Mailbox": box, "ID": "old", "InternetMessageID": key, "ChangeKey": "original", "ETag": tag,
			}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Write().Exec("INSERT INTO label_sync_state(account_id,provider_type,scope,cursor) VALUES('acc','outlook-draft-leftover',?,?)", providers.GraphID(box, "old"), string(raw)); err != nil {
				t.Fatal(err)
			}
			h.runDueOutlookDraftLeftovers(ctx)
			h.runDueOutlookDraftLeftovers(ctx)
			var wantReads, wantAttempts, wantDeletes int32
			if change != "expired" && change != "reconnected" {
				wantReads = 1
			}
			if change == "unchanged" || change == "race" {
				wantAttempts = 1
			}
			if change == "unchanged" {
				wantDeletes = 1
			}
			if reads.Load() != wantReads || attempts.Load() != wantAttempts || deletes.Load() != wantDeletes {
				t.Fatalf("reads %d, attempts %d, deletions %d", reads.Load(), attempts.Load(), deletes.Load())
			}
			if due, err := db.DueOutlookDraftLeftovers(ctx, time.Now().Add(24*time.Hour)); err != nil || len(due) != 0 {
				t.Fatal("terminal result was queued for another attempt")
			}
		})
	}
}
