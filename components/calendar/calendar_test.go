package calendar

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

func render(t *testing.T, ctx context.Context, p Props) string {
	t.Helper()
	var out strings.Builder
	if err := Calendar(p).Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// The first column is always written out, so a Sunday start in a language
// whose weeks start on Monday isn't lost to the script's language default.
func TestCalendarStartsTheWeekOnTheUsersDay(t *testing.T) {
	spanish := i18n.WithLocale(context.Background(), i18n.Locale("es"))
	for setting, want := range map[string]string{"": "1", "sunday": "0", "saturday": "6"} {
		html := render(t, i18n.WithWeekStart(spanish, setting), Props{Mode: ModeSingle})
		if !strings.Contains(html, `data-templ-week-starts-on="`+want+`"`) {
			t.Errorf("week_start %q: want data-templ-week-starts-on=%q in %s", setting, want, html)
		}
	}
	monday := Monday
	html := render(t, i18n.WithWeekStart(spanish, "sunday"), Props{WeekStartsOn: &monday})
	if !strings.Contains(html, `data-templ-week-starts-on="1"`) {
		t.Errorf("a given first day should win over the user's: %s", html)
	}
}

// Weekday headers, month names and the script's locale follow the page's
// language.
func TestCalendarSpeaksThePagesLanguage(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), i18n.Locale("es"))
	html := render(t, ctx, Props{Mode: ModeSingle, CaptionLayout: CaptionLayoutDropdown, DefaultMonth: time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC), StartMonth: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), EndMonth: time.Date(2030, 12, 1, 0, 0, 0, 0, time.UTC)})
	for _, want := range []string{
		`data-templ-locale="es"`,
		`data-templ-weekday-names="[&#34;dom&#34;,&#34;lun&#34;,&#34;mar&#34;,&#34;mié&#34;,&#34;jue&#34;,&#34;vie&#34;,&#34;sáb&#34;]"`,
		`aria-label="Elige el mes"`,
		">ene<", ">dic<",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("Spanish calendar is missing %s", want)
		}
	}
	if strings.Contains(html, `aria-label="Choose the month"`) {
		t.Error("Spanish calendar has an English menu label")
	}
}

// Gofer's menus are its select, never a native one; they start on the month
// shown, list the years latest first within the calendar's range, and send
// nothing with a form.
func TestCalendarMenusUseGofersSelect(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), i18n.English)
	html := render(t, ctx, Props{
		Mode:          ModeSingle,
		CaptionLayout: CaptionLayoutDropdown,
		Selected:      time.Date(2027, time.March, 14, 0, 0, 0, 0, time.UTC),
		StartMonth:    time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC),
		EndMonth:      time.Date(2028, time.December, 1, 0, 0, 0, 0, time.UTC),
	})
	if strings.Contains(html, "<select") {
		t.Fatal("calendar renders a native select")
	}
	if !strings.Contains(html, `data-slot="calendar-caption"`) || strings.Count(html, `data-slot="select"`) != 2 {
		t.Fatalf("want the caption with two selects: %s", html)
	}
	// The month shown first is the chosen date's.
	if !strings.Contains(html, `data-templ-default-month="2027-03-14"`) {
		t.Errorf("the chosen date's month should show first: %s", html)
	}
	month := regexp.MustCompile(`<input[^>]*value="(\d+)"[^>]*data-templ-calendar-month`).FindStringSubmatch(html)
	year := regexp.MustCompile(`<input[^>]*value="(\d+)"[^>]*data-templ-calendar-year`).FindStringSubmatch(html)
	if month == nil || month[1] != "2" || year == nil || year[1] != "2027" {
		t.Errorf("menus start on month %v, year %v; want 2 (March) and 2027", month, year)
	}
	years := regexp.MustCompile(`data-slot="select-item" data-templ-value="(\d{4})"`).FindAllStringSubmatch(html, -1)
	var got []string
	for _, y := range years {
		got = append(got, y[1])
	}
	if strings.Join(got, ",") != "2028,2027,2026,2025" {
		t.Errorf("year menu = %v, want 2028 to 2025", got)
	}
	for _, input := range regexp.MustCompile(`<input[^>]*data-templ-calendar-(?:month|year)[^>]*>`).FindAllString(html, -1) {
		if strings.Contains(input, "name=") {
			t.Errorf("a menu's field has a name: %s", input)
		}
	}
}

// With a Name the calendar carries the chosen date as YYYY-MM-DD.
func TestCalendarFieldHoldsTheDate(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), i18n.English)
	html := render(t, ctx, Props{ID: "due", Mode: ModeSingle, Name: "due_date", Form: "task-form", Selected: time.Date(2026, time.October, 2, 15, 4, 0, 0, time.UTC)})
	if !regexp.MustCompile(`<input type="hidden" id="due-input" name="due_date" form="task-form" value="2026-10-02" data-templ-calendar-input data-templ-keep>`).MatchString(html) {
		t.Errorf("want the field with 2026-10-02: %s", html)
	}
	empty := render(t, ctx, Props{Mode: ModeSingle, Name: "due_date"})
	if !strings.Contains(empty, `name="due_date" value=""`) {
		t.Errorf("an empty calendar's field should be empty: %s", empty)
	}
	if strings.Contains(render(t, ctx, Props{Mode: ModeSingle}), "data-templ-calendar-input") {
		t.Error("a calendar without a Name has a field")
	}
}

// Like templUI's calendar, only the month's own days show unless asked.
func TestCalendarLeavesOutOtherMonthsDays(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), i18n.English)
	if !strings.Contains(render(t, ctx, Props{}), `data-templ-show-outside-days="false"`) {
		t.Error("outside days show by default")
	}
	show := true
	if strings.Contains(render(t, ctx, Props{ShowOutsideDays: &show}), `data-templ-show-outside-days`) {
		t.Error("ShowOutsideDays true still hides them")
	}
}
