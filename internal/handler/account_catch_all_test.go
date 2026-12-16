package handler

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// Catch-all domains are set in the identities dialog, as typed, and refused
// with the reason when one isn't a domain, for another person's account, or
// for an account that sends only from the addresses its provider lists.
func TestAccountCatchAllDomainsInIdentitiesDialog(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	ctx := t.Context()
	account := map[string]string{"id": "victim-account"}

	rec := identityRequest(t, h, h.handleAccountIdentitiesPanel, http.MethodGet, "/", account, nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "data-account-catch-all-edit") {
		t.Fatalf("identities list = %d, want the catch-all row with its button: %q", rec.Code, rec.Body.String())
	}
	req := "/api/accounts/victim-account/identities/panel?catch_all=1"
	rec = identityRequest(t, h, h.handleAccountIdentitiesPanel, http.MethodGet, req, account, nil, true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "data-account-catch-all-form") {
		t.Fatalf("catch-all form = %d %q", rec.Code, rec.Body.String())
	}

	save := func(text string, owner bool) string {
		t.Helper()
		rec := identityRequest(t, h, h.handleSaveAccountCatchAllDomains, http.MethodPost, "/", account, url.Values{"catch_all_domains": {text}}, owner)
		if rec.Code != http.StatusOK && owner {
			t.Fatalf("save %q = %d %q", text, rec.Code, rec.Body.String())
		}
		if !owner && rec.Code != http.StatusNotFound {
			t.Fatalf("foreign save = %d, want 404", rec.Code)
		}
		return rec.Body.String()
	}
	if body := save("Robin.example, *@shop.example", true); strings.Contains(body, "data-account-catch-all-form") || !strings.Contains(body, "robin.example, shop.example") {
		t.Fatalf("saved list = %q", body)
	}
	if got, err := db.ChosenCatchAllDomains(ctx, "owner", "victim-account"); err != nil || !slices.Equal(got, []string{"robin.example", "shop.example"}) {
		t.Fatalf("stored domains = %v, %v", got, err)
	}
	body := save("robin.example, robin", true)
	if !strings.Contains(body, "data-account-catch-all-form") || !strings.Contains(body, "“robin” is not a domain name.") || !strings.Contains(body, `value="robin.example, robin"`) {
		t.Fatalf("invalid domain = %q", body)
	}
	save("mallory.example", false)
	if got, _ := db.ChosenCatchAllDomains(ctx, "owner", "victim-account"); !slices.Equal(got, []string{"robin.example", "shop.example"}) {
		t.Fatalf("domains after refused changes = %v", got)
	}

	// Gmail sends only from its own list, so the setting isn't offered.
	if _, err := db.Write().ExecContext(ctx, `UPDATE accounts SET provider = 'gmail' WHERE id = 'victim-account'`); err != nil {
		t.Fatal(err)
	}
	rec = identityRequest(t, h, h.handleSaveAccountCatchAllDomains, http.MethodPost, "/", account, url.Values{"catch_all_domains": {""}}, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("gmail save = %d, want 400", rec.Code)
	}
	rec = identityRequest(t, h, h.handleAccountIdentitiesPanel, http.MethodGet, "/", account, nil, true)
	if strings.Contains(rec.Body.String(), "data-account-catch-all") {
		t.Fatalf("gmail list shows the catch-all row: %q", rec.Body.String())
	}
}
