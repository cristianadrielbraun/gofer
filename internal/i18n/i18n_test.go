package i18n

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

func TestLocalesStartWithEnglish(t *testing.T) {
	got := Locales()
	if len(got) < 5 || got[0] != English || !slices.Contains(got, Locale("de")) || !slices.Contains(got, Locale("es")) || !slices.Contains(got, Locale("pt-br")) || !slices.Contains(got, Locale("zh-cn")) {
		t.Fatalf("Locales() = %v, want English first and German, Spanish, Brazilian Portuguese and Simplified Chinese present", got)
	}
	if locale, ok := Parse("pt-BR"); !ok || locale != "pt-br" {
		t.Fatalf("Parse(pt-BR) = %q, %v", locale, ok)
	}
	if locale, ok := Parse("zh-CN"); !ok || locale != "zh-cn" {
		t.Fatalf("Parse(zh-CN) = %q, %v", locale, ok)
	}
}

func TestMatchPicksTheBestCatalog(t *testing.T) {
	cases := map[string]Locale{
		"":                         English,
		"es-AR,es;q=0.9,en;q=0.8":  "es",
		"es-419":                   "es",
		"fr-FR,fr;q=0.9":           English,
		"fr-FR,es;q=0.5,en;q=0.4":  "es",
		"en-GB,en;q=0.9,es;q=0.8":  English,
		"de-CH, de;q=0.9, *;q=0.5": "de",
		"de-DE,de;q=0.9,en;q=0.8":  "de",
		"fr-FR,de;q=0.5,en;q=0.4":  "de",
		"pt-BR,pt;q=0.9,en;q=0.8":  "pt-br",
		"pt":                       "pt-br",
		"pt-PT":                    "pt-br",
		"fr-FR,pt;q=0.5,en;q=0.4":  "pt-br",
		"zh-CN,zh;q=0.9,en;q=0.8":  "zh-cn",
		"zh":                       "zh-cn",
		"fr-FR,zh;q=0.5,en;q=0.4":  "zh-cn",
	}
	for header, want := range cases {
		if got := Match(header); got != want {
			t.Errorf("Match(%q) = %q, want %q", header, got, want)
		}
	}
}

func TestFromRequestPrefersTheCookie(t *testing.T) {
	r := httptest.NewRequest("GET", "/login", nil)
	r.Header.Set("Accept-Language", "en-US")
	r.Header.Set("Cookie", CookieName+"=es")
	if got := FromRequest(r); got != "es" {
		t.Fatalf("cookie es: got %q", got)
	}
	r.Header.Set("Cookie", CookieName+"=xx")
	if got := FromRequest(r); got != English {
		t.Fatalf("unknown cookie: got %q, want the browser's English", got)
	}
}

func TestFromSettingLeavesAutoToTheBrowser(t *testing.T) {
	for _, value := range []string{"", "auto", "xx"} {
		if _, ok := FromSetting(value); ok {
			t.Errorf("FromSetting(%q) chose a language", value)
		}
	}
	if got, ok := FromSetting("es"); !ok || got != "es" {
		t.Errorf("FromSetting(es) = %q, %v", got, ok)
	}
}

func TestTranslateFallsBackAndFillsPlaceholders(t *testing.T) {
	saved := catalogs
	defer func() { catalogs = saved }()
	catalogs = map[Locale]map[string]string{
		English: {"greet": "Hello, {name}", "only.en": "English only", "msg.one": "{count} message", "msg.other": "{count} messages"},
		"es":    {"greet": "Hola, {name}", "msg.one": "{count} mensaje", "msg.other": "{count} mensajes"},
	}
	ctx := WithLocale(context.Background(), "es")
	if got := T(ctx, "greet", "name", "Ana"); got != "Hola, Ana" {
		t.Errorf("T greet = %q", got)
	}
	if got := T(ctx, "only.en"); got != "English only" {
		t.Errorf("missing Spanish message = %q, want the English one", got)
	}
	if got := T(ctx, "no.such.key"); got != "no.such.key" {
		t.Errorf("missing everywhere = %q, want the key", got)
	}
	if got := N(ctx, "msg", 1); got != "1 mensaje" {
		t.Errorf("N 1 = %q", got)
	}
	if got := N(ctx, "msg", 0); got != "0 mensajes" {
		t.Errorf("N 0 = %q", got)
	}
	if got := N(ctx, "msg", 1234, "count", "1.234"); got != "1.234 mensajes" {
		t.Errorf("N with a formatted count = %q", got)
	}
	if got := T(context.Background(), "greet", "name", "Ana"); got != "Hello, Ana" {
		t.Errorf("no locale in context = %q, want English", got)
	}
}

