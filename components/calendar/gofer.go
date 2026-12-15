package calendar

import (
	"context"
	"strconv"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// Gofer's additions to v2's Calendar: the user's language and first day of
// the week, a form field that carries the chosen date, and the month and year
// menus drawn with Gofer's select instead of native ones (CONTRIBUTING: no
// native <select>).

// weekStart is the first column of the month: the day given, else the day
// the user's weeks start on. It is always written out, so the script never
// falls back to the language's own first day.
func weekStart(ctx context.Context, p Props) Day {
	if p.WeekStartsOn != nil {
		return *p.WeekStartsOn
	}
	return Day(i18n.WeekStart(ctx))
}

// weekdayNames are the short weekday names, Sunday first, in the page's
// language, as JSON for the script's weekday headers.
func weekdayNames(ctx context.Context) string {
	dates := i18n.Dates(ctx)
	names := make([]string, 7)
	for day := time.Sunday; day <= time.Saturday; day++ {
		names[day] = dates.WeekdayShortName(day)
	}
	return toJSON(names)
}

// choice is an entry of the month or year menu.
type choice struct {
	Value string
	Label string
}

// monthChoices are the month menu's entries: the month's index (0 for
// January, as the script counts) and its short name in the page's language.
func monthChoices(ctx context.Context) []choice {
	dates := i18n.Dates(ctx)
	choices := make([]choice, 12)
	for month := time.January; month <= time.December; month++ {
		choices[month-1] = choice{Value: strconv.Itoa(int(month) - 1), Label: dates.MonthShortName(month)}
	}
	return choices
}

// navMonths is react-day-picker's getNavMonths for the menus: the first and
// last month the calendar goes to. Without StartMonth the year menu starts
// 100 years back, without EndMonth it ends with this year.
func navMonths(p Props, now time.Time) (start, end time.Time) {
	start, end = p.StartMonth, p.EndMonth
	if start.IsZero() {
		start = time.Date(now.Year()-100, time.January, 1, 0, 0, 0, 0, time.UTC)
	}
	if end.IsZero() {
		end = time.Date(now.Year(), time.December, 1, 0, 0, 0, 0, time.UTC)
	}
	return firstOfMonth(start), firstOfMonth(end)
}

// yearChoices are the year menu's entries, the latest year first.
func yearChoices(p Props, now time.Time) []choice {
	start, end := navMonths(p, now)
	var choices []choice
	for year := end.Year(); year >= start.Year(); year-- {
		choices = append(choices, choice{Value: strconv.Itoa(year), Label: strconv.Itoa(year)})
	}
	return choices
}

// initialMonth is react-day-picker's getInitialMonth: the month shown first,
// Month, else DefaultMonth, else this month, kept within the menus' range.
func initialMonth(p Props, now time.Time) time.Time {
	month := p.Month
	if month.IsZero() {
		month = p.DefaultMonth
	}
	if month.IsZero() {
		month = now
	}
	month = firstOfMonth(month)
	start, end := navMonths(p, now)
	if month.After(end) {
		month = end
	}
	if month.Before(start) {
		month = start
	}
	return month
}

func firstOfMonth(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// singleSelected is the chosen date of a single-date calendar, zero when
// there is none.
func singleSelected(p Props) time.Time {
	if t, ok := p.Selected.(time.Time); ok {
		return t
	}
	return time.Time{}
}

// inputValue is the form field's value: the chosen date as YYYY-MM-DD, or
// empty.
func inputValue(p Props) string {
	if t := singleSelected(p); !t.IsZero() {
		return isoDate(t)
	}
	return ""
}

// hasMenus reports whether the calendar shows Gofer's month and year menus.
func hasMenus(p Props) bool {
	return p.CaptionLayout == CaptionLayoutDropdown || p.CaptionLayout == CaptionLayoutDropdownMonths || p.CaptionLayout == CaptionLayoutDropdownYears
}
