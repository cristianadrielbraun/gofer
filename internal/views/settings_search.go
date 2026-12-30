package views

import (
	"context"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/googlefonts"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/textweight"
)

// SettingsSearchPath is where the Settings sidebar's search field loads the
// list of settings from.
const SettingsSearchPath = "/settings/search"

// SettingsSearchScope is what decides, besides ctx, which settings a person
// has, so that search doesn't list the others.
type SettingsSearchScope struct {
	// SignIn is false in open mode, whose Security page has no sign-in
	// methods or sessions.
	SignIn bool
	// OwnerMailSecurity is true where the person approves mail security
	// exceptions themselves (personal and open mode).
	OwnerMailSecurity bool
	// OwnProxies is true when the person's policies let them add proxies.
	OwnProxies bool
}

// settingsSearchEntry is one setting, card or section that Settings search
// finds.
type settingsSearchEntry struct {
	section string
	// anchor is the data-setting-anchor of the row or card to show, or ""
	// for the section itself.
	anchor string
	// title and description are the translation keys the page itself uses.
	title       string
	description string
	// card is the title key of the card the setting is in, for a title that
	// says too little without it, such as "Email" under Pane layout.
	card string
	// words is true when the setting has more words to find it by, in
	// settings.search.words (settingsSearchWordsKey).
	words bool
	// shown leaves the setting out for people who don't have it.
	shown func(context.Context, SettingsSearchScope) bool
}

func settingsSearchSignIn(_ context.Context, scope SettingsSearchScope) bool { return scope.SignIn }

func settingsSearchFonts(context.Context, SettingsSearchScope) bool { return googlefonts.Enabled() }

