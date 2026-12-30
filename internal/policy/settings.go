package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/translation"
)

// The settings policies decide. Each is declared once, here; the console,
// the resolver and the audit log all read these declarations.

// MFARequired requires two-factor sign-in. Administrators need it
// whatever this says. The Default policy's value is the instance's
// "require two-factor sign-in of everyone" (auth_system_state.mfa_policy),
// which no other policy can turn off for anyone.
var MFARequired = Bool(Spec{
	Key: "auth.mfa_required", Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.mfa_required", Help: "admin.policy.setting.mfa_required.help",
}, false).adapt(func(ctx context.Context, q Querier) (json.RawMessage, bool, bool, error) {
	var policy string
	err := q.QueryRowContext(ctx, `SELECT mfa_policy FROM auth_system_state WHERE id = 1`).Scan(&policy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, fmt.Errorf("read the instance two-factor policy: %w", err)
	}
	everyone := policy == "all_users"
	return json.RawMessage(strconv.FormatBool(everyone)), everyone, true, nil
})

// MFAPasskeyCounts lets a passkey, with its PIN or biometrics, be the
// second step that MFARequired asks for; a password or provider sign-in
// still takes the authenticator app code. It's read from the policy that
// decides MFARequired for someone. The Default policy's requirement for
// everyone always takes the app code, so its value is fixed.
var MFAPasskeyCounts = Bool(Spec{
	Key: "auth.mfa_passkey_counts", Category: CategorySecurity, Kind: KindSecurity, Companion: true,
	Label: "admin.policy.setting.mfa_passkey_counts", Help: "admin.policy.setting.mfa_passkey_counts.help",
}, false).adapt(func(context.Context, Querier) (json.RawMessage, bool, bool, error) {
	return json.RawMessage(`false`), false, true, nil
})

// The ways to start signing in SignInMethods chooses from.
const (
	SignInPassword  = "password"
	SignInPasskey   = "passkey"
	SignInGoogle    = "google"
	SignInMicrosoft = "microsoft"
	SignInOIDC      = "oidc"
	// SignInMail is the address and password of the person's login account.
	SignInMail = "mail"
)

// SignInMethods are the ways people may start signing in. One left out is
// refused, at sign-in and to verify again for sensitive actions, and can't
// be set up; a passkey left out isn't the second step of two-factor
// sign-in either. What was set up stays, unused. Only the ways the server
// has set up are offered at all, and administrators aren't limited.
var SignInMethods = Subset(Spec{
	Key: "auth.sign_in_methods", Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.sign_in_methods", Help: "admin.policy.setting.sign_in_methods.help",
}, SignInPassword, SignInPasskey, SignInGoogle, SignInMicrosoft, SignInOIDC, SignInMail)

// SessionIdleTimeout signs people out after this long without using Gofer.
// Each use moves the end later, as far as SessionLifetime allows, so a new
// value applies to a session from its next use. It applies to
// administrators too.
var SessionIdleTimeout = Enum(Spec{
	Key: "auth.session_idle_timeout", Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.session_idle_timeout", Help: "admin.policy.setting.session_idle_timeout.help",
}, "30d", "15m", "30m", "1h", "4h", "8h", "1d", "7d", "30d", "90d")

// SessionLifetime signs people out this long after they sign in, however
// much they use Gofer. A session keeps the length it started with, so a
// new value applies from people's next sign-in. It applies to
// administrators too.
var SessionLifetime = Enum(Spec{
	Key: "auth.session_lifetime", Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.session_lifetime", Help: "admin.policy.setting.session_lifetime.help",
}, "30d", "1h", "4h", "8h", "12h", "1d", "7d", "14d", "30d", "90d")

// PasswordMinimumLength is how many characters a new password needs. Gofer
// never takes fewer than 15, so a policy can only ask for more. Passwords
// people already have keep working: a longer minimum applies the next time
// they set one. Administrators follow the Default policy's.
var PasswordMinimumLength = Int(Spec{
	Key: "auth.password_min_length", Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.password_min_length", Help: "admin.policy.setting.password_min_length.help",
}, 15, 15, 64)

