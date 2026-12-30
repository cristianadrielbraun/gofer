package handler

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The allowed mail lists on the Policies pages: the Default policy's and a
// named policy's Mail tab show them, and each list's dialog adds or removes
// one entry at a time, sets a named policy's list or leaves it to the
// policies after it. Every change comes back to the dialog.

// adminPolicyLists are the list settings, by key, and the list each is.
var adminPolicyLists = map[string]string{
	policy.MailAllowedServers.Key:   storage.MailAllowlistServer,
	policy.MailAllowedDomains.Key:   storage.MailAllowlistDomain,
	policy.MailAllowedProviders.Key: storage.MailAllowlistProvider,
	// The server exceptions are lists too, of the kinds they were.
	policy.MailDiscoveryOverHTTP.Key:  models.MailSecurityExceptionHTTPDiscovery,
	policy.MailUnencryptedServers.Key: models.MailSecurityExceptionPlaintextTransport,
	policy.MailPrivateServers.Key:     models.MailSecurityExceptionPrivateTarget,
	// The proxies people may choose, with the default among them.
	policy.MailProxies.Key: adminPolicyProxyList,
	// The meeting servers people get.
	policy.MeetingServers.Key: adminPolicyMeetingServerList,
}

// adminPolicyProxyList is the proxies list's name among the lists; its
// changes go through ChangeProxyList, not ChangeMailList.
const adminPolicyProxyList = "proxies"

// adminPolicyMeetingServerList is the meeting servers' name among the
// lists; changeAdminMeetingServers makes its changes.
const adminPolicyMeetingServerList = "meeting_servers"

// adminPolicyServerList reports whether setting is a list of servers,
// whose entries are a protocol, a host and a port.
func adminPolicyServerList(setting *policy.Setting) bool {
	return setting == policy.MailUnencryptedServers || setting == policy.MailPrivateServers
}

// adminPolicyListText is a list's value in words: what it holds, or that it
// limits nothing.
func adminPolicyListText(ctx context.Context, setting *policy.Setting, value any) string {
	entries, _ := value.([]string)
	if setting == policy.MailAllowedProviders {
		gmail, outlook := slices.Contains(entries, providers.ProviderGmail), slices.Contains(entries, providers.ProviderOutlook)
		switch {
		case gmail && outlook:
			return i18n.T(ctx, "admin.policies.providers.both")
		case gmail:
			return "Gmail"
		case outlook:
			return "Outlook"
		}
		return i18n.T(ctx, "admin.policies.providers.none")
	}
	if setting == policy.MeetingServers {
		return adminMeetingServersText(ctx, value)
	}
	// The proxies are ids; the dialog shows their names.
	if setting == policy.MailProxies {
		if len(entries) == 0 {
			return i18n.T(ctx, "admin.policies.proxies.none")
		}
		return i18n.N(ctx, "admin.policies.proxies.count", len(entries), "count", i18n.Number(ctx, len(entries)))
	}
	// Server exceptions say only how many there are: their entries are
	// long, and the dialog lists them.
	if adminPolicyExceptionList(setting) && len(entries) > 0 {
		key := "admin.policies.exceptions.servers_count"
		if !adminPolicyServerList(setting) {
			key = "admin.policies.exceptions.domains_count"
		}
		return i18n.N(ctx, key, len(entries), "count", i18n.Number(ctx, len(entries)))
	}
	switch {
	case len(entries) == 0 && adminPolicyExceptionList(setting):
		return i18n.T(ctx, "admin.policies.list.no_exceptions")
	case len(entries) == 0:
		return i18n.T(ctx, "admin.policies.list.no_limit")
	case len(entries) > 3:
		return i18n.T(ctx, "admin.policies.list.more", "entries", strings.Join(entries[:3], ", "), "count", i18n.Number(ctx, len(entries)-3))
	}
	return strings.Join(entries, ", ")
}

