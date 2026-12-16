package handler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// adminJobsKeepFinished is how long a finished job stays on the Jobs page.
const adminJobsKeepFinished = 24 * time.Hour

// adminJobs lists the long-running work the console's Jobs page shows. It
// lives in memory only: the work it lists does not survive a restart
// either. Each change is published to administrators as an admin-job
// event. A nil list ignores every call, so handlers built without one
// (tests, mostly) need no checks.
type adminJobs struct {
	mu      sync.Mutex
	next    int64
	jobs    []*adminJobEntry
	now     func() time.Time
	publish func(models.AdminJob)
}

type adminJobEntry struct {
	job  models.AdminJob
	stop func()
	// quiet jobs leave the list when they finish without a problem, so
	// work Gofer repeats on a schedule doesn't fill it.
	quiet bool
	// bulk is what a finished bulk change did, for whoever started it;
	// seen says they opened it, so the Users page stops offering it.
	bulk *views.AdminUsersBulkData
	seen bool
}

func newAdminJobs(publish func(models.AdminJob)) *adminJobs {
	return &adminJobs{now: time.Now, publish: publish}
}

// adminJobsPublisher sends each change to the administrators' event stream.
func adminJobsPublisher(syncer *mail.SyncOrchestrator) func(models.AdminJob) {
	return func(job models.AdminJob) {
		if syncer == nil {
			return
		}
		syncer.Events().Publish(mail.Event{Type: mail.EventAdminJob, AdminOnly: true, Payload: map[string]any{"job": job}})
	}
}

// start lists a new running job and returns its id. stop, when not nil,
// is what the Stop button calls; quiet jobs are dropped when they finish
// cleanly.
func (j *adminJobs) start(kind, forUserID, forUsername, startedBy string, stop func(), quiet bool) string {
	if j == nil {
		return ""
	}
	return j.add(models.AdminJob{Kind: kind, ForUserID: forUserID, ForUsername: forUsername, StartedBy: startedBy}, stop, quiet)
}

// startBulk lists a new bulk change to total people that the administrator
// with startedByID started, unless one of theirs is still running: then
// it reports false. stop ends the change.
func (j *adminJobs) startBulk(action, startedByID, startedBy string, total int, stop func()) (string, bool) {
	if j == nil {
		return "", false
	}
	j.mu.Lock()
	for _, entry := range j.jobs {
		if entry.job.Kind == models.AdminJobBulkChange && entry.job.StartedByID == startedByID && entry.job.Running() {
			j.mu.Unlock()
			return "", false
		}
	}
	j.mu.Unlock()
	job := models.AdminJob{Kind: models.AdminJobBulkChange, StartedBy: startedBy, StartedByID: startedByID, Action: action, Total: total}
	return j.add(job, stop, false), true
}

// add lists job as running, under a new id.
func (j *adminJobs) add(job models.AdminJob, stop func(), quiet bool) string {
	j.mu.Lock()
	j.next++
	job.ID, job.State, job.StartedAt, job.CanStop = strconv.FormatInt(j.next, 10), models.AdminJobRunning, j.now().UTC(), stop != nil
	entry := &adminJobEntry{job: job, stop: stop, quiet: quiet}
	j.jobs = append(j.jobs, entry)
	j.prune()
	j.mu.Unlock()
	j.send(job)
	return job.ID
}

// progress records how far a running job has got.
func (j *adminJobs) progress(id string, done, total int) {
	j.change(id, func(entry *adminJobEntry) bool {
		if !entry.job.Running() || (entry.job.Done == done && entry.job.Total == total) {
			return false
		}
		entry.job.Done, entry.job.Total = done, total
		return true
	})
}

// finish ends a job: state is done, stopped or failed, and errText says
// why it failed.
func (j *adminJobs) finish(id, state, errText string) {
	j.finishBulk(id, state, errText, nil)
}

// finishBulk ends a bulk change as finish does, keeping what it did for
// whoever started it.
func (j *adminJobs) finishBulk(id, state, errText string, result *views.AdminUsersBulkData) {
	if j == nil || id == "" {
		return
	}
	j.mu.Lock()
	index := j.index(id)
	if index < 0 || !j.jobs[index].job.Running() {
		j.mu.Unlock()
		return
	}
	entry := j.jobs[index]
	entry.bulk = result
	entry.job.State, entry.job.Error, entry.job.FinishedAt, entry.job.CanStop = state, errText, j.now().UTC(), false
	entry.stop = nil
	job := entry.job
	if entry.quiet && state == models.AdminJobDone {
		j.jobs = slices.Delete(j.jobs, index, index+1)
	}
	j.mu.Unlock()
	j.send(job)
}

