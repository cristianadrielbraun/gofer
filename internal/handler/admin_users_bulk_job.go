package handler

import (
	"context"
	"log"
	"net/http"
	"slices"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// adminUsersBulkProgressStep is how many people a background change goes
// through between reports of its progress, so thousands of people don't
// send thousands of events.
const adminUsersBulkProgressStep = 20

// adminUsersBulkBackgroundPlan is the dialog of a change to everyone a
// list matches when they're more than one step takes: how many it would
// change and how many it leaves out, by reason, without naming them.
func (h *Handler) adminUsersBulkBackgroundPlan(ctx context.Context, actor admin.Actor, action admin.BulkAction, query auth.AdministratorUserQuery, policy auth.InstanceMFAPolicy, plan views.AdminUsersBulkData) (views.AdminUsersBulkData, error) {
	query.Limit = -1
	page, err := h.auth.ListAdministratorUserPage(ctx, actor.UserID, actor.SessionID, query)
	if err != nil {
		return plan, err
	}
	plan.Background = true
	counts := map[string]int{}
	for _, user := range page.Users {
		reason := string(admin.BulkReason(actor.UserID, action, user, policy))
		if reason == "" {
			plan.ChangeCount++
			continue
		}
		if counts[reason] == 0 {
			plan.LeftOutCounts = append(plan.LeftOutCounts, views.AdminUsersBulkReasonCount{Reason: reason})
		}
		counts[reason]++
	}
	for i := range plan.LeftOutCounts {
		plan.LeftOutCounts[i].Count = counts[plan.LeftOutCounts[i].Reason]
	}
	// The most common reasons first.
	slices.SortStableFunc(plan.LeftOutCounts, func(a, b views.AdminUsersBulkReasonCount) int { return b.Count - a.Count })
	return plan, nil
}

// startAdminUsersBulkJob starts a change to everyone the form's list
// matches as a background job, once the administrator's permission and
// verification check out, and goes back to the list, where its progress
// shows. The list is read again now, so the job changes who matches when
// it starts. An administrator runs one such change at a time.
func (h *Handler) startAdminUsersBulkJob(w http.ResponseWriter, r *http.Request, actor admin.Actor, action admin.BulkAction) {
	ctx := r.Context()
	list := adminUsersListFrom(r.PostFormValue("list"))
	back := list
	if back == "" {
		back = adminUsersPath
	}
	longCtx, err := h.auth.VerifyLongChange(ctx, actor.UserID, actor.SessionID, action.Permission())
	if err != nil {
		h.adminUserChangeFailed(w, r, err, adminUsersBulkChange(action), views.AdminUserInvitationFormData{})
		return
	}
	query := adminUsersBulkAllQuery(adminUsersQueryFrom(r.PostForm))
	query.Limit = -1
	page, err := h.auth.ListAdministratorUserPage(ctx, actor.UserID, actor.SessionID, query)
	if err != nil {
		h.adminUserChangeFailed(w, r, err, adminUsersBulkChange(action), views.AdminUserInvitationFormData{})
		return
	}
	if len(page.Users) == 0 {
		h.setAdminFlashError(w, i18n.T(ctx, "admin.users.bulk.nothing"))
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	ids := make([]string, len(page.Users))
	for i, user := range page.Users {
		ids[i] = user.ID
	}
	// The job outlives the request, keeping its values: who asked, their
	// language, and the verification it started with.
	jobCtx, cancel := context.WithCancel(context.WithoutCancel(longCtx))
	id, started := h.jobs.startBulk(string(action), actor.UserID, currentUsername(ctx), len(ids), cancel)
	if !started {
		cancel()
		h.setAdminFlashError(w, i18n.T(ctx, "admin.users.bulk.job.already_running"))
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	go h.runAdminUsersBulkJob(jobCtx, cancel, id, actor, action, ids, list)
	h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.users.bulk.job.started"))
	http.Redirect(w, r, back, http.StatusSeeOther)
}

// runAdminUsersBulkJob makes the background change with id and keeps what
// it did for whoever started it. Stopping it leaves the people not reached
// yet as they are.
func (h *Handler) runAdminUsersBulkJob(ctx context.Context, cancel context.CancelFunc, id string, actor admin.Actor, action admin.BulkAction, ids []string, list string) {
	defer cancel()
	run := admin.LongBulk{Progress: func(done, total int) {
		if done == total || done%adminUsersBulkProgressStep == 0 {
			h.jobs.progress(id, done, total)
		}
	}}
	if h.ownedMailbox != nil && (action == admin.BulkDisable || action == admin.BulkEnable) {
		// Each person's mail is paused or resumed in their own storage,
		// with the time limit a single change has.
		run.PersonContext = h.ownedAdminDiagnosticContext
	}
	result, err := h.adminService().BulkLong(ctx, actor, action, ids, run)
	if err != nil {
		log.Printf("change many people (%s) in the background: %v", action, err)
		h.jobs.finishBulk(id, models.AdminJobFailed, i18n.T(ctx, "admin.users.bulk.job.failed"), nil)
		return
	}
	done := adminUsersBulkDone(action, list, result)
	h.jobs.finishBulk(id, adminUsersBulkJobState(result), "", &done)
}

// adminUsersBulkJobState is how a background change ended: stopped when
// it was stopped before reaching everyone, done otherwise.
func adminUsersBulkJobState(result *admin.BulkResult) string {
	for _, outcome := range result.Outcomes {
		if outcome.Reason == admin.ReasonStopped {
			return models.AdminJobStopped
		}
	}
	return models.AdminJobDone
}

// adminUsersBulkJobsData is the strip above the Users list for the
// signed-in administrator, returning to the list at list.
func (h *Handler) adminUsersBulkJobsData(ctx context.Context, userID, list string) views.AdminUsersBulkJobsData {
	data := views.AdminUsersBulkJobsData{Jobs: h.jobs.bulkJobsBy(userID), ListPath: list, StopTokens: map[string]string{}}
	for _, item := range data.Jobs {
		if item.Job.State == models.AdminJobRunning && item.Job.CanStop {
			data.StopTokens[item.Job.ID] = auth.CSRFToken(ctx, http.MethodPost, views.AdminUsersBulkJobStopPath(item.Job.ID))
		}
	}
	return data
}

// handleAdminUsersBulkJobs answers the strip of the administrator's
// background changes, which the Users page asks for again while one runs.
func (h *Handler) handleAdminUsersBulkJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.GetCurrentUser(ctx)
	if h.auth == nil || !h.auth.IsEnabled() || user == nil {
		http.NotFound(w, r)
		return
	}
	data := h.adminUsersBulkJobsData(ctx, user.ID, adminUsersListFrom(r.URL.Query().Get("list")))
	setAdminPageHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := views.AdminUsersBulkJobs(data).Render(ctx, w); err != nil {
		log.Printf("render the background changes to many people: %v", err)
	}
}

// handleStopAdminUsersBulkJob stops one of the administrator's own
// background changes, from the strip above the Users list. Someone
// else's is stopped from the Jobs page, which notes it in the log.
func (h *Handler) handleStopAdminUsersBulkJob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	user := auth.GetCurrentUser(ctx)
	if h.auth == nil || !h.auth.IsEnabled() || user == nil {
		http.NotFound(w, r)
		return
	}
	back := adminUsersListFrom(r.PostFormValue("list"))
	if back == "" {
		back = adminUsersPath
	}
	job, listed := h.jobs.get(r.PathValue("id"))
	if !listed || job.Kind != models.AdminJobBulkChange || job.StartedByID != user.ID {
		http.NotFound(w, r)
		return
	}
	if _, stopped := h.jobs.requestStop(job.ID); stopped {
		h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.jobs.stopping", "job", views.AdminJobKindName(ctx, job.Kind)))
	} else {
		h.setAdminFlashError(w, i18n.T(ctx, "admin.jobs.not_running"))
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
