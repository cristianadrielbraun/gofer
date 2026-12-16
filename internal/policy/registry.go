package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
)

// Kind is what a setting is about, which decides who may change it and how
// the console groups it.
type Kind string

const (
	KindSecurity   Kind = "security"
	KindCapability Kind = "capability"
	KindLimit      Kind = "limit"
	KindPrivacy    Kind = "privacy"
	// KindPreference is a default people can change for themselves, unless
	// a policy locks it.
	KindPreference Kind = "preference"
)

// Category is the tab of the policy editor a setting is on.
type Category string

const (
	CategorySecurity Category = "security"
	CategoryAccounts Category = "accounts"
	// CategoryComposeDisplay is for what people see in Settings under
	// Compose and display, such as translating messages.
	CategoryComposeDisplay Category = "compose_display"
	// CategoryAdvanced is for what people see in Settings under Advanced,
	// such as notifications.
	CategoryAdvanced Category = "advanced"
	// CategoryAppearance is for what people see in Settings under
	// Appearance, such as the color mode.
	CategoryAppearance Category = "appearance"
	// CategoryRegional is for what people see in Settings under Regional,
	// such as their language.
	CategoryRegional Category = "regional"
	// CategorySync is for what people see in Settings under Sync and
	// unified folders & tags, such as how often accounts are checked.
	CategorySync        Category = "sync"
	CategoryData        Category = "data"
	CategoryPreferences Category = "preferences"
	CategoryActivity    Category = "activity"
	// CategoryBranding is for what people see before they sign in and
	// where they find help: the server's name, a sign-in message and a
	// support link.
	CategoryBranding Category = "branding"
)

// Spec describes a setting, whatever its type.
type Spec struct {
	// Key names it in storage, the API and the audit log, such as
	// "mail.own_proxies". It never changes once released.
	Key      string
	Category Category
	Kind     Kind
	// InstanceOnly settings only make sense for the whole server: only the
	// Default policy sets them.
	InstanceOnly bool
	// Companion settings are part of another setting's value, changed with
	// it, and not counted or named on their own.
	Companion bool
	// Label and Help are translation keys.
	Label string
	Help  string
	// Preference is, for a preference, the key of the person's own setting
	// it sets: a policy gives it a default, which people's own choice wins
	// over, or locks it to its value.
	Preference string
}

// Setting is a declared setting: its spec, its built-in default, and how
// its values are checked.
type Setting struct {
	Spec
	builtin any
	decode  func(json.RawMessage) (any, error)
	// adapter reads the Default policy's value from where the setting
	// lived before policies; nil for a setting policies store themselves.
	adapter Adapter
	// Min and Max bound a number, and Max a list's length; Options are an
	// enum's choices.
	Min, Max int
	Options  []string
	// NoneAllowed lets a Subset be stored with none of its options chosen,
	// which turns off what they're the choices for.
	NoneAllowed bool
}

// Adapter reads a setting's Default policy value from where it lived
// before policies, so it doesn't move: the stored value, and whether no
// other policy may change it. ok is false when nothing is stored there.
type Adapter func(ctx context.Context, q Querier) (raw json.RawMessage, enforced, ok bool, err error)

// Adapted reports whether the setting's Default policy value lives
// elsewhere: it's changed where it lives, not by saving it to the Default
// policy.
func (setting *Setting) Adapted() bool { return setting.adapter != nil }

// adapt gives setting its adapter.
func (setting *Setting) adapt(adapter Adapter) *Setting {
	setting.adapter = adapter
	return setting
}

// Default is the value the setting has when no policy sets it.
func (setting *Setting) Default() any { return setting.builtin }

// Decode reads a stored value, refusing one of the wrong type or outside
// the setting's bounds.
func (setting *Setting) Decode(raw json.RawMessage) (any, error) {
	return setting.decode(raw)
}

// Encode turns a value into what's stored, checking it the same way. A
// list is stored cleaned, sorted and without repeats.
func (setting *Setting) Encode(value any) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrValueInvalid, setting.Key, err)
	}
	return setting.canonical(raw)
}

// canonical is raw as it's stored: checked, then written again from what
// it says.
func (setting *Setting) canonical(raw json.RawMessage) (json.RawMessage, error) {
	decoded, err := setting.decode(raw)
	if err != nil {
		return nil, err
	}
	canonical, err := json.Marshal(decoded)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrValueInvalid, setting.Key, err)
	}
	return canonical, nil
}

func invalid(key, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", ErrValueInvalid, key, fmt.Sprintf(format, args...))
}

// Bool declares an on/off setting.
func Bool(spec Spec, builtin bool) *Setting { return register(boolSetting(spec, builtin)) }

// Int declares a whole number from min to max.
func Int(spec Spec, builtin, min, max int) *Setting {
	return register(intSetting(spec, builtin, min, max))
}

// Enum declares a choice of one of options.
func Enum(spec Spec, builtin string, options ...string) *Setting {
	return register(enumSetting(spec, builtin, options...))
}

// StringList declares a list of entries, each cleaned by clean, which
// refuses one it doesn't take, and at most max of them. Nothing is listed
// by default.
func StringList(spec Spec, clean func(string) (string, error), max int) *Setting {
	return register(listSetting(spec, clean, max))
}

// Text declares a value cleaned by clean, which refuses one it doesn't
// take, "" by default. It's for a choice of something that's saved
// elsewhere, such as one of the administrator's proxies.
func Text(spec Spec, clean func(string) (string, error)) *Setting {
	setting := &Setting{Spec: spec, builtin: ""}
	setting.decode = func(raw json.RawMessage) (any, error) {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, invalid(spec.Key, "not text")
		}
		cleaned, err := clean(value)
		if err != nil {
			return nil, invalid(spec.Key, "%q: %v", value, err)
		}
		return cleaned, nil
	}
	return register(setting)
}

