package policy

import (
	"context"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// MinSyncIntervalForUser is, in minutes, the shortest time between checks
// of their accounts the policies in db, the central database, let the
// person with userID choose, with 0 for no minimum. With no userID it's
// the Default policy's.
func MinSyncIntervalForUser(ctx context.Context, db *storage.DB, userID string) (int, error) {
	cache := mailCache(db)
	var effective *Effective
	var err error
	if userID = strings.TrimSpace(userID); userID == "" {
		effective, err = cache.ForInstance(ctx)
	} else {
		effective, err = cache.ForUser(ctx, userID)
	}
	if err != nil {
		return 0, fmt.Errorf("work out how often someone may sync: %w", err)
	}
	return effective.Int(MinSyncInterval), nil
}

// SyncIntervalForUser is how many minutes apart the person with userID's
// accounts are checked when they chose chosen: at least their policies'
// minimum. If the policies can't be read, it's chosen, with the error.
func SyncIntervalForUser(ctx context.Context, db *storage.DB, userID string, chosen int) (int, error) {
	minimum, err := MinSyncIntervalForUser(ctx, db, userID)
	if err != nil {
		return chosen, err
	}
	return max(chosen, minimum), nil
}
