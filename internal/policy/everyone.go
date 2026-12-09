package policy

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sort"
)

// Everyone works out every setting's value for each person policies
// reach: webmail users who can sign in or accept an invitation and aren't
// being deleted. It reads the policies, assignments and group memberships
// once, so a change's impact can be worked out by comparing two calls,
// before and after it, in the change's transaction.
func Everyone(ctx context.Context, q Querier) (map[string]*Effective, error) {
	in, err := load(ctx, q, "")
	if err != nil {
		return nil, err
	}
	people := map[string]map[string]applied{}
	rows, err := q.QueryContext(ctx, `
		SELECT id FROM users
		WHERE user_type = 'webmail' AND deletion_pending = 0 AND status IN ('active', 'pending')`)
	if err != nil {
		return nil, fmt.Errorf("list the people policies reach: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read a person policies reach: %w", err)
		}
		people[id] = map[string]applied{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// As load reads them for one person: a direct assignment first, then
	// their groups by name.
	rows, err = q.QueryContext(ctx, `
		SELECT a.target_id, a.policy_id, a.target_kind, '', '', ''
		FROM policy_assignments a WHERE a.target_kind = 'user'
		UNION ALL
		SELECT m.user_id, a.policy_id, a.target_kind, g.id, g.name, g.name_normalized
		FROM policy_assignments a
		JOIN directory_groups g ON a.target_kind = 'group' AND g.id = a.target_id
		JOIN directory_group_members m ON m.group_id = g.id
		ORDER BY 1, 2, 3 DESC, 6, 4`)
	if err != nil {
		return nil, fmt.Errorf("load everyone's policy assignments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var userID, policyID, kind, groupID, groupName, sortName string
		if err := rows.Scan(&userID, &policyID, &kind, &groupID, &groupName, &sortName); err != nil {
			return nil, fmt.Errorf("read a policy assignment: %w", err)
		}
		applies, reached := people[userID]
		if !reached {
			continue
		}
		if _, seen := applies[policyID]; seen {
			continue
		}
		applies[policyID] = applied{direct: TargetKind(kind) == TargetUser, groupID: groupID, groupName: groupName}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	everyone := make(map[string]*Effective, len(people))
	for userID, applies := range people {
		one := in
		one.userID, one.applies = userID, applies
		everyone[userID] = resolve(one)
	}
	return everyone, nil
}

// Change is one person's value of a setting before and after a change,
// when the value or whether it's locked differs.
type Change struct {
	UserID string
	Before Resolved
	After  Resolved
}

// Impact is what a change does to people's settings: by setting key,
// whose value or lock it changes, and everything Before and After it for
// those people.
type Impact struct {
	Changes map[string][]Change
	Before  map[string]*Effective
	After   map[string]*Effective
}

// People are the IDs of everyone the impact changes a setting of, sorted.
func (impact Impact) People() []string {
	ids := make([]string, 0, len(impact.After))
	for id := range impact.After {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Compare compares two Everyone results: who has a different value, or
// the same value newly locked or unlocked. Where a value came from doesn't
// count, nor whole-server settings, which reach nobody in particular.
// Someone in only one of the two isn't compared. Each setting's changes
// are in user ID order.
func Compare(before, after map[string]*Effective) Impact {
	impact := Impact{Changes: map[string][]Change{}, Before: map[string]*Effective{}, After: map[string]*Effective{}}
	ids := make([]string, 0, len(after))
	for id := range after {
		if _, ok := before[id]; ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, setting := range Settings() {
		if setting.InstanceOnly {
			continue
		}
		for _, id := range ids {
			was, now := before[id].Get(setting), after[id].Get(setting)
			if was.Locked == now.Locked && reflect.DeepEqual(was.Value, now.Value) {
				continue
			}
			impact.Changes[setting.Key] = append(impact.Changes[setting.Key], Change{UserID: id, Before: was, After: now})
			impact.Before[id], impact.After[id] = before[id], after[id]
		}
	}
	return impact
}

// Without leaves keys out of the impact, and the people only they
// changed.
func (impact Impact) Without(keys ...string) Impact {
	kept := Impact{Changes: map[string][]Change{}, Before: map[string]*Effective{}, After: map[string]*Effective{}}
	for key, changes := range impact.Changes {
		if slices.Contains(keys, key) {
			continue
		}
		kept.Changes[key] = changes
		for _, change := range changes {
			kept.Before[change.UserID], kept.After[change.UserID] = impact.Before[change.UserID], impact.After[change.UserID]
		}
	}
	return kept
}
