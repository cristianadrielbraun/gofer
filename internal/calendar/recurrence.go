package calendar

import (
	"errors"
	"fmt"
	"time"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"
)

const (
	// maxSeriesDates is how many of one series' dates are read at a time. An
	// event every quarter of an hour stays below it for half a year.
	maxSeriesDates = 20000
	// maxSeriesWalk is how many dates are counted from a series' start. An
	// event every hour for a hundred years stays below it.
	maxSeriesWalk = 1000000
	// maxRepeatInterval keeps the sums on dates from overflowing. No rule
	// needs more: ten million seconds are almost four months.
	maxRepeatInterval = 10000000
	// maxRepeatTimes is how many times a day a rule can name.
	maxRepeatTimes = 24 * 60
	// maxShortRepeatYears is how long ago a series that repeats within the
	// day can have started, as each of its days takes many steps.
	maxShortRepeatYears = 100
)

// ErrTooManyDates is a series with more dates than Gofer reads.
var ErrTooManyDates = errors.New("the event repeats too often")

// SeriesDates are the dates of a repeating event between from and until, both
// included, in order. The event has an RRULE, RDATEs or both. Times without a
// zone are read in zone. A rule that can't be worked out in a short time, or
// that makes more dates than anyone's calendar has, is an error.
func SeriesDates(event *ical.Component, zone *time.Location, from, until time.Time) ([]time.Time, error) {
	var dates []time.Time
	tooMany := false
	err := EachSeriesDate(event, zone, until, func(at time.Time) bool {
		if at.Before(from) {
			return true
		}
		if len(dates) == maxSeriesDates {
			tooMany = true
			return false
		}
		dates = append(dates, at)
		return true
	})
	if err == nil && tooMany {
		err = ErrTooManyDates
	}
	if err != nil {
		return nil, err
	}
	return dates, nil
}

// EachSeriesDate calls visit with each date of a repeating event, in order,
// from its start through until, and stops when visit returns false. It
// refuses the events SeriesDates does, and gives ErrTooManyDates when until
// is too many dates away from the start.
func EachSeriesDate(event *ical.Component, zone *time.Location, until time.Time, visit func(time.Time) bool) (err error) {
	// checkRepeatRule refuses every rule known to make the library panic. One
	// it doesn't know yet costs its own event, not all of Gofer.
	defer func() {
		if recover() != nil {
			err = errors.New("repeat rule: it can't be read")
		}
	}()
	if event.Props.Get(ical.PropDateTimeStart) == nil {
		return errors.New("the repeating event has no start")
	}
	start, err := event.Props.DateTime(ical.PropDateTimeStart, zone)
	if err != nil {
		return fmt.Errorf("repeating event start: %w", err)
	}
	rule, err := event.Props.RecurrenceRule()
	if err != nil {
		return fmt.Errorf("repeat rule: %w", err)
	}
	var set *rrule.Set
	if rule != nil {
		if err := checkRepeatRule(rule, start, until); err != nil {
			return fmt.Errorf("repeat rule: %w", err)
		}
		if set, err = event.RecurrenceSet(zone); err != nil {
			return err
		}
	} else if set, err = listedDates(event, zone, start); err != nil {
		return err
	}
	next := set.Iterator()
	for walked := 0; ; walked++ {
		at, ok := next()
		if !ok || at.After(until) {
			return nil
		}
		if walked == maxSeriesWalk {
			return ErrTooManyDates
		}
		if !visit(at) {
			return nil
		}
	}
}

// listedDates are the dates of a series that has no rule: its start and the
// RDATEs it lists. go-ical gives such an event no set at all.
func listedDates(event *ical.Component, zone *time.Location, start time.Time) (*rrule.Set, error) {
	set := &rrule.Set{}
	set.RDate(start)
	for _, prop := range event.Props[ical.PropRecurrenceDates] {
		at, err := prop.DateTime(zone)
		if err != nil {
			return nil, fmt.Errorf("repeating event date: %w", err)
		}
		set.RDate(at)
	}
	for _, prop := range event.Props[ical.PropExceptionDates] {
		at, err := prop.DateTime(zone)
		if err != nil {
			return nil, fmt.Errorf("repeating event exception: %w", err)
		}
		set.ExDate(at)
	}
	return set, nil
}