var placeholderPattern = regexp.MustCompile(`\{[a-zA-Z_]+\}`)

func placeholders(message string) []string {
	found := placeholderPattern.FindAllString(message, -1)
	sort.Strings(found)
	return slices.Compact(found)
}

// Forms a language has a category for but words like ".other", so its catalog
// may leave them out.
var optionalPluralForms = map[Locale][]string{
	"es":    {"many"},
	"it":    {"many"},
	"pt-br": {"many"},
	"ro":    {"few"},
}

// pluralForms returns the forms counted messages take in locale.
func pluralForms(locale Locale) []string {
	forms := []string{pluralForm(locale, 1_000_000)}
	for count := 0; count <= 200; count++ {
		forms = append(forms, pluralForm(locale, count))
	}
	sort.Strings(forms)
	return slices.Compact(forms)
}

// pluralBase returns the key of the counted message that key is a form of.
// A key such as "rules.accounts.many", with no English ".one" and ".other"
// beside it, is an ordinary message.
func pluralBase(key string) (base, form string, ok bool) {
	dot := strings.LastIndex(key, ".")
	if dot < 0 {
		return "", "", false
	}
	base, form = key[:dot], key[dot+1:]
	_, one := catalogs[English][base+".one"]
	_, other := catalogs[English][base+".other"]
	switch form {
	case "zero", "one", "two", "few", "many", "other":
		return base, form, one && other
	}
	return "", "", false
}

// catalogProblems lists where locale's catalog differs from English's: it has
// English's messages and its own plural forms, using only English's
// placeholders.
func catalogProblems(locale Locale) []string {
	english, messages := catalogs[English], catalogs[locale]
	forms := pluralForms(locale)
	var problems []string
	report := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(string(locale)+": "+format, args...))
	}
	for key, message := range messages {
		if strings.TrimSpace(message) == "" && !(key == "number.group" && message != "") {
			report("%s is empty", key)
		}
		base, form, counted := pluralBase(key)
		var allowed []string
		if counted {
			if form != "one" && form != "other" && !slices.Contains(forms, form) {
				report("%s is a form the language doesn't have", key)
			}
			// ".one" may need the number English leaves out of its own, as
			// Russian does, where it is also used for 21.
			allowed = append(placeholders(english[base+".one"]), placeholders(english[base+".other"])...)
			if form == "one" && locale != English && pluralForm(locale, 21) == "one" &&
				slices.Contains(placeholders(english[base+".other"]), "{count}") &&
				!slices.Contains(placeholders(message), "{count}") {
				report("%s needs {count}, as it is also used for 21", key)
			}
		} else if _, ok := english[key]; ok {
			allowed = placeholders(english[key])
		} else {
			report("%s is not an English message", key)
			continue
		}
		// A translation may leave a value out, as "el único mensaje" does
		// with {count}, but can't use one English doesn't fill in.
		if locale != English {
			for _, name := range placeholders(message) {
				if !slices.Contains(allowed, name) {
					report("%s uses %s, which English doesn't have", key, name)
				}
			}
		}
		if base, ok := strings.CutSuffix(key, ".one"); ok && messages[base+".other"] == "" {
			report("%s has no .other form", key)
		}
	}
	if locale == English {
		return problems
	}
	for key := range english {
		if _, ok := messages[key]; !ok {
			report("%s is missing", key)
		}
		base, form, counted := pluralBase(key)
		if !counted || form != "other" {
			continue
		}
		for _, form := range forms {
			if form != "one" && form != "other" && !slices.Contains(optionalPluralForms[locale], form) && messages[base+"."+form] == "" {
				report("%s.%s is missing", base, form)
			}
		}
	}
	return problems
}