// settingsSearchEntries lists what Settings search finds, in the order of
// the sidebar and of each page. A new setting needs an entry here and a
// data-setting-anchor on its row; TestSettingsSearchFindsEverySetting fails
// without them.
// Sync mode and unified tags are listed even for someone without accounts or
// tags, whose Sync page doesn't have them: the result then only opens the page.
var settingsSearchEntries = func() []settingsSearchEntry {
	entries := []settingsSearchEntry{
		{section: "accounts", title: "settings.section.accounts.title", description: "settings.section.accounts.description", words: true},

		{section: "sync", title: "settings.section.sync.title", description: "settings.section.sync.description"},
		{section: "sync", anchor: "sync-frequency", title: "settings.sync.frequency_title", description: "settings.sync.frequency_description", words: true},
		{section: "sync", anchor: "sync-mode", title: "settings.sync.mode_title", description: "settings.sync.mode_description_imap", words: true},
		{section: "sync", anchor: "unified-folders", title: "settings.unified.title", description: "settings.unified.description", words: true},
		{section: "sync", anchor: "unified-folders-enabled", title: "settings.unified.enable_title", description: "settings.unified.enable_description"},
		{section: "sync", anchor: "unified-tags", title: "settings.unified.tags_title", description: "settings.unified.tags_description", words: true},
		{section: "sync", anchor: "scheduled-view", title: "appearance.scheduled_title", description: "appearance.scheduled_help"},

		{section: "rules", title: "settings.section.rules.title", description: "settings.section.rules.description", words: true},

		{section: "operations", title: "settings.section.operations.title", description: "settings.section.operations.description", words: true},

		{section: "diagnostics", title: "settings.section.diagnostics.title", description: "settings.section.diagnostics.description", words: true,
			shown: func(ctx context.Context, _ SettingsSearchScope) bool { return auth.OwnerInstance(ctx) }},

		{section: "contacts", title: "settings.section.contacts.title", description: "settings.section.contacts.description"},
		{section: "contacts", anchor: "local-contacts", title: "settings.contacts.local_title", description: "settings.contacts.local_description"},
		{section: "contacts", anchor: "auto-create-contacts", title: "settings.contacts.auto_create_title", description: "settings.contacts.auto_create_description", words: true},
		{section: "contacts", anchor: "contact-sources", title: "settings.contacts.sources_title", description: "settings.contacts.sources_description", words: true},
		{section: "contacts", anchor: "recreate-contacts", title: "settings.contacts.no_recreate_title", description: "settings.contacts.no_recreate_description"},
		{section: "contacts", anchor: "delete-discovered-contacts", title: "settings.contacts.delete_discovered_title", description: "settings.contacts.delete_discovered_description"},
		{section: "contacts", anchor: "suppressed-contacts", title: "settings.contacts.suppressed_title", description: "settings.contacts.suppressed_description"},
		{section: "contacts", anchor: "contact-sync", title: "settings.contacts.provider_title", description: "settings.contacts.provider_description"},
		{section: "contacts", anchor: "account-contacts", title: "settings.contacts.account_contacts", description: "settings.contacts.account_contacts_description"},

		{section: "appearance", title: "settings.section.appearance.title", description: "settings.section.appearance.description"},
		{section: "appearance", anchor: "visual-style", title: "settings.appearance.style_title", description: "settings.appearance.style_description", words: true},
		{section: "appearance", anchor: "color-mode", title: "settings.appearance.mode_title", words: true},
		{section: "appearance", anchor: "own-themes", title: "settings.theme.own_title", description: "settings.theme.own_description", words: true},
		{section: "appearance", anchor: "fonts", title: "settings.appearance.fonts.title", description: "settings.appearance.fonts.description", words: true, shown: settingsSearchFonts},
		{section: "appearance", anchor: "body-font", title: "settings.appearance.fonts.body", description: "settings.appearance.fonts.body_description", card: "settings.appearance.fonts.title", shown: settingsSearchFonts},
		{section: "appearance", anchor: "heading-font", title: "settings.appearance.fonts.heading", description: "settings.appearance.fonts.heading_description", card: "settings.appearance.fonts.title", shown: settingsSearchFonts},
		{section: "appearance", anchor: "text-weight", title: "settings.appearance.weights.title", description: "settings.appearance.weights.description", words: true},
	}
	for _, role := range textweight.Roles {
		key := "settings.appearance.weights." + role.Name
		entries = append(entries, settingsSearchEntry{section: "appearance", anchor: "text-weight-" + role.Name, title: key, description: key + "_description", card: "settings.appearance.weights.title"})
	}
	return append(entries, []settingsSearchEntry{
		{section: "appearance", anchor: "messages", title: "settings.messages.title", description: "settings.messages.description"},
		{section: "appearance", anchor: "message-style", title: "settings.messages.style.title", description: "settings.messages.style.description", words: true},
		{section: "appearance", anchor: "attachment-position", title: "settings.messages.attachment_position.title", description: "settings.messages.attachment_position.description"},
		{section: "appearance", anchor: "pane-layout", title: "settings.panes.title", description: "settings.panes.description", words: true},
		{section: "appearance", anchor: "pane-layout-mail", title: "settings.panes.mail", description: "settings.panes.mail_description", card: "settings.panes.title"},
		{section: "appearance", anchor: "single-click-open", title: "settings.panes.single_click_title", description: "settings.panes.single_click_description"},
		{section: "appearance", anchor: "pane-layout-contacts", title: "settings.panes.contacts", description: "settings.panes.contacts_description", card: "settings.panes.title"},
		{section: "appearance", anchor: "pane-layout-calendar", title: "settings.panes.calendar", description: "settings.panes.calendar_description", card: "settings.panes.title"},
		{section: "appearance", anchor: "mail-calendar-sidebar", title: "settings.panes.mail_calendar_sidebar_title", description: "settings.panes.mail_calendar_sidebar_description"},
		{section: "appearance", anchor: "mail-calendar-sidebar-phones", title: "settings.panes.mail_calendar_sidebar_phones_title", description: "settings.panes.mail_calendar_sidebar_phones_description", card: "settings.panes.mail_calendar_sidebar_title"},
		{section: "appearance", anchor: "scrollbars", title: "settings.panes.scrollbars_title", description: "settings.panes.scrollbars_description"},

		{section: "regional", title: "settings.section.regional.title", description: "settings.section.regional.description"},
		{section: "regional", anchor: "language", title: "settings.regional.language.title", description: "settings.regional.language.description"},
		{section: "regional", anchor: "date-format", title: "settings.regional.date_format.title", description: "settings.regional.date_format.description"},
		{section: "regional", anchor: "time-format", title: "settings.regional.time_format.title", description: "settings.regional.time_format.description", words: true},
		{section: "regional", anchor: "week-start", title: "settings.regional.week_start.title", description: "settings.regional.week_start.description", words: true},
		{section: "regional", anchor: "timezone", title: "settings.regional.timezone.title", description: "settings.regional.timezone.description", words: true},

		{section: "compose-display", title: "settings.section.compose-display.title", description: "settings.section.compose-display.description"},
		{section: "compose-display", anchor: "compose-windows", title: "settings.compose.title", description: "settings.compose.description", words: true},
		{section: "compose-display", anchor: "compose-new", title: "settings.compose.new_title", description: "settings.compose.new_description", card: "settings.compose.title"},
		{section: "compose-display", anchor: "compose-reply", title: "settings.compose.reply_title", description: "settings.compose.reply_description", card: "settings.compose.title"},
		{section: "compose-display", anchor: "compose-format", title: "settings.compose.format_title", description: "settings.compose.format_description", words: true},
		{section: "compose-display", anchor: "compose-autosave", title: "settings.compose.autosave.title", description: "settings.compose.autosave.description"},
		{section: "compose-display", anchor: "signatures", title: "settings.signatures.title", description: "settings.signatures.description"},
		{section: "compose-display", anchor: "list-view", title: "settings.list.title", description: "settings.list.description"},
		{section: "compose-display", anchor: "list-navigation", title: "settings.list.navigation.title", description: "settings.list.navigation.description", words: true},
		{section: "compose-display", anchor: "sender-display", title: "settings.list.sender.title", description: "settings.list.sender.description"},
		{section: "compose-display", anchor: "card-actions-on-hover", title: "settings.list.card_actions_hover.title", description: "settings.list.card_actions_hover.description"},
		{section: "compose-display", anchor: "highlight-unread", title: "settings.list.highlight_unread.title", description: "settings.list.highlight_unread.description"},
		{section: "compose-display", anchor: "mark-read", title: "settings.list.mark_read.title", description: "settings.list.mark_read.description"},
		{section: "compose-display", anchor: "group-conversations", title: "settings.list.group.title", description: "settings.list.group.description", words: true},
		{section: "compose-display", anchor: "thread-order", title: "settings.list.thread_order.title", description: "settings.list.thread_order.description"},
		{section: "compose-display", anchor: "subject-threading", title: "settings.list.subject_threading.title", description: "settings.list.subject_threading.description"},
		{section: "compose-display", anchor: "subject-threading-window", title: "settings.list.subject_threading.window_title", description: "settings.list.subject_threading.window_description", card: "settings.list.subject_threading.title"},
		{section: "compose-display", anchor: "subject-threading-late-replies", title: "settings.list.subject_threading.late_replies_title", description: "settings.list.subject_threading.late_replies_description"},
		{section: "compose-display", anchor: "subject-threading-max", title: "settings.list.subject_threading.max_title", description: "settings.list.subject_threading.max_description"},
		{section: "compose-display", anchor: "regroup-conversations", title: "settings.list.subject_threading.regroup_title", description: "settings.list.subject_threading.regroup_description"},
		{section: "compose-display", anchor: "translation", title: "settings.translation.title", description: "settings.translation.description"},
		{section: "compose-display", anchor: "translation-button", title: "settings.translation.button_title", description: "settings.translation.button_description"},
		{section: "compose-display", anchor: "translation-service", title: "settings.translation.service_title", description: "settings.translation.service_description"},
		{section: "compose-display", anchor: "translation-target", title: "settings.translation.target_title", description: "settings.translation.target_description", card: "settings.translation.title"},

		{section: "security", title: "settings.section.security.title", description: "settings.section.security.description", shown: settingsSearchSignIn},
		{section: "security", title: "settings.section.security.title", description: "settings.section.security-open.description",
			shown: func(_ context.Context, scope SettingsSearchScope) bool { return !scope.SignIn }},
		{section: "security", anchor: "privacy", title: "security.privacy.title", description: "security.privacy.description"},
		{section: "security", anchor: "remote-images", title: "security.privacy.remote_images.title", description: "security.privacy.remote_images.description", words: true},
		{section: "security", anchor: "local-sign-in", title: "security.local.title", description: "security.local.description", words: true, shown: settingsSearchSignIn},
		{section: "security", anchor: "password", title: "identities.password", shown: settingsSearchSignIn},
		{section: "security", anchor: "passkeys", title: "security.passkeys.title", description: "security.passkeys.description", words: true, shown: settingsSearchSignIn},
		{section: "security", anchor: "application-sign-in", title: "security.apps.title", description: "security.apps.description", words: true, shown: settingsSearchSignIn},
		{section: "security", anchor: "authenticator-app", title: "security.totp.title", words: true, shown: settingsSearchSignIn},
		{section: "security", anchor: "recovery-codes", title: "security.recovery.title", description: "security.recovery.description", words: true, shown: settingsSearchSignIn},
		{section: "security", anchor: "sessions", title: "security.sessions.title", description: "security.sessions.description", words: true, shown: settingsSearchSignIn},
		{section: "security", anchor: "security-activity", title: "security.activity.title", description: "security.activity.description", shown: settingsSearchSignIn},
		{section: "security", anchor: "mail-security", title: "security.mail.title", description: "security.mail.description", words: true,
			shown: func(_ context.Context, scope SettingsSearchScope) bool { return scope.OwnerMailSecurity }},
		{section: "security", anchor: "own-proxies", title: "own_proxies.title", description: "own_proxies.detail", words: true,
			shown: func(_ context.Context, scope SettingsSearchScope) bool { return scope.OwnProxies }},

		{section: "advanced", title: "settings.section.advanced.title", description: "settings.section.advanced.description"},
		{section: "advanced", anchor: "shared-mailboxes", title: "settings.shared_mailboxes.title", description: "settings.shared_mailboxes.description"},
		{section: "advanced", anchor: "shared-mailboxes-auto-identities", title: "settings.shared_mailboxes.auto_identities_title", description: "settings.shared_mailboxes.auto_identities_description"},
		{section: "advanced", anchor: "shared-mailboxes-prefix", title: "settings.shared_mailboxes.prefix_title", description: "settings.shared_mailboxes.prefix_description", card: "settings.shared_mailboxes.title"},
		{section: "advanced", anchor: "shared-mailboxes-verify-sender", title: "settings.shared_mailboxes.verify_title", description: "settings.shared_mailboxes.verify_description", card: "settings.shared_mailboxes.title"},
		{section: "advanced", anchor: "shared-mailboxes-disable-removed", title: "settings.shared_mailboxes.disable_removed_title", description: "settings.shared_mailboxes.disable_removed_description"},
		{section: "advanced", anchor: "shared-mailboxes-show-address", title: "settings.shared_mailboxes.show_address_title", description: "settings.shared_mailboxes.show_address_description"},
		{section: "advanced", anchor: "shared-mailboxes-in-unified", title: "settings.shared_mailboxes.in_unified_title", description: "settings.shared_mailboxes.in_unified_description"},
		{section: "advanced", anchor: "shared-mailboxes-empty-with-unified", title: "settings.shared_mailboxes.empty_with_unified_title", description: "settings.shared_mailboxes.empty_with_unified_description"},
		{section: "advanced", anchor: "online-meetings", title: "settings.meetings.title", description: "settings.meetings.description", words: true,
			shown: func(ctx context.Context, _ SettingsSearchScope) bool {
				return onlineMeetingSettingsShown(calendar.MeetingPreferencesFrom(ctx))
			}},
		{section: "advanced", anchor: "ai-access", title: "settings.mcp.title", description: "settings.mcp.description", words: true},
		{section: "advanced", anchor: "ai-access-address", title: "settings.mcp.endpoint", description: "settings.mcp.endpoint_description_oauth", card: "settings.mcp.title"},
		{section: "advanced", anchor: "ai-access-apps", title: "settings.mcp.apps", description: "settings.mcp.apps_description", card: "settings.mcp.title"},
		{section: "advanced", anchor: "ai-access-tokens", title: "settings.mcp.tokens", description: "settings.mcp.tokens_description", card: "settings.mcp.title"},
		{section: "advanced", anchor: "prefetch-on-hover", title: "settings.advanced.prefetch_title", description: "settings.advanced.prefetch_description", words: true},
		{section: "advanced", anchor: "desktop-notifications", title: "settings.notifications.title", description: "settings.notifications.description", words: true},
		{section: "advanced", anchor: "notification-appearance", title: "settings.notifications.appearance_title", description: "settings.notifications.appearance_description"},
		{section: "advanced", anchor: "title-unread-count", title: "settings.title_unread.title", description: "settings.title_unread.description"},
		{section: "advanced", anchor: "email-links", title: "settings.mailto.title", words: true},

		{section: "export-import", title: "settings.section.export-import.title", description: "settings.section.export-import.description", words: true},
		{section: "export-import", anchor: "profile-export", title: "transfer.profile.export", description: "transfer.profile.intro", words: true},
		{section: "export-import", anchor: "profile-import", title: "transfer.profile.import", description: "transfer.profile.import_detail"},
		{section: "export-import", anchor: "mail-export", title: "transfer.mail.export", description: "transfer.mail.export_detail", words: true},
		{section: "export-import", anchor: "mail-import", title: "transfer.mail.import", description: "transfer.mail.import_detail"},
		{section: "export-import", anchor: "mail-transfer", title: "transfer.mail.transfer", description: "transfer.mail.transfer_detail", words: true},

		{section: "about", title: "settings.section.about.title", description: "settings.section.about.description"},
		{section: "about", anchor: "version", title: "about.version.title"},
		{section: "about", anchor: "updates", title: "about.updates.title", words: true},
		{section: "about", anchor: "libraries", title: "about.libraries.title", description: "about.libraries.description", words: true},
	}...)
}()

