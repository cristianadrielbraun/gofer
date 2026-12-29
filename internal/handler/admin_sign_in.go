package handler

import (
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// handleAdminSignIn shows how the server is set up for each way to sign in
// and to connect Gmail and Outlook mailboxes: what's set up, the redirect
// addresses to register with each provider, and the settings that set up
// the rest. It changes nothing; those are environment settings, and
// secrets only show as set.
func (h *Handler) handleAdminSignIn(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.auth == nil || !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	cfg := h.auth.Config()
	data := views.AdminSignInSetupData{
		BaseURL:      cfg.BaseURL,
		PoliciesHref: views.AdminPolicyPath(policy.DefaultID, views.AdminPolicyTabSecurity),
	}

	builtIn := views.AdminSignInCard{Key: "built_in", Title: i18n.T(ctx, "admin.sign_in.built_in"), State: views.AdminSignInBuiltIn, Policies: true,
		Facts: []views.AdminSignInFact{
			{Label: "admin.sign_in.password", ValueKey: "admin.sign_in.available"},
			{Label: "admin.sign_in.authenticator", ValueKey: "admin.sign_in.available"},
		}}
	if domain := cfg.PasskeyDomain(); domain != "" {
		builtIn.Facts = append(builtIn.Facts, views.AdminSignInFact{Label: "admin.sign_in.passkeys", ValueKey: "admin.sign_in.passkeys_for", Placeholder: "domain", Value: domain})
	} else {
		builtIn.Facts = append(builtIn.Facts, views.AdminSignInFact{Label: "admin.sign_in.passkeys", ValueKey: "admin.sign_in.passkeys_unavailable"})
	}
	if h.auth.HasMailLogin() {
		builtIn.Facts = append(builtIn.Facts, views.AdminSignInFact{Label: "admin.sign_in.mail_accounts", ValueKey: "admin.sign_in.mail_accounts_per_person"})
	}
	data.SignIn = append(data.SignIn, builtIn)

	for _, provider := range cfg.SignInProviders {
		card := views.AdminSignInCard{Key: provider.Method, Title: i18n.T(ctx, "admin.sign_in.provider."+provider.Method),
			State: adminSignInState(provider.Ready, provider.Missing), Settings: provider.Settings, Missing: provider.Missing, Policies: true}
		if provider.Ready {
			if provider.Method == policy.SignInOIDC {
				card.Facts = append(card.Facts,
					views.AdminSignInFact{Label: "admin.sign_in.button_name", Value: provider.Name},
					views.AdminSignInFact{Label: "admin.sign_in.issuer", Value: provider.Issuer, Code: true})
			}
			card.Facts = append(card.Facts,
				views.AdminSignInFact{Label: "admin.sign_in.client_id", Value: provider.ClientID, Code: true, Short: true},
				views.AdminSignInFact{Label: "admin.sign_in.client_secret", ValueKey: "admin.sign_in.secret_set"})
			if provider.Method == policy.SignInMicrosoft {
				card.Facts = append(card.Facts, views.AdminSignInFact{Label: "admin.sign_in.tenant", Value: provider.Tenant, Code: true})
			}
		}
		// The redirect address is what to register, set up or not yet.
		card.Facts = append(card.Facts, views.AdminSignInFact{Label: "admin.sign_in.callback", Value: provider.CallbackURL, Code: true})
		data.SignIn = append(data.SignIn, card)
	}

	if mailboxes := h.mailCredentials().Config(); mailboxes != nil {
		data.Mailboxes = adminMailboxSetupCards(mailboxes)
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionSignIn,
		Content: views.AdminSignInSetupPage(data),
	})
}

// adminSignInState is a card's state from what's set.
func adminSignInState(ready bool, missing []string) string {
	switch {
	case ready:
		return views.AdminSignInReady
	case len(missing) > 0:
		return views.AdminSignInIncomplete
	}
	return views.AdminSignInNotSetUp
}

// adminMailboxSetupCards are the Gmail and Outlook cards: whose app
// registration connects mailboxes, and how.
func adminMailboxSetupCards(cfg *mailauth.Config) []views.AdminSignInCard {
	gmail := views.AdminSignInCard{Key: "gmail", Title: "Gmail", State: adminSignInState(cfg.GoogleClient != nil, cfg.GoogleMissing),
		Settings: []string{"GOOGLE_OAUTH_CLIENT_ID", "GOOGLE_OAUTH_CLIENT_SECRET"}, Missing: cfg.GoogleMissing}
	if cfg.GoogleClient != nil {
		gmail.Facts = append(gmail.Facts,
			views.AdminSignInFact{Label: "admin.sign_in.client_id", Value: cfg.GoogleClient.ClientID, Code: true, Short: true},
			views.AdminSignInFact{Label: "admin.sign_in.client_secret", ValueKey: "admin.sign_in.secret_set"})
	}
	gmail.Facts = append(gmail.Facts, views.AdminSignInFact{Label: "admin.sign_in.callback", Value: cfg.BaseURL + mailauth.GoogleMailboxCallbackPath, Code: true})

	outlook := views.AdminSignInCard{Key: "outlook", Title: "Outlook", State: views.AdminSignInReady}
	switch client := cfg.MicrosoftClient; {
	case client == nil:
		// Only "off" leaves Outlook without a client.
		outlook.State = views.AdminSignInTurnedOff
		outlook.Facts = []views.AdminSignInFact{{Label: "admin.sign_in.settings", Value: "MICROSOFT_OAUTH_CLIENT_ID=off", Code: true}}
	case client.ClientID == mailauth.BuiltInMicrosoftClientID:
		outlook.Facts = []views.AdminSignInFact{
			{Label: "admin.sign_in.registration", ValueKey: "admin.sign_in.registration_built_in"},
			{Label: "admin.sign_in.connects_with", ValueKey: "admin.sign_in.device_code"},
		}
	default:
		outlook.Facts = []views.AdminSignInFact{
			{Label: "admin.sign_in.registration", ValueKey: "admin.sign_in.registration_own"},
			{Label: "admin.sign_in.client_id", Value: client.ClientID, Code: true, Short: true},
		}
		if cfg.MicrosoftDeviceCode {
			outlook.Facts = append(outlook.Facts, views.AdminSignInFact{Label: "admin.sign_in.connects_with", ValueKey: "admin.sign_in.device_code"})
		} else {
			outlook.Facts = append(outlook.Facts,
				views.AdminSignInFact{Label: "admin.sign_in.client_secret", ValueKey: "admin.sign_in.secret_set"},
				views.AdminSignInFact{Label: "admin.sign_in.connects_with", ValueKey: "admin.sign_in.redirect"},
				views.AdminSignInFact{Label: "admin.sign_in.callback", Value: client.RedirectURL, Code: true})
		}
	}
	if cfg.MicrosoftClient != nil {
		outlook.Facts = append(outlook.Facts, views.AdminSignInFact{Label: "admin.sign_in.tenant", Value: cfg.MicrosoftTenant, Code: true})
	}
	return []views.AdminSignInCard{gmail, outlook}
}
