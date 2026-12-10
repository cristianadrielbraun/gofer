package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"testing"
)

// Everyone resolves each person exactly as ForUser does, in one pass, and
// leaves out administrators and people being deleted.
func TestEveryoneIsWhatEachPersonResolvesTo(t *testing.T) {
	db := newStore(t)
	ctx := t.Context()
	for _, statement := range []string{
		`INSERT INTO users (id, username, username_normalized, created_at, updated_at) VALUES ('u-pavel', 'pavel', 'pavel', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO users (id, username, username_normalized, status, created_at, updated_at) VALUES ('u-noor', 'noor', 'noor', 'pending', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('g-alpha', 'Alpha team', 'alpha team', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'u-ines', CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-alpha', 'u-ines', CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'u-noor', CURRENT_TIMESTAMP)`,
		`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'u-leaving', CURRENT_TIMESTAMP)`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	create(t, db, "p-field", "Field rules")
	create(t, db, "p-ines", "Ines only")
	if _, err := inTx(t, db, func(ctx context.Context, tx *sql.Tx) (any, error) {
		// Both of Ines's groups have Field rules: Alpha team names it.
		if _, err := Assign(ctx, tx, "p-field", []Target{{TargetGroup, "g-field"}, {TargetGroup, "g-alpha"}}, "u-admin", monday); err != nil {
			return nil, err
		}
		if _, err := Assign(ctx, tx, "p-ines", []Target{{TargetUser, "u-ines"}}, "u-admin", monday); err != nil {
			return nil, err
		}
		if _, err := SetValues(ctx, tx, "p-field", 1, []ValueChange{
			{Key: OwnProxies.Key, JSON: json.RawMessage(`true`)},
			{Key: GroupConversations.Key, JSON: json.RawMessage(`false`), Locked: true},
		}, "u-admin", monday); err != nil {
			return nil, err
		}
		_, err := SetValues(ctx, tx, "p-ines", 1, []ValueChange{{Key: MailExport.Key, JSON: json.RawMessage(`false`)}}, "u-admin", monday)
		return nil, err
	}); err != nil {
		t.Fatal(err)
	}

	everyone, err := Everyone(ctx, db.Read())
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for id := range everyone {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	if want := []string{"u-ines", "u-noor", "u-pavel"}; !slices.Equal(ids, want) {
		t.Fatalf("Everyone reached %v, want %v", ids, want)
	}
	for _, id := range ids {
		one, err := ForUser(ctx, db.Read(), id)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := everyone[id].describe(), one.describe(); got != want {
			t.Fatalf("%s from Everyone:\n%s\nfrom ForUser:\n%s", id, got, want)
		}
	}
	if got := everyone["u-ines"].Get(OwnProxies); got.Source.GroupName != "Alpha team" {
		t.Fatalf("Ines's own proxies came through %q, want Alpha team", got.Source.GroupName)
	}
}

// Compare names who has a different value, or a lock added or taken
// away, and leaves out where a value comes from.
func TestChangesAreWhoseValueOrLockDiffers(t *testing.T) {
	db := newStore(t)
	ctx := t.Context()
	if _, err := db.Write().Exec(`INSERT INTO users (id, username, username_normalized, created_at, updated_at) VALUES ('u-pavel', 'pavel', 'pavel', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().Exec(`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'u-ines', CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	create(t, db, "p-field", "Field rules")
	before, err := Everyone(ctx, db.Read())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inTx(t, db, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if _, err := Assign(ctx, tx, "p-field", []Target{{TargetGroup, "g-field"}}, "u-admin", monday); err != nil {
			return nil, err
		}
		// The built-in value again, from a policy, changes nothing; the
		// same value locked does.
		_, err := SetValues(ctx, tx, "p-field", 1, []ValueChange{
			{Key: MailExport.Key, JSON: json.RawMessage(`true`)},
			{Key: GroupConversations.Key, JSON: json.RawMessage(`true`), Locked: true},
			{Key: MailMaxAccounts.Key, JSON: json.RawMessage(`2`)},
		}, "u-admin", monday)
		return nil, err
	}); err != nil {
		t.Fatal(err)
	}
	after, err := Everyone(ctx, db.Read())
	if err != nil {
		t.Fatal(err)
	}
	changes := Compare(before, after).Changes
	var keys []string
	for key, people := range changes {
		keys = append(keys, key)
		if len(people) != 1 || people[0].UserID != "u-ines" {
			t.Fatalf("%s changed for %+v, want only Ines", key, people)
		}
	}
	slices.Sort(keys)
	if want := []string{MailMaxAccounts.Key, GroupConversations.Key}; !slices.Equal(keys, want) {
		t.Fatalf("changed settings = %v, want %v", keys, want)
	}
	if got := changes[MailMaxAccounts.Key][0]; got.Before.Value != 0 || got.After.Value != 2 {
		t.Fatalf("Ines's account limit went %v -> %v", got.Before.Value, got.After.Value)
	}
}
