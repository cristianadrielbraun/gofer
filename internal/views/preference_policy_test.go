package views

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"
)

// A preference the policies lock can't be changed in Settings, which says
// the administrator set it.
func TestSettingsShowLockedPreferences(t *testing.T) {
	render := func(locked map[string]string) string {
		t.Helper()
		ctx := ContextWithLockedPreferences(context.Background(), func() map[string]string { return locked })
		var out bytes.Buffer
		if err := SettingsComposeDisplayTab(map[string]string{"group_conversations": "false"}, nil).Render(ctx, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	toggle := func(html string) string {
		return regexp.MustCompile(`<input[^>]*id="group-conversations"[^>]*>`).FindString(html)
	}
	html := render(nil)
	if strings.Contains(html, `data-preference-locked`) || strings.Contains(toggle(html), " disabled") {
		t.Fatal("unlocked, grouping is turned off or a note shows")
	}
	html = render(map[string]string{"group_conversations": "false"})
	if !strings.Contains(html, `data-preference-locked="group_conversations"`) || !strings.Contains(html, "Your administrator set this, so you can&#39;t change it.") {
		t.Fatal("locked, no note")
	}
	if switchHTML := toggle(html); !strings.Contains(switchHTML, " disabled") || !strings.Contains(switchHTML, `aria-describedby="group-conversations-locked"`) {
		t.Fatalf("locked, the switch = %q", switchHTML)
	}
}
