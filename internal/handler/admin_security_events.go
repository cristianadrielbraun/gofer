package handler

import (
	"context"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

const adminSecurityActivityPath = "/admin/activity"

func adminSecurityActivityViewData(ctx context.Context, page *auth.AdministratorSecurityEventPage) views.AdminSecurityActivityData {
	data := views.AdminSecurityActivityData{ManagedMode: true}
	if page == nil {
		return data
	}
	data.TotalEvents = page.TotalEvents
	data.Page = page.Page
	data.TotalPages = page.TotalPages
	data.PreviousPage = page.Page - 1
	data.NextPage = page.Page + 1
	data.HasPrevious = page.Page > 1
	data.HasNext = page.Page < page.TotalPages
	data.Events = make([]views.AdminSecurityActivityEventData, 0, len(page.Events))
	for _, event := range page.Events {
		actor := strings.TrimSpace(event.ActorUsername)
		if actor == "" {
			actor = i18n.T(ctx, "security.event.actor.system")
		}
		subject := strings.TrimSpace(event.SubjectUsername)
		if subject == "" {
			subject = i18n.T(ctx, "security.event.subject.instance")
		}
		status := i18n.T(ctx, "security.event.status.failed")
		if event.Success {
			status = i18n.T(ctx, "security.event.status.completed")
		}
		data.Events = append(data.Events, views.AdminSecurityActivityEventData{
			Title:          securityEventTitle(ctx, event.EventType, event.Success),
			Detail:         securityEventDetail(ctx, event.Reason, event.Success),
			OccurredAt:     formatSecuritySessionTime(ctx, event.OccurredAt),
			Client:         views.ClientLabel(ctx, event.UserAgent),
			Status:         status,
			Actor:          actor,
			Subject:        subject,
			SubjectDeleted: event.SubjectDeleted,
			Successful:     event.Success,
		})
	}
	if len(page.Events) > 0 {
		data.FirstEvent = (page.Page-1)*page.PageSize + 1
		data.LastEvent = data.FirstEvent + int64(len(page.Events)) - 1
	}
	return data
}

func parseAdminSecurityActivityFilter(r *http.Request) (auth.AdministratorSecurityEventFilter, error) {
	values, present := r.URL.Query()["filter"]
	if !present {
		return auth.AdministratorSecurityEventFilterAll, nil
	}
	if len(values) != 1 || values[0] == "" {
		return "", errors.New("filter must be one supported activity category")
	}
	filter := auth.AdministratorSecurityEventFilter(values[0])
	if !filter.Valid() || filter == auth.AdministratorSecurityEventFilterAll {
		return "", errors.New("filter must be one supported activity category")
	}
	return filter, nil
}

func setAdminSecurityActivityHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
}

func (h *Handler) handleAdminSecurityActivity(w http.ResponseWriter, r *http.Request) {
	setAdminSecurityActivityHeaders(w)
	requestedPage, err := parseSecurityActivityPage(r)
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}
	filter, err := parseAdminSecurityActivityFilter(r)
	if err != nil {
		http.Error(w, serverText(r.Context(), err.Error()), http.StatusBadRequest)
		return
	}

	data := views.AdminSecurityActivityData{
		ManagedMode: h.auth != nil && h.auth.IsEnabled(),
		Filter:      string(filter),
	}
	verification := views.AdminSecurityVerificationData{}
	if data.ManagedMode {
		access, accessErr := h.auth.GetSecuritySettingsAccess(r.Context(), auth.GetSessionToken(r))
		if errors.Is(accessErr, auth.ErrSecuritySessionInvalid) {
			auth.ClearSessionCookie(w, h.auth.Config().SecureCookies)
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			return
		}
		if accessErr != nil {
			log.Printf("authorize administrator security activity: %v", accessErr)
			http.Error(w, i18n.T(r.Context(), "server.error.failed_to_authorize_administrator_security_activity"), http.StatusInternalServerError)
			return
		}
		if !access.StepUpFresh {
			data.StepUpRequired = true
			verification = adminSecurityVerificationViewData(
				r.Context(), access, adminSecurityActivityReturnTo(requestedPage, filter),
				r.URL.Query().Get("verification_required") == "1",
			)
		}

		currentUser := auth.GetCurrentUser(r.Context())
		currentSession := auth.GetCurrentSession(r.Context())
		actorUserID := ""
		actorSessionID := ""
		if currentUser != nil {
			actorUserID = currentUser.ID
		}
		if currentSession != nil {
			actorSessionID = currentSession.ID
		}
		if !data.StepUpRequired {
			retention, retentionErr := h.auth.AuthenticationEventRetention(r.Context())
			if retentionErr != nil {
				log.Printf("load authentication event retention: %v", retentionErr)
				http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_administrator_security_activity"), http.StatusInternalServerError)
				return
			}
			page, loadErr := h.auth.ListAdministratorSecurityEventPage(
				r.Context(), actorUserID, actorSessionID, filter, requestedPage,
			)
			switch {
			case loadErr == nil:
				data = adminSecurityActivityViewData(r.Context(), page)
				data.Filter = string(filter)
				if err := h.adminSecurityRetentionViewData(r, &data, retention.Days, actorUserID); err != nil {
					log.Printf("load authentication event retention: %v", err)
					http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_administrator_security_activity"), http.StatusInternalServerError)
					return
				}
			case errors.Is(loadErr, auth.ErrRecentStepUpRequired):
				data.StepUpRequired = true
				data.Filter = string(filter)
				access.StepUpFresh = false
				verification = adminSecurityVerificationViewData(
					r.Context(), access, adminSecurityActivityReturnTo(requestedPage, filter), true,
				)
			case errors.Is(loadErr, auth.ErrAdministratorRequired):
				http.Error(w, i18n.T(r.Context(), "server.error.admin_access_required"), http.StatusForbidden)
				return
			default:
				log.Printf("load administrator security activity: %v", loadErr)
				http.Error(w, i18n.T(r.Context(), "server.error.failed_to_load_administrator_security_activity"), http.StatusInternalServerError)
				return
			}
		}
	}

	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{
		Section: views.AdminSectionActivity,
		Content: views.AdminSecurityActivityPage(data, verification),
	})
}

