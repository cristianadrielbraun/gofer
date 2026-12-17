package mailauth

import (
	"context"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"golang.org/x/oauth2"
)

func googleAccountScopes() []string {
	return []string{
		"openid",
		"email",
		"profile",
		"https://mail.google.com/",
		"https://www.googleapis.com/auth/contacts",
		GoogleCalendarReadOnlyScope,
		GoogleCalendarEventsScope,
		GoogleCalendarAppCreatedScope,
	}
}

// GoogleAccountOAuthURL is where a Google account signs in. fullCalendar also
// asks to manage all the person's calendars. Google keeps what was granted
// before, so an ordinary reconnect doesn't take that away again.
func (m *Service) GoogleAccountOAuthURL(state string, fullCalendar bool) string {
	cfg := m.accountOAuthConfig()
	if fullCalendar {
		cfg.Scopes = append(append([]string(nil), cfg.Scopes...), GoogleCalendarFullScope)
	}
	return cfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce, oauth2.SetAuthURLParam("include_granted_scopes", "true"))
}

// MicrosoftAccountOAuthURL adds delegated mail permissions only for an
// explicit shared mailbox reconnect.
func (m *Service) MicrosoftAccountOAuthURL(state string, shared bool) string {
	cfg := m.microsoftAccountOAuthConfig()
	cfg.Scopes = withSharedMailScopes(cfg.Scopes, shared)
	return cfg.AuthCodeURL(state, oauth2.SetAuthURLParam("prompt", "consent"))
}

// ExchangeAccountCode redeems a Google sign-in for an account. It goes
// through the proxy ctx carries, the one of the account being connected, and
// binds the token to it, so the requests that follow take the same route.
func (m *Service) ExchangeAccountCode(ctx context.Context, code string) (*oauth2.Token, error) {
	proxy := netguard.ProxyFrom(ctx)
	token, err := m.accountOAuthConfig().Exchange(withOAuthProxy(ctx, proxy), code)
	if err != nil {
		return nil, fmt.Errorf("oauth exchange: %w", err)
	}
	netguard.BindBearerProxy(token.AccessToken, proxy)
	return token, nil
}

// ExchangeMicrosoftAccountCode is ExchangeAccountCode for Microsoft.
func (m *Service) ExchangeMicrosoftAccountCode(ctx context.Context, code string, shared bool) (*oauth2.Token, error) {
	proxy := netguard.ProxyFrom(ctx)
	token, err := m.microsoftAccountOAuthConfig().Exchange(withOAuthProxy(ctx, proxy), code, oauth2.SetAuthURLParam("scope", strings.Join(withSharedMailScopes(microsoftAccountTokenExchangeScopes(), shared), " ")))
	if err != nil {
		return nil, fmt.Errorf("oauth exchange: %w", err)
	}
	netguard.BindBearerProxy(token.AccessToken, proxy)
	return token, nil
}

// microsoftAccountTokenScopes are what a Microsoft sign-in asks to allow:
// Graph, and IMAP for real-time folders. Microsoft issues a token for one
// resource at a time, so redeeming the sign-in asks only for Graph's, and an
// IMAP token is asked for on its own when a folder is watched.
func microsoftAccountTokenScopes() []string {
	return append(microsoftAccountTokenExchangeScopes(), microsoftIMAPScope)
}

// microsoftDeviceSignInScopes are what a device code sign-in asks to allow.
// Microsoft refuses to redeem one whose scopes name more than one service
// (AADSTS70011, "not compatible with each other"), so IMAP is asked for under
// Graph's name.
func microsoftDeviceSignInScopes() []string {
	return append(microsoftAccountTokenExchangeScopes(), microsoftGraphIMAPScope)
}

func microsoftAccountTokenExchangeScopes() []string {
	return []string{"openid", "email", "profile", "offline_access", microsoftGraphContactsScope, microsoftGraphCalendarWriteScope, microsoftGraphMailScope, microsoftGraphMailSendScope, microsoftGraphMailboxSettingsScope}
}

func (m *Service) accountOAuthConfig() *oauth2.Config {
	cfg := m.config.GoogleClient
	return &oauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: m.config.BaseURL + "/auth/google/mailbox/callback", Scopes: cfg.Scopes, Endpoint: cfg.Endpoint}
}

func (m *Service) microsoftAccountOAuthConfig() *oauth2.Config {
	cfg := m.config.MicrosoftClient
	return &oauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: m.config.BaseURL + "/auth/microsoft/mailbox/callback", Scopes: cfg.Scopes, Endpoint: cfg.Endpoint}
}