// Every catalog has exactly English's messages, using only its placeholders,
// so a language can't silently fall behind.
func TestCatalogsMatchEnglish(t *testing.T) {
	for _, locale := range Locales() {
		if catalogs[locale]["language.native_name"] == "" {
			t.Errorf("%s: language.native_name is empty", locale)
		}
		for _, problem := range catalogProblems(locale) {
			t.Error(problem)
		}
	}
}

func TestPluralFormFollowsTheLanguage(t *testing.T) {
	cases := map[Locale]map[int]string{
		"en":    {0: "other", 1: "one", 2: "other", 21: "other"},
		"ru":    {0: "many", 1: "one", 2: "few", 5: "many", 11: "many", 21: "one", 22: "few", 112: "many"},
		"uk":    {1: "one", 3: "few", 12: "many", 101: "one"},
		"sk":    {1: "one", 2: "few", 4: "few", 5: "other", 22: "other"},
		"pt-br": {0: "other", 1: "one", 2: "other"},
		"zh-cn": {0: "other", 1: "one", 2: "other"},
	}
	for locale, counts := range cases {
		for count, want := range counts {
			if got := pluralForm(locale, count); got != want {
				t.Errorf("pluralForm(%s, %d) = %q, want %q", locale, count, got, want)
			}
		}
	}
}

// The languages Gofer already had keep their text: ".one" for 1 and ".other"
// for every other count.
func TestEarlierLanguagesKeepTheirCountedText(t *testing.T) {
	counts := []int{1_000_000}
	for count := 0; count <= 200; count++ {
		counts = append(counts, count)
	}
	for _, locale := range []Locale{"de", "en", "es", "it", "pt-br", "ro", "zh-cn"} {
		for key := range catalogs[English] {
			base, ok := strings.CutSuffix(key, ".one")
			if !ok {
				continue
			}
			for _, count := range counts {
				form := ".other"
				if count == 1 {
					form = ".one"
				}
				want := format(catalogs[locale][base+form], []any{"count", count})
				if got := TranslateCount(locale, base, count); got != want {
					t.Fatalf("%s: %s for %d = %q, want %q", locale, base, count, got, want)
				}
			}
		}
	}
}

func TestTranslateCountPicksTheLanguagesForm(t *testing.T) {
	saved := catalogs
	defer func() { catalogs = saved }()
	catalogs = map[Locale]map[string]string{
		English: {"msg.one": "{count} message", "msg.other": "{count} messages", "new.one": "{count} file", "new.other": "{count} files"},
		"ru":    {"msg.one": "{count} письмо", "msg.few": "{count} письма", "msg.many": "{count} писем", "msg.other": "{count} письма"},
		"sk":    {"msg.one": "{count} správa", "msg.other": "{count} správ"},
	}
	cases := []struct {
		locale Locale
		key    string
		count  int
		want   string
	}{
		{"ru", "msg", 21, "21 письмо"},
		{"ru", "msg", 3, "3 письма"},
		{"ru", "msg", 5, "5 писем"},
		{"sk", "msg", 3, "3 správ"},
		{"ru", "new", 21, "21 files"},
		{"ru", "new", 1, "1 file"},
		{"ru", "none", 2, "none.other"},
	}
	for _, c := range cases {
		if got := TranslateCount(c.locale, c.key, c.count); got != c.want {
			t.Errorf("TranslateCount(%s, %s, %d) = %q, want %q", c.locale, c.key, c.count, got, c.want)
		}
	}
}

