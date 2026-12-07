package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Operations for everyone lists who needs a look and says how many more
// there are; with nobody, it says so. One person's detail colors what needs
// attention and leaves the server's counters out.
func TestAdminMailOperationsPage(t *testing.T) {
	render := func(data AdminOperationsData) string {
		html := renderForTest(t, func(out *bytes.Buffer) error { return AdminMailOperationsPage(data).Render(context.Background(), out) })
		return strings.Join(strings.Fields(html), " ")
	}
	everyone := render(AdminOperationsData{Everyone: &AdminDiagnosticsEveryone{
		Summary: storage.UserHealthSummary{MailOpsPending: 4, MailOpsFailed: 3, OutgoingFailed: 1},
		People:  []storage.UserHealthPerson{{UserID: "ana", Username: "Ana", MailOpsFailed: 3}},
		More:    21,
	}})
	for _, want := range []string{"Nobody has been checked yet", `data-admin-diagnostics-person="ana"`, "3 need attention", "And 21 more people.",
		`data-admin-stat-tone="warning"><p class="text-xs font-medium text-muted-foreground">Need attention</p><p class="mt-1 text-xl font-bold tabular-nums text-amber-700 dark:text-amber-300">3</p>`,
		`id="admin-ops-retention"`, `id="admin-ops-smtp"`} {
		if !strings.Contains(everyone, want) {
			t.Errorf("Operations for everyone is missing %s", want)
		}
	}
	if nobody := render(AdminOperationsData{Everyone: &AdminDiagnosticsEveryone{}}); !strings.Contains(nobody, "Nobody&#39;s mail operations need a look.") || strings.Contains(nobody, "data-admin-diagnostics-people-more") {
		t.Error("Operations with nobody to look at doesn't say so")
	}

	person := render(AdminOperationsData{Status: models.MailOperationsAdminStatus{
		Scope: models.AdminWebmailScope{SelectedUserID: "ana", SelectedUsername: "Ana"}, Total: 5, ActionRequired: 2, Parked: 1,
		ByOrigin: []models.MailOperationAdminOriginCount{{Source: "rule", Kind: "mark_read", Total: 2, ActionRequired: 2, Parked: 1}},
	}})
	for _, want := range []string{`data-admin-ops-origin="rule:mark_read"`, "1 can&#39;t be completed", `data-admin-ops-parked><div class="rounded-lg border bg-card px-4 py-3 border-amber-500/30" data-admin-stat-tone="warning">`} {
		if !strings.Contains(person, want) {
			t.Errorf("one person's Operations is missing %s", want)
		}
	}
	if strings.Contains(person, `id="admin-ops-retention"`) || strings.Contains(person, "data-admin-diagnostics-people") {
		t.Error("one person's Operations shows the server's counters or the people list")
	}
}
