package auth

import (
	"slices"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// The Sign-in page learns which providers are set up, what's missing from
// those set up in part, which LoadConfig leaves off, and where each one
// sends people back.
func TestSignInProvidersSayWhatsSetUpAndWhatsMissing(t *testing.T) {
	for _, name := range []string{"GOFER_GOOGLE_LOGIN_CLIENT_ID", "GOFER_GOOGLE_LOGIN_CLIENT_SECRET", "GOFER_MICROSOFT_LOGIN_CLIENT_ID",
		"GOFER_MICROSOFT_LOGIN_CLIENT_SECRET", "GOFER_MICROSOFT_LOGIN_TENANT", "GOFER_OIDC_LOGIN_ISSUER", "GOFER_OIDC_LOGIN_CLIENT_ID",
		"GOFER_OIDC_LOGIN_CLIENT_SECRET", "GOFER_OIDC_LOGIN_NAME"} {
		t.Setenv(name, "")
	}
	byMethod := func(cfg *Config) map[string]SignInProviderSetup {
		found := map[string]SignInProviderSetup{}
		for _, p := range cfg.SignInProviders {
			found[p.Method] = p
		}
		return found
	}

	cfg := LoadConfig("https://mail.example.test")
	for method, p := range byMethod(cfg) {
		if p.Ready || len(p.Missing) > 0 || len(p.Settings) == 0 {
			t.Fatalf("%s with nothing set = %+v, want not set up, nothing missing", method, p)
		}
	}
	if got := cfg.PasskeyDomain(); got != "mail.example.test" {
		t.Fatalf("passkeys are for %q", got)
	}

	t.Setenv("GOFER_GOOGLE_LOGIN_CLIENT_ID", "google-client.example")
	t.Setenv("GOFER_GOOGLE_LOGIN_CLIENT_SECRET", "google-secret")
	t.Setenv("GOFER_MICROSOFT_LOGIN_CLIENT_ID", "microsoft-client")
	t.Setenv("GOFER_OIDC_LOGIN_CLIENT_ID", "oidc-client")
	t.Setenv("GOFER_OIDC_LOGIN_CLIENT_SECRET", "oidc-secret")
	t.Setenv("GOFER_OIDC_LOGIN_ISSUER", "http://id.example.test")
	cfg = LoadConfig("https://mail.example.test")
	providers := byMethod(cfg)

	google := providers[policy.SignInGoogle]
	if !google.Ready || google.ClientID != "google-client.example" || !google.SecretSet || google.CallbackURL != "https://mail.example.test/auth/google/login/callback" || cfg.GoogleLoginClient == nil {
		t.Fatalf("Google = %+v", google)
	}
	microsoft := providers[policy.SignInMicrosoft]
	if microsoft.Ready || !slices.Equal(microsoft.Missing, []string{"GOFER_MICROSOFT_LOGIN_CLIENT_SECRET"}) || microsoft.Tenant != "common" || cfg.MicrosoftLoginClient != nil {
		t.Fatalf("Microsoft without a secret = %+v", microsoft)
	}
	// An issuer that isn't https is as good as missing, as LoadConfig sees it.
	oidc := providers[policy.SignInOIDC]
	if oidc.Ready || !slices.Equal(oidc.Missing, []string{"GOFER_OIDC_LOGIN_ISSUER"}) || cfg.OIDCLoginClient != nil {
		t.Fatalf("OpenID Connect with an http issuer = %+v", oidc)
	}
}
