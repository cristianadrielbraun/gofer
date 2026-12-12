package views

import (
	"context"
	"io"
	"slices"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// AccountAdding is what a person's policies let them add on the Accounts
// tab: which types of account, and how many accounts in all.
type AccountAdding struct {
	// Types are the account types allowed, by provider name (imap, gmail,
	// outlook, jmap, dav), or nil for every one.
	Types []string
	// Limit is the most accounts they may have, 0 for no limit, and Count
	// how many of theirs count toward it: all but Local folders.
	Limit, Count int
}

// Allows reports whether accounts of accountType may be added.
func (a AccountAdding) Allows(accountType string) bool {
	return a.Types == nil || slices.Contains(a.Types, accountType)
}

// AllowsMail reports whether any type of mail account may be added.
func (a AccountAdding) AllowsMail() bool {
	return a.Allows(providers.ProviderIMAP) || a.Allows(providers.ProviderGmail) ||
		a.Allows(providers.ProviderOutlook) || a.Allows(providers.ProviderJMAP)
}

// AllowsMailForDAV reports whether an account with only calendars or
// contacts can get mail, which comes over IMAP or JMAP.
func (a AccountAdding) AllowsMailForDAV() bool {
	return a.Allows(providers.ProviderIMAP) || a.Allows(providers.ProviderJMAP)
}

// Full reports whether the person has as many accounts as they may.
func (a AccountAdding) Full() bool {
	return a.Limit > 0 && a.Count >= a.Limit
}

type accountAddingKey struct{}

// WithAccountAdding renders component knowing what the person may add. A
// page rendered without it offers every type, with no limit: the server
// refuses what isn't allowed either way.
func WithAccountAdding(component templ.Component, adding AccountAdding) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		return component.Render(ContextWithAccountAdding(ctx, adding), w)
	})
}

// ContextWithAccountAdding is ctx knowing what the person may add, for
// pages rendered with it, as WithAccountAdding is for one component.
func ContextWithAccountAdding(ctx context.Context, adding AccountAdding) context.Context {
	return context.WithValue(ctx, accountAddingKey{}, adding)
}

// accountAddingOf is what the person may add, as WithAccountAdding said.
func accountAddingOf(ctx context.Context) AccountAdding {
	adding, _ := ctx.Value(accountAddingKey{}).(AccountAdding)
	return adding
}
