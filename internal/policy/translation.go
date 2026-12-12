package policy

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// TranslationProvidersForUser are the translation services the person with
// userID may use, from the policies in db, the central database. With no
// userID they're the Default policy's. None means translating isn't
// allowed.
func TranslationProvidersForUser(ctx context.Context, db *storage.DB, userID string) ([]string, error) {
	cache := mailCache(db)
	var effective *Effective
	var err error
	if userID = strings.TrimSpace(userID); userID == "" {
		effective, err = cache.ForInstance(ctx)
	} else {
		effective, err = cache.ForUser(ctx, userID)
	}
	if err != nil {
		return nil, fmt.Errorf("work out which translation services someone may use: %w", err)
	}
	return slices.Clone(effective.Strings(TranslationProviders)), nil
}