// finishBackground ends a check Gofer runs on its own: done, or failed
// with err, or stopped when Gofer is shutting down (ctx ended).
func (j *adminJobs) finishBackground(ctx context.Context, id string, err error) {
	switch {
	case err == nil:
		j.finish(id, models.AdminJobDone, "")
	case ctx.Err() != nil:
		j.finish(id, models.AdminJobStopped, "")
	default:
		j.finish(id, models.AdminJobFailed, err.Error())
	}
}

// stopping marks a running job as stopping when it was stopped from its
// own page rather than from the Jobs page.
func (j *adminJobs) stopping(id string) {
	j.change(id, func(entry *adminJobEntry) bool {
		if entry.job.State != models.AdminJobRunning {
			return false
		}
		entry.job.State, entry.job.CanStop = models.AdminJobStopping, false
		return true
	})
}

// requestStop asks a running job to stop. It reports the job and whether
// it was asked; a finished job, or one that can't stop, is not.
func (j *adminJobs) requestStop(id string) (models.AdminJob, bool) {
	if j == nil {
		return models.AdminJob{}, false
	}
	j.mu.Lock()
	index := j.index(id)
	if index < 0 {
		j.mu.Unlock()
		return models.AdminJob{}, false
	}
	entry := j.jobs[index]
	if entry.job.State != models.AdminJobRunning || entry.stop == nil {
		job := entry.job
		j.mu.Unlock()
		return job, false
	}
	entry.job.State, entry.job.CanStop = models.AdminJobStopping, false
	stop := entry.stop
	job := entry.job
	j.mu.Unlock()
	j.send(job)
	// The work's own stop may take its own locks and report back here.
	stop()
	return job, true
}

