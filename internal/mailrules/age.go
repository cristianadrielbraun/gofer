package mailrules

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Age is how old mail has to be for an age condition: a number of days,
// months or years. A condition keeps it as its value, written "years:1".
type Age struct {
	Count int
	Unit  string
}

// The units of an Age.
const (
	AgeDays   = "days"
	AgeMonths = "months"
	AgeYears  = "years"
)

// AgeUnits are the units of an Age, in the order the rule form offers them.
var AgeUnits = []string{AgeDays, AgeMonths, AgeYears}

// DefaultAge is what a new age condition starts with.
var DefaultAge = Age{12, AgeMonths}

// ErrAge is an age condition without a whole number of days, months or years,
// or with one of more than a hundred years.
var ErrAge = errors.New("choose how old mail has to be, up to 100 years")

// ageLimits are the most of each unit an age can have: a hundred years.
var ageLimits = map[string]int{AgeDays: 36500, AgeMonths: 1200, AgeYears: 100}

// ParseAge reads an age condition's value. Anything but a whole number from 1
// up to a hundred years' worth of a known unit is ErrAge.
func ParseAge(value string) (Age, error) {
	unit, number, _ := strings.Cut(strings.TrimSpace(value), ":")
	count, err := strconv.Atoi(strings.TrimSpace(number))
	if err != nil || !slices.Contains(AgeUnits, unit) || count < 1 || count > ageLimits[unit] {
		return Age{}, ErrAge
	}
	return Age{count, unit}, nil
}

func (a Age) String() string {
	return a.Unit + ":" + strconv.Itoa(a.Count)
}

// Before is the time mail has to be from before to be this old at now. A month
// or a year back from a day that month doesn't have is the month's last day.
func (a Age) Before(now time.Time) time.Time {
	months := a.Count
	switch a.Unit {
	case AgeDays:
		return now.AddDate(0, 0, -a.Count)
	case AgeYears:
		months *= 12
	}
	back := now.AddDate(0, -months, 0)
	if back.Day() != now.Day() {
		back = back.AddDate(0, 0, -back.Day())
	}
	return back
}
