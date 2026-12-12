package mail

import (
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// An account is checked no more often than its owner's policies allow,
// whatever shorter interval they chose, and others' choices are kept.
func TestUserMailIsCheckedNoMoreOftenThanTheMinimum(t *testing.T) {
	f := newUserOutlookFixture(t)
	for _, owner := range []string{"alice", "bob"} {
		f.local(t, owner, func(db *storage.DB) error { return db.SetSetting(t.Context(), owner, "sync_interval_minutes", "2") })
	}
	interval := func(owner string) time.Duration {
		t.Helper()
		scope, err := f.worker.snapshotAccount(t.Context(), owner, f.ids[owner], false)
		if err != nil {
			t.Fatal(err)
		}
		return scope.pollInterval
	}
	if got := interval("alice"); got != 2*time.Minute {
		t.Fatalf("with no minimum = %v", got)
	}
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT OR IGNORE INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES (?, 'Default', 'default', 1, NULL, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, []any{policy.DefaultID}},
		{`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-slow', 'Slow', 'slow', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('p-slow', ?, '15', CURRENT_TIMESTAMP)`, []any{policy.MinSyncInterval.Key}},
		{`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('p-slow', 'user', 'alice', CURRENT_TIMESTAMP)`, nil},
		{`INSERT INTO admin_revisions (name, revision) VALUES (?, 1) ON CONFLICT(name) DO UPDATE SET revision = revision + 1`, []any{directory.RevisionPolicy}},
	} {
		if _, err := f.system.Write().Exec(statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	if got := interval("alice"); got != 15*time.Minute {
		t.Fatalf("2 minutes with a 15-minute minimum = %v", got)
	}
	if got := interval("bob"); got != 2*time.Minute {
		t.Fatalf("someone else's 2 minutes = %v", got)
	}
}
