package handler

import (
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// adminPolicySearchWords are the translation keys of other words to find a
// policy's setting by. Most are the ones Settings has for what people see of
// the same setting.
var adminPolicySearchWords = map[string]string{
	policy.MFARequired.Key:               "settings.search.words.authenticator_app",
	policy.SignInMethods.Key:             "admin.search.words.sign_in",
	policy.SessionIdleTimeout.Key:        "settings.search.words.sessions",
	policy.SessionLifetime.Key:           "settings.search.words.sessions",
	policy.OwnProxies.Key:                "settings.search.words.own_proxies",
	policy.MailProxies.Key:               "settings.search.words.own_proxies",
	policy.MailPrivateServers.Key:        "settings.search.words.mail_security",
	policy.MailUnencryptedServers.Key:    "settings.search.words.mail_security",
	policy.MailMaxAccounts.Key:           "admin.search.words.max_accounts",
	policy.MailExport.Key:                "settings.search.words.mail_export",
	policy.MailImport.Key:                "settings.search.words.mail_transfer",
	policy.ProfileTransfer.Key:           "settings.search.words.profile_export",
	policy.WebPush.Key:                   "settings.search.words.desktop_notifications",
	policy.Jitsi.Key:                     "settings.search.words.online_meetings",
	policy.MeetingServers.Key:            "settings.search.words.online_meetings",
	policy.OwnMeetingServers.Key:         "settings.search.words.online_meetings",
	policy.AIAccess.Key:                  "settings.search.words.ai_access",
	policy.MinSyncInterval.Key:           "settings.search.words.sync_frequency",
	policy.MaxKeepContent.Key:            "admin.search.words.storage",
	policy.KeepContentMaxMessageSize.Key: "admin.search.words.storage",
	policy.KeepContentOverLimit.Key:      "admin.search.words.storage",
	policy.GroupConversations.Key:        "settings.search.words.group_conversations",
	policy.ThemeMode.Key:                 "settings.search.words.color_mode",
	policy.ThemeStyle.Key:                "settings.search.words.visual_style",
	policy.TimeFormat.Key:                "settings.search.words.time_format",
	policy.WeekStart.Key:                 "settings.search.words.week_start",
	policy.ServerName.Key:                "admin.search.words.branding",
	policy.SignInMessage.Key:             "admin.search.words.branding",
}

// handleAdminSearch sends the console's pages and settings for its search
// field: the ones the administrator's role shows them.
func (h *Handler) handleAdminSearch(w http.ResponseWriter, r *http.Request) {
	if h.auth == nil || !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	data := views.AdminSearchData{Mailboxes: h.mailCredentials().Config() != nil, MailServers: h.auth.HasMailLogin()}
	if views.AdminCan(ctx, authz.DiagnosticsRead) {
		data.Configuration = h.configuration
	}
	if views.AdminCan(ctx, authz.PoliciesRead) {
		for _, tab := range adminPolicyTabs {
			for _, setting := range policy.Settings() {
				if _, shown := adminPolicySettings[setting.Key]; !shown || setting.Category != tab.category {
					continue
				}
				found := views.AdminSearchPolicy{
					Key: setting.Key, Tab: tab.tab, TabLabel: i18n.T(ctx, tab.label),
					Title: i18n.T(ctx, setting.Label), Description: adminPolicyHelpInFull(ctx, setting),
				}
				if words, ok := adminPolicySearchWords[setting.Key]; ok {
					found.Words = i18n.T(ctx, words)
				}
				data.Policies = append(data.Policies, found)
			}
		}
	}
	h.writeAdminFragment(w, r, views.AdminSearchResults(data))
}
