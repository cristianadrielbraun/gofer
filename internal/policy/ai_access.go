package policy

import (
	"context"
	"fmt"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// AIAccessForUser reports whether the person with userID may connect AI
// apps to their mail, from the policies in db, the central database.
func AIAccessForUser(ctx context.Context, db *storage.DB, userID string) (bool, error) {
	effective, err := mailCache(db).ForUser(ctx, userID)
	if err != nil {
		return false, fmt.Errorf("work out whether someone may use AI access: %w", err)
	}
	return effective.Bool(AIAccess), nil
}
