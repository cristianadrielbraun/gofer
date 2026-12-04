package policy

import (
	"context"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// WebPushForUser reports whether the person with userID may get Web Push
// notifications, from the policies in db, the central database. With no
// userID it's the Default policy's answer.
func WebPushForUser(ctx context.Context, db *storage.DB, userID string) (bool, error) {
	cache := mailCache(db)
	var effective *Effective
	var err error
	if userID = strings.TrimSpace(userID); userID == "" {
		effective, err = cache.ForInstance(ctx)
	} else {
		effective, err = cache.ForUser(ctx, userID)
	}
	if err != nil {
		return false, fmt.Errorf("work out whether someone may get Web Push notifications: %w", err)
	}
	return effective.Bool(WebPush), nil
}
