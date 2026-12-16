package mailauth

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"time"
)

// An SMTP token is refreshed for Outlook's SMTP scope alone, never taken from
// the cached Graph token. A grant without SMTP sending asks Microsoft nothing.
func TestUserMicrosoftSMTPToken(t *testing.T) {
	var scopes []string
	f := newUserCredentialFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
		}
		scopes = append(scopes, r.FormValue("scope"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "smtp-token", "refresh_token": "rotated", "expires_in": 3600, "scope": microsoftSMTPScope})
	}))
	account := f.service.Account("alice", f.ids["outlook"])
	smtpToken := func() (string, error) {
		return account.GetMicrosoftSMTPTokenForAccount(t.Context(), f.ids["outlook"])
	}
	needsConsent := func() bool {
		t.Helper()
		needs, err := account.MicrosoftNeedsSMTPConsentForAccount(t.Context(), f.ids["outlook"])
		if err != nil {
			t.Fatal(err)
		}
		return needs
	}

	f.grant(t, "outlook", "mailbox-access", "refresh", false, strings.Join(append(microsoftGraphMailScopes(), microsoftGraphIMAPScope), " "))
	if _, err := smtpToken(); !errors.Is(err, ErrMicrosoftSMTPNotGranted) || !needsConsent() {
		t.Fatalf("SMTP token of a grant without SMTP.Send = %v", err)
	}
	if len(scopes) != 0 {
		t.Fatalf("asked Microsoft for %q for a grant without SMTP.Send", scopes)
	}

	f.grant(t, "outlook", "mailbox-access", "refresh", false, strings.Join(append(microsoftGraphMailScopes(), microsoftGraphSMTPScope), " "))
	if needsConsent() {
		t.Fatal("a grant with SMTP.Send needs the consent")
	}
	if token, err := smtpToken(); err != nil || token != "smtp-token" {
		t.Fatalf("SMTP token = %q %v; want a fresh token, not the cached Graph one", token, err)
	}
	if len(scopes) != 1 || scopes[0] != microsoftSMTPScope {
		t.Fatalf("asked for scopes %q, want only %s", scopes, microsoftSMTPScope)
	}
	if token, err := f.service.GetMicrosoftGraphMailTokenForUser(t.Context(), "alice", f.ids["outlook"]); err != nil || token != "mailbox-access" {
		t.Fatalf("mailbox token = %q %v, want the cached one kept", token, err)
	}
	if _, err := account.GetMicrosoftSMTPTokenForAccount(t.Context(), "another-account"); !errors.Is(err, storage.ErrAccountRoute) {
		t.Fatalf("another account's token: %v, want a route error", err)
	}
	if _, err := account.MicrosoftNeedsSMTPConsentForAccount(t.Context(), "another-account"); !errors.Is(err, storage.ErrAccountRoute) {
		t.Fatalf("another account's grant: %v, want a route error", err)
	}
}

func TestGrantAllowsSMTP(t *testing.T) {
	for granted, want := range map[string]bool{
		"": false,
		microsoftGraphMailScope + " " + microsoftGraphIMAPScope + " " + microsoftGraphMailboxSettingsScope: false,
		microsoftGraphMailScope + " " + microsoftGraphSMTPScope:                                            true,
		microsoftGraphMailScope + " " + microsoftSMTPScope:                                                 true,
		"mail.readwrite smtp.send":                                                                         true,
		"Mail.ReadWrite HTTPS://GRAPH.MICROSOFT.COM/SMTP.SEND":                                             true,
		"Mail.ReadWrite SMTP.SendAsApp":                                                                    false,
	} {
		if got := grantAllowsSMTP(granted); got != want {
			t.Errorf("grantAllowsSMTP(%q) = %v, want %v", granted, got, want)
		}
	}
}

