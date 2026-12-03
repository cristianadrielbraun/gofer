package handler

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// lockedPreferencesKept reports whether updates leave alone the
// preferences the person's policies lock. A locked preference sent with
// its locked value changes nothing, so it's taken out of updates instead.
func lockedPreferencesKept(ctx context.Context, updates map[string]string) bool {
	set, ok := storage.PreferencePolicyFrom(ctx)
	if !ok {
		return true
	}
	for key, locked := range set.Locked {
		value, sent := updates[key]
		if !sent {
			continue
		}
		if value != locked {
			return false
		}
		delete(updates, key)
	}
	return true
}
