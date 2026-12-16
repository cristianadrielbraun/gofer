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
		// The drawn switch and its hidden input: the label is on the one, the
		// disabled state on the other.
		return regexp.MustCompile(`(?s)<span[^>]*data-slot="switch"[^>]*>(?:(?:[^<]|<[^i])*?)<input[^>]*id="group-conversations"[^>]*>`).FindString(html)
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

// A locked color mode turns off both mode buttons, and a locked style every
// style choice and building a Custom theme, each with the note.
func TestAppearanceShowsLockedModeAndStyle(t *testing.T) {
	render := func(locked map[string]string) string {
		t.Helper()
		ctx := ContextWithLockedPreferences(context.Background(), func() map[string]string { return locked })
		var out bytes.Buffer
		if err := SettingsAppearanceTab(map[string]string{"theme": "light", "theme_style": "minimal"}).Render(ctx, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	tags := func(html, pattern string) []string {
		return regexp.MustCompile(pattern).FindAllString(html, -1)
	}
	html := render(nil)
	if strings.Contains(html, "data-preference-locked") || strings.Contains(html, "data-mode-locked") {
		t.Fatal("unlocked, a note shows")
	}
	for _, radio := range tags(html, `<input[^>]*name="theme_style"[^>]*>`) {
		if disabledAttribute.MatchString(radio) {
			t.Fatalf("unlocked, a style is turned off: %q", radio)
		}
	}
	html = render(map[string]string{"theme": "light"})
	if !strings.Contains(html, `data-preference-locked="theme"`) || !strings.Contains(html, "data-mode-locked") || strings.Contains(html, `data-preference-locked="theme_style"`) {
		t.Fatal("color mode locked, no note or the style's note")
	}
	for _, button := range tags(html, `<button[^>]*data-mode="(light|dark)"[^>]*>`) {
		if !disabledAttribute.MatchString(button) || !strings.Contains(button, `aria-describedby="theme-mode-locked"`) {
			t.Fatalf("color mode locked, a mode button = %q", button)
		}
	}
	html = render(map[string]string{"theme_style": "minimal"})
	// Each drawn radio with its hidden input: the label is on the one, the
	// disabled state on the other.
	radios := tags(html, `<span[^>]*data-slot="radio-group-item"[^>]*>(?:[^<]|<[^i])*?<input[^>]*name="theme_style"[^>]*>`)
	if !strings.Contains(html, `data-preference-locked="theme_style"`) || len(radios) != 3 {
		t.Fatalf("style locked, no note or %d styles", len(radios))
	}
	for _, radio := range radios {
		if !disabledAttribute.MatchString(radio) || !strings.Contains(radio, `aria-describedby="theme-style-locked"`) {
			t.Fatalf("style locked, a style = %q", radio)
		}
	}
	if build := tags(html, `<button[^>]*data-custom-theme-build[^>]*>`); len(build) != 1 || !disabledAttribute.MatchString(build[0]) {
		t.Fatalf("style locked, building a theme = %q", build)
	}
}

// A locked regional preference's dropdown is turned off, with the note,
// and the others stay as they are.
func TestRegionalShowsLockedPreferences(t *testing.T) {
	ctx := ContextWithLockedPreferences(context.Background(), func() map[string]string { return map[string]string{"language": "es", "week_start": "sunday"} })
	var out bytes.Buffer
	if err := SettingsRegionalTab(map[string]string{"language": "es", "week_start": "sunday"}).Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	// The button whose hidden input carries attribute.
	trigger := func(attribute string) string {
		at := strings.Index(html, attribute)
		if at < 0 {
			return ""
		}
		start := strings.LastIndex(html[:at], "<button")
		return html[start : start+strings.Index(html[start:], ">")+1]
	}
	for attribute, note := range map[string]string{"data-language-input": "language-locked", "data-week-start-input": "week-start-locked"} {
		if button := trigger(attribute); !disabledAttribute.MatchString(button) || !strings.Contains(button, `aria-describedby="`+note+`"`) || !strings.Contains(html, `id="`+note+`"`) {
			t.Fatalf("locked, %s = %q", attribute, button)
		}
	}
	for _, attribute := range []string{"data-date-format-input", "data-time-format-input"} {
		if button := trigger(attribute); button == "" || disabledAttribute.MatchString(button) {
			t.Fatalf("unlocked, %s = %q", attribute, button)
		}
	}
}
