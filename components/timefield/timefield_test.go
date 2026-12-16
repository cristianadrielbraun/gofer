package timefield

import (
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

func TestValueReadsTimesOfDay(t *testing.T) {
	for in, want := range map[string]string{"09:05": "09:05", "9:05": "09:05", "23:59": "23:59", "24:00": "", "9": "", "": "", "noon": ""} {
		if got := Value(in); got != want {
			t.Errorf("Value(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChoicesListTheDayOnTheUsersClock(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), i18n.English)
	day := Choices(i18n.Dates(i18n.WithDatePrefs(ctx, "", "24h")), "", 0)
	if len(day) != 96 || day[0] != (Choice{"00:00", "00:00"}) || day[55] != (Choice{"13:45", "13:45"}) || day[95].Value != "23:45" {
		t.Fatalf("24-hour day = %d times, %v … %v", len(day), day[0], day[len(day)-1])
	}
	twelve := Choices(i18n.Dates(i18n.WithDatePrefs(ctx, "", "12h")), "", 0)
	if twelve[0] != (Choice{"00:00", "12:00 AM"}) || twelve[55] != (Choice{"13:45", "1:45 PM"}) {
		t.Fatalf("12-hour labels = %v, %v", twelve[0], twelve[55])
	}
	if hourly := Choices(i18n.Dates(ctx), "", 60); len(hourly) != 24 {
		t.Fatalf("hourly = %d times", len(hourly))
	}
	if odd := Choices(i18n.Dates(ctx), "", 7); len(odd) != 96 {
		t.Fatalf("a step that doesn't divide an hour lists %d times, want the default's 96", len(odd))
	}
}

func TestChoicesKeepAGivenTimeBetweenSteps(t *testing.T) {
	f := i18n.Dates(i18n.WithDatePrefs(i18n.WithLocale(context.Background(), i18n.English), "", "24h"))
	values := func(choices []Choice) string {
		var v []string
		for _, c := range choices {
			v = append(v, c.Value)
		}
		return strings.Join(v, " ")
	}
	if got := values(Choices(f, "09:07", 0)); !strings.Contains(got, "09:00 09:07 09:15") || len(strings.Fields(got)) != 97 {
		t.Fatalf("09:07 isn't in its place: %s", got)
	}
	if got := values(Choices(f, "23:50", 0)); !strings.HasSuffix(got, "23:45 23:50") {
		t.Fatalf("23:50 isn't last: %s", got[len(got)-20:])
	}
	if got := Choices(f, "09:15", 0); len(got) != 96 {
		t.Fatalf("a listed time was added again: %d times", len(got))
	}
	if got := Choices(f, "later", 0); len(got) != 96 {
		t.Fatalf("a value that isn't a time was added: %d times", len(got))
	}
}

func render(t *testing.T, ctx context.Context, c templ.Component) string {
	t.Helper()
	var b strings.Builder
	if err := c.Render(ctx, &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestTimeFieldPostsTheTimeAndShowsItsLabel(t *testing.T) {
	ctx := i18n.WithDatePrefs(i18n.WithLocale(context.Background(), i18n.English), "", "12h")
	html := render(t, ctx, TimeField(Props{ID: "lunch-start", Name: "start_time", Value: "13:07", Attributes: templ.Attributes{"aria-label": "Starts at"}}))
	for _, want := range []string{
		`name="start_time" value="13:07"`,
		`data-time-field-input="lunch-start-times"`,
		`id="lunch-start"`,
		`aria-label="Starts at"`,
		`data-templ-controls="lunch-start-times"`,
		`>1:07 PM</span>`,
		`data-templ-value="13:07"`,
		`data-time-field-content`,
		`mobile-sheet`,
		`<template data-time-field-typed>`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %s", want)
		}
	}
	if !strings.Contains(html, `data-templ-value="13:07" aria-selected="true"`) && !strings.Contains(html, `data-templ-value="13:07" data-selected="true"`) {
		t.Errorf("13:07 isn't the chosen item")
	}

	empty := render(t, ctx, TimeField(Props{ID: "lunch-end", Name: "end_time"}))
	if !strings.Contains(empty, `name="end_time" value=""`) || !strings.Contains(empty, ">Select time</span>") {
		t.Errorf("an empty field doesn't show its placeholder")
	}
}
