package storage

import (
	"context"
	"path/filepath"
	"testing"
)

// A policy's default reaches people who haven't chosen for themselves,
// including those whose settings were saved before choices were listed and
// still hold Gofer's built-in value; a choice of their own wins over it, and
// a locked value wins over everything.
func TestPreferencePoliciesMeetPeoplesOwnChoices(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	for _, user := range []string{"alex", "sam", "robin"} {
		if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized) VALUES (?, ?, ?)`, user, user, user); err != nil {
			t.Fatal(err)
		}
	}
	// Alex's settings were saved before choices were listed: the built-in
	// "true" is there without being chosen.
	if err := db.SetSetting(ctx, "alex", "ui_settings", `{"group_conversations":"true","theme":"dark"}`); err != nil {
		t.Fatal(err)
	}
	// Sam chose grouping, keeping the built-in value.
	if err := db.MergeUISettings(ctx, "sam", map[string]string{"group_conversations": "true"}); err != nil {
		t.Fatal(err)
	}
	// Robin changed something else only.
	if err := db.MergeUISettings(ctx, "robin", map[string]string{"compose_format": "plain"}); err != nil {
		t.Fatal(err)
	}
	read := func(user string, set PreferencePolicy) string {
		t.Helper()
		return db.GetUISettings(ContextWithPreferencePolicy(ctx, func() PreferencePolicy { return set }), user)["group_conversations"]
	}
	byDefault := PreferencePolicy{Defaults: map[string]string{"group_conversations": "false"}}
	for user, want := range map[string]string{"alex": "false", "sam": "true", "robin": "false"} {
		if got := read(user, byDefault); got != want {
			t.Errorf("%s with a default of not grouped = %q, want %q", user, got, want)
		}
	}
	locked := PreferencePolicy{Locked: map[string]string{"group_conversations": "false"}}
	for _, user := range []string{"alex", "sam", "robin"} {
		if got := read(user, locked); got != "false" {
			t.Errorf("%s with not grouped locked = %q", user, got)
		}
	}
	if got := db.GetUISettings(ctx, "alex")["group_conversations"]; got != "true" {
		t.Errorf("with no policy = %q", got)
	}
}
