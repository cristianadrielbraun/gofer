package views

import (
	"context"
	"sync"
)

type webPushAllowedKey struct{}

// ContextWithWebPushAllowed records how to tell whether the signed-in
// person's policies let them get Web Push notifications. allowed is asked
// at most once, and only when a page shows the notification settings.
func ContextWithWebPushAllowed(ctx context.Context, allowed func() bool) context.Context {
	return context.WithValue(ctx, webPushAllowedKey{}, sync.OnceValue(allowed))
}

// WebPushAllowed reports whether the signed-in person may get Web Push
// notifications. Without a record it's true: the server refuses Web Push
// the policies don't allow either way.
func WebPushAllowed(ctx context.Context) bool {
	allowed, ok := ctx.Value(webPushAllowedKey{}).(func() bool)
	return !ok || allowed()
}
