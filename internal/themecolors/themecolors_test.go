package themecolors

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestParseAcceptsKnownColors(t *testing.T) {
	o, ok := Parse(`{"light":{"primary":"#1D4ED8"},"dark":{"sidebar":"#101820"}}`)
	if !ok {
		t.Fatal("Parse refused valid changes")
	}
	if got := o.Encode(); got != `{"dark":{"sidebar":"#101820"},"light":{"primary":"#1d4ed8"}}` {
		t.Fatalf("Encode = %s", got)
	}
	if o, ok := Parse(""); !ok || !o.Empty() || o.Encode() != "" {
		t.Fatal("empty input should be no changes")
	}
}

func TestParseRefusesUnsafeOrUnknownValues(t *testing.T) {
	for _, raw := range []string{
		`not json`,
		`{"sepia":{"primary":"#1d4ed8"}}`,
		`{"light":{"xp-face":"#1d4ed8"}}`,
		`{"light":{"primary":"red"}}`,
		`{"light":{"primary":"#1d4ed8;}body{display:none"}}`,
		`{"light":{"primary":"#36f"}}`,
	} {
		if _, ok := Parse(raw); ok {
			t.Errorf("Parse(%q) accepted", raw)
		}
	}
}

func TestCSSKeepsModesApart(t *testing.T) {
	o, _ := Parse(`{"light":{"primary":"#1d4ed8","card":"#ffffff"},"dark":{"muted-foreground":"#aaaaaa"}}`)
	css := o.CSS("classic")
	root := `:is(html,[data-theme-preview],[data-theme-probe])[data-theme="classic"]`
	for _, want := range []string{
		root + `:not(.dark){--card:#ffffff;--primary:#1d4ed8;}`,
		root + `:not(.dark) .mail-list-item{--primary:#1d4ed8;}`,
		root + `.dark{--muted-foreground:#aaaaaa;}`,
		root + `.dark .mail-list-item{--muted-foreground:#aaaaaa;}`,
	} {
		if !strings.Contains(css, want) {
			t.Errorf("CSS lacks %s\n%s", want, css)
		}
	}
	if o.CSS("express") != "" {
		t.Fatal("Express should get no overrides")
	}
	if (Overrides{}).CSS("classic") != "" {
		t.Fatal("no changes should write no CSS")
	}
}

// A changed Unread color applies to the whole page, and Primary leaves it be.
func TestCSSWritesTheUnreadColor(t *testing.T) {
	o, ok := Parse(`{"light":{"unread":"#C02040"},"dark":{"primary":"#1d4ed8"}}`)
	if !ok {
		t.Fatal("Parse refused the unread color")
	}
	css := o.CSS("minimal")
	if !strings.Contains(css, `:not(.dark){--unread:#c02040;}`) {
		t.Errorf("CSS lacks the unread color\n%s", css)
	}
	if strings.Count(css, "--unread:") != 1 {
		t.Errorf("a changed Primary shouldn't set the unread color\n%s", css)
	}
}

// The editor lists every color the editable styles define, and only those.
func TestGroupsCoverThemeColors(t *testing.T) {
	defined := regexp.MustCompile(`--([a-z-]+):\s*#[0-9a-fA-F]{6}\s*;`)
	// Each style's background is in backgrounds.css, which the page reads
	// before its stylesheets, in rules for that style.
	backgrounds, err := os.ReadFile("../../assets/css/themes/backgrounds.css")
	if err != nil {
		t.Fatal(err)
	}
	rules := regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(string(backgrounds), -1)
	for _, style := range BuiltinStyles {
		data, err := os.ReadFile("../../assets/css/themes/" + style + ".css")
		if err != nil {
			t.Fatal(err)
		}
		css := string(data)
		for _, rule := range rules {
			if strings.Contains(rule[1], `[data-theme="`+style+`"]`) {
				css += rule[2]
			}
		}
		seen := map[string]bool{}
		for _, m := range defined.FindAllStringSubmatch(css, -1) {
			seen[m[1]] = true
		}
		for name := range seen {
			if !known[name] {
				t.Errorf("%s defines --%s, which the editor does not list", style, name)
			}
		}
		for name := range known {
			// A color that follows another works only while no style defines it.
			if Follows[name] != "" {
				if strings.Contains(css, "--"+name+":") {
					t.Errorf("%s defines --%s, which should follow --%s", style, name, Follows[name])
				}
				continue
			}
			if !seen[name] {
				t.Errorf("the editor lists --%s, which %s does not define", name, style)
			}
		}
	}
}