// get returns one job, while it is listed.
func (j *adminJobs) get(id string) (models.AdminJob, bool) {
	if j == nil {
		return models.AdminJob{}, false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if index := j.index(id); index >= 0 {
		return j.jobs[index].job, true
	}
	return models.AdminJob{}, false
}

// bulkJobsBy returns the bulk changes the administrator with userID
// started that the Users page still shows them: those running, and those
// finished whose result they haven't opened, with what those did. Newest
// first.
func (j *adminJobs) bulkJobsBy(userID string) []views.AdminUsersBulkJob {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.prune()
	var jobs []views.AdminUsersBulkJob
	for index := len(j.jobs) - 1; index >= 0; index-- {
		entry := j.jobs[index]
		if entry.job.Kind != models.AdminJobBulkChange || entry.job.StartedByID != userID || (!entry.job.Running() && entry.seen) {
			continue
		}
		item := views.AdminUsersBulkJob{Job: entry.job}
		if entry.bulk != nil {
			item.Changed, item.LeftOut = len(entry.bulk.Change), len(entry.bulk.LeftOut)
		}
		jobs = append(jobs, item)
	}
	return jobs
}

// bulkResult returns what the finished bulk change with id did, when the
// administrator with userID started it, and notes that they've seen it.
func (j *adminJobs) bulkResult(id, userID string) (views.AdminUsersBulkData, bool) {
	if j == nil {
		return views.AdminUsersBulkData{}, false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	index := j.index(id)
	if index < 0 {
		return views.AdminUsersBulkData{}, false
	}
	entry := j.jobs[index]
	if entry.job.Kind != models.AdminJobBulkChange || entry.job.StartedByID != userID || entry.bulk == nil {
		return views.AdminUsersBulkData{}, false
	}
	entry.seen = true
	return *entry.bulk, true
}

// list returns the running jobs and those finished in the last day, newest
// first.
// bulkFor returns the change to many people with id when the
// administrator or service account with userID started it, and once it's
// finished, what it did. It doesn't count as their having seen it.
func (j *adminJobs) bulkFor(id, userID string) (models.AdminJob, *views.AdminUsersBulkData, bool) {
	if j == nil || id == "" || userID == "" {
		return models.AdminJob{}, nil, false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.prune()
	index := j.index(id)
	if index < 0 || j.jobs[index].job.Kind != models.AdminJobBulkChange || j.jobs[index].job.StartedByID != userID {
		return models.AdminJob{}, nil, false
	}
	return j.jobs[index].job, j.jobs[index].bulk, true
}

func (j *adminJobs) list() []models.AdminJob {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.prune()
	jobs := make([]models.AdminJob, 0, len(j.jobs))
	for index := len(j.jobs) - 1; index >= 0; index-- {
		jobs = append(jobs, j.jobs[index].job)
	}
	return jobs
}

func (j *adminJobs) change(id string, update func(*adminJobEntry) bool) {
	if j == nil || id == "" {
		return
	}
	j.mu.Lock()
	index := j.index(id)
	if index < 0 || !update(j.jobs[index]) {
		j.mu.Unlock()
		return
	}
	job := j.jobs[index].job
	j.mu.Unlock()
	j.send(job)
}

func (j *adminJobs) index(id string) int {
	return slices.IndexFunc(j.jobs, func(entry *adminJobEntry) bool { return entry.job.ID == id })
}

// prune drops jobs that finished more than a day ago. The caller holds mu.
func (j *adminJobs) prune() {
	cutoff := j.now().UTC().Add(-adminJobsKeepFinished)
	j.jobs = slices.DeleteFunc(j.jobs, func(entry *adminJobEntry) bool {
		return !entry.job.Running() && entry.job.FinishedAt.Before(cutoff)
	})
}

func (j *adminJobs) send(job models.AdminJob) {
	if j.publish != nil {
		j.publish(job)
	}
}

// currentUsername names the signed-in person for the Jobs page, or "" when
// there is none.
func currentUsername(ctx context.Context) string {
	if user := auth.GetCurrentUser(ctx); user != nil {
		return user.Username
	}
	return ""
}

// handleAdminJobs shows the Jobs page, or with ?list=1 only its lists, which
// the page fetches again as jobs change. It reads memory and the mail jobs'
// own records; it opens no one's data.
func (h *Handler) handleAdminJobs(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if h.auth == nil || !h.auth.IsEnabled() {
		http.NotFound(w, r)
		return
	}
	data := views.AdminJobsData{Jobs: h.adminJobsAll(ctx), StopTokens: map[string]string{}}
	for _, job := range data.Jobs {
		if job.CanStop {
			data.StopTokens[job.ID] = auth.CSRFToken(ctx, http.MethodPost, views.AdminJobStopPath(job.ID))
		}
	}
	if r.URL.Query().Get("list") == "1" {
		setAdminPageHeaders(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := views.AdminJobsList(data).Render(ctx, w); err != nil {
			log.Printf("jobs: render list: %v", err)
		}
		return
	}
	h.renderAdminPage(w, r, http.StatusOK, views.AdminShellPage{Section: views.AdminSectionJobs, Content: views.AdminJobsPage(data)})
}

// handleStopAdminJob stops a running job after noting in the log who
// stopped it. A job that has finished, or can't be stopped, is left alone
// and the page says so.
func (h *Handler) handleStopAdminJob(w http.ResponseWriter, r *http.Request) {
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
	record := func(job models.AdminJob) error {
		return h.auth.RecordJobStopped(ctx, user.ID, session.ID, job.Kind, job.ForUserID, job.ForUsername)
	}
	id := r.PathValue("id")
	var job models.AdminJob
	stopped := false
	var err error
	if listed, ok := h.jobs.get(id); ok {
		job = listed
		if listed.State == models.AdminJobRunning && listed.CanStop {
			if err = record(listed); err == nil {
				_, stopped = h.jobs.requestStop(id)
			}
		}
	} else {
		job, stopped, err = h.stopAdminMailJob(id, record)
	}
	switch {
	case errors.Is(err, auth.ErrAdministratorRequired):
		http.Error(w, i18n.T(ctx, "server.error.admin_access_required"), http.StatusForbidden)
		return
	case err != nil:
		log.Printf("jobs: record stopping job %s: %v", id, err)
		h.setAdminFlashError(w, i18n.T(ctx, "admin.jobs.stop_failed"))
	case stopped:
		h.setAdminFlashSuccess(w, i18n.T(ctx, "admin.jobs.stopping", "job", views.AdminJobKindName(ctx, job.Kind)))
	default:
		h.setAdminFlashError(w, i18n.T(ctx, "admin.jobs.not_running"))
	}
	http.Redirect(w, r, views.AdminJobsPath, http.StatusSeeOther)
}

// adminMailJobSeparator joins a mail job's kind and id into its id on the
// Jobs page, which the Stop route splits again.
const adminMailJobSeparator = "~"

// mailJobChanged tells the Jobs page a person's mail job was saved, so an
// open page fetches its lists again. The event carries the kind and state
// only; the page reads the rest.
func (j *adminJobs) mailJobChanged(kind string, info mailJobInfo) {
	if j == nil {
		return
	}
	j.send(models.AdminJob{ID: kind + adminMailJobSeparator + info.ID, Kind: kind, State: adminMailJobState(info.State)})
}

// adminMailJobState is a mail job's state as the Jobs page names it, or ""
// for an upload waiting for its owner to choose what to import.
func adminMailJobState(state string) string {
	switch state {
	case mailJobRunning:
		return models.AdminJobRunning
	case mailJobPaused:
		return models.AdminJobPaused
	case mailJobDone:
		return models.AdminJobDone
	case mailJobCanceled:
		return models.AdminJobStopped
	}
	return ""
}

// adminMailJobs lists everyone's mail exports, imports and transfers for
// the Jobs page: those not finished, and those finished in the last day.
// It reads the jobs' own records and names their owners from the system
// database; it opens no one's data.
func (h *Handler) adminMailJobs(ctx context.Context, now time.Time) []models.AdminJob {
	owner := h.mailJobsHandler()
	var jobs []models.AdminJob
	add := func(kind string, info *mailJobInfo, done, total int) {
		job := models.AdminJob{
			ID: kind + adminMailJobSeparator + info.ID, Kind: kind, ForUserID: info.Owner,
			State: adminMailJobState(info.State), Done: done, Total: total, Error: info.Error,
			StartedAt: info.CreatedAt, FinishedAt: info.FinishedAt, CanStop: info.State == mailJobRunning,
		}
		if job.State == "" || (!job.Running() && now.Sub(info.FinishedAt) > adminJobsKeepFinished) {
			return
		}
		jobs = append(jobs, job)
	}
	if m := owner.mailExports; m != nil {
		list, err := m.jobs("")
		if err != nil {
			log.Printf("jobs: list mail exports: %v", err)
		}
		for _, job := range list {
			done, total := job.totals()
			add(models.AdminJobMailExport, &job.mailJobInfo, done, total)
		}
	}
	if m := owner.mailImports; m != nil {
		list, err := m.jobs("")
		if err != nil {
			log.Printf("jobs: list mail imports: %v", err)
		}
		for _, job := range list {
			done, total, _, _, _ := job.totals()
			add(models.AdminJobMailImport, &job.mailJobInfo, done, total)
		}
	}
	if m := owner.mailTransfers; m != nil {
		list, err := m.jobs("")
		if err != nil {
			log.Printf("jobs: list mail transfers: %v", err)
		}
		for _, job := range list {
			done, total, _, _, _, _ := job.totals()
			add(models.AdminJobMailTransfer, &job.mailJobInfo, done, total)
		}
	}
	names := map[string]string{}
	for i := range jobs {
		id := jobs[i].ForUserID
		if _, known := names[id]; !known {
			names[id] = h.adminJobUsername(ctx, id)
		}
		// People start their own mail jobs.
		jobs[i].ForUsername, jobs[i].StartedBy = names[id], names[id]
	}
	return jobs
}

// adminJobUsername names a person by their id, or gives the id itself when
// they can't be found, such as after they were deleted.
func (h *Handler) adminJobUsername(ctx context.Context, userID string) string {
	var username string
	if err := h.db.Read().QueryRowContext(ctx, `SELECT username FROM users WHERE id = ?`, userID).Scan(&username); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Printf("jobs: name person %s: %v", userID, err)
		}
		return userID
	}
	return username
}

// adminJobsAll is the Jobs page's list: the console's own jobs and
// people's mail jobs, newest first.
func (h *Handler) adminJobsAll(ctx context.Context) []models.AdminJob {
	jobs := append(h.jobs.list(), h.adminMailJobs(ctx, time.Now())...)
	slices.SortStableFunc(jobs, func(a, b models.AdminJob) int { return b.StartedAt.Compare(a.StartedAt) })
	return jobs
}

// stopAdminMailJob stops a person's mail job by its id on the Jobs page,
// once stopping it has been recorded. It reports false for a job that
// isn't running, or no longer exists.
func (h *Handler) stopAdminMailJob(id string, record func(models.AdminJob) error) (models.AdminJob, bool, error) {
	kind, jobID, ok := strings.Cut(id, adminMailJobSeparator)
	if !ok {
		return models.AdminJob{}, false, nil
	}
	owner := h.mailJobsHandler()
	var info *mailJobInfo
	var stop func()
	switch {
	case kind == models.AdminJobMailExport && owner.mailExports != nil:
		if job, err := owner.mailExports.load(jobID); err == nil {
			info, stop = &job.mailJobInfo, func() { owner.mailExports.stopByAdmin(job) }
		}
	case kind == models.AdminJobMailImport && owner.mailImports != nil:
		if job, err := owner.mailImports.load(jobID); err == nil {
			info, stop = &job.mailJobInfo, func() { owner.mailImports.stopByAdmin(job) }
		}
	case kind == models.AdminJobMailTransfer && owner.mailTransfers != nil:
		if job, err := owner.mailTransfers.load(jobID); err == nil {
			info, stop = &job.mailJobInfo, func() { owner.mailTransfers.stopByAdmin(job) }
		}
	}
	if info == nil || info.State != mailJobRunning {
		return models.AdminJob{}, false, nil
	}
	job := models.AdminJob{ID: id, Kind: kind, ForUserID: info.Owner, ForUsername: h.adminJobUsername(context.Background(), info.Owner), State: models.AdminJobRunning}
	if err := record(job); err != nil {
		return job, false, err
	}
	stop()
	return job, true, nil
}
