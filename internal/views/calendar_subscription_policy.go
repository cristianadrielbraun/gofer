package views

import (
	"context"
	"sync"
)

type calendarSubscriptionsAllowedKey struct{}

// ContextWithCalendarSubscriptionsAllowed records how to tell whether the
// signed-in person's policies let them subscribe to calendars. allowed is
// asked at most once, and only when a page shows subscriptions.
func ContextWithCalendarSubscriptionsAllowed(ctx context.Context, allowed func() bool) context.Context {
	return context.WithValue(ctx, calendarSubscriptionsAllowedKey{}, sync.OnceValue(allowed))
}

// CalendarSubscriptionsAllowed reports whether the signed-in person may
// subscribe to calendars. Without a record it's true: the server refuses
// subscriptions the policies don't allow either way.
func CalendarSubscriptionsAllowed(ctx context.Context) bool {
	allowed, ok := ctx.Value(calendarSubscriptionsAllowedKey{}).(func() bool)
	return !ok || allowed()
}
