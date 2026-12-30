package handler

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The meeting servers a policy gives people, in a dialog like the other
// lists', with the form Settings has for people's own.

// adminMeetingServersText is a list of meeting servers in words: their
// names, or that there are none.
func adminMeetingServersText(ctx context.Context, value any) string {
	servers, _ := value.([]calendar.MeetingServer)
	if len(servers) == 0 {
		return i18n.T(ctx, "admin.policies.meeting_servers.none")
	}
	var names []string
	for _, server := range servers {
		names = append(names, server.Name)
	}
	if len(names) > 3 {
		return i18n.T(ctx, "admin.policies.list.more", "entries", strings.Join(names[:3], ", "), "count", i18n.Number(ctx, len(names)-3))
	}
	return strings.Join(names, ", ")
}

// adminStoredMeetingServers are the meeting servers a policy's values list.
func adminStoredMeetingServers(values []policy.Value) []calendar.MeetingServer {
	for _, stored := range values {
		if stored.Key == policy.MeetingServers.Key {
			decoded, _ := policy.MeetingServers.Decode(stored.JSON)
			servers, _ := decoded.([]calendar.MeetingServer)
			return servers
		}
	}
	return nil
}

// adminEditMeetingServer fills a list dialog's form with the meeting server
// at address, to change it. Without that server, the form adds one.
func adminEditMeetingServer(d *views.AdminPolicyListDialog, address string) {
	for _, server := range d.MeetingServers {
		if server.Address == address {
			d.MeetingServer = views.MeetingServerForm{Replacing: address, Server: server}
		}
	}
}

// changeAdminMeetingServers makes a change to the meeting servers a policy
// gives people, then comes back to the dialog. On the Default policy, an
// empty list is setting none.
func (h *Handler) changeAdminMeetingServers(w http.ResponseWriter, r *http.Request, actor admin.Actor, policyID string, op auth.MailListOp) {
	ctx, setting := r.Context(), policy.MeetingServers
	detail, err := h.adminService().Policy(ctx, actor, policyID)
	if err != nil {
		h.refuseAdminPolicyListChange(w, r, actor, policyID, setting, err)
		return
	}
	servers := slices.Clone(adminStoredMeetingServers(detail.Values))
	form := meetingServerFormSent(r)
	switch op {
	case auth.MailListAdd:
		servers, err = calendar.PutMeetingServer(servers, form.Replacing, form.Server)
	case auth.MailListRemove:
		servers = calendar.RemoveMeetingServer(servers, form.Replacing)
	case auth.MailListSet, auth.MailListClear:
	default:
		http.Error(w, i18n.T(ctx, "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}
	if refused, ok := refuseMeetingServer(ctx, form, err); ok {
		h.refuseAdminMeetingServer(w, r, actor, detail.Policy, detail.Values, refused)
		return
	}
	change := policy.ValueChange{Key: setting.Key}
	if op != auth.MailListClear && !(detail.Policy.Default && len(servers) == 0) {
		if servers == nil {
			servers = []calendar.MeetingServer{}
		}
		change.JSON, err = setting.Encode(servers)
	}
	if err == nil {
		_, err = h.adminService().SetPolicyValues(ctx, actor, policyID, detail.Policy.Version, []policy.ValueChange{change},
			adminTwoFactorChoice(r), adminSignInMethodsChoice(r), adminPolicyImpactChoice(r))
	}
	if err != nil {
		h.refuseAdminPolicyListChange(w, r, actor, policyID, setting, err)
		return
	}
	h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.policies.setting_saved", "setting", i18n.T(ctx, setting.Label)))
	if detail.Policy.Default {
		redirectAdmin(w, r, views.AdminPolicySettingPath(setting.Key))
		return
	}
	redirectAdmin(w, r, views.AdminNamedPolicySettingPath(policyID, setting.Key))
}

// refuseAdminMeetingServer shows the dialog again with the server that was
// sent and why it isn't taken.
func (h *Handler) refuseAdminMeetingServer(w http.ResponseWriter, r *http.Request, actor admin.Actor, found policy.Policy, values []policy.Value, refused views.MeetingServerForm) {
	ctx, setting := r.Context(), policy.MeetingServers
	if !found.Default {
		h.renderNamedPolicy(w, r, adminNamedPolicyExtras{tab: adminPolicyTabOf(setting), setting: setting.Key, status: http.StatusBadRequest, meetingServer: &refused})
		return
	}
	dialog, err := h.adminPolicyListDialog(ctx, found, setting, values, "", "")
	if err != nil {
		h.adminPolicyLoadFailed(w, r, err)
		return
	}
	dialog.MeetingServer = refused
	h.renderDefaultPolicy(w, r, adminPolicyTabOf(setting), adminDefaultPolicyExtras{status: http.StatusBadRequest, listDialog: dialog})
}