// adminPolicyValueText is a setting's value in words, whatever its kind.
func adminPolicyValueText(ctx context.Context, setting *policy.Setting, value any) string {
	if _, list := adminPolicyLists[setting.Key]; list {
		return adminPolicyListText(ctx, setting, value)
	}
	return adminPolicyValueLabel(ctx, setting, value)
}

// adminPolicyStoredList is the list a policy stores for setting, and
// whether it stores one.
func adminPolicyStoredList(setting *policy.Setting, values []policy.Value) ([]string, bool) {
	for _, stored := range values {
		if stored.Key != setting.Key {
			continue
		}
		decoded, err := setting.Decode(stored.JSON)
		if err != nil {
			return nil, true
		}
		entries, _ := decoded.([]string)
		return entries, true
	}
	return nil, false
}

// adminPolicyListDialogFor is a list's dialog on the policy with policyID:
// what the policy stores, and the form every change posts to.
func adminPolicyListDialogFor(ctx context.Context, found policy.Policy, setting *policy.Setting, values []policy.Value, typed, refusal string) *views.AdminPolicyListDialog {
	action := views.AdminNamedPolicySettingPath(found.ID, setting.Key)
	if found.Default {
		action = views.AdminPolicySettingPath(setting.Key)
	}
	entries, set := adminPolicyStoredList(setting, values)
	d := &views.AdminPolicyListDialog{
		Key: setting.Key, Title: i18n.T(ctx, setting.Label), Help: adminPolicyHelpInFull(ctx, setting),
		Action: action, CSRFToken: auth.CSRFToken(ctx, http.MethodPost, action),
		Named: !found.Default, Set: set || found.Default, Entries: entries,
		Typed: typed, Error: refusal,
	}
	switch setting {
	case policy.MailAllowedServers:
		d.Empty = i18n.T(ctx, "admin.allowlist.servers_empty")
		d.Placeholder = i18n.T(ctx, "admin.allowlist.or", "a", "imap.example.org", "b", "*.example.org")
		d.AddLabel = i18n.T(ctx, "admin.allowlist.add_server")
	case policy.MailAllowedDomains:
		d.Empty = i18n.T(ctx, "admin.allowlist.domains_empty")
		d.Placeholder = i18n.T(ctx, "admin.allowlist.or", "a", "example.org", "b", "*.example.org")
		d.AddLabel = i18n.T(ctx, "admin.allowlist.add_domain")
	case policy.MailDiscoveryOverHTTP:
		d.Empty = i18n.T(ctx, "admin.policies.exceptions.domains_empty")
		d.Placeholder = "lab.example.org"
		d.AddLabel = i18n.T(ctx, "admin.policies.exceptions.add_domain")
		d.Confirm, d.ConfirmAction = i18n.T(ctx, "admin.security.http_confirm"), i18n.T(ctx, "admin.security.http_confirm_action")
	case policy.MailUnencryptedServers, policy.MailPrivateServers:
		d.Empty = i18n.T(ctx, "admin.policies.exceptions.servers_empty")
		d.Protocols = storage.ServerExceptionProtocols(adminPolicyLists[setting.Key])
		d.AddLabel = i18n.T(ctx, "admin.policies.exceptions.add_server")
		if setting == policy.MailUnencryptedServers {
			d.Confirm, d.ConfirmAction = i18n.T(ctx, "admin.security.plaintext_confirm"), i18n.T(ctx, "admin.security.plaintext_confirm_action")
		} else {
			d.Confirm, d.ConfirmAction = i18n.T(ctx, "admin.security.private_confirm"), i18n.T(ctx, "admin.security.private_confirm_action")
		}
	case policy.MeetingServers:
		d.Empty = i18n.T(ctx, "settings.meetings.none")
		d.AddLabel = i18n.T(ctx, "settings.meetings.add")
		d.MeetingServers, d.MeetingServerList = adminStoredMeetingServers(values), true
	case policy.MailProxies:
		d.Empty = i18n.T(ctx, "admin.policies.proxies.empty")
		d.AddLabel = i18n.T(ctx, "admin.policies.proxies.add")
	case policy.MailAllowedProviders:
		d.Providers = true
		d.Gmail, d.Outlook = slices.Contains(entries, providers.ProviderGmail), slices.Contains(entries, providers.ProviderOutlook)
		servers, _ := adminPolicyStoredList(policy.MailAllowedServers, values)
		d.ServersLimited = len(servers) > 0 || d.Gmail || d.Outlook
	}
	return d
}

