package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/admin"
	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Jobs list keeps running work and what finished in the last day,
// newest first. Work Gofer repeats on a schedule leaves when it finishes
// cleanly, a stop is asked once, and every change is published.
func TestAdminJobsList(t *testing.T) {
	now := time.Date(2026, time.March, 2, 9, 0, 0, 0, time.UTC)
	var published []models.AdminJob
	jobs := newAdminJobs(func(job models.AdminJob) { published = append(published, job) })
	jobs.now = func() time.Time { return now }

	stops := 0
	contacts := jobs.start(models.AdminJobContactCheck, "alice", "alex", "sam", func() { stops++ }, false)
	scheduled := jobs.start(models.AdminJobAvatarCheck, "", "", "", nil, true)
	jobs.progress(contacts, 3, 10)
	if job, _ := jobs.get(contacts); job.Done != 3 || job.Total != 10 || !job.CanStop || job.ForUsername != "alex" {
		t.Fatalf("contact backfill = %+v", job)
	}
	if job, _ := jobs.get(scheduled); job.CanStop {
		t.Error("a job without a stop offers Stop")
	}
	if _, asked := jobs.requestStop(scheduled); asked {
		t.Error("a job without a stop was asked to stop")
	}

	jobs.finish(scheduled, models.AdminJobDone, "")
	if _, ok := jobs.get(scheduled); ok {
		t.Error("a scheduled check that finished cleanly stays listed")
	}
	failing := jobs.start(models.AdminJobAvatarCheck, "", "", "", nil, true)
	jobs.finish(failing, models.AdminJobFailed, "the database is busy")
	if job, ok := jobs.get(failing); !ok || job.Error != "the database is busy" || job.FinishedAt.IsZero() {
		t.Errorf("a scheduled check that failed = %+v, listed %v", job, ok)
	}

	if job, asked := jobs.requestStop(contacts); !asked || job.State != models.AdminJobStopping || job.CanStop || stops != 1 {
		t.Fatalf("stopping = %+v asked %v, stops %d", job, asked, stops)
	}
	if _, asked := jobs.requestStop(contacts); asked || stops != 1 {
		t.Error("a stopping job was asked again")
	}
	jobs.progress(contacts, 4, 10)
	if job, _ := jobs.get(contacts); job.State != models.AdminJobStopping {
		t.Error("progress undid stopping")
	}
	jobs.finish(contacts, models.AdminJobStopped, "")
	if listed := jobs.list(); len(listed) != 2 || listed[0].ID != failing || listed[1].ID != contacts {
		t.Fatalf("list = %+v", listed)
	}
	if last := published[len(published)-1]; last.ID != contacts || last.State != models.AdminJobStopped {
		t.Errorf("last published = %+v", last)
	}

	now = now.Add(adminJobsKeepFinished + time.Minute)
	running := jobs.start(models.AdminJobAvatarCheck, "", "", "sam", nil, false)
	if listed := jobs.list(); len(listed) != 1 || listed[0].ID != running {
		t.Errorf("after a day = %+v", listed)
	}

	var none *adminJobs
	none.progress(none.start(models.AdminJobAvatarCheck, "", "", "", nil, false), 1, 2)
	if none.list() != nil {
		t.Error("a missing list lists jobs")
	}
}

// The avatar check reports to the Jobs list: progress while it runs, and
// done, stopped or failed when it ends. Its own Cancel marks it stopping.
func TestAdminJobsFollowAvatarChecks(t *testing.T) {
	h := &Handler{jobs: newAdminJobs(nil)}
	run := func() string {
		id := h.jobs.start(models.AdminJobAvatarCheck, "", "", "sam", func() { h.cancelAvatarBackfill() }, false)
		h.avatarBackfillJobID = id
		h.setAvatarBackfillState(models.AvatarBackfillState{InProgress: true, Processed: 3, Total: 8})
		if job, _ := h.jobs.get(id); job.Done != 3 || job.Total != 8 {
			t.Fatalf("progress = %+v", job)
		}
		return id
	}
	running := models.AvatarBackfillState{InProgress: true, Processed: 3, Total: 8}

	done := run()
	h.setAvatarBackfillState(models.AvatarBackfillState{Processed: 8, Total: 8})
	stopped := run()
	h.avatarBackfillCancel = func() {}
	h.avatarBackfillState = running
	if !h.cancelAvatarBackfill() {
		t.Fatal("the avatar check didn't cancel")
	}
	if job, _ := h.jobs.get(stopped); job.State != models.AdminJobStopping {
		t.Errorf("canceled from its page = %+v", job)
	}
	h.setAvatarBackfillState(finishAvatarBackfillCanceled(running, context.Canceled))
	failed := run()
	h.setAvatarBackfillState(finishAvatarBackfillCanceled(running, errors.New("the database is busy")))

	for id, want := range map[string]string{done: models.AdminJobDone, stopped: models.AdminJobStopped, failed: models.AdminJobFailed} {
		if job, _ := h.jobs.get(id); job.State != want {
			t.Errorf("job %s = %s, want %s", id, job.State, want)
		}
	}
	if job, _ := h.jobs.get(failed); job.Error != "the database is busy" {
		t.Errorf("failed check's error = %q", job.Error)
	}
}

