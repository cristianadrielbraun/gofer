package mailauth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"golang.org/x/oauth2"
)

func TestRefreshTokenForScopesClassifiesPermanentAndTemporaryFailures(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		body       string
		retryAfter string
		code       string
		wantRetry  bool
	}{
		{name: "revoked refresh token", status: http.StatusBadRequest, body: `{"error":"invalid_grant","error_description":"refresh token revoked"}`, code: "invalid_grant"},
		{name: "temporary outage", status: http.StatusServiceUnavailable, body: `{"error":"temporarily_unavailable"}`, retryAfter: "60", code: "temporarily_unavailable", wantRetry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := refreshTokenForScopes(context.Background(), &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL}}, "refresh-token-secret", nil)
			if err == nil {
				t.Fatal("refreshTokenForScopes() error = nil")
			}
			var tokenErr *OAuthTokenError
			if !errors.As(err, &tokenErr) {
				t.Fatalf("error = %T %v, want OAuthTokenError", err, err)
			}
			if tokenErr.Code != tc.code || tokenErr.Status != tc.status {
				t.Fatalf("token error = %#v, want code=%q status=%d", tokenErr, tc.code, tc.status)
			}
			if strings.Contains(err.Error(), "refresh-token-secret") || strings.Contains(err.Error(), "revoked") {
				t.Fatalf("token error exposed secret/provider description: %v", err)
			}
			_, ok := tokenErr.RetryAfter()
			if ok != tc.wantRetry {
				t.Fatalf("RetryAfter() ok = %v, want %v", ok, tc.wantRetry)
			}
		})
	}
}

func TestGmailRefreshUsesEncryptedMigratedCredential(t *testing.T) {
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO users (id, username, username_normalized, name) VALUES ('owner', 'owner', 'owner', 'Owner');
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('gmail-account', 'owner', 'gmail', 'google-subject', 'owner@gmail.com');
		INSERT INTO oauth_accounts (
			id, account_id, provider, provider_account_id, access_token, refresh_token, scopes
		) VALUES (
			'legacy-google', 'gmail-account', 'google', 'google-subject',
			'expired-access-token', 'legacy-refresh-token', 'https://mail.google.com/'
		);`); err != nil {
		t.Fatalf("insert legacy Gmail credential: %v", err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm() error = %v", err)
		}
		if got := r.FormValue("grant_type"); got != "refresh_token" {
			t.Fatalf("grant_type = %q, want refresh_token", got)
		}
		if got := r.FormValue("refresh_token"); got != "legacy-refresh-token" {
			t.Fatalf("refresh_token = %q, want migrated credential", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"fresh-access-token","refresh_token":"rotated-refresh-token","token_type":"Bearer","expires_in":3600}`))
	}))
	defer server.Close()

	manager := New(&Config{GoogleClient: &oauth2.Config{
		ClientID: "client-id", ClientSecret: "client-secret",
		Endpoint: oauth2.Endpoint{TokenURL: server.URL},
	}}, db, testMailboxCredentialKey)
	if err := manager.SecureOAuthCredentials(ctx); err != nil {
		t.Fatalf("SecureOAuthCredentials() error = %v", err)
	}
	if token, err := manager.RefreshOAuthTokenForAccount(ctx, "gmail-account"); err != nil || token != "fresh-access-token" {
		t.Fatalf("RefreshOAuthTokenForAccount() = %q, %v", token, err)
	}
	stored := storedOAuthTokenRecord(
		t, manager, ctx, "gmail-account", providers.OAuthGoogle,
		"expired-access-token", "legacy-refresh-token", "fresh-access-token", "rotated-refresh-token",
	)
	if stored.AccessToken != "fresh-access-token" || stored.RefreshToken != "rotated-refresh-token" {
		t.Fatalf("refreshed credential = access:%q refresh:%q", stored.AccessToken, stored.RefreshToken)
	}
}

