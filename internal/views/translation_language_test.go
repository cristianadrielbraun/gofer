package views

import (
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

func TestTranslationLanguagesHoldEveryInterfaceLanguage(t *testing.T) {
	offered := map[string]bool{}
	for _, option := range translationLanguageOptions(t.Context()) {
		offered[option.Value] = true
	}
	for _, locale := range i18n.Locales() {
		if target := i18n.TranslationTarget(i18n.WithLocale(t.Context(), locale), "auto"); !offered[target] {
			t.Errorf("the interface in %s translates to %q, which nobody can choose", locale, target)
		}
	}
}

func TestTranslationSettingNamesTheAutomaticLanguage(t *testing.T) {
	ctx := i18n.WithLocale(t.Context(), "it")
	for setting, want := range map[string]string{"": "Automatica (Italiano)", "auto": "Automatica (Italiano)", "de": "Tedesco"} {
		if got := translationLanguageSettingLabel(ctx, setting); got != want {
			t.Errorf("setting %q reads %q, want %q", setting, got, want)
		}
	}
	var out strings.Builder
	if err := SettingsComposeDisplayTab(map[string]string{"translation_target_language": "auto"}, nil).Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	// Once as the current choice and once in the list, to come back to.
	if n := strings.Count(out.String(), "Automatica (Italiano)"); n != 2 {
		t.Errorf("the setting names the automatic language %d times, want 2", n)
	}
}
