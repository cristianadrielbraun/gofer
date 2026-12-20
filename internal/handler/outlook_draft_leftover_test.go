package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"golang.org/x/oauth2"
)

// A draft left behind in the mailbox its From moved it out of is removed on a
// later try when Outlook refuses the first one, so sync doesn't bring it back
// as a second draft with the same Message-ID.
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

	h.removeOutlookDraftLeftover(ctx, storage.OutlookDraftLeftover{AccountID: "acc", ProviderMessageID: "old-draft"})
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
