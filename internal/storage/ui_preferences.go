package storage

import (
	"context"
	"maps"
	"slices"
	"strings"
)

// PreferencePolicy is what someone's policies set for their preferences,
// by the key of each in their settings: Defaults apply until they choose
// for themselves, and Locked always apply.
type PreferencePolicy struct {
	Defaults map[string]string
	Locked   map[string]string
}

type preferencePolicyKey struct{}

// ContextWithPreferencePolicy records how to find what the signed-in
// person's policies set for their preferences. GetUISettings applies it;
// get is asked at most once per context it's called with.
func ContextWithPreferencePolicy(ctx context.Context, get func() PreferencePolicy) context.Context {
	return context.WithValue(ctx, preferencePolicyKey{}, get)
}

// PreferencePolicyFrom is what ctx records the signed-in person's policies
// set for their preferences, if anything.
func PreferencePolicyFrom(ctx context.Context) (PreferencePolicy, bool) {
	get, ok := ctx.Value(preferencePolicyKey{}).(func() PreferencePolicy)
	if !ok {
		return PreferencePolicy{}, false
	}
	return get(), true
}

// PolicyPreferenceKeys are the preferences policies can set a default for
// or lock, by their key in people's settings.
var PolicyPreferenceKeys = []string{"group_conversations"}

// chosenPreferencesKey lists, in someone's stored settings, the
// preferences they chose for themselves, comma separated.
const chosenPreferencesKey = "chosen_preferences"

// PreferenceChosen reports whether stored, someone's settings as saved,
// holds their own choice for key. Settings saved before choices were
// listed held Gofer's built-in values for preferences nobody touched, so
// there a value other than the built-in one counts as chosen.
func PreferenceChosen(stored map[string]string, key string) bool {
	if slices.Contains(strings.Split(stored[chosenPreferencesKey], ","), key) {
		return true
	}
	value := stored[key]
	return value != "" && value != defaultUISettings()[key]
}

// ApplyPreferencePolicy sets, in settings, the preferences policy sets:
// each default where stored holds no choice of the person's own, and each
// locked value whatever they chose.
func ApplyPreferencePolicy(settings, stored map[string]string, policy PreferencePolicy) {
	for key, value := range policy.Defaults {
		if !PreferenceChosen(stored, key) {
			settings[key] = value
		}
	}
	for key, value := range policy.Locked {
		settings[key] = value
	}
}

// keepPreferenceChanges takes out of updates the preferences policies can
// set that it doesn't change: Settings pages send every setting with each
// save, so a preference sent with the value the person already sees isn't
// a choice of theirs, and a locked one can't change. current is their
// settings with built-in values, stored as saved; ctx may record what
// their policies set.
func keepPreferenceChanges(ctx context.Context, updates, current, stored map[string]string) {
	seen := maps.Clone(current)
	policy, _ := PreferencePolicyFrom(ctx)
	ApplyPreferencePolicy(seen, stored, policy)
	for _, key := range PolicyPreferenceKeys {
		value, sent := updates[key]
		if !sent {
			continue
		}
		if _, locked := policy.Locked[key]; locked || value == seen[key] {
			delete(updates, key)
		}
	}
}

// withChosenPreferences adds the preferences in updates that policies can
// set to the ones current lists as chosen.
func withChosenPreferences(current, updates map[string]string) {
	chosen := strings.Split(current[chosenPreferencesKey], ",")
	for key := range updates {
		if slices.Contains(PolicyPreferenceKeys, key) && !slices.Contains(chosen, key) {
			chosen = append(chosen, key)
		}
	}
	chosen = slices.DeleteFunc(chosen, func(key string) bool { return key == "" })
	slices.Sort(chosen)
	current[chosenPreferencesKey] = strings.Join(chosen, ",")
}