func TestGoogleCalendarTokenRequiresCalendarScope(t *testing.T) {
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO users (id, username, username_normalized, name)
		VALUES ('default', 'default', 'default', 'Default');
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('gmail-account', 'default', 'gmail', 'google-subject', 'person@gmail.com');`); err != nil {
		t.Fatalf("insert Gmail account: %v", err)
	}

	manager := New(&Config{GoogleClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
	expiresAt := time.Now().Add(time.Hour)
	if err := manager.UpsertOAuthAccount(ctx, "gmail-account", providers.OAuthGoogle, "google-subject", "gmail-token", "refresh-token", "Bearer", &expiresAt, "https://mail.google.com/"); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	if token, err := manager.GetGoogleCalendarTokenForAccount(ctx, "gmail-account"); err == nil || token != "" || !strings.Contains(err.Error(), "reconnect Google") {
		t.Fatalf("GetGoogleCalendarTokenForAccount() = %q, %v; want reconnect guidance", token, err)
	}

	if err := manager.UpsertOAuthAccount(ctx, "gmail-account", providers.OAuthGoogle, "google-subject", "calendar-token", "refresh-token", "Bearer", &expiresAt, GoogleCalendarReadOnlyScope); err != nil {
		t.Fatalf("UpsertOAuthAccount(calendar scope) error = %v", err)
	}
	token, err := manager.GetGoogleCalendarTokenForAccount(ctx, "gmail-account")
	if err != nil {
		t.Fatalf("GetGoogleCalendarTokenForAccount(calendar scope) error = %v", err)
	}
	if token != "calendar-token" {
		t.Fatalf("Google Calendar token = %q, want cached token", token)
	}
}

func TestMicrosoftGraphContactsTokenUsesGraphScopeAndPreservesCachedAccessToken(t *testing.T) {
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
		VALUES ('acc', 'default', 'outlook', 'subject-id', 'person@outlook.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	var gotScope string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm() error = %v", err)
		}
		gotScope = r.FormValue("scope")
		if got := r.FormValue("grant_type"); got != "refresh_token" {
			t.Fatalf("grant_type = %q, want refresh_token", got)
		}
		if got := r.FormValue("refresh_token"); got != "refresh-token" {
			t.Fatalf("refresh_token = %q, want refresh-token", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"graph.header.payload","refresh_token":"rotated-refresh-token","token_type":"Bearer","expires_in":3600}`))
	}))
	defer server.Close()

	manager := NewManager(&Config{
		MicrosoftClient: &oauth2.Config{
			ClientID:     "client-id",
			ClientSecret: "client-secret",
			Endpoint:     oauth2.Endpoint{TokenURL: server.URL},
		},
	}, db, testMailboxCredentialKey)
	expiresAt := time.Now().Add(time.Hour)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "cached-mail-token", "refresh-token", "Bearer", &expiresAt, microsoftGraphMailScope); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	token, err := manager.GetMicrosoftGraphContactsTokenForAccount(ctx, "acc")
	if err != nil {
		t.Fatalf("GetMicrosoftGraphContactsTokenForAccount() error = %v", err)
	}
	if token != "graph.header.payload" {
		t.Fatalf("token = %q, want graph token", token)
	}
	if gotScope != microsoftGraphContactsScope {
		t.Fatalf("scope = %q, want %q", gotScope, microsoftGraphContactsScope)
	}

	stored := storedOAuthTokenRecord(
		t, manager, ctx, "acc", providers.OAuthMicrosoft,
		"cached-mail-token", "refresh-token", "rotated-refresh-token",
	)
	if stored.AccessToken != "cached-mail-token" {
		t.Fatalf("stored access token = %q, want cached access token preserved", stored.AccessToken)
	}
	if stored.RefreshToken != "rotated-refresh-token" {
		t.Fatalf("stored refresh token = %q, want rotated refresh token", stored.RefreshToken)
	}
}

func TestMicrosoftGraphCalendarTokenUsesCalendarScopeAndPreservesCachedAccessToken(t *testing.T) {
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
		VALUES ('acc', 'default', 'outlook', 'subject-id', 'person@outlook.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	manager := NewManager(&Config{MicrosoftClient: &oauth2.Config{}}, db, testMailboxCredentialKey)
	expiresAt := time.Now().Add(time.Hour)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "cached-calendar-token", "refresh-token", "Bearer", &expiresAt, microsoftGraphCalendarScope); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	token, err := manager.GetMicrosoftGraphCalendarTokenForAccount(ctx, "acc")
	if err != nil {
		t.Fatalf("GetMicrosoftGraphCalendarTokenForAccount() error = %v", err)
	}
	if token != "cached-calendar-token" {
		t.Fatalf("token = %q, want cached calendar token", token)
	}
}

