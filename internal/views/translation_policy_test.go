package views

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"
)

func renderedWithTranslation(t *testing.T, allowed *bool, render func(context.Context, *bytes.Buffer) error) string {
	t.Helper()
	ctx := context.Background()
	if allowed != nil {
		ctx = ContextWithTranslationAllowed(ctx, func() bool { return *allowed })
	}
	var out bytes.Buffer
	if err := render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// The message view offers Translate, on wide and small screens, only to
// people whose policies let them translate. The body style tabs stay.
func TestMessageViewOffersTranslateOnlyWhenAllowed(t *testing.T) {
	yes, no := true, false
	for _, tt := range []struct {
		allowed *bool
		offered bool
	}{{nil, true}, {&yes, true}, {&no, false}} {
		html := renderedWithTranslation(t, tt.allowed, func(ctx context.Context, out *bytes.Buffer) error {
			return MailViewBodyByID("42").Render(ctx, out)
		})
		for _, control := range []string{`data-email-translation-control`, `data-translate-email-icon-shell="42"`, `data-translate-email="42"`} {
			if strings.Contains(html, control) != tt.offered {
				t.Fatalf("allowed %v: %s shown = %v", tt.allowed, control, !tt.offered)
			}
		}
		if !strings.Contains(html, `data-email-translation-shell="42"`) {
			t.Fatalf("allowed %v: the body style row is gone", tt.allowed)
		}
	}
}

// Settings turns Translate off, and says why, while no translation service
// is allowed: the switch can't be turned on and the choices under it are
// dimmed, whatever the person saved.
func TestTranslationSettingsSayWhenTranslatingIsNotAllowed(t *testing.T) {
	no := false
	html := renderedWithTranslation(t, &no, func(ctx context.Context, out *bytes.Buffer) error {
		return SettingsComposeDisplayTab(map[string]string{"translation_button_enabled": "true"}, nil).Render(ctx, out)
	})
	if !strings.Contains(html, `data-policy-note data-translation-not-allowed`) || !strings.Contains(html, "Your administrator doesn&#39;t allow translating messages.") {
		t.Fatalf("no note: %q", html)
	}
	// The drawn switch and its hidden input: the label is on the one, the
	// state on the other.
	toggle := regexp.MustCompile(`<span[^>]*data-slot="switch"[^>]*>(?:[^<]|<[^i])*?<input[^>]*id="translation-button-enabled"[^>]*>`).FindString(html)
	if toggle == "" || strings.Contains(toggle, " checked") || !strings.Contains(toggle, " disabled") || !strings.Contains(toggle, `aria-describedby="translation-not-allowed"`) {
		t.Fatalf("the switch = %q", toggle)
	}
	if strings.Count(html, `name="translation_provider"`) != 1 || !regexp.MustCompile(`<button[^>]*data-slot="select-trigger"[^>]* disabled[^>]*>(?:[^<]|<[^i]|<i[^n])*<input[^>]*name="translation_provider"[^>]* disabled`).MatchString(html) {
		t.Fatalf("the service choice isn't turned off: %q", html)
	}

	yes := true
	html = renderedWithTranslation(t, &yes, func(ctx context.Context, out *bytes.Buffer) error {
		return SettingsComposeDisplayTab(map[string]string{"translation_button_enabled": "true"}, nil).Render(ctx, out)
	})
	toggle = regexp.MustCompile(`<input[^>]*id="translation-button-enabled"[^>]*>`).FindString(html)
	if strings.Contains(html, "data-translation-not-allowed") || !strings.Contains(toggle, " checked") || strings.Contains(toggle, " disabled") {
		t.Fatalf("allowed: the switch = %q", toggle)
	}
}