// adminPolicyListDialog is adminPolicyListDialogFor with, for the proxies
// list, the administrator's proxies by name: those the policy offers, which
// is its default, and those it could add.
func (h *Handler) adminPolicyListDialog(ctx context.Context, found policy.Policy, setting *policy.Setting, values []policy.Value, typed, refusal string) (*views.AdminPolicyListDialog, error) {
	d := adminPolicyListDialogFor(ctx, found, setting, values, typed, refusal)
	store := h.proxyStore()
	if setting != policy.MailProxies || store == nil {
		return d, nil
	}
	saved, err := store.ListOutboundProxies(ctx)
	if err != nil {
		return nil, err
	}
	defaultID := ""
	for _, stored := range values {
		if stored.Key != policy.MailDefaultProxy.Key {
			continue
		}
		if decoded, err := policy.MailDefaultProxy.Decode(stored.JSON); err == nil {
			defaultID = decoded.(string)
		}
	}
	d.ProxyList = true
	for _, p := range saved {
		if slices.Contains(d.Entries, p.ID) {
			d.Proxies = append(d.Proxies, views.AdminPolicyProxy{ID: p.ID, Name: p.Name, Default: p.ID == defaultID})
		} else {
			d.ProxyChoices = append(d.ProxyChoices, views.AdminPolicyProxy{ID: p.ID, Name: p.Name})
		}
	}
	return d, nil
}

// changeAdminPolicyList makes the change a list's dialog sent to the policy
// with policyID, then comes back to the dialog. The mailboxes the change
// refuses stop, and the ones it lets in reconnect, right away.
func (h *Handler) changeAdminPolicyList(w http.ResponseWriter, r *http.Request, actor admin.Actor, policyID string, setting *policy.Setting) {
	ctx := r.Context()
	if h.ownedMailbox != nil {
		var cancel context.CancelFunc
		ctx, cancel = h.ownedAdminDiagnosticContext(ctx)
		defer cancel()
		r = r.WithContext(ctx)
	}
	op := auth.MailListOp(r.PostFormValue("op"))
	if setting == policy.MailProxies {
		h.changeAdminPolicyProxies(w, r, actor, policyID, op)
		return
	}
	if setting == policy.MeetingServers {
		h.changeAdminMeetingServers(w, r, actor, policyID, op)
		return
	}
	list := adminPolicyLists[setting.Key]
	if adminPolicyServerList(setting) && op == auth.MailListAdd {
		// The form sends a server's protocol, host and port; the entry is
		// written from them, as typed, so a refused one fills the form in
		// again.
		_ = r.ParseForm()
		r.PostForm.Set("value", strings.TrimSpace(r.PostFormValue("protocol"))+"://"+adminPolicyServerHost(r.PostFormValue("host"))+":"+strings.TrimSpace(r.PostFormValue("port")))
	}
	value, err := h.adminService().ChangeMailList(ctx, actor, policyID, list, r.PostFormValue("value"), op, adminPolicyImpactChoice(r))
	if err != nil {
		h.refuseAdminPolicyListChange(w, r, actor, policyID, setting, err)
		return
	}
	if h.ownedMailbox != nil {
		h.checkMailRefusalsIfChanged(ctx)
	}
	if adminPolicyExceptionList(setting) {
		// Accounts that connect through the server connect, or stop, as
		// their owners' exceptions now say. Setting or clearing a whole
		// list can change any server's.
		if op == auth.MailListAdd || op == auth.MailListRemove {
			h.restartAccountsUsingServerException(ctx, list, value)
		} else {
			h.reconnectAllAccounts(ctx)
		}
	}
	h.setAdminFlashSuccess(w, adminPolicyListNotice(ctx, setting, op, value))
	if policyID == policy.DefaultID {
		redirectAdmin(w, r, views.AdminPolicySettingPath(setting.Key))
		return
	}
	redirectAdmin(w, r, views.AdminNamedPolicySettingPath(policyID, setting.Key))
}