// adminSecurityRetentionViewData fills the tab's Settings dialog: how long
// events are kept, open when ?retention=1 asks. With ?days= shorter than
// that, the dialog asks first to remove the events older than it.
func (h *Handler) adminSecurityRetentionViewData(r *http.Request, data *views.AdminSecurityActivityData, days int, actorUserID string) error {
	ctx := r.Context()
	data.RetentionDays = days
	data.RetentionMinimum, data.RetentionMaximum = auth.MinimumAuthenticationEventRetentionDays, auth.MaximumAuthenticationEventRetentionDays
	data.RetentionCSRFToken = auth.CSRFToken(ctx, http.MethodPost, views.AdminSecurityRetentionPath)
	query := r.URL.Query()
	data.RetentionOpen = query.Get("retention") == "1"
	shorter, err := strconv.Atoi(query.Get("days"))
	if !data.RetentionOpen || err != nil || shorter < data.RetentionMinimum || shorter >= days {
		return nil
	}
	removes, err := h.auth.CountAuthenticationEventsOlderThan(ctx, actorUserID, shorter)
	if err != nil {
		return err
	}
	if removes > 0 {
		data.RetentionConfirmDays, data.RetentionRemoves = shorter, removes
	}
	return nil
}

// handleSetSecurityRetention keeps sign-in and security events for the
// chosen number of days. Keeping them for less time removes the older ones,
// so it asks first, in the dialog, saying how many.
func (h *Handler) handleSetSecurityRetention(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.auth == nil || !h.auth.IsEnabled() {
		http.Error(w, i18n.T(ctx, "server.error.managed_authentication_is_required"), http.StatusForbidden)
		return
	}
	actor, ok := h.adminActor(w, r)
	if !ok {
		return
	}
	retry := adminSecurityActivityPath + "?retention=1"
	days, err := strconv.Atoi(strings.TrimSpace(r.PostFormValue("days")))
	if err != nil || days < auth.MinimumAuthenticationEventRetentionDays || days > auth.MaximumAuthenticationEventRetentionDays {
		h.setAdminFlashError(w, i18n.T(ctx, "auth.admin.retention.invalid", "min", i18n.Number(ctx, auth.MinimumAuthenticationEventRetentionDays), "max", i18n.Number(ctx, auth.MaximumAuthenticationEventRetentionDays)))
		http.Redirect(w, r, retry, http.StatusSeeOther)
		return
	}
	current, err := h.auth.AuthenticationEventRetention(ctx)
	if err != nil {
		log.Printf("load authentication event retention: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_update_security_activity_retention"), http.StatusInternalServerError)
		return
	}
	if days < current.Days && r.PostFormValue("confirm") != "1" {
		removes, err := h.auth.CountAuthenticationEventsOlderThan(ctx, actor.UserID, days)
		if err != nil {
			log.Printf("count authentication events to remove: %v", err)
			http.Error(w, i18n.T(ctx, "server.error.failed_to_update_security_activity_retention"), http.StatusInternalServerError)
			return
		}
		if removes > 0 {
			http.Redirect(w, r, retry+"&days="+strconv.Itoa(days), http.StatusSeeOther)
			return
		}
	}
	result, err := h.auth.SetAuthenticationEventRetention(ctx, auth.SetAuthenticationEventRetentionOptions{
		ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, Days: days,
	})
	switch {
	case err == nil:
	case errors.Is(err, auth.ErrRecentStepUpRequired):
		http.Redirect(w, r, adminSecurityActivityPath+"?verification_required=1", http.StatusSeeOther)
		return
	case errors.Is(err, auth.ErrAdministratorRequired):
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	case errors.Is(err, auth.ErrAuthenticationEventRetentionInvalid):
		h.setAdminFlashError(w, i18n.T(ctx, "auth.admin.retention.invalid", "min", i18n.Number(ctx, auth.MinimumAuthenticationEventRetentionDays), "max", i18n.Number(ctx, auth.MaximumAuthenticationEventRetentionDays)))
		http.Redirect(w, r, retry, http.StatusSeeOther)
		return
	default:
		log.Printf("set authentication event retention: %v", err)
		http.Error(w, i18n.T(ctx, "server.error.failed_to_update_security_activity_retention"), http.StatusInternalServerError)
		return
	}
	if result.Changed {
		h.wakeAuthenticationEventRetention()
		h.setAdminFlashSuccess(w, i18n.N(ctx, "auth.admin.retention.changed", days, "count", i18n.Number(ctx, days)))
	} else {
		h.setAdminFlashSuccess(w, i18n.N(ctx, "auth.admin.retention.unchanged", days, "count", i18n.Number(ctx, days)))
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, adminSecurityActivityPath, http.StatusSeeOther)
}
