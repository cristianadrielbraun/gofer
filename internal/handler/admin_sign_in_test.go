package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Sign-in page shows how each way to sign in is set up, the redirect
// address to register, and what's missing, never a secret; Auditors see
// it, Help desk doesn't.
func TestAdminSignInPageShowsTheSetup(t *testing.T) {
	manager, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	cfg := manager.Config()
	cfg.SignInProviders = []auth.SignInProviderSetup{
		{Method: policy.SignInGoogle, Ready: true, ClientID: "google-client.example", SecretSet: true, CallbackURL: cfg.BaseURL + "/auth/google/login/callback",
			Settings: []string{"GOFER_GOOGLE_LOGIN_CLIENT_ID", "GOFER_GOOGLE_LOGIN_CLIENT_SECRET"}},
		{Method: policy.SignInMicrosoft, Missing: []string{"GOFER_MICROSOFT_LOGIN_CLIENT_SECRET"}, ClientID: "microsoft-client", Tenant: "common",
			Settings: []string{"GOFER_MICROSOFT_LOGIN_CLIENT_ID", "GOFER_MICROSOFT_LOGIN_CLIENT_SECRET", "GOFER_MICROSOFT_LOGIN_TENANT"}},
		{Method: policy.SignInOIDC, Settings: []string{"GOFER_OIDC_LOGIN_ISSUER", "GOFER_OIDC_LOGIN_CLIENT_ID", "GOFER_OIDC_LOGIN_CLIENT_SECRET", "GOFER_OIDC_LOGIN_NAME"}},
	}

	response := getSecuritySettingsPath(t, stack, views.AdminSignInPath, sessionCookie)
	body := strings.Join(strings.Fields(response.Body.String()), " ")
	if response.Code != http.StatusOK {
		t.Fatalf("Sign-in page = %d", response.Code)
	}
	for _, want := range []string{
		`data-admin-navigation-label="Sign-in"`,
		`data-admin-sign-in-card="built_in" data-admin-sign-in-state="built_in"`, "Made for gofer.example",
		`data-admin-sign-in-card="google" data-admin-sign-in-state="ready"`, "google-client.example", cfg.BaseURL + "/auth/google/login/callback",
		`data-admin-sign-in-card="microsoft" data-admin-sign-in-state="incomplete"`, "Missing or not valid", "GOFER_MICROSOFT_LOGIN_CLIENT_SECRET",
		`data-admin-sign-in-card="oidc" data-admin-sign-in-state="off"`, "Set up with", "GOFER_OIDC_LOGIN_ISSUER",
		`href="` + views.AdminPolicyPath(policy.DefaultID, views.AdminPolicyTabSecurity) + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the Sign-in page is missing %s", want)
		}
	}
	// A long client ID shows by its start and end, whole in its tooltip.
	if !strings.Contains(body, `data-admin-sign-in-short="google-client.example">google-c…mple</code>`) {
		t.Error("the client ID isn't shortened")
	}
	// A provider set up in part shows what's missing, not its client.
	microsoft := body[strings.Index(body, `data-admin-sign-in-card="microsoft"`):]
	microsoft = microsoft[:strings.Index(microsoft, "</section>")]
	if strings.Contains(microsoft, "microsoft-client") {
		t.Error("a provider that isn't set up shows its client ID")
	}

	setAdministratorRole(t, db, authz.RoleAuditor)
	if seen := getSecuritySettingsPath(t, stack, views.AdminSignInPath, sessionCookie); seen.Code != http.StatusOK {
		t.Errorf("Sign-in page for an Auditor = %d", seen.Code)
	}
	setAdministratorRole(t, db, authz.RoleHelpDesk)
	if refused := getSecuritySettingsPath(t, stack, views.AdminSignInPath, sessionCookie); refused.Code != http.StatusForbidden {
		t.Errorf("Sign-in page for Help desk = %d", refused.Code)
	}
}

// Gmail and Outlook say whose registration connects mailboxes and how: a
// secret is only "set", a device code needs no redirect address, and
// Outlook turned off says so.
func TestAdminMailboxSetupCards(t *testing.T) {
	cards := func(c *mailauth.Config) map[string]views.AdminSignInCard {
		found := map[string]views.AdminSignInCard{}
		for _, card := range adminMailboxSetupCards(c) {
			found[card.Key] = card
		}
		return found
	}
	has := func(card views.AdminSignInCard, label string) (views.AdminSignInFact, bool) {
		for _, fact := range card.Facts {
			if fact.Label == label {
				return fact, true
			}
		}
		return views.AdminSignInFact{}, false
	}

	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "")
	t.Setenv("GOOGLE_OAUTH_CLIENT_SECRET", "")
	t.Setenv("MICROSOFT_OAUTH_CLIENT_ID", "")
	t.Setenv("MICROSOFT_OAUTH_CLIENT_SECRET", "")
	t.Setenv("MICROSOFT_OAUTH_TENANT", "")
	built := cards(mailauth.LoadConfig("https://mail.example.test", true))
	if built["gmail"].State != views.AdminSignInNotSetUp || len(built["gmail"].Settings) != 2 {
		t.Fatalf("Gmail with nothing set = %+v", built["gmail"])
	}
	if fact, ok := has(built["outlook"], "admin.sign_in.registration"); !ok || fact.ValueKey != "admin.sign_in.registration_built_in" {
		t.Fatalf("Outlook on Gofer's registration = %+v", built["outlook"])
	}
	if _, ok := has(built["outlook"], "admin.sign_in.callback"); ok {
		t.Fatal("Outlook connecting with a device code shows a redirect address")
	}

	t.Setenv("GOOGLE_OAUTH_CLIENT_ID", "gmail-client.example")
	t.Setenv("GOOGLE_OAUTH_CLIENT_SECRET", "gmail-secret")
	t.Setenv("MICROSOFT_OAUTH_CLIENT_ID", "outlook-client")
	t.Setenv("MICROSOFT_OAUTH_CLIENT_SECRET", "outlook-secret")
	own := cards(mailauth.LoadConfig("https://mail.example.test", true))
	if fact, ok := has(own["gmail"], "admin.sign_in.callback"); own["gmail"].State != views.AdminSignInReady || !ok || fact.Value != "https://mail.example.test/auth/google/mailbox/callback" {
		t.Fatalf("Gmail set up = %+v", own["gmail"])
	}
	if fact, ok := has(own["outlook"], "admin.sign_in.connects_with"); !ok || fact.ValueKey != "admin.sign_in.redirect" {
		t.Fatalf("Outlook on its own registration with a secret = %+v", own["outlook"])
	}
	for _, card := range own {
		for _, fact := range card.Facts {
			if strings.Contains(fact.Value, "secret") {
				t.Fatalf("%s shows a secret: %+v", card.Key, fact)
			}
		}
	}

	t.Setenv("MICROSOFT_OAUTH_CLIENT_ID", "off")
	if off := cards(mailauth.LoadConfig("https://mail.example.test", true))["outlook"]; off.State != views.AdminSignInTurnedOff {
		t.Fatalf("Outlook turned off = %+v", off)
	}
}
