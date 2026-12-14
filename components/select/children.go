package selectcomp

import (
	"context"
	"io"
	"reflect"

	"github.com/a-h/templ"
)

// Value is SelectValue: the selected value's label. Gofer: children, when
// given, are that label as the page knows it (templUI's selectbox showed
// them); the script shows the chosen item's text after a change.
func Value(props ...ValueProps) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		return value(hasChildren(templ.GetChildren(ctx)), props...).Render(ctx, w)
	})
}

// hasChildren reports whether children is a component the caller gave, not
// the empty one templ hands out without children.
func hasChildren(children templ.Component) bool {
	got, none := reflect.ValueOf(children), reflect.ValueOf(templ.NopComponent)
	if got.Kind() != reflect.Func {
		return children != nil
	}
	return got.Pointer() != none.Pointer()
}
