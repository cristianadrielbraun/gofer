// Package i18n translates Gofer's interface. Each language is a flat JSON
// catalog in locales/, named after its language code. English is complete by
// definition; a key missing from another catalog falls back to English.
//
// Messages use named placeholders such as {account}. Counted messages have a
// ".one" and an ".other" form in English, and N picks the form by the
// language's CLDR plural category, so a catalog may also have ".zero", ".two",
// ".few" and ".many" ones.
package i18n

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strings"

	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"
)

// Locale is a language code with a catalog in locales/, such as "en".
type Locale string

const (
	// English is the source language and the fallback for missing messages.
	English Locale = "en"
	// CookieName holds a chosen language for pages shown before sign-in.
	CookieName = "gofer_lang"
	// PickCookieName marks a language picked on a page shown before
	// sign-in, which is then saved as the user's language once they sign in.
	PickCookieName = "gofer_lang_pick"
	// SettingKey is the UI setting that holds a user's language. An empty
	// value or "auto" follows the browser.
	SettingKey = "language"
)

//go:embed locales/*.json
var localeFiles embed.FS

var (
	catalogs = map[Locale]map[string]string{}
	locales  []Locale
	matcher  language.Matcher
)

func init() {
	entries, err := localeFiles.ReadDir("locales")
	if err != nil {
		panic(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		data, err := localeFiles.ReadFile(path.Join("locales", name))
		if err != nil {
			panic(err)
		}
		messages := map[string]string{}
		if err := json.Unmarshal(data, &messages); err != nil {
			panic(fmt.Sprintf("i18n: locales/%s: %v", name, err))
		}
		locale := Locale(strings.TrimSuffix(name, ".json"))
		catalogs[locale] = messages
		locales = append(locales, locale)
	}
	if catalogs[English] == nil {
		panic("i18n: locales/en.json is missing")
	}
	// English first, the rest in code order.
	sort.Slice(locales, func(i, j int) bool {
		if locales[i] == English || locales[j] == English {
			return locales[i] == English
		}
		return locales[i] < locales[j]
	})
	tags := make([]language.Tag, len(locales))
	for i, locale := range locales {
		tags[i] = language.MustParse(string(locale))
	}
	matcher = language.NewMatcher(tags)
}

// Locales returns every language with a catalog, English first.
func Locales() []Locale {
	return append([]Locale(nil), locales...)
}

// Parse returns the locale for a code such as "es", or false when Gofer has
// no catalog for it.
func Parse(code string) (Locale, bool) {
	locale := Locale(strings.ToLower(strings.TrimSpace(code)))
	_, ok := catalogs[locale]
	return locale, ok
}

// Match picks the best catalog for preferences such as an Accept-Language
// header, falling back to English.
func Match(preferences ...string) Locale {
	tag, index := language.MatchStrings(matcher, preferences...)
	if index > 0 && index < len(locales) && strings.Contains(string(locales[index]), "-") {
		return locales[index]
	}
	base, _ := tag.Base()
	if locale, ok := Parse(base.String()); ok {
		return locale
	}
	return English
}

// FromRequest picks the language for a request that has no signed-in
// choice: the language cookie, then the browser's languages.
func FromRequest(r *http.Request) Locale {
	if cookie, err := r.Cookie(CookieName); err == nil {
		if locale, ok := Parse(cookie.Value); ok {
			return locale
		}
	}
	return Match(r.Header.Get("Accept-Language"))
}

// FromSetting returns the locale a saved language setting asks for, or false
// when it is empty, "auto" or unknown, so the browser's language applies.
func FromSetting(value string) (Locale, bool) {
	if value == "" || value == "auto" {
		return "", false
	}
	return Parse(value)
}

type contextKey struct{}

// WithLocale returns a context that renders in locale.
func WithLocale(ctx context.Context, locale Locale) context.Context {
	return context.WithValue(ctx, contextKey{}, locale)
}

// FromContext returns the context's locale, English when none was set.
func FromContext(ctx context.Context) Locale {
	if ctx != nil {
		if locale, ok := ctx.Value(contextKey{}).(Locale); ok {
			return locale
		}
	}
	return English
}

// Lang returns the context's language code for an HTML lang attribute.
func Lang(ctx context.Context) string {
	return string(FromContext(ctx))
}

// NativeName is a language's name in that language, such as "Español", for
// language pickers.
func NativeName(locale Locale) string {
	return lookup(locale, "language.native_name")
}

// T returns the message for key in the context's language. args are
// placeholder names and values in pairs: T(ctx, "mail.moved", "folder", name).
func T(ctx context.Context, key string, args ...any) string {
	return Translate(FromContext(ctx), key, args...)
}

// N returns the form of a counted message for count, such as key+".one" or
// key+".other". count also fills the {count} placeholder, unless args give
// one.
func N(ctx context.Context, key string, count int, args ...any) string {
	return TranslateCount(FromContext(ctx), key, count, args...)
}

// Translate is T for a known locale, for work outside a request.
func Translate(locale Locale, key string, args ...any) string {
	return format(lookup(locale, key), args)
}

// TranslateCount is N for a known locale, for work outside a request.
func TranslateCount(locale Locale, key string, count int, args ...any) string {
	// The caller's own {count}, such as a formatted number, comes first and
	// wins; the plain count fills it in otherwise.
	return format(lookupCount(locale, key, count), append(append([]any{}, args...), "count", count))
}

// lookupCount finds the message for count. A language lacking the form it
// needs uses its own ".other" before English, which only has ".one" and
// ".other".
func lookupCount(locale Locale, key string, count int) string {
	for _, form := range []string{pluralForm(locale, count), "other"} {
		if message := catalogs[locale][key+"."+form]; message != "" {
			return message
		}
	}
	if count == 1 {
		return lookup(English, key+".one")
	}
	return lookup(English, key+".other")
}

// Has reports whether key names a message, for text built from data, such
// as an audit event's action, that may name one Gofer has no words for.
func Has(key string) bool {
	_, ok := catalogs[English][key]
	return ok
}

func lookup(locale Locale, key string) string {
	if message, ok := catalogs[locale][key]; ok && message != "" {
		return message
	}
	if message, ok := catalogs[English][key]; ok {
		return message
	}
	// Showing the key makes a missing message easy to spot and to find.
	return key
}

var pluralCategories = map[plural.Form]string{
	plural.Zero:  "zero",
	plural.One:   "one",
	plural.Two:   "two",
	plural.Few:   "few",
	plural.Many:  "many",
	plural.Other: "other",
}

// pluralForm returns the CLDR plural category for count, with two exceptions:
// 1 is always "one", which Chinese has no category for although its catalog
// words it, and Brazilian Portuguese says "0 mensagens", not the singular
// CLDR gives it. Keep in step with assets/js/i18n.js.
func pluralForm(locale Locale, count int) string {
	switch {
	case count == 1:
		return "one"
	case count == 0 && locale == "pt-br":
		return "other"
	}
	if count < 0 {
		count = -count
	}
	return pluralCategories[plural.Cardinal.MatchPlural(language.Make(string(locale)), count, 0, 0, 0, 0)]
}

func format(message string, args []any) string {
	if len(args) < 2 || !strings.Contains(message, "{") {
		return message
	}
	pairs := make([]string, 0, len(args))
	for i := 0; i+1 < len(args); i += 2 {
		name, ok := args[i].(string)
		if !ok {
			continue
		}
		pairs = append(pairs, "{"+name+"}", fmt.Sprint(args[i+1]))
	}
	return strings.NewReplacer(pairs...).Replace(message)
}

// TranslationTarget is the language mail is translated into: the chosen one,
// or the interface's when chosen is empty or "auto".
func TranslationTarget(ctx context.Context, chosen string) string {
	chosen = strings.TrimSpace(chosen)
	if chosen != "" && chosen != "auto" {
		return chosen
	}
	locale := FromContext(ctx)
	if locale == "zh-cn" {
		return "zh-CN"
	}
	base, _, _ := strings.Cut(string(locale), "-")
	return base
}

// LanguageName names a language, such as "de" or "zh-CN", in the context's
// language: "German", "Alemán". Each name is a "language.name.<code>"
// message; a language without one shows its code.
func LanguageName(ctx context.Context, code string) string {
	key := "language.name." + strings.ToLower(strings.TrimSpace(code))
	if name := T(ctx, key); name != key {
		return name
	}
	if base, _, ok := strings.Cut(key, "-"); ok {
		if name := T(ctx, base); name != base {
			return name
		}
	}
	return code
}
