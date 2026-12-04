package handler

import (
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// adminOverviewRecent is how many administrative changes the Overview shows.
const adminOverviewRecent = 5

// adminOverviewRefusedSince is how far back the Overview counts refused
// attempts.
const adminOverviewRefusedSince = 7 * 24 * time.Hour

// handleAdminOverview shows the console's front page: the people, what
// needs an administrator, and the latest administrative changes. It reads
// only the central database, so it stays quick however many people there
// are; what's wrong with people's mail comes from their health snapshots.
func (h *Handler) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.auth == nil || !h.auth.IsEnabled() {
		http.Redirect(w, r, views.AdminAvatarsPath, http.StatusFound)
		return
	}
	// Each part is for those whose role may see what it counts.
	var counts auth.AdministratorUserCounts
	stepUpRequired := false
	if views.AdminCan(ctx, authz.UsersRead) {
		// The counts are everyone's; a page of one is all the list it takes.
		state, ok := h.loadAdminUserList(w, r, views.AdminUsersQuery{}, 1)
		if !ok {
			return
		}
		counts, stepUpRequired = state.counts, state.data.StepUpRequired
	}
	// The Users list holds mail users; administrators, counted apart, lead
	// to their own page.
	user, session := auth.GetCurrentUser(ctx), auth.GetCurrentSession(ctx)
	var administratorCounts auth.AdministratorUserCounts
	if views.AdminCan(ctx, authz.AdminsRead) {
		administrators, err := h.auth.ListAdministratorUserPage(ctx, user.ID, session.ID, auth.AdministratorUserQuery{Administrators: true, Limit: 1})
		if err != nil {
			log.Printf("admin overview: count administrators: %v", err)
			http.Error(w, i18n.T(ctx, "server.error.failed_to_load_administrator_users"), http.StatusInternalServerError)
			return
		}
		administratorCounts = administrators.Counts
	}
	data := views.AdminOverviewData{
		Total: counts.Total, Active: counts.Active, Pending: counts.Pending,
		Disabled: counts.Disabled, Administrators: administratorCounts.Administrators,
	}
	// Each item leads to the people it counts.
	for _, item := range []views.AdminOverviewItem{
		{Key: "reset_requests", Count: counts.ResetRequested, Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionResetRequested)}.Path(1)},
		{Key: "mfa_setup", Count: counts.MFASetup, Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionMFASetup)}.Path(1)},
		{Key: "expired_invitations", Count: counts.InvitationExpired, Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionInvitationExpired)}.Path(1)},
		{Key: "deletions", Count: counts.Deleting, Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionDeleting)}.Path(1)},
		{Key: "cant_sign_in", Count: counts.CantSignIn, Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionCantSignIn)}.Path(1)},
		{Key: "sync_failing", Count: counts.SyncFailing, Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionSyncFailing)}.Path(1)},
		{Key: "mail_refused", Count: counts.MailRefused, Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionMailRefused)}.Path(1)},
		{Key: "mail_not_sent", Count: counts.MailNotSent, Href: views.AdminUsersQuery{Attention: string(auth.AdministratorUserAttentionMailNotSent)}.Path(1)},
		{Key: "administrator_reset_requests", Count: administratorCounts.ResetRequested, Href: views.AdminAdministratorsPath},
		{Key: "administrator_mfa_setup", Count: administratorCounts.MFASetup, Href: views.AdminAdministratorsPath},
	} {
		if item.Count > 0 {
			data.Attention = append(data.Attention, item)
		}
	}
	switch {
	case !views.AdminCan(ctx, authz.ActivityRead):
	case stepUpRequired:
		data.RecentLocked = true
	default:
		page, err := h.auth.ListAdministrationEvents(ctx, user.ID, session.ID, audit.Filter{}, 0, adminOverviewRecent)
		switch {
		case err == nil:
			data.Recent = page.Records
		case errors.Is(err, auth.ErrRecentStepUpRequired):
			data.RecentLocked = true
		default:
			log.Printf("admin overview: load recent changes: %v", err)
			http.Error(w, i18n.T(ctx, "server.error.failed_to_load_administrator_security_activity"), http.StatusInternalServerError)
			return
		}
		if !data.RecentLocked {
			// Refused attempts are part of the log, so only a session that
			// may read it sees them counted.
			refused, err := h.auth.ListAdministrationEvents(ctx, user.ID, session.ID, audit.Filter{
				Action: auth.AuditActionAccessDenied, Since: time.Now().Add(-adminOverviewRefusedSince),
			}, 0, audit.MaxPageSize)
			switch {
			case err != nil:
				log.Printf("admin overview: count refused attempts: %v", err)
			case len(refused.Records) > 0:
				data.Attention = append(data.Attention, views.AdminOverviewItem{
					Key: "refused", Count: len(refused.Records), Href: views.AdminAuditActivityPath + "?kind=access",
				})
			}
		}
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionOverview,
		Content: views.AdminOverviewPage(data),
	})
}
