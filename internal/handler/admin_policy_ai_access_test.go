package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Default policy's Advanced tab shows AI access, not allowed until an
// administrator switches it on there.
func TestDefaultPolicyAllowsAIAccess(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	key := policy.AIAccess.Key
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyTabPath(views.AdminPolicyTabAdvanced), sessionCookie).Body.String()
	}
	shown := page()
	if row := policyRow(t, shown, key); !strings.Contains(row, "AI access") || !strings.Contains(row, `data-admin-policy-switch`) {
		t.Fatalf("the row = %q", row)
	}
	if got := policyRowValue(t, shown, key); got != "Not allowed" {
		t.Fatalf("before any change the row shows %q", got)
	}
	for _, step := range []struct{ value, shown string }{{"true", "Allowed"}, {"false", "Not allowed"}} {
		form := formFields(t, page(), `data-admin-policy-inline="`+key+`"`)
		form.Set("value", step.value)
		if saved := postSecuritySettings(t, stack, views.AdminPolicySettingPath(key), form, sessionCookie); saved.Code != http.StatusSeeOther {
			t.Fatalf("%s = %d %q", step.value, saved.Code, saved.Body.String())
		}
		if stored := storedPolicyValue(t, db, policy.DefaultID, key); stored != step.value {
			t.Fatalf("%s stored %s", step.value, stored)
		}
		if got := policyRowValue(t, page(), key); got != step.shown {
			t.Fatalf("%s shown as %q", step.value, got)
		}
	}
}

// A named policy can allow AI access for the people it's assigned to, or
// leave it to the policies after it.
func TestNamedPolicyAllowsAIAccess(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	key := policy.AIAccess.Key
	page := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", views.AdminPolicyTabAdvanced), sessionCookie).Body.String()
	}
	if got := policyRowValue(t, page(), key); got != "Not set" {
		t.Fatalf("the row = %q", got)
	}
	for _, step := range []struct{ value, shown string }{{"true", "Allowed"}, {"", "Not set"}} {
		form := formFields(t, page(), `data-admin-policy-inline="`+key+`"`)
		form.Set("value", step.value)
		if saved := postSecuritySettings(t, stack, views.AdminNamedPolicySettingPath("p-office", key), form, sessionCookie); saved.Code != http.StatusSeeOther {
			t.Fatalf("%q = %d %q", step.value, saved.Code, saved.Body.String())
		}
		if stored := storedPolicyValue(t, db, "p-office", key); stored != step.value {
			t.Fatalf("%q stored %s", step.value, stored)
		}
		if got := policyRowValue(t, page(), key); got != step.shown {
			t.Fatalf("%q shown as %q", step.value, got)
		}
	}
}
