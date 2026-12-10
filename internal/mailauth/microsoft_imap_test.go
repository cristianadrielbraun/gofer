package mailauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"golang.org/x/oauth2"
)

// A Microsoft sign-in asks to allow IMAP too, but redeems the sign-in for a
// Graph token: Microsoft gives a token for one resource at a time.
func TestMicrosoftSignInAllowsIMAPButRedeemsForGraph(t *testing.T) {
	if !slices.Contains(microsoftAccountTokenScopes(), microsoftIMAPScope) {
		t.Fatalf("sign-in scopes %v don't ask for IMAP", microsoftAccountTokenScopes())
	}
	for _, scope := range microsoftAccountTokenExchangeScopes() {
		if strings.HasPrefix(scope, "https://outlook.office.com/") {
			t.Fatalf("redeeming the sign-in asks for %s, want Graph scopes only", scope)
		}
	}
}

// microsoftIMAPAccount is a shared-mode Outlook account with a cached Graph
// token, whose token endpoint answers with answer.
func microsoftIMAPAccount(t *testing.T, answer http.HandlerFunc) (*Manager, *[]string) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', 'outlook', 'subject-id', 'alex@example.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	var scopes []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm() error = %v", err)
		}
		scopes = append(scopes, r.FormValue("scope"))
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	manager := NewManager(&Config{MicrosoftClient: &oauth2.Config{ClientID: "client-id", Endpoint: oauth2.Endpoint{TokenURL: server.URL}}}, db, testMailboxCredentialKey)
	expiresAt := time.Now().Add(time.Hour)
	// The stored grant lists every scope asked for, IMAP's too, so only the
	// rule that IMAP never uses the cached token keeps Graph's from serving.
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "cached-graph-token", "refresh-token", "Bearer", &expiresAt, strings.Join(microsoftAccountTokenScopes(), " ")); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}
	return manager, &scopes
}

// The IMAP token is asked for with the IMAP scope alone, never taken from
// the cached Graph token, and the Graph token stays cached.
func TestMicrosoftIMAPTokenIsAskedForOnItsOwn(t *testing.T) {
	manager, scopes := microsoftIMAPAccount(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "imap-token", "refresh_token": "rotated-refresh-token", "token_type": "Bearer", "expires_in": 3600, "scope": microsoftIMAPScope})
	})
	ctx := context.Background()
	token, err := manager.GetMicrosoftIMAPTokenForAccount(ctx, "acc")
	if err != nil || token != "imap-token" {
		t.Fatalf("GetMicrosoftIMAPTokenForAccount() = %q, %v; want the IMAP token", token, err)
	}
	if len(*scopes) != 1 || (*scopes)[0] != microsoftIMAPScope {
		t.Fatalf("asked for scopes %q, want only %s", *scopes, microsoftIMAPScope)
	}
	if graph, err := manager.GetMicrosoftGraphMailTokenForAccount(ctx, "acc"); err != nil || graph != "cached-graph-token" {
		t.Fatalf("Graph token = %q, %v; want the cached one kept", graph, err)
	}
}

// An account whose sign-in never allowed IMAP is told to sign in again.
// Other failures, such as Microsoft being unavailable, are not that.
func TestMicrosoftIMAPTokenWithoutConsentAsksToSignInAgain(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		signIn     bool
	}{
		{"consent missing", `{"error":"invalid_grant","error_description":"AADSTS65001: The user or administrator has not consented to use the application."}`, true},
		{"scope not granted", `{"error":"invalid_grant","error_description":"AADSTS70000: The request was denied because one or more scopes requested are unauthorized or expired."}`, true},
		{"server busy", `{"error":"temporarily_unavailable","error_description":"AADSTS50196: The server terminated an operation."}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager, _ := microsoftIMAPAccount(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tc.body))
			})
			_, err := manager.GetMicrosoftIMAPTokenForAccount(context.Background(), "acc")
			if err == nil {
				t.Fatal("GetMicrosoftIMAPTokenForAccount() succeeded")
			}
			if got := errors.Is(err, ErrMicrosoftIMAPNotGranted); got != tc.signIn {
				t.Fatalf("asks to sign in again = %t, want %t (%v)", got, tc.signIn, err)
			}
		})
	}
}

// For an owner's account the IMAP token is asked for on its own too, and
// neither the cached mailbox token nor a missing consent is mistaken.
func TestUserMicrosoftIMAPToken(t *testing.T) {
	var consent bool
	var scopes []string
	f := newUserCredentialFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		scopes = append(scopes, r.FormValue("scope"))
		w.Header().Set("Content-Type", "application/json")
		if !consent {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"AADSTS65001: The user or administrator has not consented to use the application."}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "imap-token", "refresh_token": "rotated", "expires_in": 3600, "scope": microsoftIMAPScope})
	}))
	f.grant(t, "outlook", "mailbox-access", "refresh", false, strings.Join(append(microsoftGraphMailScopes(), microsoftIMAPScope), " "))
	account := f.service.Account("alice", f.ids["outlook"])

	if _, err := account.GetMicrosoftIMAPTokenForAccount(t.Context(), f.ids["outlook"]); !errors.Is(err, ErrMicrosoftIMAPNotGranted) {
		t.Fatalf("without consent: %v, want ErrMicrosoftIMAPNotGranted", err)
	}
	consent = true
	if token, err := account.GetMicrosoftIMAPTokenForAccount(t.Context(), f.ids["outlook"]); err != nil || token != "imap-token" {
		t.Fatalf("with consent: %q %v, want the IMAP token", token, err)
	}
	if len(scopes) != 2 || scopes[0] != microsoftIMAPScope || scopes[1] != microsoftIMAPScope {
		t.Fatalf("asked for scopes %q, want the IMAP scope each time", scopes)
	}
	if token, err := f.service.GetMicrosoftGraphMailTokenForUser(t.Context(), "alice", f.ids["outlook"]); err != nil || token != "mailbox-access" {
		t.Fatalf("mailbox token = %q %v, want the cached one kept", token, err)
	}
	if _, err := f.service.Account("alice", f.ids["outlook"]).GetMicrosoftIMAPTokenForAccount(t.Context(), "another-account"); !errors.Is(err, storage.ErrAccountRoute) {
		t.Fatalf("another account's token: %v, want a route error", err)
	}
}