// Allowing SMTP sending adds that one permission to what a device sign-in
// asks, under Graph's name, since Microsoft refuses to redeem a device code
// whose scopes name two services (AADSTS70011).
func TestMicrosoftSMTPDeviceSignInAddsOnlySMTPUnderGraph(t *testing.T) {
	base, smtp := microsoftDeviceSignInScopes(), microsoftSMTPDeviceSignInScopes()
	if !slices.Equal(smtp, append(slices.Clone(base), microsoftGraphSMTPScope)) {
		t.Fatalf("SMTP device scopes = %q, want %q and %s", smtp, base, microsoftGraphSMTPScope)
	}
	if slices.Contains(base, microsoftGraphSMTPScope) {
		t.Fatalf("a plain device sign-in asks for SMTP sending: %q", base)
	}
	for _, scope := range smtp {
		if strings.Contains(scope, "://") && !strings.HasPrefix(scope, "https://graph.microsoft.com/") {
			t.Errorf("SMTP device scopes name another service's %q", scope)
		}
	}
}

// An account of the shared database sends over SMTP only when its grant
// allows it. Its SMTP token is refreshed for Outlook's SMTP scope alone, the
// cached Graph token stays, and a grant without SMTP asks Microsoft nothing.
func TestMicrosoftSMTPTokenForAccount(t *testing.T) {
	manager, scopes := microsoftIMAPAccount(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "smtp-token", "refresh_token": "rotated-refresh-token", "token_type": "Bearer", "expires_in": 3600, "scope": microsoftSMTPScope})
	})
	ctx := t.Context()
	grant := func(granted ...string) {
		t.Helper()
		expiresAt := time.Now().Add(time.Hour)
		if err := manager.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "cached-graph-token", "refresh-token", "Bearer", &expiresAt, strings.Join(granted, " ")); err != nil {
			t.Fatalf("UpsertOAuthAccount() error = %v", err)
		}
	}
	check := func(wantNeeds, wantReconnectAsks bool) {
		t.Helper()
		if needs, err := manager.MicrosoftNeedsSMTPConsentForAccount(ctx, "acc"); err != nil || needs != wantNeeds {
			t.Fatalf("needs SMTP consent = %t, %v; want %t", needs, err, wantNeeds)
		}
		if asks, err := manager.MicrosoftReconnectAsksSMTP(ctx, "acc", false); err != nil || asks != wantReconnectAsks {
			t.Fatalf("a reconnect asks for SMTP = %t, %v; want %t", asks, err, wantReconnectAsks)
		}
		if asks, err := manager.MicrosoftReconnectAsksSMTP(ctx, "acc", true); err != nil || !asks {
			t.Fatalf("the mail access button asks for SMTP = %t, %v", asks, err)
		}
	}

	grant(append(microsoftGraphMailScopes(), microsoftGraphIMAPScope)...)
	check(true, false)
	if _, err := manager.GetMicrosoftSMTPTokenForAccount(ctx, "acc"); !errors.Is(err, ErrMicrosoftSMTPNotGranted) {
		t.Fatalf("SMTP token of a grant without SMTP.Send = %v", err)
	}
	if len(*scopes) != 0 {
		t.Fatalf("asked Microsoft for %q for a grant without SMTP.Send", *scopes)
	}

	grant(append(microsoftGraphMailScopes(), microsoftGraphSMTPScope)...)
	check(false, true)
	if token, err := manager.GetMicrosoftSMTPTokenForAccount(ctx, "acc"); err != nil || token != "smtp-token" {
		t.Fatalf("SMTP token = %q, %v; want a fresh token, not the cached Graph one", token, err)
	}
	if len(*scopes) != 1 || (*scopes)[0] != microsoftSMTPScope {
		t.Fatalf("asked for scopes %q, want only %s", *scopes, microsoftSMTPScope)
	}
	if graph, err := manager.GetMicrosoftGraphMailTokenForAccount(ctx, "acc"); err != nil || graph != "cached-graph-token" {
		t.Fatalf("Graph token = %q, %v; want the cached one kept", graph, err)
	}
	if needs, err := manager.MicrosoftNeedsSMTPConsentForAccount(ctx, "missing"); err != nil || needs {
		t.Fatalf("an account with no grant needs SMTP consent = %t, %v", needs, err)
	}
}
