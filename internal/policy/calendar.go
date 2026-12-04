package policy

import (
	"context"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// CalendarSubscriptionsForUser reports whether the person with userID may
// subscribe to calendars, from the policies in db, the central database.
// With no userID it's the Default policy's answer.
func CalendarSubscriptionsForUser(ctx context.Context, db *storage.DB, userID string) (bool, error) {
	cache := mailCache(db)
	var effective *Effective
	var err error
	if userID = strings.TrimSpace(userID); userID == "" {
		effective, err = cache.ForInstance(ctx)
	} else {
		effective, err = cache.ForUser(ctx, userID)
	}
	if err != nil {
		return false, fmt.Errorf("work out whether someone may subscribe to calendars: %w", err)
	}
	return effective.Bool(CalendarSubscriptions), nil
}
