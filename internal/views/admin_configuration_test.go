package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

func renderAdminConfiguration(t *testing.T, ctx context.Context, settings []models.ConfigSetting) string {
	t.Helper()
	var out bytes.Buffer
	if err := AdminConfigurationPage(settings).Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(out.String()), " ")
}

// The page shows each setting's value or word, its source, and a link to
// the page that covers its group, only for administrators who can open it.
func TestAdminConfigurationPageShowsValuesSourcesAndLinks(t *testing.T) {
	settings := []models.ConfigSetting{
		{Name: "GOFER_BASE_URL", Group: models.ConfigGroupServer, Value: "https://mail.example.com", FromEnvironment: true},
		{Name: "GOFER_SHUTDOWN_TIMEOUT", Group: models.ConfigGroupServer, Value: "20s"},
		{Name: "GOFER_SETUP_TOKEN", Group: models.ConfigGroupServer, Word: models.ConfigValueNotSet},
		{Name: "GOFER_SECRET_KEY", Group: models.ConfigGroupServer, Word: models.ConfigValueSet, FromEnvironment: true},
		{Name: "GOFER_ALLOWED_CIDRS", Group: models.ConfigGroupNetwork, Word: models.ConfigValueAnyNetwork},
		{Name: "GOOGLE_OAUTH_CLIENT_ID", Group: models.ConfigGroupProviders, Word: models.ConfigValueNotSet},
	}
	body := renderAdminConfiguration(t, context.Background(), settings)
	for _, want := range []string{
		`data-admin-configuration-setting="GOFER_BASE_URL"`, "https://mail.example.com",
		"The address people open Gofer at.",
		"20s", "Any network", "Not set", "Set",
		"Gofer reads these when it starts.",
		`href="/admin/security/network"`, "Open Network",
		`href="/admin/security/sign-in-setup"`, "Open Sign-in",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page is missing %s", want)
		}
	}
	for _, unwanted := range []string{"admin.configuration.", `data-admin-configuration-group="capacity"`, `data-admin-configuration-group="troubleshooting"`} {
		if strings.Contains(body, unwanted) {
			t.Errorf("the page shows %s", unwanted)
		}
	}
	// Each row says where its value came from; "Not set" needs no badge.
	rows := map[string]string{}
	for _, part := range strings.Split(body, `data-admin-configuration-setting="`)[1:] {
		name, row, _ := strings.Cut(part, `"`)
		rows[name] = row
	}
	for name, want := range map[string]string{
		"GOFER_BASE_URL": "Environment", "GOFER_SECRET_KEY": "Environment",
		"GOFER_SHUTDOWN_TIMEOUT": "Default", "GOFER_ALLOWED_CIDRS": "Default",
		"GOFER_SETUP_TOKEN": "", "GOOGLE_OAUTH_CLIENT_ID": "",
	} {
		row := rows[name]
		for _, badge := range []string{"Environment", "Default"} {
			if has := strings.Contains(row, ">"+badge+"<") || strings.Contains(row, "> "+badge+" <"); has != (badge == want) {
				t.Errorf("%s shows the %s badge: %v, want %q", name, badge, has, want)
			}
		}
	}

	operator := WithAdminGrant(context.Background(), authz.Grant{Role: authz.RoleOperator, Scope: authz.ScopeEveryone})
	body = renderAdminConfiguration(t, operator, settings)
	if strings.Contains(body, "Open Network") || strings.Contains(body, "Open Sign-in") {
		t.Error("an operator, who can't open Network or Sign-in, is offered links to them")
	}
	if !strings.Contains(body, "https://mail.example.com") {
		t.Error("an operator doesn't see the settings")
	}
}