func TestCatalogCheckAsksForTheLanguagesPluralForms(t *testing.T) {
	saved := catalogs
	defer func() { catalogs = saved }()
	english := map[string]string{"off.one": "Disable 1 person", "off.other": "Disable {count} people", "rules.accounts.many": "{count} accounts"}
	russian := map[string]string{"off.one": "Отключить {count} человека", "off.few": "Отключить {count} человек", "off.many": "Отключить {count} человек", "off.other": "Отключить {count} человека", "rules.accounts.many": "Учётных записей: {count}"}
	catalogs = map[Locale]map[string]string{English: english, "ru": russian}
	if got := catalogProblems("ru"); len(got) != 0 {
		t.Fatalf("complete Russian catalog: %v", got)
	}
	delete(russian, "off.few")
	russian["off.one"] = "Отключить одного человека"
	got := catalogProblems("ru")
	sort.Strings(got)
	want := []string{"ru: off.few is missing", "ru: off.one needs {count}, as it is also used for 21"}
	if !slices.Equal(got, want) {
		t.Fatalf("problems = %v, want %v", got, want)
	}
}

// Of two messages with the same key, reading the catalog keeps the last one
// and says nothing about the other, even when they differ.
func TestCatalogsHaveEachMessageOnce(t *testing.T) {
	for _, locale := range Locales() {
		data, err := localeFiles.ReadFile("locales/" + string(locale) + ".json")
		if err != nil {
			t.Fatal(err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		if _, err := decoder.Token(); err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				t.Fatalf("%s: %v", locale, err)
			}
			var message string
			if err := decoder.Decode(&message); err != nil {
				t.Fatalf("%s: %v: %v", locale, key, err)
			}
			if seen[key.(string)] {
				t.Errorf("%s: %s is there more than once", locale, key)
			}
			seen[key.(string)] = true
		}
	}
}

// Each language lists itself by its own name in the language picker. A
// catalog translated from English can carry over English's "English" here, so
// the name must contain what the catalog itself calls its language, as
// "Português (Brasil)" contains "Português".
func TestNativeNamesNameTheirOwnLanguage(t *testing.T) {
	for _, locale := range Locales() {
		messages := catalogs[locale]
		base, _, _ := strings.Cut(string(locale), "-")
		own := messages["language.name."+base]
		if own == "" {
			t.Errorf("%s: language.name.%s is missing", locale, base)
			continue
		}
		if native := messages["language.native_name"]; !strings.Contains(native, own) {
			t.Errorf("%s: language.native_name is %q, want a name containing %q", locale, native, own)
		}
	}
}

var (
	// Only whole literal keys: a key built at run time, such as
	// "settings.section."+name, can't be checked here.
	goKeyPattern = regexp.MustCompile(`i18n\.(T|N|Translate|TranslateCount)\(\s*[^,()]+,\s*"([^"]+)"\s*[,)]`)
	jsKeyPattern = regexp.MustCompile(`goferT(n)?\(\s*["']([^"']+)["']\s*[,)]`)
)

