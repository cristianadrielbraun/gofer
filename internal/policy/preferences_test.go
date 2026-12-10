package policy

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Every preference a policy can set is one the settings store keeps
// people's choices of.
func TestPreferencesAreOnesPeoplesChoicesAreKeptFor(t *testing.T) {
	for _, setting := range Settings() {
		if strings.HasPrefix(setting.Key, "test.") {
			continue
		}
		if setting.Preference != "" && !slices.Contains(storage.PolicyPreferenceKeys, setting.Preference) {
			t.Errorf("%s sets %s, which people's choices aren't kept for", setting.Key, setting.Preference)
		}
		if (setting.Preference != "") != (setting.Kind == KindPreference) {
			t.Errorf("%s: a preference names the setting it sets, and only a preference", setting.Key)
		}
	}
}

// A policy's preference value is a default unless it's locked, and one no
// policy sets is neither.
func TestPreferencesForUserAreDefaultsOrLocked(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Write().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users (id, username, username_normalized) VALUES ('alex', 'alex', 'alex')`)
	exec(`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, DefaultID)
	set, err := PreferencesForUser(ctx, db, "alex")
	if err != nil || len(set.Defaults) != 0 || len(set.Locked) != 0 {
		t.Fatalf("with nothing set = %+v, %v", set, err)
	}
	exec(`INSERT INTO policy_values (policy_id, setting_key, value_json, locked, updated_at) VALUES (?, ?, 'false', 0, CURRENT_TIMESTAMP)`, DefaultID, GroupConversations.Key)
	exec(`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, directory.RevisionPolicy)
	if set, err = PreferencesForUser(ctx, db, "alex"); err != nil || set.Defaults["group_conversations"] != "false" || len(set.Locked) != 0 {
		t.Fatalf("a default = %+v, %v", set, err)
	}
	exec(`UPDATE policy_values SET locked = 1 WHERE setting_key = ?`, GroupConversations.Key)
	exec(`UPDATE admin_revisions SET revision = revision + 1 WHERE name = ?`, directory.RevisionPolicy)
	if set, err = PreferencesForUser(ctx, db, "alex"); err != nil || set.Locked["group_conversations"] != "false" || len(set.Defaults) != 0 {
		t.Fatalf("locked = %+v, %v", set, err)
	}
}
