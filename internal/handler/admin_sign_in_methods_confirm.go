package handler

import (
	"context"
	"errors"
	"net/http"
	"sort"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// A change that takes a way to sign in from people who use it, through a
// policy, is refused until the administrator confirms having seen what it
// does. The page then shows that, and sends the same form again with the
// answer.

// adminSignInMethodsChoice is the answer the form carries, if any.
func adminSignInMethodsChoice(r *http.Request) auth.SignInMethodsChoice {
	return auth.SignInMethodsChoice{
		Confirmed: r.PostFormValue("confirm_sign_in_methods") == "1",
		SignOut:   r.PostFormValue("sign_in_methods_sign_out") == "1",
	}
}

// adminSignInMethodsConfirmation is the question to ask about err, or nil
// when err isn't a change waiting for one.
func adminSignInMethodsConfirmation(ctx context.Context, r *http.Request, err error) *views.AdminSignInMethodsConfirm {
	var waiting *auth.SignInMethodsConfirmationError
	if !errors.As(err, &waiting) {
		return nil
	}
	preview := waiting.Preview
	confirm := &views.AdminSignInMethodsConfirm{
		Action: r.URL.Path, CSRFToken: auth.CSRFToken(ctx, http.MethodPost, r.URL.Path),
		Count: preview.People, BlockedTotal: preview.BlockedTotal, SessionsToEnd: preview.SessionsToEnd,
		Fields: adminResentFields(r, "confirm_sign_in_methods", "sign_in_methods_sign_out"),
	}
	for _, person := range preview.Blocked {
		confirm.Blocked = append(confirm.Blocked, views.AdminSignInPerson{ID: person.ID, Username: person.Username})
	}
	return confirm
}

// adminResentFields are the fields of r's form a confirmation sends again,
// in order: all but its token and the confirmation's own answers.
func adminResentFields(r *http.Request, own ...string) []views.AdminFormField {
	skip := map[string]bool{auth.CSRFFormFieldName: true}
	for _, name := range own {
		skip[name] = true
	}
	names := make([]string, 0, len(r.PostForm))
	for name := range r.PostForm {
		if !skip[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var fields []views.AdminFormField
	for _, name := range names {
		for _, value := range r.PostForm[name] {
			fields = append(fields, views.AdminFormField{Name: name, Value: value})
		}
	}
	return fields
}

// adminSignInMethodsRefusal says how many people a refused change would
// take a way to sign in from, where the page can't ask.
func adminSignInMethodsRefusal(ctx context.Context, err error) string {
	count := 0
	var waiting *auth.SignInMethodsConfirmationError
	if errors.As(err, &waiting) {
		count = waiting.Preview.People
	}
	return i18n.N(ctx, "admin.policies.error.sign_in_methods", count, "count", i18n.Number(ctx, count))
}
