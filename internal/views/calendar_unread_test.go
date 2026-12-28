package views

import (
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// A calendar that synced names the events it couldn't read, with an icon of
// its own.
func TestCalendarSourceNamesUnreadEvents(t *testing.T) {
	for unread, want := range map[string]string{"": "ok", "“Team <call>”": "unread"} {
		var b strings.Builder
		source := models.AccountCalendarSource{ID: "work", SyncState: "ok", LastSyncedAt: "2026-12-05T10:00:00Z", SyncError: unread}
		if err := CalendarSourceSyncIndicator(source, false).Render(t.Context(), &b); err != nil {
			t.Fatal(err)
		}
		html := b.String()
		for _, icon := range []string{"syncing", "failed", "unread", "ok", "pending"} {
			_, after, found := strings.Cut(html, `data-calendar-source-sync-icon="`+icon+`"`)
			tag, _, _ := strings.Cut(after, ">")
			if shown := !strings.Contains(tag, " hidden"); !found || shown != (icon == want) {
				t.Errorf("unread %q: icon %s shown %t", unread, icon, shown)
			}
		}
		if named := strings.Contains(html, `can&#39;t read some events, so changes to them don&#39;t show here: “Team &lt;call&gt;”"`); named != (unread != "") {
			t.Errorf("unread %q: named %t in %s", unread, named, html)
		}
	}
}
