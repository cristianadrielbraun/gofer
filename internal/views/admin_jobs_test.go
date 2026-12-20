package views

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// The Jobs list puts running work above what finished, shows progress, and
// offers Stop, with a dialog that says what stopping leaves, only for a
// running job with a form token and to administrators who may operate
// diagnostics. A finished job says when, and why it failed.
func TestAdminJobsListRendersJobs(t *testing.T) {
	started := time.Date(2026, time.March, 2, 9, 0, 0, 0, time.UTC)
	data := AdminJobsData{
		Jobs: []models.AdminJob{
			{ID: "3", Kind: models.AdminJobContactCheck, ForUserID: "u-1", ForUsername: "alex", StartedBy: "sam", State: models.AdminJobRunning, Done: 2, Total: 5, StartedAt: started, CanStop: true},
			{ID: "2", Kind: models.AdminJobAvatarCheck, State: models.AdminJobRunning, StartedAt: started, CanStop: true},
			{ID: "1", Kind: models.AdminJobAvatarCheck, State: models.AdminJobFailed, Error: "the database is busy", StartedAt: started, FinishedAt: started.Add(time.Minute)},
		},
		StopTokens: map[string]string{"3": "token-three"},
	}
	render := func(ctx context.Context) string {
		return renderForTest(t, func(out *bytes.Buffer) error { return AdminJobsList(data).Render(ctx, out) })
	}
	html := render(context.Background())
	for _, want := range []string{
		"Contact backfill", "For alex · Started by sam", "2 of 5 processed", `action="/admin/system/jobs/3/stop"`, `value="token-three"`,
		"Contacts already added stay.", "For everyone · Started by Gofer", "the database is busy",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the Jobs list is missing %s", want)
		}
	}
	if strings.Count(html, "data-admin-job-stop=") != 1 {
		t.Error("Stop is offered for a job without a form token")
	}
	if running, finished := strings.Index(html, `id="admin-jobs-running"`), strings.Index(html, `id="admin-jobs-finished"`); running < 0 || finished < running || strings.Index(html, "the database is busy") < finished {
		t.Error("the failed job isn't under Finished")
	}
	reader := WithAdminGrant(context.Background(), authz.Grant{Role: authz.RoleAuditor, Scope: authz.ScopeEveryone})
	if strings.Contains(render(reader), "data-admin-job-stop") {
		t.Error("an Auditor is offered Stop")
	}
	empty := renderForTest(t, func(out *bytes.Buffer) error { return AdminJobsList(AdminJobsData{}).Render(context.Background(), out) })
	if !strings.Contains(empty, "Nothing is running.") || !strings.Contains(empty, "Nothing has finished in the last day.") {
		t.Error("an empty Jobs page doesn't say so")
	}
}

// The activity log names the job that was stopped, and the person it was
// for when there was one.
func TestAdminAuditSentenceJobStopped(t *testing.T) {
	ctx := context.Background()
	person := adminAuditSentence(ctx, audit.Record{Event: audit.Event{Action: "job.stopped", Target: audit.Target{Kind: "user", ID: "u-1", Label: "alex"}, Metadata: map[string]any{"job": models.AdminJobContactCheck}}})
	if person != "Stopped a job for alex: Contact backfill" {
		t.Errorf("person's job = %q", person)
	}
	everyone := adminAuditSentence(ctx, audit.Record{Event: audit.Event{Action: "job.stopped", Target: audit.Target{Kind: "instance"}, Metadata: map[string]any{"job": models.AdminJobAvatarCheck}}})
	if everyone != "Stopped a job: Avatar check" {
		t.Errorf("everyone's job = %q", everyone)
	}
}

// A paused mail job sits with the running ones, says where it stopped and
// why, and has no Stop: it isn't doing anything.
func TestAdminJobsListRendersPausedMailJob(t *testing.T) {
	started := time.Date(2026, time.March, 2, 9, 0, 0, 0, time.UTC)
	data := AdminJobsData{Jobs: []models.AdminJob{{
		ID: "mail-import~1", Kind: models.AdminJobMailImport, ForUserID: "u-1", ForUsername: "alex", StartedBy: "alex",
		State: models.AdminJobPaused, Done: 40, Total: 90, Error: "The mail server refused the message.", StartedAt: started,
	}}}
	html := renderForTest(t, func(out *bytes.Buffer) error { return AdminJobsList(data).Render(context.Background(), out) })
	for _, want := range []string{"Mail import", "Paused at 40 of 90", "The mail server refused the message.", "Started by alex,"} {
		if !strings.Contains(html, want) {
			t.Errorf("the paused import is missing %s", want)
		}
	}
	if strings.Contains(html, "40 of 90 processed") {
		t.Error("the paused import shows a moving progress bar")
	}
	if strings.Contains(html, "For alex") || strings.Contains(html, "data-admin-job-stop") || strings.Index(html, "Mail import") > strings.Index(html, `id="admin-jobs-finished"`) {
		t.Error("the paused import names alex twice, offers Stop, or sits under Finished")
	}
}

