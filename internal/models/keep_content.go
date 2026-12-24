package models

import (
	"strconv"
	"strings"
	"time"
)

// KeepContent is how much of an account's mail Gofer downloads ahead of time
// and keeps on its own disk: the bodies, the original message and its
// attachments. The mail stays in its folders and still follows the server.
type KeepContent string

const (
	// KeepContentWhenOpened downloads a message only when it is opened or
	// about to be, and keeps it as KeepOpened says. It is the default.
	KeepContentWhenOpened KeepContent = ""
	// KeepContentAll keeps every message of the account.
	KeepContentAll KeepContent = "all"
)

// KeepContentDayChoices are the windows "Keep the last N days" offers.
var KeepContentDayChoices = []int{30, 90, 365}

const keepContentDaysPrefix = "days:"

// KeepContentDays keeps the mail of the last days days. Only the
// KeepContentDayChoices are valid.
func KeepContentDays(days int) KeepContent {
	return KeepContent(keepContentDaysPrefix + strconv.Itoa(days))
}

// ParseKeepContent reads a stored or submitted level. Anything but the known
// levels is not valid, so a hand-edited value never keeps more than offered.
func ParseKeepContent(value string) (KeepContent, bool) {
	level := KeepContent(strings.TrimSpace(value))
	switch level {
	case KeepContentWhenOpened, KeepContentAll:
		return level, true
	}
	if level.Days() > 0 {
		return level, true
	}
	return KeepContentWhenOpened, false
}

// Days is the window of a "last N days" level, or 0 for the other levels.
func (k KeepContent) Days() int {
	value, ok := strings.CutPrefix(string(k), keepContentDaysPrefix)
	if !ok {
		return 0
	}
	days, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	for _, choice := range KeepContentDayChoices {
		if days == choice {
			return days
		}
	}
	return 0
}

// KeepsAhead reports whether the level downloads mail before it is opened.
func (k KeepContent) KeepsAhead() bool {
	return k == KeepContentAll || k.Days() > 0
}

// Since is the oldest mail the level keeps at now: the zero time for all
// mail. It is only meaningful when KeepsAhead.
func (k KeepContent) Since(now time.Time) time.Time {
	if days := k.Days(); days > 0 {
		return now.AddDate(0, 0, -days)
	}
	return time.Time{}
}

// Rank orders the levels from keeping least to keeping most, so a limit can
// be compared with a choice.
func (k KeepContent) Rank() int {
	if k == KeepContentAll {
		return len(KeepContentDayChoices) + 1
	}
	days := k.Days()
	for i, choice := range KeepContentDayChoices {
		if days == choice {
			return i + 1
		}
	}
	return 0
}

// KeepOpened is how long an account's mail stays on disk after it was last
// opened, unless its KeepContent level keeps it anyway.
type KeepOpened string

// KeepOpenedAlways never removes mail that was opened. It is the default.
const KeepOpenedAlways KeepOpened = ""

// KeepOpenedDays removes mail days days after it was last opened. Only the
// KeepContentDayChoices are valid.
func KeepOpenedDays(days int) KeepOpened {
	return KeepOpened(KeepContentDays(days))
}

// ParseKeepOpened reads a stored or submitted choice. Anything but the known
// choices is not valid and never removes anything.
func ParseKeepOpened(value string) (KeepOpened, bool) {
	choice := KeepOpened(strings.TrimSpace(value))
	if choice == KeepOpenedAlways || choice.Days() > 0 {
		return choice, true
	}
	return KeepOpenedAlways, false
}

// Days is after how many days without opening it mail is removed, or 0 when
// it always stays.
func (k KeepOpened) Days() int { return KeepContent(k).Days() }

// Before is the time at now before which mail must have been last opened to
// be removed. It is only meaningful when Days isn't 0.
func (k KeepOpened) Before(now time.Time) time.Time {
	return now.AddDate(0, 0, -k.Days())
}

// FolderKeepContent is a folder's own choice about keeping its mail.
type FolderKeepContent string

const (
	// FolderKeepContentAccount follows the account's level, except in Spam
	// and Trash, which keep nothing ahead of time.
	FolderKeepContentAccount FolderKeepContent = ""
	// FolderKeepContentOn follows the account's level, Spam and Trash too.
	FolderKeepContentOn FolderKeepContent = "on"
	// FolderKeepContentOff keeps nothing ahead of time.
	FolderKeepContentOff FolderKeepContent = "off"
)

// ParseFolderKeepContent reads a stored or submitted folder choice.
func ParseFolderKeepContent(value string) (FolderKeepContent, bool) {
	choice := FolderKeepContent(strings.TrimSpace(value))
	switch choice {
	case FolderKeepContentAccount, FolderKeepContentOn, FolderKeepContentOff:
		return choice, true
	}
	return FolderKeepContentAccount, false
}

// FolderKeepsContent reports whether a folder with role, sharedRole (its
// role in a shared mailbox, "" for the account's own) and choice keeps its
// mail ahead of time when its account does. Without a choice of its own, a
// folder keeps its mail unless it is Spam, which some servers call junk, or
// Trash.
func FolderKeepsContent(role, sharedRole string, choice FolderKeepContent) bool {
	switch choice {
	case FolderKeepContentOn:
		return true
	case FolderKeepContentOff:
		return false
	}
	return !keepContentSkipsRole(role) && !keepContentSkipsRole(sharedRole)
}

func keepContentSkipsRole(role string) bool {
	return role == "spam" || role == "junk" || role == "trash"
}

// FolderKept is how much of a folder's mail its account's level keeps:
// Wanted messages, Kept of them on disk, their sizes as the server reported
// them, and the folder's own Choice.
type FolderKept struct {
	Choice                 FolderKeepContent
	Kept, Wanted           int
	KeptBytes, WantedBytes int64
}
