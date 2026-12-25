package handler

import (
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// The wizard's "Use as sender name" switch picks the new account's sender
// name. A form without the choice, as the API and older pages send, leaves
// it empty so the account sends under its name as before.
func TestAccountSenderNameFromForm(t *testing.T) {
	for _, tc := range []struct {
		name string
		form url.Values
		want string
	}{
		{"no choice", url.Values{"display_name": {"Alex Rivera"}, "sender_name": {"Ignored"}}, ""},
		{"display name", url.Values{"sender_name_choice": {"1"}, "sender_name_same": {"1"}, "display_name": {" Alex Rivera "}}, "Alex Rivera"},
		{"own name", url.Values{"sender_name_choice": {"1"}, "display_name": {"Alex (GMX)"}, "sender_name": {" Alex Rivera "}}, "Alex Rivera"},
		{"own name left empty", url.Values{"sender_name_choice": {"1"}, "display_name": {"Alex (GMX)"}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "/api/accounts", strings.NewReader(tc.form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if got := accountRequestFromForm(r).SenderName; got != tc.want {
				t.Fatalf("sender name = %q, want %q", got, tc.want)
			}
		})
	}
}