// Subset declares a choice of one or more of options, all of them by
// default. It's stored sorted, without repeats, like a list.
func Subset(spec Spec, options ...string) *Setting {
	return register(subsetSetting(spec, false, options...))
}

// SubsetOrNone declares a choice of any of options, none of them included,
// all of them by default. Choosing none turns off what they're the choices
// for, such as translating with no service allowed.
func SubsetOrNone(spec Spec, options ...string) *Setting {
	return register(subsetSetting(spec, true, options...))
}

func subsetSetting(spec Spec, noneAllowed bool, options ...string) *Setting {
	all := slices.Clone(options)
	sort.Strings(all)
	setting := &Setting{Spec: spec, builtin: all, Max: len(options), Options: slices.Clone(options), NoneAllowed: noneAllowed}
	setting.decode = func(raw json.RawMessage) (any, error) {
		var chosen []string
		if err := json.Unmarshal(raw, &chosen); err != nil || chosen == nil {
			return nil, invalid(spec.Key, "not a list")
		}
		for _, option := range chosen {
			if !slices.Contains(options, option) {
				return nil, invalid(spec.Key, "%q isn't one of the choices", option)
			}
		}
		sort.Strings(chosen)
		chosen = slices.Compact(chosen)
		if len(chosen) == 0 && !noneAllowed {
			return nil, invalid(spec.Key, "nothing chosen")
		}
		return chosen, nil
	}
	return setting
}

// Subsets are every value a Subset setting can be stored as: each choice
// of one or more of its options, and of none when it allows that, as
// Encode writes it.
func (setting *Setting) Subsets() []string {
	options := slices.Clone(setting.Options)
	sort.Strings(options)
	var subsets []string
	if setting.NoneAllowed {
		subsets = append(subsets, "[]")
	}
	for mask := 1; mask < 1<<len(options); mask++ {
		var chosen []string
		for i, option := range options {
			if mask&(1<<i) != 0 {
				chosen = append(chosen, option)
			}
		}
		raw, err := json.Marshal(chosen)
		if err != nil {
			panic(err)
		}
		subsets = append(subsets, string(raw))
	}
	return subsets
}

func listSetting(spec Spec, clean func(string) (string, error), max int) *Setting {
	setting := &Setting{Spec: spec, builtin: []string{}, Max: max}
	setting.decode = func(raw json.RawMessage) (any, error) {
		var entries []string
		if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
			return nil, invalid(spec.Key, "not a list")
		}
		cleaned := make([]string, 0, len(entries))
		for _, entry := range entries {
			value, err := clean(entry)
			if err != nil {
				return nil, invalid(spec.Key, "%q: %v", entry, err)
			}
			cleaned = append(cleaned, value)
		}
		sort.Strings(cleaned)
		cleaned = slices.Compact(cleaned)
		if len(cleaned) > max {
			return nil, invalid(spec.Key, "more than %d entries", max)
		}
		return cleaned, nil
	}
	return setting
}

func boolSetting(spec Spec, builtin bool) *Setting {
	setting := &Setting{Spec: spec, builtin: builtin}
	setting.decode = func(raw json.RawMessage) (any, error) {
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, invalid(spec.Key, "not on or off")
		}
		return value, nil
	}
	return setting
}

func intSetting(spec Spec, builtin, min, max int) *Setting {
	if builtin < min || builtin > max {
		panic(fmt.Sprintf("policy: %s: default %d outside %d–%d", spec.Key, builtin, min, max))
	}
	setting := &Setting{Spec: spec, builtin: builtin, Min: min, Max: max}
	setting.decode = func(raw json.RawMessage) (any, error) {
		var value int
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, invalid(spec.Key, "not a whole number")
		}
		if value < min || value > max {
			return nil, invalid(spec.Key, "%d outside %d–%d", value, min, max)
		}
		return value, nil
	}
	return setting
}

func enumSetting(spec Spec, builtin string, options ...string) *Setting {
	if !slices.Contains(options, builtin) {
		panic(fmt.Sprintf("policy: %s: default %q isn't an option", spec.Key, builtin))
	}
	setting := &Setting{Spec: spec, builtin: builtin, Options: slices.Clone(options)}
	setting.decode = func(raw json.RawMessage) (any, error) {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil || !slices.Contains(options, value) {
			return nil, invalid(spec.Key, "not one of the choices")
		}
		return value, nil
	}
	return setting
}

var (
	registryMu sync.RWMutex
	registry   = map[string]*Setting{}
)

// ErrUnknownSetting is a key no setting is declared with.
var ErrUnknownSetting = errors.New("no setting has that key")

func register(setting *Setting) *Setting {
	if !validKey(setting.Key) || setting.Category == "" || setting.Kind == "" || setting.Label == "" {
		panic(fmt.Sprintf("policy: incomplete setting %q", setting.Key))
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, taken := registry[setting.Key]; taken {
		panic(fmt.Sprintf("policy: setting %q declared twice", setting.Key))
	}
	registry[setting.Key] = setting
	return setting
}

// Lookup returns the setting declared with key.
func Lookup(key string) (*Setting, bool) {
	registryMu.RLock()
	defer registryMu.RUnlock()
	setting, ok := registry[key]
	return setting, ok
}

// Settings lists every declared setting by key.
func Settings() []*Setting {
	registryMu.RLock()
	defer registryMu.RUnlock()
	settings := make([]*Setting, 0, len(registry))
	for _, setting := range registry {
		settings = append(settings, setting)
	}
	sort.Slice(settings, func(i, j int) bool { return settings[i].Key < settings[j].Key })
	return settings
}
