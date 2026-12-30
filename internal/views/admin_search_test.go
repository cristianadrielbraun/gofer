package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// A page added to the navigation without an entry fails here.
func TestAdminSearchFindsEveryPage(t *testing.T) {
	listed := map[string]bool{}
	for _, entry := range adminSearchEntries {
		if _, _, ok := adminSearchPage(entry.section); !ok {
			t.Errorf("%s isn't in the navigation", entry.section)
		}
		if entry.title == "" && entry.name == "" {
			listed[entry.section] = true
		}
	}
	for _, group := range append(adminNavigation, adminNavGroup{items: []adminNavItem{adminAccountNavItem}}) {
		for _, item := range group.items {
			if !listed[item.section] {
				t.Errorf("%s has no entry in adminSearchEntries", item.section)
			}
		}
	}
}

func TestAdminSearchTextIsTranslated(t *testing.T) {
	for _, entry := range adminSearchEntries {
		for _, key := range []string{entry.title, entry.description, entry.card, entry.words} {
			if key != "" && !i18n.Has(key) {
				t.Errorf("%s/%s: %s has no text", entry.section, entry.anchor, key)
			}
		}
	}
	data := AdminSearchData{
		Policies:      []AdminSearchPolicy{{Key: "auth.mfa_required", TabLabel: "Seguridad", Title: "Inicio de sesión en dos pasos"}},
		Configuration: []models.ConfigSetting{{Name: "GOFER_ADDR", Group: models.ConfigGroupServer}},
	}
	var out bytes.Buffer
	if err := AdminSearchResults(data).Render(i18n.WithLocale(context.Background(), "es"), &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{">Usuarios</span>", "Política predeterminada › Seguridad", `href="/admin/policies/default#auth-mfa-required"`, "Configuración › Servidor", `data-admin-navigation-label="Usuarios"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the results are missing %s", want)
		}
	}
}

// The console has the field twice, for its sidebar and for phones, each with
// its own list.
func TestAdminShellHasSearch(t *testing.T) {
	var out bytes.Buffer
	if err := AdminShell(AdminShellPage{Section: AdminSectionUsers, Content: adminEmptyState("Nothing here.")}).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	page := out.String()
	for _, id := range []string{"admin-search", "admin-search-phone"} {
		if strings.Count(page, `id="`+id+`"`) != 1 || strings.Count(page, `id="`+id+`-results"`) != 1 || !strings.Contains(page, `aria-controls="`+id+`-results"`) {
			t.Errorf("%s isn't there once, with its results", id)
		}
	}
	if strings.Count(page, `data-settings-search-source="`+AdminSearchPath+`"`) != 2 || !strings.Contains(page, "settings-search.js") {
		t.Error("the search fields can't load their list")
	}
}