// SessionLength is how long a SessionIdleTimeout or SessionLifetime choice
// lasts: a number of minutes (m), hours (h) or days (d). ok is false for
// anything else.
func SessionLength(choice string) (length time.Duration, ok bool) {
	if len(choice) < 2 {
		return 0, false
	}
	count, err := strconv.Atoi(choice[:len(choice)-1])
	if err != nil || count <= 0 {
		return 0, false
	}
	switch choice[len(choice)-1] {
	case 'm':
		return time.Duration(count) * time.Minute, true
	case 'h':
		return time.Duration(count) * time.Hour, true
	case 'd':
		return time.Duration(count) * 24 * time.Hour, true
	}
	return 0, false
}

// SecurityRetentionDays is how long sign-in and security events are kept
// (auth_system_state.auth_event_retention_days).
var SecurityRetentionDays = Int(Spec{
	Key: "audit.security_retention_days", Category: CategoryActivity, Kind: KindSecurity, InstanceOnly: true,
	Label: "admin.policy.setting.security_retention_days", Help: "admin.policy.setting.security_retention_days.help",
}, 180, 1, 365).adapt(func(ctx context.Context, q Querier) (json.RawMessage, bool, bool, error) {
	var days int
	err := q.QueryRowContext(ctx, `SELECT auth_event_retention_days FROM auth_system_state WHERE id = 1`).Scan(&days)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, fmt.Errorf("read the security event retention: %w", err)
	}
	return json.RawMessage(strconv.Itoa(days)), false, true, nil
})

