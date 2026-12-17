package mailauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestMicrosoftAccountInfoFromIDToken(t *testing.T) {
	idToken := testMicrosoftIDToken(t, map[string]any{
		"aud":                "client-id",
		"exp":                time.Now().Add(time.Hour).Unix(),
		"sub":                "subject-id",
		"preferred_username": "person@outlook.com",
		"name":               "Person Outlook",
	})

	info, err := microsoftAccountInfoFromIDToken(idToken, "client-id", time.Now())
	if err != nil {
		t.Fatalf("parse microsoft id token: %v", err)
	}
	if got := info.ProviderAccountID(); got != "subject-id" {
		t.Fatalf("provider account id = %q, want subject-id", got)
	}
	if got := info.EmailAddress(); got != "person@outlook.com" {
		t.Fatalf("email address = %q, want person@outlook.com", got)
	}
	if info.Name != "Person Outlook" {
		t.Fatalf("name = %q, want Person Outlook", info.Name)
	}
}

func TestMicrosoftAccountInfoFromIDTokenRejectsAudienceMismatch(t *testing.T) {
	idToken := testMicrosoftIDToken(t, map[string]any{
		"aud":                "other-client",
		"exp":                time.Now().Add(time.Hour).Unix(),
		"sub":                "subject-id",
		"preferred_username": "person@outlook.com",
	})

	_, err := microsoftAccountInfoFromIDToken(idToken, "client-id", time.Now())
	if err == nil || !strings.Contains(err.Error(), "audience mismatch") {
		t.Fatalf("error = %v, want audience mismatch", err)
	}
}

func TestMicrosoftAccountOAuthURLForcesConsentForContacts(t *testing.T) {
	manager := New(&Config{
		BaseURL: "https://gofer.example",
		MicrosoftClient: &oauth2.Config{
			ClientID:    "client-id",
			RedirectURL: "https://gofer.example/auth/microsoft/mailbox/callback",
			Scopes:      microsoftAccountTokenScopes(),
			Endpoint:    oauth2.Endpoint{AuthURL: "https://login.example/authorize"},
		},
	}, nil, testMailboxCredentialKey)

	rawURL := manager.MicrosoftAccountOAuthURL("state-value", false)
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse auth url: %v", err)
	}
	values := parsed.Query()
	if got := values.Get("prompt"); got != "consent" {
		t.Fatalf("prompt = %q, want consent", got)
	}
	for _, scope := range []string{microsoftGraphContactsScope, microsoftGraphCalendarWriteScope, microsoftGraphMailScope, microsoftGraphMailSendScope, microsoftGraphMailboxSettingsScope} {
		if !strings.Contains(values.Get("scope"), scope) {
			t.Fatalf("scope = %q, want Graph scope %q", values.Get("scope"), scope)
		}
	}
	// IMAP is only for watching folders in real time; mail is still sent
	// through Graph.
	if !strings.Contains(values.Get("scope"), microsoftIMAPScope) {
		t.Fatalf("scope = %q, want the IMAP scope for real-time folders", values.Get("scope"))
	}
	if strings.Contains(values.Get("scope"), "outlook.office.com/SMTP") {
		t.Fatalf("scope = %q, must not request the Outlook SMTP scope", values.Get("scope"))
	}
}

func TestExchangeMicrosoftAccountCodeRequestsGraphMailScopes(t *testing.T) {
	ctx := context.Background()
	var gotScope string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatalf("ParseForm() error = %v", err)
		}
		gotScope = r.FormValue("scope")
		if got := r.FormValue("grant_type"); got != "authorization_code" {
			t.Fatalf("grant_type = %q, want authorization_code", got)
		}
		if got := r.FormValue("code"); got != "auth-code" {
			t.Fatalf("code = %q, want auth-code", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"graph-token","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600,"scope":"https://graph.microsoft.com/Contacts.ReadWrite https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send https://graph.microsoft.com/MailboxSettings.ReadWrite"}`))
	}))
	defer server.Close()

	manager := New(&Config{
		BaseURL: "https://gofer.example",
		MicrosoftClient: &oauth2.Config{
			ClientID:     "client-id",
			ClientSecret: "client-secret",
			RedirectURL:  "https://gofer.example/auth/microsoft/mailbox/callback",
			Endpoint:     oauth2.Endpoint{TokenURL: server.URL},
		},
	}, nil, testMailboxCredentialKey)

	token, err := manager.ExchangeMicrosoftAccountCode(ctx, "auth-code", false)
	if err != nil {
		t.Fatalf("ExchangeMicrosoftAccountCode() error = %v", err)
	}
	if token.AccessToken != "graph-token" {
		t.Fatalf("access token = %q, want graph-token", token.AccessToken)
	}
	if gotScope != strings.Join(microsoftAccountTokenExchangeScopes(), " ") {
		t.Fatalf("scope = %q, want Microsoft token exchange scopes", gotScope)
	}
}

func testMicrosoftIDToken(t *testing.T, payload map[string]any) string {
	t.Helper()
	header, err := json.Marshal(map[string]any{"alg": "none"})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(body) + "."
}

func TestMicrosoftSharedMailConsentIsBoundToReconnect(t *testing.T) {
	m := New(&Config{MicrosoftClient: &oauth2.Config{ClientID: "app", Scopes: microsoftAccountTokenScopes(), Endpoint: oauth2.Endpoint{AuthURL: "https://login.example/authorize"}}}, nil, testMailboxCredentialKey)
	for _, shared := range []bool{false, true, false} {
		u, err := url.Parse(m.MicrosoftAccountOAuthURL("state", shared))
		if err != nil {
			t.Fatal(err)
		}
		for _, scope := range []string{"Mail.ReadWrite.Shared", "Mail.Send.Shared"} {
			if strings.Contains(u.Query().Get("scope"), scope) != shared {
				t.Fatalf("shared=%t scopes=%q", shared, u.Query().Get("scope"))
			}
		}
	}
	for _, test := range []struct {
		tenant, scopes string
		ok             bool
	}{
		{"", "Mail.ReadWrite.Shared Mail.Send.Shared", false},
		{"9188040d-6c67-4c5b-b112-36a304b66dad", "Mail.ReadWrite.Shared Mail.Send.Shared", false},
		{"11111111-2222-4333-8444-555555555555", "Mail.Send.Shared", false},
		{"11111111-2222-4333-8444-555555555555", "Mail.ReadWrite.Shared Mail.Send.Shared", true},
	} {
		token := (&oauth2.Token{AccessToken: "fixture"}).WithExtra(map[string]any{"scope": test.scopes, "id_token": testMicrosoftIDToken(t, map[string]any{"aud": "app", "exp": time.Now().Add(time.Hour).Unix(), "tid": test.tenant, "sub": "subject", "email": "alex@example.com"})})
		info, err := m.GetMicrosoftAccountInfo(t.Context(), token)
		if err != nil {
			t.Fatal(err)
		}
		if info.SharedMailGranted(token) != test.ok {
			t.Fatalf("grant for tenant %q scopes %q", test.tenant, test.scopes)
		}
	}
}
