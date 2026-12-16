package views

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// With a minimum from the policies, the Sync tab turns off the shorter
// intervals and says why.
func TestSyncSettingsShowTheMinimum(t *testing.T) {
	render := func(settings models.SyncSettings) string {
		t.Helper()
		var out bytes.Buffer
		if err := SettingsSyncTab(settings, nil, nil).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	disabled := func(html, value string) bool {
		item := regexp.MustCompile(`<[^>]*data-slot="select-item"[^>]*data-templ-value="` + value + `"[^>]*>`).FindString(html)
		if item == "" {
			t.Fatalf("no %s-minute choice", value)
		}
		return strings.Contains(item, `aria-disabled="true"`)
	}
	html := render(models.SyncSettings{SyncIntervalMinutes: 5})
	if strings.Contains(html, "data-sync-interval-minimum") || disabled(html, "1") {
		t.Fatal("with no minimum, a choice is off or a note shows")
	}
	html = render(models.SyncSettings{SyncIntervalMinutes: 15, MinSyncIntervalMinutes: 15})
	if !strings.Contains(html, "data-sync-interval-minimum") || !strings.Contains(html, "more often than every 15 minutes.") {
		t.Fatal("with a minimum, no note")
	}
	if !disabled(html, "1") || !disabled(html, "10") || disabled(html, "15") || disabled(html, "30") {
		t.Fatal("the choices under the minimum aren't the ones turned off")
	}
}