// A person's export, import or transfer an administrator stopped says so
// in Settings, instead of looking canceled by them.
func TestMailJobsStoppedByAdministrator(t *testing.T) {
	ctx := context.Background()
	if got := mailExportJobStatus(ctx, MailExportJob{State: "canceled", StoppedByAdmin: true}); !strings.HasPrefix(got, "Stopped by an administrator") {
		t.Errorf("export = %q", got)
	}
	if got := mailExportJobStatus(ctx, MailExportJob{State: "canceled"}); !strings.HasPrefix(got, "Canceled") {
		t.Errorf("export canceled by its owner = %q", got)
	}
	if got := mailImportJobStatus(ctx, MailImportJob{State: "canceled", StoppedByAdmin: true, Imported: 3}); !strings.HasPrefix(got, "Stopped by an administrator after") {
		t.Errorf("import = %q", got)
	}
	if got := mailTransferJobStatus(ctx, MailTransferJob{State: "canceled", StoppedByAdmin: true, Copied: 3}); !strings.HasPrefix(got, "Stopped by an administrator after") {
		t.Errorf("transfer = %q", got)
	}
	if got := mailTransferJobStatus(ctx, MailTransferJob{State: "canceled", Copied: 3}); !strings.HasPrefix(got, "Canceled after") {
		t.Errorf("transfer canceled by its owner = %q", got)
	}
}

// The strip above the Users list asks for itself again only while a
// change runs, and offers Stop on a running change and the result on a
// finished one. The Jobs page names a change by what it does.
func TestAdminUsersBulkJobsStrip(t *testing.T) {
	running := models.AdminJob{ID: "7", Kind: models.AdminJobBulkChange, Action: "disable", State: models.AdminJobRunning, Done: 40, Total: 300, CanStop: true}
	finished := models.AdminJob{ID: "6", Kind: models.AdminJobBulkChange, Action: "sign-out", State: models.AdminJobDone, Total: 250}
	render := func(data AdminUsersBulkJobsData) string {
		return renderForTest(t, func(out *bytes.Buffer) error { return AdminUsersBulkJobs(data).Render(context.Background(), out) })
	}
	html := render(AdminUsersBulkJobsData{
		Jobs:     []AdminUsersBulkJob{{Job: running}, {Job: finished, Changed: 240, LeftOut: 10}},
		ListPath: "/admin/users?q=crowd", StopTokens: map[string]string{"7": "token-7"},
	})
	for _, want := range []string{`hx-get="/admin/users/bulk/jobs?list=%2Fadmin%2Fusers%3Fq%3Dcrowd"`, `hx-trigger="every 2s"`, "Disable: 300 people", "40 of 300 processed",
		`data-admin-users-bulk-job-stop="7"`, "Sign out everywhere: 250 people", "Changed: 240 · Left out: 10", `href="/admin/users?bulk-job=6"`} {
		if !strings.Contains(html, want) {
			t.Errorf("the strip is missing %s", want)
		}
	}
	if done := render(AdminUsersBulkJobsData{Jobs: []AdminUsersBulkJob{{Job: finished}}}); strings.Contains(done, "hx-trigger") {
		t.Error("the strip keeps asking for itself with nothing running")
	}
	jobs := renderForTest(t, func(out *bytes.Buffer) error {
		return AdminJobsList(AdminJobsData{Jobs: []models.AdminJob{running}}).Render(context.Background(), out)
	})
	if !strings.Contains(jobs, "Change to many people: Disable: 300 people") {
		t.Error("the Jobs page doesn't say what the change does")
	}
}

func TestAdminJobKindNamesGofersOwnChecks(t *testing.T) {
	ctx := context.Background()
	if got := AdminJobKindName(ctx, models.AdminJobHealthCheck); got != "Mail and storage check" {
		t.Errorf("health check = %q", got)
	}
	if got := AdminJobKindName(ctx, models.AdminJobRefusalCheck); got != "Allowed mail servers check" {
		t.Errorf("refusal check = %q", got)
	}
	if got := AdminJobKindName(ctx, models.AdminJobKeepMail); got != "Keeping mail on this server" {
		t.Errorf("keep mail = %q", got)
	}
}
