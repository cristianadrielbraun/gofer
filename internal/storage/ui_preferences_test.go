package storage

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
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
	// Sam turned grouping off and on again: the built-in value, chosen.
	for _, value := range []string{"false", "true"} {
		if err := db.MergeUISettings(ctx, "sam", map[string]string{"group_conversations": value}); err != nil {
			t.Fatal(err)
		}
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

// Settings pages send every setting with each save, so a preference sent
// with the value the person already sees isn't recorded as their choice,
// and a locked one isn't changed.
func TestSavingEverySettingKeepsPreferencesUnchosen(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized) VALUES ('alex', 'alex', 'alex')`); err != nil {
		t.Fatal(err)
	}
	with := func(set PreferencePolicy) context.Context {
		return ContextWithPreferencePolicy(context.Background(), func() PreferencePolicy { return set })
	}
	notGrouped := with(PreferencePolicy{Defaults: map[string]string{"group_conversations": "false"}})
	everything := db.GetUISettings(notGrouped, "alex")
	everything["compose_format"] = "plain"
	if err := db.MergeUISettings(notGrouped, "alex", everything); err != nil {
		t.Fatal(err)
	}
	grouped := with(PreferencePolicy{Defaults: map[string]string{"group_conversations": "true"}})
	if got := db.GetUISettings(grouped, "alex"); got["group_conversations"] != "true" || got["compose_format"] != "plain" {
		t.Fatalf("after saving every setting, a new default = %q, compose format %q", got["group_conversations"], got["compose_format"])
	}
	locked := with(PreferencePolicy{Locked: map[string]string{"group_conversations": "false"}})
	if err := db.MergeUISettings(locked, "alex", map[string]string{"group_conversations": "true", "compose_format": "html"}); err != nil {
		t.Fatal(err)
	}
	got := db.GetUISettings(grouped, "alex")
	if got["group_conversations"] != "true" || got["compose_format"] != "html" {
		t.Fatalf("saving over a lock = %q, compose format %q", got["group_conversations"], got["compose_format"])
	}
	if PreferenceChosen(db.rawUISettings(context.Background(), "alex"), "group_conversations") {
		t.Fatal("saving over a lock recorded a choice")
	}
	// Pages learn which preferences are locked, and saving that back
	// doesn't store it.
	two := with(PreferencePolicy{Locked: map[string]string{"theme_style": "minimal", "theme": "light"}})
	shown := db.GetUISettings(two, "alex")
	if shown[LockedPreferencesKey] != "theme,theme_style" || shown["theme"] != "light" || shown["theme_style"] != "minimal" {
		t.Fatalf("with two locks = %v", shown)
	}
	if err := db.MergeUISettings(two, "alex", shown); err != nil {
		t.Fatal(err)
	}
	if raw := db.rawUISettings(context.Background(), "alex"); raw[LockedPreferencesKey] != "" || raw["theme"] != "dark" || raw["theme_style"] != "classic" {
		t.Fatalf("saved = %v", raw)
	}
	if _, listed := db.GetUISettings(context.Background(), "alex")[LockedPreferencesKey]; listed {
		t.Fatal("without locks, locked preferences are listed")
	}
}

// A regional preference left out of people's settings is Gofer's own
// value, and so is one saved as Automatic or Monday: neither is a choice a
// policy's default would lose to.
func TestRegionalBuiltinsAreNotChoices(t *testing.T) {
	for _, stored := range []map[string]string{
		{},
		{"language": "auto", "date_format": "auto", "time_format": "auto", "week_start": "monday"},
	} {
		for _, key := range []string{"language", "date_format", "time_format", "week_start"} {
			if PreferenceChosen(stored, key) {
				t.Errorf("%s in %v counts as chosen", key, stored)
			}
		}
	}
	if !PreferenceChosen(map[string]string{"week_start": "sunday"}, "week_start") {
		t.Error("Sunday doesn't count as chosen")
	}
	updates := map[string]string{"language": "auto", "week_start": "monday", "date_format": "dd/mm/yyyy"}
	keepPreferenceChanges(context.Background(), updates, map[string]string{}, map[string]string{})
	if len(updates) != 1 || updates["date_format"] != "dd/mm/yyyy" {
		t.Fatalf("kept = %v", updates)
	}
}

// UI settings that were larger than the limit before there was one can be
// made smaller, but not larger.
func TestMergeUISettingsOverTheLimit(t *testing.T) {
	db, err := New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized) VALUES ('alex', 'alex', 'alex')`); err != nil {
		t.Fatal(err)
	}
	if err := db.SetUISettings(ctx, "alex", map[string]string{"theme": "light", "note": strings.Repeat("x", 2*MaxUISettingsBytes)}); err != nil {
		t.Fatal(err)
	}
	if err := db.MergeUISettings(ctx, "alex", map[string]string{"theme": "dark", "other": "more"}); !errors.Is(err, ErrUISettingsTooLarge) {
		t.Fatalf("a larger change = %v, want ErrUISettingsTooLarge", err)
	}
	if got := db.GetUISettings(ctx, "alex")["theme"]; got != "light" {
		t.Fatalf("the refused change set the theme to %q", got)
	}
	if err := db.MergeUISettings(ctx, "alex", map[string]string{"theme": "dark", "note": strings.Repeat("x", MaxUISettingsBytes)}); err != nil {
		t.Fatalf("a smaller change = %v", err)
	}
	if got := db.GetUISettings(ctx, "alex")["theme"]; got != "dark" {
		t.Fatalf("theme = %q after a smaller change", got)
	}
}
