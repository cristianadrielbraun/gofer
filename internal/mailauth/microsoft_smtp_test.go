package mailauth

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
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
