package views

import (
	"context"
	"sync"

	"github.com/a-h/templ"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

type lockedPreferencesKey struct{}

// ContextWithLockedPreferences records how to find the preferences the
// signed-in person's policies lock, by their settings key. locked is asked
// at most once, and only when a page shows one of them.
func ContextWithLockedPreferences(ctx context.Context, locked func() map[string]string) context.Context {
	return context.WithValue(ctx, lockedPreferencesKey{}, sync.OnceValue(locked))
}

// PreferenceLocked reports whether the signed-in person's policies lock
// the preference with this settings key, so they can't change it.
func PreferenceLocked(ctx context.Context, key string) bool {
	locked, ok := ctx.Value(lockedPreferencesKey{}).(func() map[string]string)
	if !ok {
		return false
	}
	_, isLocked := locked()[key]
	return isLocked
}

// preferenceNoteID is noteID while the preference with settings key key is
// locked, for a control to point to the note saying why, and "" otherwise.
func preferenceNoteID(ctx context.Context, key, noteID string) string {
	if PreferenceLocked(ctx, key) {
		return noteID
	}
	return ""
}

// preferenceControlAttributes are a preference control's attributes, which
// point to the note saying why it can't be changed while it's locked.
func preferenceControlAttributes(ctx context.Context, key, noteID string, attributes templ.Attributes) templ.Attributes {
	if PreferenceLocked(ctx, key) {
		attributes["aria-describedby"] = noteID
	}
	return attributes
}

// RegionalChoiceLabel is how Settings > Regional names value of the
// regional preference with settings key key, such as a language's own name
// or a date written in a format.
func RegionalChoiceLabel(ctx context.Context, key, value string) string {
	switch key {
	case i18n.SettingKey:
		return languageSettingLabel(ctx, value)
	case i18n.DateFormatSettingKey:
		return dateFormatLabel(ctx, value)
	case i18n.TimeFormatSettingKey:
		return timeFormatLabel(ctx, value)
	case i18n.WeekStartSettingKey:
		return weekStartLabel(ctx, i18n.ParseWeekStart(value))
	}
	return value
}
