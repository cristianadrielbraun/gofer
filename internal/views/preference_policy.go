package views

import (
	"context"
	"sync"

	"github.com/a-h/templ"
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

// preferenceControlAttributes are a preference control's attributes, which
// point to the note saying why it can't be changed while it's locked.
func preferenceControlAttributes(ctx context.Context, key, noteID string, attributes templ.Attributes) templ.Attributes {
	if PreferenceLocked(ctx, key) {
		attributes["aria-describedby"] = noteID
	}
	return attributes
}
