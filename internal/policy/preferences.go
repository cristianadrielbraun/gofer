package policy

import (
	"context"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// PreferencesForUser is what the policies in db, the central database, set
// for the preferences of the person with userID: the defaults their own
// choices win over, and the values they can't change. A preference no
// policy sets is in neither.
func PreferencesForUser(ctx context.Context, db *storage.DB, userID string) (storage.PreferencePolicy, error) {
	set := storage.PreferencePolicy{Defaults: map[string]string{}, Locked: map[string]string{}}
	effective, err := mailCache(db).ForUser(ctx, strings.TrimSpace(userID))
	if err != nil {
		return set, fmt.Errorf("work out someone's preference defaults: %w", err)
	}
	for _, setting := range Settings() {
		if setting.Preference == "" {
			continue
		}
		resolved := effective.Get(setting)
		if resolved.Source.Kind == SourceBuiltin {
			continue
		}
		value := fmt.Sprint(resolved.Value)
		if resolved.Locked {
			set.Locked[setting.Preference] = value
		} else {
			set.Defaults[setting.Preference] = value
		}
	}
	return set, nil
}
