package views

import (
	"context"
	"strings"
	"sync"
)

// Branding is what the server's administrators want people to see: the
// server's name, a message on the sign-in page, and where to get help.
// Every field is "" when unset, and pages then look as they always have.
type Branding struct {
	ServerName    string
	SignInMessage string
	// SupportHref is the support link as a link: an https address, or a
	// mailto: link for an email address.
	SupportHref string
}

// supportInNewTab says whether the support link opens a web page, which
// goes in a new tab; an email address opens the mail app instead.
func (b Branding) supportInNewTab() bool {
	return strings.HasPrefix(b.SupportHref, "https://")
}

type brandingKey struct{}

// WithBranding gives the pages of a request the server's branding, read by
// load the first time a page asks for it, so a request that shows none
// never reads it.
func WithBranding(ctx context.Context, load func() Branding) context.Context {
	return context.WithValue(ctx, brandingKey{}, sync.OnceValue(load))
}

// BrandingFrom is the request's branding, or none when the request has
// none, as in personal and open mode.
func BrandingFrom(ctx context.Context) Branding {
	if load, ok := ctx.Value(brandingKey{}).(func() Branding); ok {
		return load()
	}
	return Branding{}
}
