package httpguard

// NetworkSummary is how Gofer is reached, as the console's Network page
// shows it: the settings as Gofer understood them at start.
type NetworkSummary struct {
	ListenAddr string
	BaseURL    string
	// ListensOnLoopback is set when only this computer can reach the
	// listen address.
	ListensOnLoopback bool
	// HTTPS is set when GOFER_BASE_URL uses https.
	HTTPS bool
	// AllowedCIDRs are the client networks GOFER_ALLOWED_CIDRS allows;
	// none means the mode's default.
	AllowedCIDRs []string
	// TrustedProxyCIDRs are the reverse proxies whose forwarded client
	// addresses Gofer believes.
	TrustedProxyCIDRs          []string
	AllowInsecureLAN           bool
	AllowUnauthenticatedRemote bool
	OutlookWebhooks            bool
	// OutlookWebhookURL is where Microsoft announces changes, when
	// OutlookWebhooks is on.
	OutlookWebhookURL               string
	OutlookWebhooksSkipAllowedCIDRs bool
	// Warnings are the risky combinations found, by name (the Network*
	// warnings), most serious first.
	Warnings []string
}

// The risky combinations Summary warns about.
const (
	// NetworkWarningInsecureLAN: people sign in over plain HTTP on the
	// local network, so their sign-in cookies travel unencrypted there.
	NetworkWarningInsecureLAN = "insecure_lan"
	// NetworkWarningDirectBehindProxy: Gofer is behind a reverse proxy but
	// listens on every network with no allowed networks set, so it can be
	// reached directly, around the proxy.
	NetworkWarningDirectBehindProxy = "direct_behind_proxy"
	// NetworkWarningWebhooksAllowlist: the allowed networks may turn away
	// Microsoft's servers announcing Outlook changes.
	NetworkWarningWebhooksAllowlist = "webhooks_allowlist"
)

// Summary is the configuration as the console shows it, with the risky
// combinations in it when sign-in is required (authEnabled). A nil Config
// is an empty summary.
func (c *Config) Summary(authEnabled bool) NetworkSummary {
	if c == nil {
		return NetworkSummary{}
	}
	summary := NetworkSummary{
		ListenAddr:                      c.ListenAddr,
		BaseURL:                         c.BaseURL,
		ListensOnLoopback:               c.listenLoopback,
		HTTPS:                           c.SecureCookies(),
		AllowInsecureLAN:                c.AllowInsecureLAN,
		AllowUnauthenticatedRemote:      c.AllowUnauthenticatedRemote,
		OutlookWebhooks:                 c.OutlookWebhooks,
		OutlookWebhookURL:               c.OutlookWebhookURL(),
		OutlookWebhooksSkipAllowedCIDRs: c.OutlookWebhooksSkipAllowedCIDRs,
	}
	for _, prefix := range c.allowedCIDRs {
		summary.AllowedCIDRs = append(summary.AllowedCIDRs, prefix.String())
	}
	for _, prefix := range c.trustedProxyCIDRs {
		summary.TrustedProxyCIDRs = append(summary.TrustedProxyCIDRs, prefix.String())
	}
	if c.WarnInsecureLAN(authEnabled) {
		summary.Warnings = append(summary.Warnings, NetworkWarningInsecureLAN)
	}
	if len(c.trustedProxyCIDRs) > 0 && !c.listenLoopback && len(c.allowedCIDRs) == 0 {
		summary.Warnings = append(summary.Warnings, NetworkWarningDirectBehindProxy)
	}
	if c.WarnOutlookWebhooksBehindAllowlist() {
		summary.Warnings = append(summary.Warnings, NetworkWarningWebhooksAllowlist)
	}
	return summary
}