// Every literal key the code asks for exists in English.
func TestUsedKeysExist(t *testing.T) {
	root := filepath.Join("..", "..")
	english := catalogs[English]
	check := func(file, key string, counted bool) {
		if counted {
			for _, form := range []string{".one", ".other"} {
				if _, ok := english[key+form]; !ok {
					t.Errorf("%s: %s%s is not in en.json", file, key, form)
				}
			}
			return
		}
		if _, ok := english[key]; !ok {
			t.Errorf("%s: %s is not in en.json", file, key)
		}
	}
	for _, dir := range []string{"internal", "components", filepath.Join("assets", "js")} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			name := entry.Name()
			var pattern *regexp.Regexp
			switch {
			// i18n.js defines the helpers; its examples aren't real keys.
			case strings.HasSuffix(name, "_templ.go"), strings.HasSuffix(name, "_test.go"), strings.HasSuffix(name, ".min.js"), name == "i18n.js":
				return nil
			case strings.HasSuffix(name, ".go"), strings.HasSuffix(name, ".templ"):
				pattern = goKeyPattern
			case strings.HasSuffix(name, ".js"):
				pattern = jsKeyPattern
			default:
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, match := range pattern.FindAllStringSubmatch(string(data), -1) {
				counted := match[1] == "N" || match[1] == "TranslateCount" || match[1] == "n"
				key := match[2]
				if pattern == jsKeyPattern && !forScripts(key) {
					t.Errorf("%s: browser key %s isn't sent to scripts (see scriptKeyPrefixes)", path, key)
				}
				check(path, key, counted)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestScriptHasOnlyBrowserMessagesWithEnglishFilledIn(t *testing.T) {
	saved := catalogs
	defer func() { catalogs = saved; scripts.Clear() }()
	scripts.Clear()
	catalogs = map[Locale]map[string]string{
		English: {"js.a": "A", "js.b": "B", "server": "S"},
		"es":    {"js.a": "Á"},
	}
	body, version := Script("es")
	got := string(body)
	if !strings.HasPrefix(got, "window.GOFER_I18N=") || !strings.Contains(got, `"js.a":"Á"`) || !strings.Contains(got, `"js.b":"B"`) || strings.Contains(got, "server") || !strings.Contains(got, `"locale":"es"`) {
		t.Fatalf("script = %s", got)
	}
	if len(version) != 12 {
		t.Fatalf("version = %q", version)
	}
}

func TestLanguageNames(t *testing.T) {
	en, es, zh := WithLocale(context.Background(), English), WithLocale(context.Background(), "es"), WithLocale(context.Background(), "zh-cn")
	cases := []struct{ got, want string }{
		{LanguageName(en, "de"), "German"},
		{LanguageName(en, "zh-CN"), "Chinese"},
		{LanguageName(es, "de"), "Alemán"},
		{LanguageName(es, "en"), "Inglés"},
		{LanguageName(es, "zh-CN"), "Chino"},
		{LanguageName(zh, "de"), "德语"},
		{LanguageName(zh, "zh-CN"), "中文"},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestForUserPrefersTheLastPageThenTheSavedChoice(t *testing.T) {
	ctx := context.Background()
	SetUserPrefsLoader(func(_ context.Context, userID string) (string, string, string, bool) {
		if userID == "saved-es" {
			return "es", "dd/mm/yyyy", "24h", true
		}
		return "auto", "", "", true
	})
	t.Cleanup(func() { SetUserPrefsLoader(nil) })

	if got := FromContext(ForUser(ctx, "nobody")); got != English {
		t.Fatalf("automatic with no page seen: %q", got)
	}
	saved := ForUser(ctx, "saved-es")
	if got := FromContext(saved); got != "es" {
		t.Fatalf("saved Spanish: %q", got)
	}
	if df, tf := DatePrefs(saved); df != "dd/mm/yyyy" || tf != "24h" {
		t.Fatalf("saved date settings: %q %q", df, tf)
	}
	RememberUser("seen-user", "es", "", "")
	t.Cleanup(func() { seenUsers.Delete("seen-user") })
	if got := FromContext(ForUser(ctx, "seen-user")); got != "es" {
		t.Fatalf("last page's language: %q", got)
	}
}

func TestOutlookSharedMailUsesFamiliarNames(t *testing.T) {
	for _, locale := range Locales() {
		ctx := WithLocale(t.Context(), locale)
		for _, key := range []string{
			"settings.add_account.outlook_note", "settings.wizard.outlook_api_description",
			"settings.shared_mailboxes.outlook", "server.msg.microsoft_graph_auth_is_not_configured",
			"server.msg.microsoft_graph_mail", "server.msg.microsoft_graph_mail_access_successful",
		} {
			if strings.Contains(T(ctx, key), "Graph") {
				t.Errorf("%s still uses the API name in %s", locale, key)
			}
		}
	}
}
