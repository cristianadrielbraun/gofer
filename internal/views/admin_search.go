package views

import (
	"context"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// AdminSearchPath is where the console's search field loads its list from.
const AdminSearchPath = "/admin/search"

// AdminSearchData is what the console's search lists beyond its pages and
// cards, which it knows by itself.
type AdminSearchData struct {
	// Policies are the Default policy's settings, in the order of its tabs.
	Policies []AdminSearchPolicy
	// Configuration is the server's settings. Only their names and what they
	// do are listed, never their values.
	Configuration []models.ConfigSetting
	// Mailboxes and MailServers say whether the Sign-in page has those cards.
	Mailboxes   bool
	MailServers bool
}

// AdminSearchPolicy is a setting of the Default policy, in the reader's
// language.
type AdminSearchPolicy struct {
	Key         string
	Tab         string
	TabLabel    string
	Title       string
	Description string
	Words       string
}

// adminSearchEntry is a page of the console, or a card or setting on one,
// that its search finds.
type adminSearchEntry struct {
	section string
	// path is the entry's page when it isn't the section's own.
	path string
	// anchor is the data-setting-anchor of the card to show, or "" for the
	// whole page.
	anchor string
	// title and description are the translation keys the page itself uses. A
	// page without a title has its name in the navigation, and name is a title
	// that's the same in every language.
	title       string
	name        string
	description string
	// card is the title key of the part of the page the entry is in.
	card string
	// words is the translation key of other words to find it by.
	words string
	// permission is what it takes to see the entry, besides its section.
	permission authz.Permission
	// shown leaves out what this server doesn't have.
	shown func(AdminSearchData) bool
}

func adminSearchMailboxes(data AdminSearchData) bool { return data.Mailboxes }

// adminSearchEntries lists what the console's search finds, in the order of
// the navigation and of each page. The settings of the Default policy follow
// the Policies page, and the server's settings the Configuration page; both
// come from their own lists. A new page needs an entry here, and
// TestAdminSearchFindsEveryPage fails without it.
var adminSearchEntries = []adminSearchEntry{
	{section: AdminSectionOverview, description: "admin.overview.description"},
	{section: AdminSectionUsers, description: "admin.users.description", words: "admin.search.words.users"},
	{section: AdminSectionGroups, description: "admin.groups.description", words: "admin.search.words.groups"},
	{section: AdminSectionAdministrators, description: "admin.administrators.description", words: "admin.search.words.administrators"},
	{section: AdminSectionRoles, description: "admin.roles.description", words: "admin.search.words.roles"},
	{section: AdminSectionServiceAccounts, description: "admin.service_accounts.description", words: "admin.search.words.service_accounts"},

	{section: AdminSectionPolicies, description: "admin.policies.list_description", words: "admin.search.words.policies"},
	{section: AdminSectionPolicies, path: AdminDefaultPolicyPath, title: "admin.policies.default_name", description: "admin.policies.default_description"},

	{section: AdminSectionSecurityOverview, description: "admin.security_overview.description"},
	{section: AdminSectionMailSecurity, description: "admin.proxies.page_description", words: "settings.search.words.own_proxies"},
	{section: AdminSectionSignIn, description: "admin.sign_in.description", words: "admin.search.words.sign_in"},
	{section: AdminSectionSignIn, anchor: "sign-in-built-in", title: "admin.sign_in.built_in"},
	{section: AdminSectionSignIn, anchor: "sign-in-google", title: "admin.sign_in.provider.google", words: "admin.search.words.sign_in"},
	{section: AdminSectionSignIn, anchor: "sign-in-microsoft", title: "admin.sign_in.provider.microsoft", words: "admin.search.words.sign_in"},
	{section: AdminSectionSignIn, anchor: "sign-in-oidc", title: "admin.sign_in.provider.oidc", words: "admin.search.words.sign_in"},
	{section: AdminSectionSignIn, anchor: "mail-servers", title: "admin.mail_servers.title",
		shown: func(data AdminSearchData) bool { return data.MailServers }},
	{section: AdminSectionSignIn, anchor: "sign-in-gmail", name: "Gmail", description: "admin.sign_in.mailboxes_description", card: "admin.sign_in.mailboxes", shown: adminSearchMailboxes},
	{section: AdminSectionSignIn, anchor: "sign-in-outlook", name: "Outlook", description: "admin.sign_in.mailboxes_description", card: "admin.sign_in.mailboxes", shown: adminSearchMailboxes},
	{section: AdminSectionNetwork, description: "admin.network.description"},
	{section: AdminSectionNetwork, anchor: "network-address", title: "admin.network.address", words: "admin.search.words.network_address"},
	{section: AdminSectionNetwork, anchor: "network-clients", title: "admin.network.clients", words: "admin.search.words.network_clients"},
	{section: AdminSectionNetwork, anchor: "network-webhooks", title: "admin.network.webhooks", words: "admin.search.words.network_webhooks"},
	{section: AdminSectionActivity, description: "admin.activity.description", words: "admin.search.words.activity"},
	{section: AdminSectionActivity, anchor: "security-retention", title: "admin.activity.retention.title", words: "admin.search.words.retention", permission: authz.ActivityRetention},
	{section: AdminSectionActivity, path: AdminAuditActivityPath, title: "admin.audit.heading", description: "admin.audit.description", words: "admin.search.words.activity"},
	{section: AdminSectionActivity, path: AdminAuditActivityPath, anchor: "audit-retention", title: "admin.audit.retention.title", words: "admin.search.words.retention", permission: authz.ActivityRetention},

	{section: AdminSectionSystemHealth, description: "admin.system_health.description", words: "admin.search.words.system_health"},
	{section: AdminSectionSystemHealth, anchor: "system-health-people", title: "admin.system_health.people"},
	{section: AdminSectionSystemHealth, anchor: "system-health-sync", title: "admin.system_health.sync"},
	{section: AdminSectionSystemHealth, anchor: "system-health-idle", title: "admin.system_health.idle"},
	{section: AdminSectionSystemHealth, anchor: "system-health-holding", title: "admin.system_health.holding"},
	{section: AdminSectionSystemHealth, anchor: "system-health-outgoing", title: "admin.system_health.outgoing"},
	{section: AdminSectionSystemHealth, anchor: "system-health-storage", title: "admin.system_health.storage", words: "admin.search.words.storage"},
	{section: AdminSectionSystemHealth, anchor: "system-health-version", title: "about.version.title", words: "settings.search.words.updates"},
	{section: AdminSectionJobs, description: "admin.jobs.description", words: "admin.search.words.jobs"},
	{section: AdminSectionConfiguration, description: "admin.configuration.description", words: "admin.search.words.configuration"},
	{section: AdminSectionAvatars, description: "admin.avatars.description", words: "admin.search.words.avatars"},
	{section: AdminSectionContacts, description: "admin.contacts.description"},
	{section: AdminSectionLabels, description: "admin.labels.description"},
	{section: AdminSectionOperations, description: "admin.ops.description", words: "settings.search.words.operations"},

	{section: AdminSectionAccountSecurity, description: "admin.account.description"},
}

// adminSearchAccountAnchors are the cards the administrator's own account
// page shares with the Security section of Settings, whose entries search
// uses for them.
var adminSearchAccountAnchors = map[string]bool{
	"local-sign-in": true, "password": true, "passkeys": true, "authenticator-app": true,
	"recovery-codes": true, "sessions": true, "security-activity": true,
}

// adminSearchAnchor is the data-setting-anchor of a card, a policy's setting
// or a server setting, made from its ID, key or name. It differs from a
// card's ID so that the browser doesn't jump to the card's title by itself.
func adminSearchAnchor(id string) string {
	return strings.NewReplacer(".", "-", "_", "-").Replace(strings.ToLower(strings.TrimPrefix(id, "admin-")))
}

// adminSearchPage is a section's place in the navigation, with the name of
// its group.
func adminSearchPage(section string) (item adminNavItem, group string, ok bool) {
	if section == AdminSectionAccountSecurity {
		return adminAccountNavItem, "", true
	}
	for _, candidate := range adminNavigation {
		for _, item := range candidate.items {
			if item.section == section {
				return item, candidate.label, true
			}
		}
	}
	return adminNavItem{}, "", false
}

// adminSearchResults are the pages and settings the administrator's role
// lets them see, in the language of ctx.
func adminSearchResults(ctx context.Context, data AdminSearchData) []settingsSearchResult {
	var results []settingsSearchResult
	for i, entry := range adminSearchEntries {
		item, group, ok := adminSearchPage(entry.section)
		// The administrator's own account takes no permission.
		if !ok || item.permission != "" && !AdminCan(ctx, item.permission) {
			continue
		}
		page := i18n.T(ctx, item.label)
		if (entry.permission == "" || AdminCan(ctx, entry.permission)) && (entry.shown == nil || entry.shown(data)) {
			results = append(results, adminSearchResult(ctx, entry, item.path, page, group))
		}
		if i+1 < len(adminSearchEntries) && adminSearchEntries[i+1].section == entry.section {
			continue
		}
		// What else the section has comes after its own entries.
		switch entry.section {
		case AdminSectionPolicies:
			for _, setting := range data.Policies {
				anchor := adminSearchAnchor(setting.Key)
				results = append(results, settingsSearchResult{
					Section: entry.section, Anchor: anchor, Href: AdminDefaultPolicyTabPath(setting.Tab) + "#" + anchor, Page: i18n.T(ctx, "admin.policies.default_name"),
					Title: setting.Title, Place: i18n.T(ctx, "admin.policies.default_name") + " › " + setting.TabLabel, Description: setting.Description, Words: setting.Words,
				})
			}
		case AdminSectionConfiguration:
			for _, setting := range data.Configuration {
				anchor := adminSearchAnchor(setting.Name)
				results = append(results, settingsSearchResult{
					Section: entry.section, Anchor: anchor, Href: item.path + "#" + anchor, Page: page,
					Title: setting.Name, Place: page + " › " + i18n.T(ctx, "admin.configuration.group."+setting.Group), Description: i18n.T(ctx, "admin.configuration.setting."+setting.Name),
				})
			}
		case AdminSectionAccountSecurity:
			for _, shared := range settingsSearchEntries {
				if shared.section != "security" || !adminSearchAccountAnchors[shared.anchor] {
					continue
				}
				result := settingsSearchResultFor(ctx, shared)
				result.Section, result.Href, result.Page, result.Place = entry.section, auth.ManagementAccountPath+"#"+shared.anchor, page, page
				results = append(results, result)
			}
		}
	}
	return results
}

func adminSearchResult(ctx context.Context, entry adminSearchEntry, path, page, group string) settingsSearchResult {
	if entry.path != "" {
		path = entry.path
	}
	result := settingsSearchResult{Section: entry.section, Anchor: entry.anchor, Href: path, Page: page, Title: entry.name}
	switch {
	case entry.title != "":
		result.Title, result.Place = i18n.T(ctx, entry.title), page
	case entry.name != "":
		result.Place = page
	default:
		result.Title = page
		if group != "" {
			result.Place = i18n.T(ctx, group)
		}
	}
	if entry.card != "" {
		result.Place += " › " + i18n.T(ctx, entry.card)
	}
	if entry.anchor != "" {
		result.Href += "#" + entry.anchor
	}
	if entry.description != "" {
		result.Description = i18n.T(ctx, entry.description)
	}
	if entry.words != "" {
		result.Words = i18n.T(ctx, entry.words)
	}
	return result
}
