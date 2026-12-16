package server

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/googlefonts"
	"github.com/cristianadrielbraun/gofer/internal/httpguard"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// configurationInputs are the settings as the server parsed them at start,
// for System → Configuration.
type configurationInputs struct {
	// managed is set in managed mode, the only one that uses the sync and
	// IDLE limits and the open database limit.
	managed      bool
	databasePath string
	shutdown     time.Duration
	http         *httpguard.Config
	auth         *auth.Config
	mailbox      *mailauth.Config
	// capacity is the running mail service's limits, in managed mode.
	capacity        mail.UserIMAPCapacity
	maxOpenStores   int
	vapidPublicKey  string
	vapidSubject    string
	diagnostics     diagnosticsConfig
	avatarProviders map[string]bool
	// lookup reads the environment; nil is os.LookupEnv.
	lookup func(string) (string, bool)
}

// configurationNotShown are variables Gofer's code reads that the page
// leaves out on purpose. GO_ENV is set by the release image and only
// decides how Gofer caches its own scripts and styles. The GOFER_ADMIN_
// ones are read by "gofer admin users" and "gofer admin groups", on
// whatever computer they run, never by the server. Variables read only by
// tests never need listing.
var configurationNotShown = []string{"GO_ENV", "GOFER_ADMIN_URL", "GOFER_ADMIN_TOKEN", "GOFER_ADMIN_TOKEN_FILE"}

