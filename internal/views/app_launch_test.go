package views

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func TestAppLaunchTheme(t *testing.T) {
	for _, tc := range []struct {
		style, mode, custom, override, want string
		dark                                bool
	}{
		{"classic", "dark", "", "", "#141210", true},
		{"classic", "light", "", `{"dark":{"background":"#123456"}}`, "#d6cfc2", false},
		{"minimal", "light", "", "", "#ffffff", false},
		{"minimal", "dark", "", "", "#0a0a0a", true},
		{"custom", "dark", `{"mode":"light","seed":"#16a34a","sidebar":"darker","depth":"flat","corners":"medium"}`, "", "#ecf7ed", false},
		{"express", "dark", "", "", "#d4d0c8", false},
		{"classic", "dark", "", `{"dark":{"background":"#123456"}}`, "#123456", true},
		{"custom", "light", `{"mode":"dark","seed":"#16a34a","sidebar":"dark","depth":"raised","corners":"medium"}`, `{"dark":{"background":"#234567"}}`, "#234567", true},
	} {
		settings := map[string]string{
			"theme_style": tc.style, "theme": tc.mode, "custom_theme": tc.custom,
			"theme_colors_" + tc.style: tc.override,
		}
		var out bytes.Buffer
		if err := Layout(nil, "inbox", nil, nil, -1, -1, 0, settings, nil, "", 0, models.EmailFilters{}).Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		head, _, _ := strings.Cut(out.String(), "</head>")
		root, _, _ := strings.Cut(head, "<head>")
		if strings.Contains(root, `class="dark `) != tc.dark || !strings.Contains(root, `data-theme="`+tc.style+`"`) {
			t.Errorf("wrong initial theme for %s: %s", tc.style, root)
		}
		beforeCSS, _, _ := strings.Cut(head, "<style")
		scheme := "light"
		if tc.dark {
			scheme = "dark"
		}
		if strings.Count(head, `name="color-scheme"`) != 1 || !strings.Contains(beforeCSS, `name="color-scheme" content="`+scheme+`"`) {
			t.Errorf("%s should declare the %s scheme once before CSS", tc.style, scheme)
		}
		if strings.Count(head, `name="theme-color"`) != 1 || !strings.Contains(beforeCSS, `name="theme-color" content="`+tc.want+`" media="(display-mode: standalone)"`) {
			t.Errorf("%s should declare the installed app tint %s before CSS", tc.style, tc.want)
		}
		early, _, _ := strings.Cut(head, "<script")
		if strings.Contains(early, `rel="stylesheet"`) || !strings.Contains(early, "background-color: var(--background)") ||
			!strings.Contains(early, "color-scheme: dark") || !strings.Contains(strings.TrimPrefix(early, beforeCSS), tc.want) {
			t.Errorf("%s should paint its saved background before external scripts or stylesheets", tc.style)
		}
		if !strings.Contains(head, `<script defer src="/assets/js/app-theme.js`) {
			t.Error("theme-color updates should not block the first paint")
		}
	}
}
