package utils

import (
	"strings"

	"github.com/a-h/templ"

	twmerge "github.com/Oudwins/tailwind-merge-go"
)

// TwMerge combines Tailwind classes and resolves conflicts, the last class
// winning. Unlike CN it takes plain strings and leaves Tailwind v4's
// important and variable forms as they are.
// Example: "bg-red-500 hover:bg-blue-500", "bg-green-500" → "hover:bg-blue-500 bg-green-500"
func TwMerge(classes ...string) string {
	return twmerge.Merge(classes...)
}

// If returns value if condition is true, otherwise the zero value of T.
// Example: true, "bg-red-500" → "bg-red-500"
func If[T any](condition bool, value T) T {
	var empty T
	if condition {
		return value
	}
	return empty
}

// SplitControlAttributes splits attrs into the ones for the control people
// reach and the others. Gofer's checkbox, switch and radio draw a span that
// people reach, with the role, beside a hidden native input that holds the
// value: aria-* attributes, tabindex and title belong on the span, and data
// hooks and htmx attributes on the input. Either result is nil when it
// would be empty.
func SplitControlAttributes(attrs templ.Attributes) (control, input templ.Attributes) {
	for key, value := range attrs {
		if strings.HasPrefix(key, "aria-") || key == "tabindex" || key == "title" {
			if control == nil {
				control = templ.Attributes{}
			}
			control[key] = value
			continue
		}
		if input == nil {
			input = templ.Attributes{}
		}
		input[key] = value
	}
	return control, input
}
