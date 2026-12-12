package auth

import (
	"os"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// SignInProviderSetup is how the server is set up for one way to sign in
// through another provider, as the console's Sign-in page shows it. Secrets
// are only reported as set.
type SignInProviderSetup struct {
	// Method is the policy's name for it (policy.SignInGoogle, …).
	Method string
	// Ready is set when every setting it needs is there and valid.
	Ready bool
	// Settings are the environment settings that set it up.
	Settings []string
	// Missing are the settings still missing or not valid, when some of
	// them are set; when none is, it's simply not set up.
	Missing     []string
	ClientID    string
	SecretSet   bool
	CallbackURL string
	// Tenant is Microsoft's tenant; Issuer and Name are the OpenID Connect
	// provider's address and the name on the sign-in page.
	Tenant string
	Issuer string
	Name   string
}

// loadSignInProviders reads how Google, Microsoft and OpenID Connect sign-in
// are set up, in that order, including what's missing from the ones set up
// only in part, which LoadConfig leaves off without a word.
func loadSignInProviders(baseURL string) []SignInProviderSetup {
	env := func(name string) string { return strings.TrimSpace(os.Getenv(name)) }
	provider := func(method, callback string, settings []string, required map[string]bool) SignInProviderSetup {
		setup := SignInProviderSetup{Method: method, Settings: settings, CallbackURL: baseURL + callback}
		any := false
		for _, name := range settings {
			if env(name) != "" {
				any = true
			}
		}
		for _, name := range settings {
			if required[name] && env(name) == "" {
				setup.Missing = append(setup.Missing, name)
			}
		}
		if !any {
			setup.Missing = nil
		}
		return setup
	}

	google := provider(policy.SignInGoogle, googleLoginCallbackPath,
		[]string{"GOFER_GOOGLE_LOGIN_CLIENT_ID", "GOFER_GOOGLE_LOGIN_CLIENT_SECRET"},
		map[string]bool{"GOFER_GOOGLE_LOGIN_CLIENT_ID": true, "GOFER_GOOGLE_LOGIN_CLIENT_SECRET": true})
	google.ClientID, google.SecretSet = env("GOFER_GOOGLE_LOGIN_CLIENT_ID"), env("GOFER_GOOGLE_LOGIN_CLIENT_SECRET") != ""

	microsoft := provider(policy.SignInMicrosoft, microsoftLoginCallbackPath,
		[]string{"GOFER_MICROSOFT_LOGIN_CLIENT_ID", "GOFER_MICROSOFT_LOGIN_CLIENT_SECRET", "GOFER_MICROSOFT_LOGIN_TENANT"},
		map[string]bool{"GOFER_MICROSOFT_LOGIN_CLIENT_ID": true, "GOFER_MICROSOFT_LOGIN_CLIENT_SECRET": true})
	microsoft.ClientID, microsoft.SecretSet = env("GOFER_MICROSOFT_LOGIN_CLIENT_ID"), env("GOFER_MICROSOFT_LOGIN_CLIENT_SECRET") != ""
	microsoft.Tenant = normalizeMicrosoftLoginTenant(os.Getenv("GOFER_MICROSOFT_LOGIN_TENANT"))
	if microsoft.Tenant == "" && (microsoft.ClientID != "" || microsoft.SecretSet) {
		microsoft.Missing = append(microsoft.Missing, "GOFER_MICROSOFT_LOGIN_TENANT")
	}

	oidc := provider(policy.SignInOIDC, oidcLoginCallbackPath,
		[]string{"GOFER_OIDC_LOGIN_ISSUER", "GOFER_OIDC_LOGIN_CLIENT_ID", "GOFER_OIDC_LOGIN_CLIENT_SECRET", "GOFER_OIDC_LOGIN_NAME"},
		map[string]bool{"GOFER_OIDC_LOGIN_ISSUER": true, "GOFER_OIDC_LOGIN_CLIENT_ID": true, "GOFER_OIDC_LOGIN_CLIENT_SECRET": true})
	oidc.ClientID, oidc.SecretSet = env("GOFER_OIDC_LOGIN_CLIENT_ID"), env("GOFER_OIDC_LOGIN_CLIENT_SECRET") != ""
	oidc.Issuer = normalizeOIDCLoginIssuer(os.Getenv("GOFER_OIDC_LOGIN_ISSUER"))
	oidc.Name = normalizeOIDCLoginName(os.Getenv("GOFER_OIDC_LOGIN_NAME"))
	// An issuer that's set but not a valid https address is missing too.
	if oidc.Issuer == "" && env("GOFER_OIDC_LOGIN_ISSUER") != "" {
		oidc.Missing = append(oidc.Missing, "GOFER_OIDC_LOGIN_ISSUER")
	}

	providers := []SignInProviderSetup{google, microsoft, oidc}
	for i := range providers {
		p := &providers[i]
		p.Ready = p.ClientID != "" && p.SecretSet && len(p.Missing) == 0
		if p.Method == policy.SignInMicrosoft {
			p.Ready = p.Ready && p.Tenant != ""
		}
		if p.Method == policy.SignInOIDC {
			p.Ready = p.Ready && p.Issuer != ""
		}
	}
	return providers
}

// PasskeyDomain is the domain passkeys are made for, from Gofer's address.
// It's "" when the address can't have passkeys.
func (c *Config) PasskeyDomain() string {
	if c == nil {
		return ""
	}
	domain, err := passkeyRelyingPartyID(c.BaseURL)
	if err != nil {
		return ""
	}
	return domain
}