// A contact backfill stopped from the Jobs page ends early, as stopped and
// without an error, in managed mode too, where it waits in a queue.
func TestAdminJobsStopContactBackfill(t *testing.T) {
	f := newOwnedAdminBackfillFixture(t)
	f.h.jobs = f.admin.jobs
	actor := storage.DiagnosticsActor{ID: "administrator", AuthVersion: 1}
	stopCtx, stop := context.WithCancel(context.Background())
	stop()
	f.h.contactBackfillMu.Lock()
	f.h.contactBackfillState = models.ContactBackfillState{InProgress: true}
	f.h.contactBackfillJobID = f.h.jobs.start(models.AdminJobContactCheck, "", "", "administrator", stop, false)
	id := f.h.contactBackfillJobID
	f.h.contactBackfillMu.Unlock()
	f.h.userBackfillQueue <- userContactBackfillJob{owners: []string{"alice", "bob"}, actor: &actor, stop: stopCtx}

	waitUserContactWorkers(t, func() bool { return !f.h.getContactBackfillState().InProgress })
	if state := f.h.getContactBackfillState(); state.LastError != "" || state.Processed != 0 {
		t.Errorf("stopped backfill = %+v", state)
	}
	if job, _ := f.admin.jobs.get(id); job.State != models.AdminJobStopped {
		t.Errorf("stopped backfill on Jobs = %+v", job)
	}
}

