package datepicker

import (
	"context"
	"time"

	"github.com/a-h/templ"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/utils"
)

// withDefaults fills in what a picker was given no value for: an id, the
// field's name (the id), the placeholder and the year menu's range.
func withDefaults(ctx context.Context, p Props) Props {
	if p.ID == "" {
		p.ID = utils.RandomID()
	}
	if p.Name == "" {
		p.Name = p.ID
	}
	if p.Placeholder == "" {
		p.Placeholder = i18n.T(ctx, "components.select_date")
	}
	if p.StartMonth.IsZero() {
		p.StartMonth = time.Date(1900, time.January, 1, 0, 0, 0, 0, time.UTC)
	}
	if p.EndMonth.IsZero() {
		p.EndMonth = time.Date(2100, time.December, 1, 0, 0, 0, 0, time.UTC)
	}
	return p
}

// shownValue is what the button shows: the date in the user's date format,
// as the script writes it after a choice (goferDates.date), or the
// placeholder.
func shownValue(ctx context.Context, p Props) string {
	if p.Value.IsZero() {
		return p.Placeholder
	}
	return i18n.Dates(ctx).Date(p.Value)
}

// triggerAttributes are the button's: the caller's, the popover trigger's,
// its id and data-slot="date-picker-trigger", by which scripts find it.
func triggerAttributes(p Props, trigger templ.Attributes) templ.Attributes {
	attributes := utils.MergeAttributes(p.Attributes, trigger, templ.Attributes{
		"id":        p.ID,
		"data-slot": "date-picker-trigger",
	})
	if p.HasError {
		attributes["aria-invalid"] = "true"
	}
	return attributes
}
