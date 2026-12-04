package views

import (
	"context"
	"sync"

	"github.com/a-h/templ"
)

type translationAllowedKey struct{}

// ContextWithTranslationAllowed records how to tell whether the signed-in
// person's policies let them translate messages. allowed is asked at most
// once, and only when a page shows Translate or its settings.
func ContextWithTranslationAllowed(ctx context.Context, allowed func() bool) context.Context {
	return context.WithValue(ctx, translationAllowedKey{}, sync.OnceValue(allowed))
}

// TranslationAllowed reports whether the signed-in person may translate
// messages. Without a record, as on pages shown before sign-in, it's true:
// the server refuses translations its policies don't allow either way.
func TranslationAllowed(ctx context.Context) bool {
	allowed, ok := ctx.Value(translationAllowedKey{}).(func() bool)
	return !ok || allowed()
}

// translationSwitchAttributes are the Settings switch for Translate's: it
// points to the note saying why it's off when the policies don't allow
// translating.
func translationSwitchAttributes(off bool) templ.Attributes {
	attributes := templ.Attributes{"aria-labelledby": "translation-button-enabled-label", "data-translation-setting": "enabled"}
	if off {
		attributes["aria-describedby"] = "translation-not-allowed"
	}
	return attributes
}