func TestMicrosoftGraphMailTokenUsesGraphMailSendAndMailboxSettingsScopesAndPreservesCachedAccessToken(t *testing.T) {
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
		VALUES ('acc', 'default', 'outlook', 'subject-id', 'person@outlook.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	var gotScope string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm() error = %v", err)
		}
		gotScope = r.FormValue("scope")
		if got := r.FormValue("grant_type"); got != "refresh_token" {
			t.Fatalf("grant_type = %q, want refresh_token", got)
		}
		if got := r.FormValue("refresh_token"); got != "refresh-token" {
			t.Fatalf("refresh_token = %q, want refresh-token", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"graph-mail-token","refresh_token":"rotated-refresh-token","token_type":"Bearer","expires_in":3600}`))
	}))
	defer server.Close()

	manager := NewManager(&Config{
		MicrosoftClient: &oauth2.Config{
			ClientID:     "client-id",
			ClientSecret: "client-secret",
			Endpoint:     oauth2.Endpoint{TokenURL: server.URL},
		},
	}, db, testMailboxCredentialKey)
	expiresAt := time.Now().Add(time.Hour)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "cached-contacts-token", "refresh-token", "Bearer", &expiresAt, microsoftGraphContactsScope); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	token, err := manager.GetMicrosoftGraphMailTokenForAccount(ctx, "acc")
	if err != nil {
		t.Fatalf("GetMicrosoftGraphMailTokenForAccount() error = %v", err)
	}
	if token != "graph-mail-token" {
		t.Fatalf("token = %q, want graph mail token", token)
	}
	if gotScope != strings.Join(microsoftGraphMailScopes(), " ") {
		t.Fatalf("scope = %q, want Graph mail scopes", gotScope)
	}
	if !strings.Contains(gotScope, microsoftGraphMailScope) {
		t.Fatalf("scope = %q, want Graph mail scope", gotScope)
	}
	if !strings.Contains(gotScope, microsoftGraphMailSendScope) {
		t.Fatalf("scope = %q, want Graph mail send scope", gotScope)
	}
	if !strings.Contains(gotScope, microsoftGraphMailboxSettingsScope) {
		t.Fatalf("scope = %q, want Graph mailbox settings scope", gotScope)
	}

	stored := storedOAuthTokenRecord(
		t, manager, ctx, "acc", providers.OAuthMicrosoft,
		"cached-contacts-token", "refresh-token", "rotated-refresh-token",
	)
	if stored.AccessToken != "cached-contacts-token" {
		t.Fatalf("stored access token = %q, want cached access token preserved", stored.AccessToken)
	}
	if stored.RefreshToken != "rotated-refresh-token" {
		t.Fatalf("stored refresh token = %q, want rotated refresh token", stored.RefreshToken)
	}
}

func TestMicrosoftGraphMailTokenUsesFreshCachedGraphAccessToken(t *testing.T) {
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
		VALUES ('acc', 'default', 'outlook', 'subject-id', 'person@outlook.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	manager := NewManager(&Config{}, db, testMailboxCredentialKey)
	expiresAt := time.Now().Add(time.Hour)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "cached-graph-token", "refresh-token", "Bearer", &expiresAt, strings.Join(microsoftAccountTokenScopes(), " ")); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	token, err := manager.GetMicrosoftGraphMailTokenForAccount(ctx, "acc")
	if err != nil {
		t.Fatalf("GetMicrosoftGraphMailTokenForAccount() error = %v", err)
	}
	if token != "cached-graph-token" {
		t.Fatalf("token = %q, want cached graph token", token)
	}
}

func TestGetOAuthTokenForOutlookUsesGraphMailScopesAndPreservesStoredAccess(t *testing.T) {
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
		VALUES ('acc', 'default', 'outlook', 'subject-id', 'person@outlook.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	var gotScope string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm() error = %v", err)
		}
		gotScope = r.FormValue("scope")
		if got := r.FormValue("refresh_token"); got != "refresh-token" {
			t.Fatalf("refresh_token = %q, want refresh-token", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"graph-mail-token","refresh_token":"rotated-mail-refresh-token","token_type":"Bearer","expires_in":3600,"scope":"https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite"}`))
	}))
	defer server.Close()

	manager := NewManager(&Config{
		MicrosoftClient: &oauth2.Config{
			ClientID:     "client-id",
			ClientSecret: "client-secret",
			Endpoint:     oauth2.Endpoint{TokenURL: server.URL},
		},
	}, db, testMailboxCredentialKey)
	expiresAt := time.Now().Add(time.Hour)
	if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "graph-token", "refresh-token", "Bearer", &expiresAt, microsoftGraphContactsScope); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}

	token, err := manager.GetOAuthTokenForAccount(ctx, "acc")
	if err != nil {
		t.Fatalf("GetOAuthTokenForAccount() error = %v", err)
	}
	if token != "graph-mail-token" {
		t.Fatalf("token = %q, want Graph mail token", token)
	}
	if gotScope != strings.Join(microsoftGraphMailScopes(), " ") {
		t.Fatalf("scope = %q, want Graph mail scopes", gotScope)
	}

	stored := storedOAuthTokenRecord(
		t, manager, ctx, "acc", providers.OAuthMicrosoft,
		"graph-token", "refresh-token", "rotated-mail-refresh-token",
	)
	if stored.AccessToken != "graph-token" {
		t.Fatalf("stored access token = %q, want existing access token preserved", stored.AccessToken)
	}
	if stored.RefreshToken != "rotated-mail-refresh-token" {
		t.Fatalf("stored refresh token = %q, want rotated refresh token", stored.RefreshToken)
	}
	if stored.Scopes != microsoftGraphContactsScope {
		t.Fatalf("stored scopes = %q, want existing scopes preserved", stored.Scopes)
	}
}