// changeAdminPolicyProxies makes a change to the proxies a policy offers,
// or its default, then reconnects every account so each takes the proxy
// its owner's policies now give it.
func (h *Handler) changeAdminPolicyProxies(w http.ResponseWriter, r *http.Request, actor admin.Actor, policyID string, op auth.MailListOp) {
	ctx := r.Context()
	value := strings.TrimSpace(r.PostFormValue("value"))
	if err := h.adminService().ChangeProxyList(ctx, actor, policyID, value, op, adminPolicyImpactChoice(r)); err != nil {
		h.refuseAdminPolicyListChange(w, r, actor, policyID, policy.MailProxies, err)
		return
	}
	h.reconnectAllAccounts(ctx)
	notice := i18n.T(ctx, "admin.policies.setting_saved", "setting", i18n.T(ctx, policy.MailProxies.Label))
	if name := h.outboundProxyName(ctx, value); name != "" {
		switch op {
		case auth.MailListAdd:
			notice = i18n.T(ctx, "admin.policies.proxies.added", "name", name)
		case auth.MailListRemove:
			notice = i18n.T(ctx, "admin.policies.proxies.removed", "name", name)
		case auth.ProxyListDefault:
			notice = i18n.T(ctx, "admin.policies.proxies.made_default", "name", name)
		}
	} else if op == auth.ProxyListDefault {
		notice = i18n.T(ctx, "admin.policies.proxies.no_default_saved")
	}
	h.setAdminFlashSuccess(w, notice)
	if policyID == policy.DefaultID {
		redirectAdmin(w, r, views.AdminPolicySettingPath(policy.MailProxies.Key))
		return
	}
	redirectAdmin(w, r, views.AdminNamedPolicySettingPath(policyID, policy.MailProxies.Key))
}

// outboundProxyName is the name of the administrator's proxy with id, or
// "" when there's none.
func (h *Handler) outboundProxyName(ctx context.Context, id string) string {
	store := h.proxyStore()
	if id == "" || store == nil {
		return ""
	}
	saved, err := store.ListOutboundProxies(ctx)
	if err != nil {
		return ""
	}
	for _, p := range saved {
		if p.ID == id {
			return p.Name
		}
	}
	return ""
}

// adminPolicyListNotice says what a change to a list did.
func adminPolicyListNotice(ctx context.Context, setting *policy.Setting, op auth.MailListOp, value string) string {
	switch {
	case op == auth.MailListSet || op == auth.MailListClear:
		return i18n.T(ctx, "admin.policies.setting_saved", "setting", i18n.T(ctx, setting.Label))
	case setting == policy.MailAllowedProviders:
		name := "Gmail"
		if value == providers.ProviderOutlook {
			name = "Outlook"
		}
		if op == auth.MailListAdd {
			return i18n.T(ctx, "auth.allowlist.provider_allowed", "provider", name)
		}
		return i18n.T(ctx, "auth.allowlist.provider_blocked", "provider", name)
	case op == auth.MailListRemove:
		return i18n.T(ctx, "auth.allowlist.removed")
	case setting == policy.MailAllowedDomains:
		return i18n.T(ctx, "auth.allowlist.domain_added", "domain", value)
	case setting == policy.MailDiscoveryOverHTTP:
		return i18n.T(ctx, "auth.admin.exception.http_added", "domain", value)
	case adminPolicyServerList(setting):
		return i18n.T(ctx, "admin.policies.exceptions.server_added", "server", views.ServerExceptionLabel(ctx, value))
	}
	return i18n.T(ctx, "auth.allowlist.server_added", "server", value)
}

