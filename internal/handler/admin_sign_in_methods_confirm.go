package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
)

// A change that takes a way to sign in from people who use it, through a
// policy, is refused until the administrator confirms having seen what it
// does.

// adminSignInMethodsChoice is the answer the form carries, if any.
func adminSignInMethodsChoice(r *http.Request) auth.SignInMethodsChoice {
	return auth.SignInMethodsChoice{
		Confirmed: r.PostFormValue("confirm_sign_in_methods") == "1",
		SignOut:   r.PostFormValue("sign_in_methods_sign_out") == "1",
	}
}

// adminSignInMethodsRefusal says how many people a refused change would
// take a way to sign in from.
func adminSignInMethodsRefusal(ctx context.Context, err error) string {
	count := 0
	var waiting *auth.SignInMethodsConfirmationError
	if errors.As(err, &waiting) {
		count = waiting.Preview.People
	}
	return i18n.N(ctx, "admin.policies.error.sign_in_methods", count, "count", i18n.Number(ctx, count))
}
