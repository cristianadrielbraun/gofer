package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// The Avatars page is on the console's cards and still carries every part
// diagnostics.js keeps up to date, so the live page keeps working.
func TestAdminAvatarsPageKeepsItsLiveParts(t *testing.T) {
	status := models.AvatarStatus{Backfill: models.AvatarBackfillState{InProgress: true, Processed: 1, Total: 4}}
	html := renderForTest(t, func(out *bytes.Buffer) error { return AdminPage(status, "overview").Render(context.Background(), out) })
	for _, want := range []string{
		`id="admin-avatars-backfill"`, `id="admin-avatars-senders"`, `id="admin-avatars-sources"`, `id="admin-avatars-events"`, "data-admin-diagnostics-bar",
		"data-avatar-admin", "data-avatar-state", "data-avatar-run-description", "data-avatar-progress-text", "data-avatar-progress-percent", "data-avatar-progress-bar",
		"data-avatar-log-count", "data-avatar-log-viewport", "data-avatar-sender-header", "data-avatar-event-count", "data-avatar-event-viewport",
		"data-avatar-table-live", "data-avatar-table-refresh", `data-avatar-filter="query"`, `data-avatar-event-filter="query"`,
		`data-admin-metric="total"`, `data-admin-metric="found"`, `data-admin-metric="missing"`, `data-admin-metric="checked"`, `data-admin-metric="pending"`,
		`data-admin-metric="due"`, `data-admin-metric="error"`, `data-admin-metric="providers_total"`, `data-admin-metric="provider_assignments"`,
		`data-admin-detail="started"`, `data-admin-detail="finished"`, `data-admin-detail="last_error"`, "25%",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the Avatars page is missing %s", want)
		}
	}
}
