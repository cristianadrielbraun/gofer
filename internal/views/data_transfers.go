package views

import (
	"context"
	"io"

	"github.com/a-h/templ"
)

// DataTransfersOff are the exports and imports a person's policies don't
// allow, which the Export and import tab shows turned off, with why. The
// zero value turns nothing off.
type DataTransfersOff struct {
	MailExport bool
	MailImport bool
	Profile    bool
}

type dataTransfersOffKey struct{}

// WithDataTransfersOff renders component knowing what the person may not
// export or import. A page rendered without it offers everything: the
// server still refuses what isn't allowed.
func WithDataTransfersOff(component templ.Component, off DataTransfersOff) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		return component.Render(ContextWithDataTransfersOff(ctx, off), w)
	})
}

// ContextWithDataTransfersOff is ctx knowing what the person may not
// export or import, for the Export and import tab.
func ContextWithDataTransfersOff(ctx context.Context, off DataTransfersOff) context.Context {
	return context.WithValue(ctx, dataTransfersOffKey{}, off)
}

func dataTransfersOffOf(ctx context.Context) DataTransfersOff {
	off, _ := ctx.Value(dataTransfersOffKey{}).(DataTransfersOff)
	return off
}
