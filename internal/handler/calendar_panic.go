package handler

import (
	"errors"
	"log"
	"runtime/debug"
)

// errCalendarPanicked is shown where a calendar's sync errors are; serverText
// knows it.
var errCalendarPanicked = errors.New("Something went wrong; see the server log")

// recoverCalendarPanic, deferred, turns a panic in what into err and logs the
// stack. Calendars are read in the background, where a panic ends Gofer for
// everyone, and an event that sets one off is read again after a restart.
func recoverCalendarPanic(what string, err *error) {
	if recovered := recover(); recovered != nil {
		log.Printf("%s panicked: %v\n%s", what, recovered, debug.Stack())
		*err = errCalendarPanicked
	}
}

// calendarStep runs one piece of background calendar work, so that a panic in
// it is only that piece's error and the ones after it still run.
func calendarStep(what string, work func() error) (err error) {
	defer recoverCalendarPanic(what, &err)
	return work()
}
