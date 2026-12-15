package datepicker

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
	if err := DatePicker(p).Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// The field posts the date as YYYY-MM-DD, as templUI's picker did, and the
// button shows it in the user's date format.
func TestDatePickerPostsISODateAndShowsTheUsersFormat(t *testing.T) {
	ctx := i18n.WithDatePrefs(i18n.WithLocale(context.Background(), i18n.English), "dd/mm/yyyy", "")
	html := render(t, ctx, Props{ID: "trip-start", Name: "start_date", Value: time.Date(2026, time.October, 2, 0, 0, 0, 0, time.UTC)})
	if !strings.Contains(html, `name="start_date" value="2026-10-02" data-templ-calendar-input`) {
		t.Errorf("want start_date=2026-10-02: %s", html)
	}
	value := regexp.MustCompile(`data-slot="date-picker-value"[^>]*>([^<]*)<`).FindStringSubmatch(html)
	if value == nil || strings.TrimSpace(value[1]) != "02/10/2026" {
		t.Errorf("button shows %v, want 02/10/2026", value)
	}
	if regexp.MustCompile(`\sdata-placeholder[\s>]`).MatchString(value[0]) {
		t.Error("a chosen date is drawn as a placeholder")
	}
	if !strings.Contains(html, `data-templ-controls="trip-start-popover"`) {
		t.Errorf("the button doesn't open its popover: %s", html)
	}
	// A label's for finds the button.
	if !regexp.MustCompile(`<button[^>]*id="trip-start"[^>]*data-slot="date-picker-trigger"|<button[^>]*data-slot="date-picker-trigger"[^>]*id="trip-start"`).MatchString(html) {
		t.Errorf("the button should carry the picker's id: %s", html)
	}
}

func TestDatePickerWithoutDateShowsThePlaceholder(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), i18n.Locale("es"))
	html := render(t, ctx, Props{ID: "until", Name: "repeat_until"})
	if !strings.Contains(html, `name="repeat_until" value=""`) {
		t.Errorf("want an empty field: %s", html)
	}
	if !regexp.MustCompile(`data-slot="date-picker-value" data-templ-placeholder="Elige una fecha" data-placeholder[^>]*>\s*Elige una fecha`).MatchString(html) {
		t.Errorf("want the Spanish placeholder: %s", html)
	}
}

// The year menu reaches from 1900 to 2100 unless told, as templUI's did, so
// an event can be put in next year.
func TestDatePickerYearMenuDefaultsToTemplUIsRange(t *testing.T) {
	html := render(t, i18n.WithLocale(context.Background(), i18n.English), Props{ID: "d"})
	years := regexp.MustCompile(`data-slot="select-item" data-templ-value="(\d{4})"`).FindAllStringSubmatch(html, -1)
	if len(years) != 201 || years[0][1] != "2100" || years[200][1] != "1900" {
		t.Errorf("year menu has %d years from %v", len(years), years[:1])
	}
	if !strings.Contains(html, `data-templ-start-month="1900-01-01"`) || !strings.Contains(html, `data-templ-end-month="2100-12-01"`) {
		t.Errorf("calendar range is not 1900 to 2100: %s", html)
	}
}
