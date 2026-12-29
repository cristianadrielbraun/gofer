package mail

import (
	"errors"
	"log"
	"runtime/debug"
)

// errSyncPanicked is shown where an account's sync errors are; serverText
// knows it.
var errSyncPanicked = errors.New("Something went wrong; see the server log")

// recoverSyncPanic, deferred, turns a panic while syncing what into err and
// logs the stack. Sync runs in the background, where a panic ends Gofer for
// everyone, and a message that sets one off is fetched again after a restart.
func recoverSyncPanic(what string, err *error) {
	if recovered := recover(); recovered != nil {
		log.Printf("sync %s panicked: %v\n%s", what, recovered, debug.Stack())
		*err = errSyncPanicked
	}
}