func TestMicrosoftGraphContactsTokenRejectsNonOutlookAccount(t *testing.T) {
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
		VALUES ('gmail_acc', 'default', 'gmail', 'subject-id', 'person@gmail.com')`); err != nil {
		t.Fatalf("insert account: %v", err)
	}

	manager := NewManager(&Config{}, db, testMailboxCredentialKey)
	_, err = manager.GetMicrosoftGraphContactsTokenForAccount(ctx, "gmail_acc")
	if err == nil || !strings.Contains(err.Error(), "not an Outlook account") {
		t.Fatalf("error = %v, want non-Outlook account rejection", err)
	}
}

func TestMicrosoftSharedConsentRefreshRefusal(t *testing.T) {
	ctx := t.Context()
	ordinary := strings.Join(microsoftGraphMailScopes(), " ")
	shared := strings.Join(withSharedMailScopes(microsoftGraphMailScopes(), true), " ")
	if MicrosoftGrantScopes(shared, false) != ordinary {
		t.Fatal("ordinary sign-in kept a prior shared grant")
	}
	for _, managed := range []bool{false, true} {
		var requests []string
		endpoint := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			scope := r.FormValue("scope")
			requests = append(requests, scope)
			w.Header().Set("Content-Type", "application/json")
			if scope == shared {
				http.Error(w, `{"error":"invalid_scope"}`, 400)
				return
			}
			if scope != ordinary {
				t.Error("wrong Graph token request")
			}
			_, _ = w.Write([]byte(`{"access_token":"personal","expires_in":3600,"scope":"` + ordinary + `"}`))
		})
		var grant interface {
			GetMicrosoftGraphMailTokenForAccount(context.Context, string) (string, error)
			MicrosoftSharedEnabled(context.Context, string) bool
		}
		id := "acc"
		if managed {
			f := newUserCredentialFixture(t, endpoint)
			f.grant(t, "outlook", "old", "refresh", true, MicrosoftGrantScopes(shared, true))
			id = f.ids["outlook"]
			grant = f.service.Account("alice", id)
		} else {
			db, err := storage.New(filepath.Join(t.TempDir(), "mail.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.Write().Exec(`INSERT OR IGNORE INTO users(id,username,username_normalized) VALUES('default','default','default');
		INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address) VALUES('acc','default','outlook','subject','alex@example.com')`); err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(endpoint)
			t.Cleanup(server.Close)
			m := NewManager(&Config{MicrosoftClient: &oauth2.Config{Endpoint: oauth2.Endpoint{TokenURL: server.URL}}}, db, testMailboxCredentialKey)
			expired := time.Now().Add(-time.Hour)
			if err := m.UpsertOAuthAccount(ctx, id, providers.OAuthMicrosoft, "subject", "old", "refresh", "Bearer", &expired, MicrosoftGrantScopes(shared, true)); err != nil {
				t.Fatal(err)
			}
			grant = m
		}
		if !grant.MicrosoftSharedEnabled(ctx, id) {
			t.Fatal("missing initial shared consent")
		}
		token, err := grant.GetMicrosoftGraphMailTokenForAccount(ctx, id)
		if err != nil || token != "personal" || len(requests) != 2 || requests[0] != shared || requests[1] != ordinary {
			t.Fatalf("managed=%v personal refresh failed: %v %v", managed, requests, err)
		}
		if grant.MicrosoftSharedEnabled(ctx, id) {
			t.Errorf("managed=%v retained refused grant", managed)
		}
	}
}

// A tenant can return previously granted permissions on unrelated token
// refreshes. Neither a service refresh nor a stale account may opt in.
func TestMicrosoftSharedGrantRequiresAccountOptIn(t *testing.T) {
	ctx := t.Context()
	ordinary := strings.Join(microsoftGraphMailScopes(), " ") + " " + microsoftGraphSMTPScope
	extra := ordinary + " Mail.ReadWrite.Shared Mail.Send.Shared"
	token := (&oauth2.Token{AccessToken: "refreshed"}).WithExtra(map[string]any{"scope": extra})
	t.Run("managed service", func(t *testing.T) {
		f := newUserCredentialFixture(t, http.NotFoundHandler())
		// Pre-upgrade sign-ins stored the provider response verbatim.
		f.grant(t, "outlook", "account", "refresh", false, extra)
		id := f.ids["outlook"]
		if f.service.MicrosoftSharedEnabled(ctx, "alice", id) {
			t.Error("legacy grant enabled shared mail")
		}
		record, err := f.service.load(ctx, "alice", id)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.service.publishServiceRefresh(ctx, record, token); err != nil {
			t.Fatal(err)
		}
		if f.service.MicrosoftSharedEnabled(ctx, "alice", id) {
			t.Fatal("service refresh enabled shared mail")
		}
		if needed, err := f.service.MicrosoftNeedsSMTPConsentForUser(ctx, "alice", id); err != nil || needed {
			t.Fatalf("SMTP grant lost: %v", err)
		}
	})
	t.Run("shared database", func(t *testing.T) {
		db, err := storage.New(filepath.Join(t.TempDir(), "mail.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if _, err := db.Write().Exec(`INSERT OR IGNORE INTO users(id,username,username_normalized) VALUES('default','default','default');
          INSERT INTO accounts(id,user_id,provider,provider_account_id,email_address) VALUES('acc','default','outlook','subject','alex@example.com')`); err != nil {
			t.Fatal(err)
		}
		m := NewManager(&Config{}, db, testMailboxCredentialKey)
		save := func(scopes string) {
			t.Helper()
			if err := m.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject", "account", "refresh", "Bearer", nil, scopes); err != nil {
				t.Fatal(err)
			}
		}
		save(extra)
		if m.MicrosoftSharedEnabled(ctx, "acc") {
			t.Error("legacy grant enabled shared mail")
		}
		save(ordinary)
		record, err := m.oauthTokenForAccount(ctx, "acc", providers.OAuthMicrosoft)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.storeOAuthAccessToken(ctx, record.ID, token); err != nil {
			t.Fatal(err)
		}
		if m.MicrosoftSharedEnabled(ctx, "acc") {
			t.Error("ordinary refresh enabled shared mail")
		}
		save(MicrosoftGrantScopes(extra, true))
		if _, err := db.Write().Exec(`UPDATE accounts SET provider_account_id='other' WHERE id='acc'`); err != nil {
			t.Fatal(err)
		}
		if m.MicrosoftSharedEnabled(ctx, "acc") {
			t.Error("access followed another subject")
		}
	})
}
