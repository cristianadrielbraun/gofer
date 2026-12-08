package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Contacts for everyone counts the accounts whose contacts don't sync, says
// how fresh that is, and lists who has them; with nobody, it says so.
func TestAdminContactsPageForEveryone(t *testing.T) {
	render := func(data AdminContactsData) string {
		html := renderForTest(t, func(out *bytes.Buffer) error { return AdminContactsPage(data).Render(context.Background(), out) })
		return strings.Join(strings.Fields(html), " ")
	}
	html := render(AdminContactsData{
		Status: models.ContactAdminStatus{Backfill: models.ContactBackfillState{InProgress: true, Processed: 3, Total: 4}},
		Everyone: &AdminDiagnosticsEveryone{
			Summary: storage.UserHealthSummary{ContactSyncErrors: 3, PeopleContactsFailing: 2},
			People:  []storage.UserHealthPerson{{UserID: "ana", Username: "Ana", ContactSyncErrors: 1}},
			More:    1,
		},
	})
	for _, want := range []string{"Nobody has been checked yet", `data-admin-diagnostics-person="ana"`, "1 account not syncing", "And 1 more person.",
		`data-admin-stat-tone="warning"><p class="text-xs font-medium text-muted-foreground">Accounts whose contacts don&#39;t sync</p>`, "75%"} {
		if !strings.Contains(html, want) {
			t.Errorf("Contacts for everyone is missing %s", want)
		}
	}
	if nobody := render(AdminContactsData{Everyone: &AdminDiagnosticsEveryone{}}); !strings.Contains(nobody, "Everyone&#39;s contacts are syncing.") {
		t.Error("Contacts with nobody to look at doesn't say so")
	}
}