// checkRepeatRule refuses the rules rrule-go can't take: those that make it
// panic, use up the memory, or look for a date that never comes. The rule may
// come from anyone who can put an event in a calendar, and once the library
// looks for the next date nothing can stop it, so this comes first.
func checkRepeatRule(rule *rrule.ROption, start, until time.Time) error {
	// The library takes year 0 for a year it has already set up, and the
	// start of year 1 for no start at all.
	if start.Year() < 2 {
		return errors.New("it starts too long ago")
	}
	if rule.Interval > maxRepeatInterval {
		return errors.New("the interval is too long")
	}
	// The library goes through a list once for each day or time, so a list
	// that repeats its values only makes it slower.
	for _, list := range []struct{ length, most int }{
		{len(rule.Bysetpos), 31},
		{len(rule.Bymonth), 12},
		{len(rule.Bymonthday), 62},
		{len(rule.Byyearday), 366},
		{len(rule.Byweekno), 106},
		{len(rule.Byweekday), 7 * 107},
		{len(rule.Byhour), 24},
		{len(rule.Byminute), 60},
		{len(rule.Bysecond), 60},
		{len(rule.Byeaster), 366},
	} {
		if list.length > list.most {
			return errors.New("it lists too many dates or times")
		}
	}
	if max(1, len(rule.Byhour))*max(1, len(rule.Byminute))*max(1, len(rule.Bysecond)) > maxRepeatTimes && rule.Freq < rrule.HOURLY {
		return errors.New("it lists too many times a day")
	}
	// The library marks the days counted from Easter in a list of the year's
	// days without looking whether they are in it.
	for _, days := range rule.Byeaster {
		if days < -80 || days > 250 {
			return errors.New("the days from Easter are out of range")
		}
	}
	// It does the same with the fifth Monday, and so on, of a month.
	if rule.Freq == rrule.MONTHLY || rule.Freq == rrule.YEARLY && len(rule.Bymonth) > 0 {
		for _, day := range rule.Byweekday {
			if day.N() < -5 || day.N() > 5 {
				return errors.New("a month doesn't have that many weeks")
			}
		}
	}
	if rule.Freq < rrule.HOURLY {
		return nil
	}

	if start.AddDate(maxShortRepeatYears, 0, 0).Before(until) {
		return errors.New("it repeats within the day and started too long ago")
	}
	if len(rule.Bysetpos) > 0 {
		return errors.New("it repeats within the day and picks some of its times")
	}
	onDates := len(rule.Bymonth)+len(rule.Bymonthday)+len(rule.Byyearday)+len(rule.Byweekno)+len(rule.Byeaster) > 0
	onTimes := len(rule.Byweekday)+len(rule.Byhour)+len(rule.Byminute)+len(rule.Bysecond) > 0
	if rule.Freq == rrule.MINUTELY && onDates || rule.Freq == rrule.SECONDLY && (onDates || onTimes) {
		return errors.New("it repeats every few minutes or seconds, but only on some dates")
	}
	if !repeatWithinDayMatches(rule, start) {
		return errors.New("it never comes to a date")
	}
	return nil
}

// repeatWithinDayMatches reports whether an hourly or minutely rule ever comes
// to one of the weekdays and times it names. "Every 24 hours, at 10:00" from
// 9:00 doesn't, and the library would look for that date for good.
func repeatWithinDayMatches(rule *rrule.ROption, start time.Time) bool {
	hours, minutes := rule.Byhour, rule.Byminute
	if len(hours) == 0 {
		hours = make([]int, 24)
		for i := range hours {
			hours[i] = i
		}
	}
	// Everything is counted in the rule's own step: hours or minutes.
	day, begin := 24, start.Hour()
	times := hours
	switch rule.Freq {
	case rrule.SECONDLY:
		return true // It names no times.
	case rrule.MINUTELY:
		if len(minutes) == 0 {
			minutes = make([]int, 60)
			for i := range minutes {
				minutes[i] = i
			}
		}
		day, begin = 24*60, start.Hour()*60+start.Minute()
		times = make([]int, 0, len(hours)*len(minutes))
		for _, hour := range hours {
			for _, minute := range minutes {
				times = append(times, hour*60+minute)
			}
		}
	}
	// The rule comes to every multiple of this many steps of the week, and
	// to no other.
	every, week := max(1, rule.Interval), 7*day
	for week != 0 {
		every, week = week, every%week
	}
	first := (int(start.Weekday()) + 6) % 7 // The library's weeks start on Monday.
	for weekday := range 7 {
		named := len(rule.Byweekday) == 0
		for _, day := range rule.Byweekday {
			named = named || day.Day() == weekday
		}
		if !named {
			continue
		}
		for _, at := range times {
			if ((weekday-first)*day+at-begin)%every == 0 {
				return true
			}
		}
	}
	return false
}