// The Jobs page lists the work and stops it for administrators who may
// operate diagnostics, noting who stopped what. Those who may only read
// see it without Stop, and Help desk doesn't see it.
func TestAdminJobsPageStopsJobs(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	stops := 0
	id := f.admin.jobs.start(models.AdminJobContactCheck, "alice", "alex", "administrator", func() { stops++ }, false)
	f.admin.jobs.progress(id, 2, 5)

	page := f.request(views.AdminJobsPath)
	body := page.Body.String()
	if page.Code != http.StatusOK {
		t.Fatalf("Jobs = %d", page.Code)
	}
	// The page brings the scrolling frame every console page has.
	for _, want := range []string{`data-admin-navigation-label="Jobs"`, `class="flex-1 overflow-y-auto"><div class="max-w-6xl`, "Contact backfill", "For alex", "2 of 5 processed", `data-admin-job-stop="` + id + `"`} {
		if !strings.Contains(body, want) {
			t.Errorf("Jobs is missing %s", want)
		}
	}
	if list := f.request(views.AdminJobsListPath); list.Code != http.StatusOK || strings.Contains(list.Body.String(), "data-admin-page-header") || !strings.Contains(list.Body.String(), "data-admin-jobs-list") {
		t.Errorf("the list alone = %d", list.Code)
	}

	stopJob := func(body, path string) *httptest.ResponseRecorder {
		form := url.Values{auth.CSRFFormFieldName: {csrfProofFromForm(t, body, path)}}
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: "gofer_session", Value: f.session.Token})
		w := httptest.NewRecorder()
		f.http.ServeHTTP(w, r)
		return w
	}
	path := views.AdminJobStopPath(id)
	post := func() *httptest.ResponseRecorder { return stopJob(body, path) }

	setAdministratorRole(t, f.system, authz.RoleAuditor)
	if strings.Contains(f.request(views.AdminJobsPath).Body.String(), "data-admin-job-stop") {
		t.Error("an Auditor is offered Stop")
	}
	if response := post(); response.Code != http.StatusForbidden || stops != 0 {
		t.Errorf("an Auditor's stop = %d, stops %d", response.Code, stops)
	}
	setAdministratorRole(t, f.system, authz.RoleHelpDesk)
	if response := f.request(views.AdminJobsPath); response.Code != http.StatusForbidden {
		t.Errorf("Jobs for Help desk = %d", response.Code)
	}

	setAdministratorRole(t, f.system, authz.RoleOperator)
	if response := post(); response.Code != http.StatusSeeOther || stops != 1 {
		t.Fatalf("stop = %d, stops %d", response.Code, stops)
	}
	if job, _ := f.admin.jobs.get(id); job.State != models.AdminJobStopping {
		t.Errorf("stopped job = %+v", job)
	}
	var target, metadata string
	if err := f.system.Read().QueryRow(`SELECT target_id, metadata_json FROM audit_events WHERE action = 'job.stopped'`).Scan(&target, &metadata); err != nil || target != "alice" || !strings.Contains(metadata, models.AdminJobContactCheck) {
		t.Errorf("job.stopped audit = %q %s, %v", target, metadata, err)
	}
	if response := post(); response.Code != http.StatusSeeOther || stops != 1 {
		t.Errorf("stopping again = %d, stops %d", response.Code, stops)
	}

	// A person's export that was running when Gofer stopped, and waits to
	// continue, is listed and stopped the same way.
	f.h.StartMailExports(t.Context())
	now := time.Now().UTC()
	export := &mailExportJob{mailJobInfo: mailJobInfo{ID: newMailJobID(), Owner: "alice", State: mailJobRunning, CreatedAt: now, UpdatedAt: now}}
	if err := f.h.mailExports.save(export); err != nil {
		t.Fatal(err)
	}
	mailID := models.AdminJobMailExport + adminMailJobSeparator + export.ID
	body = f.request(views.AdminJobsPath).Body.String()
	if !strings.Contains(body, "Mail export") || !strings.Contains(body, "Started by Alice.Current") {
		t.Error("Jobs doesn't list the person's export")
	}
	if response := stopJob(body, views.AdminJobStopPath(mailID)); response.Code != http.StatusSeeOther {
		t.Fatalf("stopping the export = %d", response.Code)
	}
	if saved, err := f.h.mailExports.load(export.ID); err != nil || saved.State != mailJobCanceled || !saved.StoppedByAdmin {
		t.Errorf("stopped export = %+v, %v", saved, err)
	}
	var stoppedCount int
	if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = 'job.stopped' AND target_id = 'alice'`).Scan(&stoppedCount); err != nil || stoppedCount != 2 {
		t.Errorf("job.stopped records = %d, %v", stoppedCount, err)
	}
}

// In personal mode the contact backfill runs on its own; stopped from the
// Jobs page as soon as it is listed, it ends as stopped, without an error.
func TestAdminJobsStopSharedContactBackfill(t *testing.T) {
	h, _ := newAccountOwnershipTestHandler(t)
	asked := false
	h.jobs = newAdminJobs(func(job models.AdminJob) {
		if job.State == models.AdminJobRunning && !asked {
			asked = true
			h.jobs.requestStop(job.ID)
		}
	})
	if !h.startContactBackfill(t.Context(), "owner", "owner", "sam") {
		t.Fatal("the backfill didn't start")
	}
	waitUserContactWorkers(t, func() bool { return !h.getContactBackfillState().InProgress })
	if state := h.getContactBackfillState(); state.LastError != "" {
		t.Errorf("stopped backfill's error = %q", state.LastError)
	}
	if jobs := h.jobs.list(); len(jobs) != 1 || jobs[0].State != models.AdminJobStopped {
		t.Errorf("stopped backfill on Jobs = %+v", jobs)
	}
}

// People's mail exports show on the Jobs page, named by their owner, and
// each save tells an open page. An administrator can stop a running one,
// but only once stopping it was recorded; the export then says in
// Settings that an administrator stopped it.
func TestAdminJobsListAndStopPeoplesMailJobs(t *testing.T) {
	f := newMailExportFixture(t)
	var published []models.AdminJob
	f.h.jobs = newAdminJobs(func(job models.AdminJob) { published = append(published, job) })
	// Both download slots are busy, so the export stays running, waiting.
	for range mailJobWorkers {
		f.h.mailExports.slots <- struct{}{}
	}
	defer func() {
		for range mailJobWorkers {
			<-f.h.mailExports.slots
		}
	}()
	export, err := f.h.createMailExport(t.Context(), "owner", f.account, []string{f.folders["inbox"]}, false)
	if err != nil {
		t.Fatal(err)
	}
	id := models.AdminJobMailExport + adminMailJobSeparator + export.ID
	if _, err := f.db.Write().Exec(`UPDATE users SET username = 'robin.example', username_normalized = 'robin.example' WHERE id = 'owner'`); err != nil {
		t.Fatal(err)
	}
	if len(published) == 0 || published[len(published)-1].ID != id {
		t.Errorf("saving the export published %+v", published)
	}

	jobs := f.h.adminJobsAll(t.Context())
	if len(jobs) != 1 || jobs[0].ID != id || jobs[0].ForUsername != "robin.example" || jobs[0].State != models.AdminJobRunning || !jobs[0].CanStop {
		t.Fatalf("Jobs = %+v", jobs)
	}

	refused := errors.New("verify first")
	if _, stopped, err := f.h.stopAdminMailJob(id, func(models.AdminJob) error { return refused }); stopped || !errors.Is(err, refused) {
		t.Fatalf("stopping without a record = %v, %v", stopped, err)
	}
	if job, _ := f.h.mailExports.load(export.ID); job.State != mailJobRunning {
		t.Fatalf("an unrecorded stop stopped the export: %s", job.State)
	}
	var recorded models.AdminJob
	job, stopped, err := f.h.stopAdminMailJob(id, func(job models.AdminJob) error { recorded = job; return nil })
	if !stopped || err != nil || recorded.ForUserID != "owner" || recorded.ForUsername != "robin.example" || recorded.Kind != models.AdminJobMailExport || job.ID != id {
		t.Fatalf("stop = %+v %v %v, recorded %+v", job, stopped, err, recorded)
	}
	saved, err := f.h.mailExports.load(export.ID)
	if err != nil || saved.State != mailJobCanceled || !saved.StoppedByAdmin {
		t.Fatalf("stopped export = %+v, %v", saved, err)
	}
	views, err := f.h.mailExportJobViews(context.Background(), "owner")
	if err != nil || len(views) != 1 || !views[0].StoppedByAdmin {
		t.Errorf("Settings' export = %+v, %v", views, err)
	}
	if _, stopped, _ := f.h.stopAdminMailJob(id, func(models.AdminJob) error { return nil }); stopped {
		t.Error("a stopped export was stopped again")
	}

	if listed := f.h.adminJobsAll(t.Context()); len(listed) != 1 || listed[0].State != models.AdminJobStopped {
		t.Errorf("Jobs after stopping = %+v", listed)
	}
	if later := f.h.adminMailJobs(t.Context(), time.Now().Add(adminJobsKeepFinished+time.Hour)); len(later) != 0 {
		t.Errorf("a day later = %+v", later)
	}
	for _, unknown := range []string{"nothing", models.AdminJobMailImport + adminMailJobSeparator + export.ID, models.AdminJobMailExport + adminMailJobSeparator + "../job"} {
		if _, stopped, _ := f.h.stopAdminMailJob(unknown, func(models.AdminJob) error { return nil }); stopped {
			t.Errorf("stopped %q", unknown)
		}
	}
}

// A change to many people in the background is one at a time for each
// administrator; only whoever started it sees what it did, or stops it
// from the Users page, and once they've seen the result it leaves their
// strip.
func TestAdminJobsKeepBulkChangesForWhoStartedThem(t *testing.T) {
	jobs := newAdminJobs(nil)
	stops := 0
	id, started := jobs.startBulk("disable", "ada", "ada.example", 300, func() { stops++ })
	if !started {
		t.Fatal("the first change didn't start")
	}
	if _, again := jobs.startBulk("enable", "ada", "ada.example", 300, func() {}); again {
		t.Error("a second change started while the first runs")
	}
	if other, ok := jobs.startBulk("enable", "bo", "bo.example", 300, nil); !ok {
		t.Error("another administrator's change was refused")
	} else {
		jobs.finish(other, models.AdminJobDone, "")
	}
	if strip := jobs.bulkJobsBy("ada"); len(strip) != 1 || strip[0].Job.ID != id || strip[0].Job.Action != "disable" || strip[0].Job.Total != 300 {
		t.Fatalf("ada's strip = %+v", strip)
	}

	db, err := storage.New(t.TempDir() + "/gofer.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := &Handler{db: db, auth: auth.NewManager(&auth.Config{Enabled: true}, db, auth.Dependencies{}), jobs: jobs}
	stop := func(user string) int {
		r := httptest.NewRequest(http.MethodPost, views.AdminUsersBulkJobStopPath(id), strings.NewReader("list=%2Fadmin%2Fusers%3Fq%3Dcrowd"))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.SetPathValue("id", id)
		r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: user}))
		w := httptest.NewRecorder()
		h.handleStopAdminUsersBulkJob(w, r)
		if w.Code == http.StatusSeeOther && w.Header().Get("Location") != "/admin/users?q=crowd" {
			t.Errorf("stopping went to %q", w.Header().Get("Location"))
		}
		return w.Code
	}
	if code := stop("bo"); code != http.StatusNotFound || stops != 0 {
		t.Fatalf("someone else stopped ada's change: %d, %d stops", code, stops)
	}
	if code := stop("ada"); code != http.StatusSeeOther || stops != 1 {
		t.Fatalf("ada stopping her change = %d, %d stops", code, stops)
	}

	result := views.AdminUsersBulkData{Action: "disable", Done: true, Change: []views.AdminUsersBulkPerson{{ID: "crowd-1"}}, LeftOut: []views.AdminUsersBulkPerson{{ID: "crowd-2", Reason: "stopped"}}}
	jobs.finishBulk(id, models.AdminJobStopped, "", &result)
	if strip := jobs.bulkJobsBy("ada"); len(strip) != 1 || strip[0].Changed != 1 || strip[0].LeftOut != 1 || strip[0].Job.State != models.AdminJobStopped {
		t.Fatalf("ada's finished strip = %+v", strip)
	}
	if _, ok := jobs.bulkResult(id, "bo"); ok {
		t.Error("someone else saw what ada's change did")
	}
	if got, ok := jobs.bulkResult(id, "ada"); !ok || len(got.Change) != 1 {
		t.Fatalf("ada's result = %+v, %t", got, ok)
	}
	if strip := jobs.bulkJobsBy("ada"); len(strip) != 0 {
		t.Errorf("the strip kept a result ada saw: %+v", strip)
	}
	if _, again := jobs.startBulk("enable", "ada", "ada.example", 300, nil); !again {
		t.Error("ada can't start another change after hers finished")
	}
}

func TestAdminUsersBulkJobState(t *testing.T) {
	stopped := &admin.BulkResult{Outcomes: []admin.BulkOutcome{{Changed: true}, {Reason: admin.ReasonStopped}}}
	finished := &admin.BulkResult{Outcomes: []admin.BulkOutcome{{Changed: true}, {Reason: admin.ReasonUnchanged}}}
	refused := &admin.BulkResult{Outcomes: []admin.BulkOutcome{{Changed: true}, {Reason: "policy_impact"}}, Stopped: &admin.PolicyImpactError{Losses: []admin.PolicyLoss{{People: 3}}}}
	if adminUsersBulkJobState(stopped) != models.AdminJobStopped || adminUsersBulkJobState(finished) != models.AdminJobDone || adminUsersBulkJobState(refused) != models.AdminJobStopped {
		t.Error("a background change's end is named wrong")
	}
	if got := adminUsersBulkJobRefusal(context.Background(), refused.Stopped); !strings.Contains(got, "3") {
		t.Errorf("a refused batch says %q", got)
	}
	if got := adminUsersBulkJobRefusal(context.Background(), errors.New("database is locked")); strings.Contains(got, "locked") || got == "" {
		t.Errorf("a failure says %q", got)
	}
}

// A keep-mail run that downloads is listed for its owner with its progress,
// leaves the list when it finishes cleanly, and stays when Gofer stopped it
// or it failed.
func TestAdminJobsFollowKeepMailRuns(t *testing.T) {
	f := newManagedMCPFixture(t)
	h := &Handler{jobs: newAdminJobs(nil), db: f.system}
	listed := func() []models.AdminJob {
		var jobs []models.AdminJob
		for _, job := range h.jobs.list() {
			if job.Kind == models.AdminJobKeepMail {
				jobs = append(jobs, job)
			}
		}
		return jobs
	}

	progress, finish := h.keptContentJob(managedMCPAlex, "acct-1")
	progress(423, 738)
	if jobs := listed(); len(jobs) != 1 || jobs[0].ForUserID != managedMCPAlex || jobs[0].ForUsername == managedMCPAlex || jobs[0].Done != 423 || jobs[0].Total != 738 || jobs[0].CanStop {
		t.Fatalf("running = %+v, want Alex's run at 423 of 738 without Stop", jobs)
	}
	finish(nil)
	if jobs := listed(); len(jobs) != 0 {
		t.Fatalf("finished cleanly = %+v, want it gone", jobs)
	}

	_, finish = h.keptContentJob(managedMCPAlex, "acct-1")
	finish(errors.Join(context.Canceled))
	_, finish = h.keptContentJob(managedMCPAlex, "acct-1")
	finish(errors.New("read how much mail to keep: the database is busy"))
	states := map[string]string{}
	for _, job := range listed() {
		states[job.State] = job.Error
	}
	if len(states) != 2 || states[models.AdminJobStopped] != "" || states[models.AdminJobFailed] != "read how much mail to keep: the database is busy" {
		t.Fatalf("stopped and failed runs = %v", states)
	}

	if progress, finish := (&Handler{}).keptContentJob(managedMCPAlex, "acct-1"); progress != nil || finish != nil {
		t.Fatal("reported without a Jobs list")
	}
}
