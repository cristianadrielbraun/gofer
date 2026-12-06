package handler

import (
	"errors"
	"log"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// adminSecurityOverviewRecent is how many security changes the overview
// shows.
const adminSecurityOverviewRecent = 5

// handleAdminSecurityOverview shows the Security overview: who still has to
// set up two-factor sign-in, the administrators' ways to sign in, working
// sessions by how they were signed in, failed sign-ins, the servers and
// proxies mail connects through, and the latest security changes. Each part
// is for the roles that may see what it counts.
func (h *Handler) handleAdminSecurityOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.auth == nil || !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	user, session := auth.GetCurrentUser(ctx), auth.GetCurrentSession(ctx)
	if user == nil || session == nil {
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	}
	failed := func(what string, err error) {
		log.Printf("security overview: %s: %v", what, err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_load_security_overview"), http.StatusInternalServerError)
	}
	overview, err := h.auth.SecurityOverview(ctx, user.ID)
	if err != nil {
		failed("count sign-in security", err)
		return
	}
	var counts auth.AdministratorUserCounts
	stepUpRequired := false
	if views.AdminCan(ctx, authz.UsersRead) {
		state, ok := h.loadAdminUserList(w, r, views.AdminUsersQuery{}, 1)
		if !ok {
			return
		}
		counts, stepUpRequired = state.counts, state.data.StepUpRequired
	}
	var administratorCounts auth.AdministratorUserCounts
	if views.AdminCan(ctx, authz.AdminsRead) {
		administrators, err := h.auth.ListAdministratorUserPage(ctx, user.ID, session.ID, auth.AdministratorUserQuery{Administrators: true, Limit: 1})
		if err != nil {
			failed("count administrators", err)
			return
		}
		administratorCounts = administrators.Counts
	}
	exceptions, err := h.mailSecurityExceptions(ctx)
	if err != nil {
		failed("list server exceptions", err)
		return
	}
	// Without the account store there are no proxies to count, as on the
	// Mail security page.
	var proxies []storage.OutboundProxy
	if h.accountStore != nil {
		if proxies, err = h.accountStore.ListOutboundProxies(ctx); err != nil {
			failed("list proxies", err)
			return
		}
	}

	var data views.AdminSecurityOverviewData
	var signIn []views.AdminSecurityOverviewLine
	if views.AdminCan(ctx, authz.UsersRead) {
		signIn = append(signIn, views.AdminSecurityOverviewLine{
			Key: "mfa_setup", Count: counts.MFASetup, Warn: true,
			Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionMFASetup)}.Path(1),
		})
	}
	if views.AdminCan(ctx, authz.AdminsRead) {
		signIn = append(signIn,
			views.AdminSecurityOverviewLine{Key: "administrators_mfa_setup", Count: administratorCounts.MFASetup, Warn: true, Href: views.AdminAdministratorsPath},
			views.AdminSecurityOverviewLine{Key: "administrators_no_passkey", Count: overview.AdministratorsNoPasskey, Href: views.AdminAdministratorsPath},
			views.AdminSecurityOverviewLine{Key: "administrators_few_codes", Count: overview.AdministratorsFewCodes, Warn: true, Href: views.AdminAdministratorsPath},
		)
	}
	if len(signIn) > 0 {
		data.Sections = append(data.Sections, views.AdminSecurityOverviewSection{Key: "sign_in", Lines: signIn})
	}

	sessions := views.AdminSecurityOverviewSection{Key: "sessions"}
	for _, kind := range []string{"passkey", "two_factor", "password", "legacy"} {
		if kind == "legacy" && overview.Sessions[kind] == 0 {
			continue
		}
		sessions.Lines = append(sessions.Lines, views.AdminSecurityOverviewLine{Key: "sessions_" + kind, Count: overview.Sessions[kind]})
	}
	data.Sections = append(data.Sections, sessions)

	failures := ""
	if views.AdminCan(ctx, authz.ActivityRead) {
		failures = "/admin/activity?filter=" + string(auth.AdministratorSecurityEventFilterFailures)
	}
	data.Sections = append(data.Sections, views.AdminSecurityOverviewSection{Key: "failed", Lines: []views.AdminSecurityOverviewLine{
		{Key: "failed_day", Count: overview.FailedDay, Warn: true, Href: failures, Detail: true, DetailCount: overview.ThrottledDay},
		{Key: "failed_week", Count: overview.FailedWeek, Href: failures, Detail: true, DetailCount: overview.ThrottledWeek},
	}})

	connections := views.AdminSecurityOverviewSection{Key: "connections"}
	kinds := map[string]*views.AdminSecurityOverviewLine{
		"plaintext_transport": {Key: "unencrypted_servers", Warn: true, Detail: true},
		"private_target":      {Key: "private_servers", Detail: true},
		"http_discovery":      {Key: "http_discovery"},
	}
	for _, exception := range exceptions {
		if line := kinds[exception.Kind]; line != nil {
			line.Count++
			line.DetailCount += len(exception.Accounts)
		}
	}
	for _, kind := range []string{"plaintext_transport", "private_target", "http_discovery"} {
		line := *kinds[kind]
		line.Href = "/admin/security?tab=exceptions"
		connections.Lines = append(connections.Lines, line)
	}
	administratorProxies := 0
	for _, proxy := range proxies {
		if proxy.OwnerUserID == "" {
			administratorProxies++
		}
	}
	connections.Lines = append(connections.Lines, views.AdminSecurityOverviewLine{Key: "proxies", Count: administratorProxies, Href: "/admin/security?tab=proxies"})
	if views.AdminCan(ctx, authz.UsersRead) {
		connections.Lines = append(connections.Lines, views.AdminSecurityOverviewLine{
			Key: "mail_refused", Count: counts.MailRefused, Warn: true,
			Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionMailRefused)}.Path(1),
		})
	}
	data.Sections = append(data.Sections, connections)

	switch {
	case !views.AdminCan(ctx, authz.ActivityRead):
	case stepUpRequired:
		data.RecentLocked = true
	default:
		page, err := h.auth.ListAdministrationEvents(ctx, user.ID, session.ID, audit.Filter{Action: "security."}, 0, adminSecurityOverviewRecent)
		switch {
		case err == nil:
			data.Recent = page.Records
		case errors.Is(err, auth.ErrRecentStepUpRequired):
			data.RecentLocked = true
		default:
			failed("load recent security changes", err)
			return
		}
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionSecurityOverview,
		Content: views.AdminSecurityOverviewPage(data),
	})
}
