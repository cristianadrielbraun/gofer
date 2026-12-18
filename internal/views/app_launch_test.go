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
		{"minimal", "light", "", "", "#ffffff", false},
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
		early, _, _ := strings.Cut(head, "<script")
		if strings.Contains(early, `rel="stylesheet"`) || !strings.Contains(early, "background-color: var(--background)") ||
			!strings.Contains(early, "color-scheme: dark") || !strings.Contains(early, tc.want) {
			t.Errorf("%s should paint its saved background before external scripts or stylesheets", tc.style)
		}
		if !strings.Contains(head, `<script defer src="/assets/js/app-theme.js`) {
			t.Error("theme-color updates should not block the first paint")
		}
	}
}
