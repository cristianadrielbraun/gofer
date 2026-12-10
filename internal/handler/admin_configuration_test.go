package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Configuration page lists the settings the server handed over, under
// System in the console's navigation.
func TestAdminConfigurationPage(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	f.admin.SetConfiguration([]models.ConfigSetting{
		{Name: "GOFER_ADDR", Group: models.ConfigGroupServer, Value: "127.0.0.1:9191", FromEnvironment: true},
		{Name: "GOFER_SYNC_MAX_CONCURRENT", Group: models.ConfigGroupCapacity, Value: "16"},
	})
	response := f.request(views.AdminConfigurationPath)
	if response.Code != http.StatusOK {
		t.Fatalf("Configuration page = %d", response.Code)
	}
	body := strings.Join(strings.Fields(response.Body.String()), " ")
	for _, want := range []string{
		`data-admin-navigation-label="Configuration"`,
		`data-admin-configuration-setting="GOFER_ADDR"`, "127.0.0.1:9191",
		`data-admin-configuration-setting="GOFER_SYNC_MAX_CONCURRENT"`, "How many mailbox syncs run at once.",
		`href="/admin/system/health"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the Configuration page is missing %s", want)
		}
	}
}
