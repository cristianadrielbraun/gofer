package calendar

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-ical"
)

// repeatingEvent is a VEVENT with these properties, one per line, as in a file.
func repeatingEvent(t *testing.T, lines ...string) *ical.Component {
	t.Helper()
	file := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:plan@example.test\r\n" + strings.Join(lines, "\r\n") + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	cal, err := ical.NewDecoder(strings.NewReader(file)).Decode()
	if err != nil {
		t.Fatal(err)
	}
	return cal.Events()[0].Component
}

func readSeriesDates(t *testing.T, event *ical.Component) ([]time.Time, error) {
	t.Helper()
	type result struct {
		dates []time.Time
		err   error
	}
	done := make(chan result, 1)
	go func() {
		dates, err := SeriesDates(event, time.UTC, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 4, 1, 0, 0, 0, 0, time.UTC))
		done <- result{dates, err}
	}()
	select {
	case got := <-done:
		return got.dates, got.err
	case <-time.After(20 * time.Second):
		t.Fatal("the dates never came")
		return nil, nil
	}
}

func TestSeriesDates(t *testing.T) {
	for _, test := range []struct {
		name  string
		lines []string
		count int
		first string
	}{
		{"every week", []string{"DTSTART:20261104T090000Z", "RRULE:FREQ=WEEKLY;COUNT=4"}, 4, "2026-11-04T09:00:00Z"},
		{"every day for decades", []string{"DTSTART:19700101T090000Z", "RRULE:FREQ=DAILY"}, 151, "2026-11-01T09:00:00Z"},
		{"every hour for decades", []string{"DTSTART:19700101T000000Z", "RRULE:FREQ=HOURLY"}, 151*24 + 1, "2026-11-01T00:00:00Z"},
		{"an old birthday", []string{"DTSTART;VALUE=DATE:19041224", "RRULE:FREQ=YEARLY"}, 1, "2026-12-24T00:00:00Z"},
		{"the last Friday of the month", []string{"DTSTART:20261127T090000Z", "RRULE:FREQ=MONTHLY;BYDAY=-1FR"}, 5, "2026-11-27T09:00:00Z"},
		{"the fifth Monday of the month", []string{"DTSTART:20261130T090000Z", "RRULE:FREQ=MONTHLY;BYDAY=5MO"}, 2, "2026-11-30T09:00:00Z"},
		{"the last week of the year", []string{"DTSTART:20261228T090000Z", "RRULE:FREQ=YEARLY;BYDAY=52MO"}, 1, "2026-12-28T09:00:00Z"},
		{"Easter Monday", []string{"DTSTART:20260406T090000Z", "RRULE:FREQ=YEARLY;BYEASTER=1"}, 1, "2027-03-29T09:00:00Z"},
		{"every 20 minutes on weekday mornings", []string{"DTSTART:20261102T090000Z", "RRULE:FREQ=MINUTELY;INTERVAL=20;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9,10;UNTIL=20261108T000000Z"}, 30, "2026-11-02T09:00:00Z"},
		{"every 24 hours, at the hour it starts", []string{"DTSTART:20261104T090000Z", "RRULE:FREQ=HOURLY;INTERVAL=24;BYHOUR=9;COUNT=3"}, 3, "2026-11-04T09:00:00Z"},
		{"every day with a date left out and one added", []string{"DTSTART:20261104T090000Z", "RRULE:FREQ=DAILY;COUNT=3", "EXDATE:20261104T090000Z", "RDATE:20261201T090000Z"}, 3, "2026-11-05T09:00:00Z"},
		{"only listed dates", []string{"DTSTART:20261104T090000Z", "RDATE:20261201T090000Z", "RDATE:20261110T090000Z"}, 3, "2026-11-04T09:00:00Z"},
		{"only listed dates, with one left out", []string{"DTSTART:20261104T090000Z", "RDATE:20261201T090000Z", "RDATE:20261110T090000Z", "EXDATE:20261104T090000Z"}, 2, "2026-11-10T09:00:00Z"},
	} {
		dates, err := readSeriesDates(t, repeatingEvent(t, test.lines...))
		if err != nil || len(dates) != test.count || dates[0].Format(time.RFC3339) != test.first {
			t.Errorf("%s: %d dates %v, %v; want %d from %s", test.name, len(dates), dates[:min(len(dates), 3)], err, test.count, test.first)
		}
	}
}

// Each of these made rrule-go panic, use up the memory or never return.
func TestSeriesDatesRefusesWhatCannotBeRead(t *testing.T) {
	const start = "DTSTART:20261104T090000Z"
	for _, lines := range [][]string{
		{"RRULE:FREQ=DAILY"},
		{"RDATE:20261201T090000Z"},
		{"DTSTART:00000105T090000Z", "RRULE:FREQ=WEEKLY"},
		{"DTSTART:00010101T000000Z", "RRULE:FREQ=WEEKLY"},
		{start, "RRULE:FREQ=YEARLY;BYEASTER=1000"},
		{start, "RRULE:FREQ=YEARLY;BYEASTER=-1000"},
		{start, "RRULE:FREQ=MONTHLY;BYDAY=53MO"},
		{start, "RRULE:FREQ=MONTHLY;BYDAY=-53MO"},
		{start, "RRULE:FREQ=YEARLY;BYMONTH=12;BYDAY=53MO"},
		{start, "RRULE:FREQ=MONTHLY;INTERVAL=9223372036854775807"},
		{start, "RRULE:FREQ=WEEKLY;INTERVAL=2635249153387078802"},
		{start, "RRULE:FREQ=HOURLY;INTERVAL=24;BYHOUR=10"},
		{start, "RRULE:FREQ=MINUTELY;INTERVAL=60;BYMINUTE=30"},
		{start, "RRULE:FREQ=MINUTELY;INTERVAL=7;BYHOUR=9;BYMINUTE=1;BYDAY=WE"},
		{start, "RRULE:FREQ=MINUTELY;BYMONTH=2;BYMONTHDAY=30"},
		{start, "RRULE:FREQ=SECONDLY;INTERVAL=60;BYSECOND=30"},
		{start, "RRULE:FREQ=HOURLY;BYSETPOS=300"},
		{"DTSTART:01000101T090000Z", "RRULE:FREQ=MINUTELY;BYHOUR=9;BYMINUTE=0"},
		{start, "RRULE:FREQ=DAILY;BYHOUR=9" + strings.Repeat(",9", 5000) + ";BYMINUTE=0" + strings.Repeat(",0", 5000)},
	} {
		if dates, err := readSeriesDates(t, repeatingEvent(t, lines...)); err == nil {
			t.Errorf("%.120s gave %d dates", strings.Join(lines, " "), len(dates))
		}
	}
	for _, lines := range [][]string{
		{start, "RRULE:FREQ=SECONDLY"},
		{start, "RRULE:FREQ=MINUTELY"},
		{"DTSTART:19700101T000000Z", "RRULE:FREQ=SECONDLY"},
	} {
		if _, err := readSeriesDates(t, repeatingEvent(t, lines...)); !errors.Is(err, ErrTooManyDates) {
			t.Errorf("%v: %v, want ErrTooManyDates", lines, err)
		}
	}
}
