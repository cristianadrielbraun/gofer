package views

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// Settings says why while the policies don't allow Web Push, and doesn't
// offer it, unless it's the person's saved choice.
func TestNotificationSettingsSayWhenWebPushIsNotAllowed(t *testing.T) {
	render := func(allowed bool, mode string) string {
		t.Helper()
		ctx := ContextWithWebPushAllowed(context.Background(), func() bool { return allowed })
		var out bytes.Buffer
		if err := SettingsAdvancedTab(map[string]string{"notification_mode": mode}).Render(ctx, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	offered := func(html string) bool {
		return strings.Contains(html, `data-value="web_push"`) || strings.Contains(html, `value="web_push"`)
	}
	if html := render(true, "auto"); strings.Contains(html, "data-web-push-not-allowed") || !offered(html) {
		t.Fatal("allowed: Web Push isn't offered, or a note shows")
	}
	html := render(false, "auto")
	if !strings.Contains(html, "data-web-push-not-allowed") || !strings.Contains(html, "so Gofer can notify you only while it&#39;s open in a tab.") || offered(html) {
		t.Fatal("not allowed: no note, or Web Push is offered")
	}
	if html := render(false, "web_push"); !offered(html) || !strings.Contains(html, "data-web-push-not-allowed") {
		t.Fatal("not allowed but chosen: the choice doesn't show")
	}
}