// configurationSettings lists every environment variable an administrator
// can set, in the order System → Configuration shows them, with the value
// in effect. Secrets only say whether they are set.
func configurationSettings(in configurationInputs) []models.ConfigSetting {
	lookup := in.lookup
	if lookup == nil {
		lookup = os.LookupEnv
	}
	env := func(name string) string {
		value, _ := lookup(name)
		return strings.TrimSpace(value)
	}
	set := func(name string) bool { return env(name) != "" }

	var list []models.ConfigSetting
	value := func(group, name, value string) {
		list = append(list, models.ConfigSetting{Name: name, Group: group, Value: value, FromEnvironment: set(name)})
	}
	word := func(group, name, word string) {
		list = append(list, models.ConfigSetting{Name: name, Group: group, Word: word, FromEnvironment: set(name)})
	}
	onOff := func(group, name string, on bool) {
		if on {
			word(group, name, models.ConfigValueOn)
		} else {
			word(group, name, models.ConfigValueOff)
		}
	}
	secret := func(group, name string) {
		if set(name) {
			word(group, name, models.ConfigValueSet)
		} else {
			word(group, name, models.ConfigValueNotSet)
		}
	}
	// plain shows a value that isn't secret as the environment gave it.
	plain := func(group, name string) {
		if v := env(name); v != "" {
			value(group, name, v)
		} else {
			word(group, name, models.ConfigValueNotSet)
		}
	}
	managedNumber := func(group, name string, n int) {
		if in.managed {
			value(group, name, strconv.Itoa(n))
		} else {
			word(group, name, models.ConfigValueUnused)
		}
	}

	network := in.http.Summary(in.auth != nil && in.auth.Enabled)

	g := models.ConfigGroupServer
	value(g, "GOFER_ADDR", network.ListenAddr)
	value(g, "GOFER_BASE_URL", network.BaseURL)
	value(g, "GOFER_DB_PATH", in.databasePath)
	mode := auth.ModeOpen
	if in.auth != nil {
		mode = in.auth.AuthenticationMode()
	}
	value(g, "GOFER_AUTH_MODE", string(mode))
	if set("GOFER_AUTH_ENABLED") && !set("GOFER_AUTH_MODE") {
		value(g, "GOFER_AUTH_ENABLED", env("GOFER_AUTH_ENABLED"))
	} else {
		word(g, "GOFER_AUTH_ENABLED", models.ConfigValueUnused)
	}
	if set("GOFER_SECRET_KEY") {
		word(g, "GOFER_SECRET_KEY", models.ConfigValueSet)
	} else {
		word(g, "GOFER_SECRET_KEY", models.ConfigValueGenerated)
	}
	secret(g, "GOFER_SETUP_TOKEN")
	prevent, _ := strconv.ParseBool(env("GOFER_PREVENT_STORAGE_CONVERSION"))
	onOff(g, "GOFER_PREVENT_STORAGE_CONVERSION", prevent)
	openBrowser, _ := strconv.ParseBool(env("GOFER_OPEN_BROWSER"))
	onOff(g, "GOFER_OPEN_BROWSER", openBrowser)
	value(g, "GOFER_SHUTDOWN_TIMEOUT", in.shutdown.String())

	g = models.ConfigGroupNetwork
	if len(network.AllowedCIDRs) > 0 {
		value(g, "GOFER_ALLOWED_CIDRS", strings.Join(network.AllowedCIDRs, ", "))
	} else {
		word(g, "GOFER_ALLOWED_CIDRS", models.ConfigValueAnyNetwork)
	}
	if len(network.TrustedProxyCIDRs) > 0 {
		value(g, "GOFER_TRUSTED_PROXY_CIDRS", strings.Join(network.TrustedProxyCIDRs, ", "))
	} else {
		word(g, "GOFER_TRUSTED_PROXY_CIDRS", models.ConfigValueNone)
	}
	onOff(g, "GOFER_ALLOW_INSECURE_LAN", network.AllowInsecureLAN)
	onOff(g, "GOFER_ALLOW_UNAUTHENTICATED_REMOTE", network.AllowUnauthenticatedRemote)

	g = models.ConfigGroupCapacity
	managedNumber(g, "GOFER_SYNC_MAX_CONCURRENT", in.capacity.Workers)
	managedNumber(g, "GOFER_SYNC_MAX_PER_SERVER", in.capacity.PerServerLimit)
	managedNumber(g, "GOFER_IDLE_MAX", in.capacity.IdleLimit)
	managedNumber(g, "GOFER_IDLE_MAX_PER_SERVER", in.capacity.IdlePerServerLimit)
	if start, ceiling := imap.IdleMailboxStart(), imap.IdleMailboxCeiling(); start == ceiling {
		value(g, "GOFER_IDLE_MAX_PER_MAILBOX", strconv.Itoa(start))
	} else {
		value(g, "GOFER_IDLE_MAX_PER_MAILBOX", strconv.Itoa(start)+"–"+strconv.Itoa(ceiling))
	}
	managedNumber(g, "GOFER_USER_DB_MAX_OPEN", in.maxOpenStores)
	onOff(g, "GOFER_GMAIL_API_POLL", mail.GmailAPIPollEnabled())
	value(g, "GOFER_GMAIL_ACTIVE_POLL_INTERVAL_SECONDS", strconv.Itoa(int(mail.GmailAPIActivePollInterval()/time.Second)))

	g = models.ConfigGroupFeatures
	var avatars []string
	for name, on := range in.avatarProviders {
		if on {
			avatars = append(avatars, name)
		}
	}
	slices.Sort(avatars)
	if len(avatars) > 0 {
		value(g, "GOFER_AVATAR_PROVIDERS", strings.Join(avatars, ", "))
	} else {
		word(g, "GOFER_AVATAR_PROVIDERS", models.ConfigValueNone)
	}
	onOff(g, "GOFER_GOOGLE_FONTS", googlefonts.Enabled())
	onOff(g, "GOFER_OUTLOOK_WEBHOOKS", network.OutlookWebhooks)
	if network.OutlookWebhooks {
		value(g, "GOFER_OUTLOOK_WEBHOOK_URL", network.OutlookWebhookURL)
	} else {
		word(g, "GOFER_OUTLOOK_WEBHOOK_URL", models.ConfigValueUnused)
	}
	onOff(g, "GOFER_OUTLOOK_WEBHOOKS_SKIP_ALLOWED_CIDRS", network.OutlookWebhooksSkipAllowedCIDRs)
	// Gofer only takes the keys from the environment when both are set;
	// otherwise it keeps a pair of its own in the data folder.
	vapidFromEnv := set("GOFER_VAPID_PRIVATE_KEY") && set("GOFER_VAPID_PUBLIC_KEY")
	privateKey := models.ConfigSetting{Name: "GOFER_VAPID_PRIVATE_KEY", Group: g, Word: models.ConfigValueGenerated}
	if vapidFromEnv {
		privateKey.Word, privateKey.FromEnvironment = models.ConfigValueSet, true
	}
	list = append(list, models.ConfigSetting{Name: "GOFER_VAPID_PUBLIC_KEY", Group: g, Value: in.vapidPublicKey, FromEnvironment: vapidFromEnv}, privateKey)
	value(g, "GOFER_VAPID_SUBJECT", in.vapidSubject)

	g = models.ConfigGroupProviders
	plain(g, "GOFER_GOOGLE_LOGIN_CLIENT_ID")
	secret(g, "GOFER_GOOGLE_LOGIN_CLIENT_SECRET")
	plain(g, "GOFER_MICROSOFT_LOGIN_CLIENT_ID")
	secret(g, "GOFER_MICROSOFT_LOGIN_CLIENT_SECRET")
	if in.auth != nil && in.auth.MicrosoftLoginClient != nil {
		value(g, "GOFER_MICROSOFT_LOGIN_TENANT", in.auth.MicrosoftLoginTenant)
	} else {
		plain(g, "GOFER_MICROSOFT_LOGIN_TENANT")
	}
	plain(g, "GOFER_OIDC_LOGIN_CLIENT_ID")
	secret(g, "GOFER_OIDC_LOGIN_CLIENT_SECRET")
	plain(g, "GOFER_OIDC_LOGIN_ISSUER")
	if in.auth != nil && in.auth.OIDCLoginClient != nil {
		value(g, "GOFER_OIDC_LOGIN_NAME", in.auth.OIDCLoginName)
	} else {
		plain(g, "GOFER_OIDC_LOGIN_NAME")
	}
	plain(g, "GOOGLE_OAUTH_CLIENT_ID")
	secret(g, "GOOGLE_OAUTH_CLIENT_SECRET")
	switch {
	case in.mailbox != nil && in.mailbox.MicrosoftOff:
		word(g, "MICROSOFT_OAUTH_CLIENT_ID", models.ConfigValueOff)
	case set("MICROSOFT_OAUTH_CLIENT_ID"):
		value(g, "MICROSOFT_OAUTH_CLIENT_ID", env("MICROSOFT_OAUTH_CLIENT_ID"))
	default:
		word(g, "MICROSOFT_OAUTH_CLIENT_ID", models.ConfigValueBuiltIn)
	}
	secret(g, "MICROSOFT_OAUTH_CLIENT_SECRET")
	if in.mailbox != nil && in.mailbox.MicrosoftClient != nil {
		value(g, "MICROSOFT_OAUTH_TENANT", in.mailbox.MicrosoftTenant)
	} else {
		word(g, "MICROSOFT_OAUTH_TENANT", models.ConfigValueUnused)
	}

	g = models.ConfigGroupTroubleshooting
	if in.diagnostics.profilerAddr != "" {
		value(g, "GOFER_PPROF_ADDR", in.diagnostics.profilerAddr)
	} else {
		word(g, "GOFER_PPROF_ADDR", models.ConfigValueOff)
	}
	if in.diagnostics.slowQuery > 0 {
		value(g, "GOFER_SLOW_QUERY_MS", strconv.Itoa(int(in.diagnostics.slowQuery/time.Millisecond)))
	} else {
		word(g, "GOFER_SLOW_QUERY_MS", models.ConfigValueOff)
	}
	return list
}