// settingsSearchWordsKey is the translation key of an entry's extra words:
// other names people look for it by, in their own language.
func settingsSearchWordsKey(entry settingsSearchEntry) string {
	name := entry.anchor
	if name == "" {
		name = entry.section
	}
	return "settings.search.words." + strings.ReplaceAll(name, "-", "_")
}

// settingsSearchResult is an entry in the reader's language.
type settingsSearchResult struct {
	Section     string
	Anchor      string
	Href        string // its section, scrolled to the setting (settings-search.js)
	Page        string // the console's name for the page it's on, for its loading notice
	Title       string
	Place       string // where it is: its section, and its card if that helps
	Description string
	Words       string
}

// settingsSearchResults are the settings the person has, in the language of
// ctx.
func settingsSearchResults(ctx context.Context, scope SettingsSearchScope) []settingsSearchResult {
	results := make([]settingsSearchResult, 0, len(settingsSearchEntries))
	for _, entry := range settingsSearchEntries {
		if entry.shown != nil && !entry.shown(ctx, scope) {
			continue
		}
		results = append(results, settingsSearchResultFor(ctx, entry))
	}
	return results
}

func settingsSearchResultFor(ctx context.Context, entry settingsSearchEntry) settingsSearchResult {
	result := settingsSearchResult{Section: entry.section, Anchor: entry.anchor, Href: settingsSectionHref(entry.section), Title: i18n.T(ctx, entry.title)}
	if entry.anchor != "" {
		result.Href += "#" + entry.anchor
		result.Place, _ = settingsSectionHeading(ctx, entry.section)
		if entry.card != "" {
			result.Place += " › " + i18n.T(ctx, entry.card)
		}
	}
	if entry.description != "" {
		result.Description = i18n.T(ctx, entry.description)
	}
	if entry.words {
		result.Words = i18n.T(ctx, settingsSearchWordsKey(entry))
	}
	return result
}
