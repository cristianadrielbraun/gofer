package policy

import (
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// Language is the default language, or, locked, the only one. "auto"
// follows each person's browser.
var Language = Enum(Spec{
	Key: "prefs.language", Category: CategoryRegional, Kind: KindPreference,
	Label: "settings.regional.language.title", Help: "admin.policy.setting.language.help",
	Preference: i18n.SettingKey,
}, "auto", languageOptions()...)

// DateFormat is the default way dates are written, or, locked, the only
// one. "auto" writes them as the language does.
var DateFormat = Enum(Spec{
	Key: "prefs.date_format", Category: CategoryRegional, Kind: KindPreference,
	Label: "settings.regional.date_format.title", Help: "admin.policy.setting.date_format.help",
	Preference: i18n.DateFormatSettingKey,
}, "auto", dateFormatOptions()...)

// TimeFormat is the default clock, or, locked, the only one.
var TimeFormat = Enum(Spec{
	Key: "prefs.time_format", Category: CategoryRegional, Kind: KindPreference,
	Label: "settings.regional.time_format.title", Help: "admin.policy.setting.time_format.help",
	Preference: i18n.TimeFormatSettingKey,
}, "auto", i18n.TimeFormats()...)

// WeekStart is the default first day of the week, or, locked, the only
// one.
var WeekStart = Enum(Spec{
	Key: "prefs.week_start", Category: CategoryRegional, Kind: KindPreference,
	Label: "settings.regional.week_start.title", Help: "admin.policy.setting.week_start.help",
	Preference: i18n.WeekStartSettingKey,
}, "monday", weekStartOptions()...)

func languageOptions() []string {
	options := []string{"auto"}
	for _, locale := range i18n.Locales() {
		options = append(options, string(locale))
	}
	return options
}

func dateFormatOptions() []string {
	var options []string
	for _, format := range i18n.DateFormats() {
		options = append(options, format.ID)
	}
	return options
}

func weekStartOptions() []string {
	var options []string
	for _, day := range i18n.WeekStarts() {
		options = append(options, i18n.WeekStartSetting(day))
	}
	return options
}
