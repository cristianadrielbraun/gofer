// Package timefield is Gofer's time of day field: a combobox of the day's
// times on the user's clock, with a search box that takes any typed time.
// It replaces templUI's timepicker, which v2 has no counterpart for.
package timefield

import (
	"context"
	"time"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// DefaultStep is the minutes between the times a field lists.
const DefaultStep = 15

// Choice is one time a field lists: its value, "15:04", and its label on
// the user's clock, "15:04" or "3:04 PM".
type Choice struct {
	Value string
	Label string
}

// Value returns value as the field posts it, "15:04", when it is a time of
// day ("9:05" gives "09:05"), and "" when it isn't one.
func Value(value string) string {
	t, err := time.Parse("15:04", value)
	if err != nil {
		return ""
	}
	return t.Format("15:04")
}

// Choices lists a day's times every step minutes from midnight, labelled by
// f. A step that doesn't divide an hour, or isn't between 1 and 60, is
// DefaultStep. value, when it is a time between the steps, such as 09:07
// from an event made elsewhere, joins the list in its place, so the field
// shows the time it was given.
func Choices(f i18n.DateFormatter, value string, step int) []Choice {
	if step < 1 || step > 60 || 60%step != 0 {
		step = DefaultStep
	}
	value = Value(value)
	choices := make([]Choice, 0, 24*60/step+1)
	add := func(hour, minute int) {
		choices = append(choices, Choice{Value: twoDigits(hour) + ":" + twoDigits(minute), Label: f.ClockTime(hour, minute)})
	}
	for minutes := 0; minutes < 24*60; minutes += step {
		if value != "" {
			if extra := minutesOf(value); extra > minutes-step && extra < minutes {
				add(extra/60, extra%60)
			}
		}
		add(minutes/60, minutes%60)
	}
	if value != "" && minutesOf(value) > 24*60-step {
		add(minutesOf(value)/60, minutesOf(value)%60)
	}
	return choices
}

// clock is the clock the field's times are on, "12h" or "24h", for CSS
// that makes room for AM and PM.
func clock(ctx context.Context) string {
	if i18n.Dates(ctx).Uses12HourClock() {
		return "12h"
	}
	return "24h"
}

// label is value's label among choices, or "" when value has none.
func label(choices []Choice, value string) string {
	for _, c := range choices {
		if c.Value == value {
			return c.Label
		}
	}
	return ""
}

func minutesOf(value string) int {
	t, _ := time.Parse("15:04", value)
	return t.Hour()*60 + t.Minute()
}

func twoDigits(n int) string {
	return string([]byte{byte('0' + n/10), byte('0' + n%10)})
}

// inputAttributes marks the input that holds the value with the list's id,
// so the script finds the list from the input's change.
func inputAttributes(listID string, extra templ.Attributes) templ.Attributes {
	attrs := templ.Attributes{"data-time-field-input": listID}
	for k, v := range extra {
		attrs[k] = v
	}
	return attrs
}
