package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Default policy's Sign-in page and help tab writes the server's name,
// the sign-in message and the support link in their rows. Text the
// setting doesn't take is refused, saying why, and empty text takes it
// back to none.
func TestDefaultPolicyBrandingTextInRows(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	tabPath := views.AdminDefaultPolicyTabPath(views.AdminPolicyTabBranding)
	tab := func() string {
		t.Helper()
		return getSecuritySettingsPath(t, stack, tabPath, sessionCookie).Body.String()
	}
	shown := tab()
	if !strings.Contains(getSecuritySettingsPath(t, stack, views.AdminDefaultPolicyPath, sessionCookie).Body.String(), `href="`+tabPath+`"`) {
		t.Fatal("the Default policy has no Sign-in page and help tab")
	}
	if row := policyRow(t, shown, policy.ServerName.Key); !strings.Contains(row, `data-admin-policy-text`) || !strings.Contains(row, `maxlength="60"`) || !strings.Contains(row, `<input`) {
		t.Fatalf("the server name row = %q", row)
	}
	if row := policyRow(t, shown, policy.SignInMessage.Key); !strings.Contains(row, `<textarea`) || !strings.Contains(row, `maxlength="500"`) {
		t.Fatalf("the sign-in message row = %q", row)
	}
	if row := policyRow(t, shown, policy.SupportLink.Key); !strings.Contains(row, `placeholder="https://help.example.com or help@example.com"`) {
		t.Fatalf("the support link row = %q", row)
	}
	// A setting written in its row has no dialog.
	if dialog := getSecuritySettingsPath(t, stack, views.AdminPolicySettingPath(policy.ServerName.Key), sessionCookie); dialog.Code != http.StatusNotFound {
		t.Fatalf("the server name dialog = %d, want none", dialog.Code)
	}

	send := func(key, value string) *httptest.ResponseRecorder {
		t.Helper()
		form := formFields(t, tab(), `data-admin-policy-inline="`+key+`"`)
		form.Set("value", value)
		return postSecuritySettings(t, stack, views.AdminPolicySettingPath(key), form, sessionCookie)
	}
	for _, step := range []struct{ key, value, stored string }{
		{policy.ServerName.Key, "  Example Co. mail ", `"Example Co. mail"`},
		{policy.SignInMessage.Key, "Maintenance on Saturday.\r\nUse your work username.", `"Maintenance on Saturday.\nUse your work username."`},
		{policy.SupportLink.Key, "help@example.com", `"help@example.com"`},
	} {
		if saved := send(step.key, step.value); saved.Code != http.StatusSeeOther {
			t.Fatalf("%s = %d", step.key, saved.Code)
		}
		if stored := storedPolicyValue(t, db, policy.DefaultID, step.key); stored != step.stored {
			t.Fatalf("%s stored %s, want %s", step.key, stored, step.stored)
		}
	}
	if row := policyRow(t, tab(), policy.ServerName.Key); !strings.Contains(row, `data-admin-policy-current="Example Co. mail"`) || !strings.Contains(row, `value="Example Co. mail"`) {
		t.Fatalf("after saving, the server name row = %q", row)
	}

	// An address that isn't https is refused, saying why, and the link
	// stays as it was.
	refused := send(policy.SupportLink.Key, "http://help.example.com")
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("an http link = %d", refused.Code)
	}
	page := refused.Body.String()
	if !strings.Contains(page, "Enter a web address starting with https://, or an email address.") {
		t.Fatalf("the refusal doesn't say why: %q", page)
	}
	if stored := storedPolicyValue(t, db, policy.DefaultID, policy.SupportLink.Key); stored != `"help@example.com"` {
		t.Fatalf("after the refusal the link is %s", stored)
	}

	// Emptying the name takes it back to none.
	if saved := send(policy.ServerName.Key, "  "); saved.Code != http.StatusSeeOther {
		t.Fatalf("emptying the name = %d", saved.Code)
	}
	if stored := storedPolicyValue(t, db, policy.DefaultID, policy.ServerName.Key); stored != "" {
		t.Fatalf("after emptying it the name is %s", stored)
	}

	// Named policies don't have the tab: these are for the whole server.
	if _, err := db.Write().ExecContext(t.Context(), `INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('p-office', 'Office', 'office', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	named := getSecuritySettingsPath(t, stack, views.AdminPolicyPath("p-office", views.AdminPolicyTabSecurity), sessionCookie).Body.String()
	if strings.Contains(named, views.AdminPolicyTabBranding) || strings.Contains(named, policy.ServerName.Key) {
		t.Fatal("a named policy offers the server-wide sign-in page settings")
	}
}