// OwnProxies lets people add proxies of their own for their mailboxes
// (outbound_proxy_policy.people_add).
var OwnProxies = Bool(Spec{
	Key: "mail.own_proxies", Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.own_proxies", Help: "admin.policy.setting.own_proxies.help",
}, false).adapt(func(ctx context.Context, q Querier) (json.RawMessage, bool, bool, error) {
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT people_add = 1 FROM outbound_proxy_policy WHERE singleton = 1`).Scan(&allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, false, nil
	}
	if err != nil {
		return nil, false, false, fmt.Errorf("read whether people may add proxies: %w", err)
	}
	return json.RawMessage(strconv.FormatBool(allowed)), false, true, nil
})

// The allowed mail lists, which a mailbox is checked against when it's
// saved and each time it connects (storage.MailAllowlist). An empty list
// limits nothing.
const maxMailListEntries = 5000

// MailAllowedServers are the servers IMAP, SMTP, JMAP, CalDAV and CardDAV
// connections may go to, each a host, an IP address or "*." and a domain.
var MailAllowedServers = StringList(Spec{
	Key: "mail.allowed_servers", Category: CategoryAccounts, Kind: KindSecurity,
	Label: "admin.policy.setting.mail_allowed_servers", Help: "admin.policy.setting.mail_allowed_servers.help",
}, func(entry string) (string, error) {
	return storage.NormalizeMailAllowlistEntry(storage.MailAllowlistServer, entry)
}, maxMailListEntries)

// MailAllowedDomains are the domains a mailbox's address may have.
var MailAllowedDomains = StringList(Spec{
	Key: "mail.allowed_address_domains", Category: CategoryAccounts, Kind: KindSecurity,
	Label: "admin.policy.setting.mail_allowed_address_domains", Help: "admin.policy.setting.mail_allowed_address_domains.help",
}, func(entry string) (string, error) {
	return storage.NormalizeMailAllowlistEntry(storage.MailAllowlistDomain, entry)
}, maxMailListEntries)

// MailAccountTypes are the kinds of account people may have: IMAP (iCloud
// too), Gmail, Outlook, JMAP and accounts with only calendars or contacts,
// by their provider names. An account of a type left out can't be added,
// and one people already have stops connecting until it's allowed again,
// like a mailbox the allowed mail lists refuse. Local folders isn't one of
// them: it reaches no server.
var MailAccountTypes = Subset(Spec{
	Key: "mail.account_types", Category: CategoryAccounts, Kind: KindSecurity,
	Label: "admin.policy.setting.mail_account_types", Help: "admin.policy.setting.mail_account_types.help",
}, providers.ProviderIMAP, providers.ProviderGmail, providers.ProviderOutlook, providers.ProviderJMAP, providers.ProviderDAV)

// MailMaxAccounts is how many accounts a person may have, with 0 for no
// limit. Every account counts but Local folders. Lowering it takes no
// account away: people just can't add another until they have fewer.
var MailMaxAccounts = Int(Spec{
	Key: "mail.max_accounts", Category: CategoryAccounts, Kind: KindLimit,
	Label: "admin.policy.setting.mail_max_accounts", Help: "admin.policy.setting.mail_max_accounts.help",
}, 0, 0, 1000)

// MinSyncInterval is, in minutes, the shortest time people may choose
// between checks of their accounts for new mail, events and contacts, with
// 0 for no minimum. A shorter time already chosen is checked at the
// minimum instead. Mail that arrives at once, such as through IMAP IDLE,
// still does.
var MinSyncInterval = Int(Spec{
	Key: "mail.min_sync_interval", Category: CategorySync, Kind: KindLimit,
	Label: "admin.policy.setting.min_sync_interval", Help: "admin.policy.setting.min_sync_interval.help",
}, 0, 0, 1440)

// ThemeMode is the default color mode, or, locked, the only one.
var ThemeMode = Enum(Spec{
	Key: "prefs.theme", Category: CategoryAppearance, Kind: KindPreference,
	Label: "admin.policy.setting.theme", Help: "admin.policy.setting.theme.help",
	Preference: "theme",
}, "dark", "light", "dark")

// ThemeStyle is the default visual style, or, locked, the only one. People's
// own Custom themes aren't among the choices, and a locked style keeps them
// from using one.
var ThemeStyle = Enum(Spec{
	Key: "prefs.theme_style", Category: CategoryAppearance, Kind: KindPreference,
	Label: "admin.policy.setting.theme_style", Help: "admin.policy.setting.theme_style.help",
	Preference: "theme_style",
}, "classic", "classic", "minimal", "express")

// GroupConversations is the default for showing mail grouped into
// conversations, or, locked, the only way it's shown.
var GroupConversations = Bool(Spec{
	Key: "prefs.group_conversations", Category: CategoryComposeDisplay, Kind: KindPreference,
	Label: "admin.policy.setting.group_conversations", Help: "admin.policy.setting.group_conversations.help",
	Preference: "group_conversations",
}, true)

// WebPush lets people get Web Push notifications, which arrive while Gofer
// is closed and travel through the push service of each browser's maker.
// Turned off, new devices can't be set up and nothing is sent to the ones
// already set up, which stay and get notifications again once it's
// allowed. Notifications Gofer shows while it's open in a tab don't use
// it.
var WebPush = Bool(Spec{
	Key: "privacy.web_push", Category: CategoryAdvanced, Kind: KindPrivacy,
	Label: "admin.policy.setting.web_push", Help: "admin.policy.setting.web_push.help",
}, true)

// Jitsi lets people make online meetings on Jitsi servers when they create
// an event. Turned off, they're gone from Settings and from the event form;
// links already in events stay, and still open the meeting.
var Jitsi = Bool(Spec{
	Key: "meetings.jitsi", Category: CategoryAdvanced, Kind: KindCapability,
	Label: "admin.policy.setting.jitsi", Help: "admin.policy.setting.jitsi.help",
}, true)

// MeetingServers are the servers people get from the administrator to hold
// online meetings on, beside the ones they add.
var MeetingServers = meetingServerList(Spec{
	Key: "meetings.servers", Category: CategoryAdvanced, Kind: KindCapability,
	Label: "admin.policy.setting.meeting_servers", Help: "admin.policy.setting.meeting_servers.help",
})

// OwnMeetingServers lets people add meeting servers. Turned off, the ones
// they added aren't offered for new meetings; they stay saved for when it's
// turned on again.
var OwnMeetingServers = Bool(Spec{
	Key: "meetings.own_servers", Category: CategoryAdvanced, Kind: KindCapability,
	Label: "admin.policy.setting.own_meeting_servers", Help: "admin.policy.setting.own_meeting_servers.help",
}, true)

// CalendarSubscriptions lets people subscribe to calendars published at a
// web address. Turned off, new subscriptions are refused and existing ones
// stop being refreshed: they keep the events they have, and people can
// still rename or remove them. Refreshing starts again once it's allowed.
var CalendarSubscriptions = Bool(Spec{
	Key: "privacy.calendar_subscriptions", Category: CategoryAccounts, Kind: KindPrivacy,
	Label: "admin.policy.setting.calendar_subscriptions", Help: "admin.policy.setting.calendar_subscriptions.help",
}, true)

// MailAllowedProviders are Gmail and Outlook, when they're let in while
// connections are limited. Either alone limits connections to itself.
var MailAllowedProviders = StringList(Spec{
	Key: "mail.allowed_providers", Category: CategoryAccounts, Kind: KindSecurity,
	Label: "admin.policy.setting.mail_allowed_providers", Help: "admin.policy.setting.mail_allowed_providers.help",
}, func(entry string) (string, error) {
	switch provider := strings.ToLower(strings.TrimSpace(entry)); provider {
	case providers.ProviderGmail, providers.ProviderOutlook:
		return provider, nil
	}
	return "", errors.New("not Gmail or Outlook")
}, 2)

// TranslationProviders are the services people may send a message's text
// to, to translate it. With none, Translate isn't offered and translations
// are refused. There's one service today: Google Translate's public
// endpoint.
var TranslationProviders = SubsetOrNone(Spec{
	Key: "privacy.translation_providers", Category: CategoryComposeDisplay, Kind: KindPrivacy,
	Label: "admin.policy.setting.translation_providers", Help: "admin.policy.setting.translation_providers.help",
}, translation.ProviderGoogleWebBasic)

// MailExport lets people export their mail from Settings. Turned off, it
// pauses their running exports and keeps the finished ones, which can't be
// downloaded until it's allowed again. Saving one message as a file isn't
// an export.
var MailExport = Bool(Spec{
	Key: "data.mail_export", Category: CategoryData, Kind: KindCapability,
	Label: "admin.policy.setting.mail_export", Help: "admin.policy.setting.mail_export.help",
}, true)

// MailImport lets people import mail from files in Settings. Turned off, it
// pauses their running imports.
var MailImport = Bool(Spec{
	Key: "data.mail_import", Category: CategoryData, Kind: KindCapability,
	Label: "admin.policy.setting.mail_import", Help: "admin.policy.setting.mail_import.help",
}, true)

// AIAccess lets people connect AI apps to their mail in managed mode: make
// tokens and allow apps in Settings > Advanced > AI access, which then reach
// the MCP server. It's off unless a policy turns it on, as managed servers
// had no MCP server before it. Turned off, the tokens and apps people
// already have stay listed but are refused until it's allowed again. It's
// a security setting: who has it decides what can reach their mail. In
// personal and open mode Gofer has no policies and AI access is always on.
var AIAccess = Bool(Spec{
	Key: "data.ai_access", Category: CategoryAdvanced, Kind: KindSecurity,
	Label: "admin.policy.setting.ai_access", Help: "admin.policy.setting.ai_access.help",
}, false)

// ProfileTransfer lets people export their profile, and import one, in
// Settings.
var ProfileTransfer = Bool(Spec{
	Key: "data.profile_transfer", Category: CategoryData, Kind: KindCapability,
	Label: "admin.policy.setting.profile_transfer", Help: "admin.policy.setting.profile_transfer.help",
}, true)

// MaxKeepContent is the most of each account's mail people may keep on
// this server: "when_opened" for only what they open, "days:N" for the
// last N days, or "all". A higher level someone already chose keeps this
// much instead, and what was kept beyond it is removed at the account's
// next run; their choice comes back if the limit is raised again. What
// people open is kept whatever this says.
var MaxKeepContent = Enum(Spec{
	Key: "mail.max_keep_content", Category: CategoryAccounts, Kind: KindLimit,
	Label: "admin.policy.setting.max_keep_content", Help: "admin.policy.setting.max_keep_content.help",
}, KeepContentAll, KeepContentWhenOpened, "days:30", "days:90", "days:365", KeepContentAll)

// MaxKeepContent's first and last choices.
const (
	KeepContentWhenOpened = "when_opened"
	KeepContentAll        = "all"
)

// KeepContentMaxMessageSize is, in MB, the largest message kept on this
// server on its own when people keep an account's mail. Bigger ones are
// listed in the Keep mail dialog, and kept once opened. It can't be more
// than the largest message Gofer opens.
var KeepContentMaxMessageSize = Int(Spec{
	Key: "mail.keep_content_max_message_size", Category: CategoryAccounts, Kind: KindLimit,
	Label: "admin.policy.setting.keep_content_max_message_size", Help: "admin.policy.setting.keep_content_max_message_size.help",
}, 25, 1, 64)

// KeepContentOverLimit lets people download, in one go, the mail of an
// account that is over KeepContentMaxMessageSize, from the Keep mail
// dialog or an AI app. Turned off, that's refused; opening a big message
// still works.
var KeepContentOverLimit = Bool(Spec{
	Key: "mail.keep_content_over_limit", Category: CategoryAccounts, Kind: KindCapability,
	Label: "admin.policy.setting.keep_content_over_limit", Help: "admin.policy.setting.keep_content_over_limit.help",
}, true)