// refuseAdminPolicyListChange asks about what the change would take from
// people, or shows the dialog again with why it didn't go through: on its
// field for an entry that isn't one, or as a
// message, with verification when that's why.
func (h *Handler) refuseAdminPolicyListChange(w http.ResponseWriter, r *http.Request, actor admin.Actor, policyID string, setting *policy.Setting, err error) {
	ctx := r.Context()
	if confirm := adminPolicyImpactConfirmation(ctx, r, err); confirm != nil {
		if policyID == policy.DefaultID {
			h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{impact: confirm})
		} else {
			h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), impact: confirm})
		}
		return
	}
	status, message := http.StatusBadRequest, ""
	typed, refusal := "", ""
	switch {
	case errors.Is(err, storage.ErrServerExceptionEntry) && setting == policy.MailDiscoveryOverHTTP:
		typed, refusal = r.PostFormValue("value"), i18n.T(ctx, "auth.admin.exception.domain_invalid")
	case errors.Is(err, storage.ErrServerExceptionEntry) && setting == policy.MailUnencryptedServers:
		typed, refusal = r.PostFormValue("value"), i18n.T(ctx, "auth.admin.exception.plaintext_invalid")
	case errors.Is(err, storage.ErrServerExceptionEntry):
		typed, refusal = r.PostFormValue("value"), i18n.T(ctx, "auth.admin.exception.private_invalid")
	case errors.Is(err, storage.ErrMailAllowlistEntry) && setting == policy.MailAllowedDomains:
		typed, refusal = r.PostFormValue("value"), i18n.T(ctx, "auth.allowlist.domain_invalid")
	case errors.Is(err, storage.ErrMailAllowlistEntry):
		typed, refusal = r.PostFormValue("value"), i18n.T(ctx, "auth.allowlist.server_invalid")
	case errors.Is(err, auth.ErrMailListProvider):
		message = i18n.T(ctx, "auth.allowlist.choose_provider")
	case errors.Is(err, auth.ErrProxyUnknown):
		message = i18n.T(ctx, "admin.proxies.not_found")
	default:
		status, message = adminPolicyRefusal(ctx, err, "changing a list of")
	}
	verify := admin.CodeOf(err) == admin.CodeVerificationRequired
	if policyID != policy.DefaultID {
		h.renderNamedPolicy(w, r, adminNamedPolicyExtras{
			tab: adminPolicyTabOf(setting), setting: setting.Key, status: status, pageError: message, verify: verify,
			listTyped: typed, listError: refusal,
		})
		return
	}
	dialog, loadErr := h.adminDefaultPolicyListDialog(ctx, actor, setting, typed, refusal)
	if loadErr != nil {
		h.adminPolicyLoadFailed(w, r, loadErr)
		return
	}
	h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{status: status, listDialog: dialog, pageError: message, verify: verify})
}

// adminDefaultPolicyListDialog is a list's dialog on the Default policy.
func (h *Handler) adminDefaultPolicyListDialog(ctx context.Context, actor admin.Actor, setting *policy.Setting, typed, refusal string) (*views.AdminPolicyListDialog, error) {
	detail, err := h.adminService().Policy(ctx, actor, policy.DefaultID)
	if err != nil {
		return nil, err
	}
	return h.adminPolicyListDialog(ctx, detail.Policy, setting, detail.Values, typed, refusal)
}

// adminPolicyExceptionList reports whether setting is one of the server
// exception lists.
func adminPolicyExceptionList(setting *policy.Setting) bool {
	_, exception := policy.ServerExceptionSetting(adminPolicyLists[setting.Key])
	return exception
}

// adminPolicyServerHost is a host as typed for a server entry: an IPv6
// address goes in brackets, so the port after it can be told apart.
func adminPolicyServerHost(host string) string {
	host = strings.Trim(strings.TrimSpace(host), "[]")
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}
