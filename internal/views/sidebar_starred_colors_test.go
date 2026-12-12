package views

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// Unified's Starred, with flag colors in use, folds like a folder with
// subfolders: same row, same remembered state, and open while one of its
// colors is shown.
func TestSidebarStarredColorsFoldLikeAFolderWithSubfolders(t *testing.T) {
	starred := models.Folder{ID: "starred", Name: "Starred", Icon: "star", IsVirtual: true}
	colors := []keywords.FlagColor{keywords.FlagColorOrange, keywords.FlagColorBlue}
	render := func(activeFolder string, filters models.EmailFilters, settings map[string]string) string {
		t.Helper()
		var out bytes.Buffer
		if err := SidebarStarredColors(starred, activeFolder, filters, colors, settings).Render(t.Context(), &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	html := render("inbox", models.EmailFilters{}, map[string]string{"sidebar_folder_collapsed": `{"__unified__:starred":true}`})
	for _, want := range []string{
		`data-sidebar-folder="__unified__:starred" data-sidebar-folder-collapsed="true"`,
		`hx-get="/folder/starred"`,
		`data-sidebar-folder-row data-sidebar-folder-toggle="__unified__:starred"`,
		`aria-expanded="false"`,
		`data-mail-flag-color="orange"`,
		`data-mail-flag-color="blue"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("folded Starred missing %q: %s", want, html)
		}
	}
	if strings.Contains(html, "<details") || strings.Contains(html, "<summary") {
		t.Fatalf("Starred has an expand control of its own: %s", html)
	}

	html = render("search", models.EmailFilters{
		FlagColor:   keywords.FlagColorBlue,
		SearchScope: &models.MailSearchScope{Kind: models.MailSearchAll, ExcludeSpamTrash: true},
	}, map[string]string{"sidebar_folder_collapsed": `{"__unified__:starred":true}`})
	for _, want := range []string{
		`data-sidebar-folder="__unified__:starred" data-sidebar-folder-active data-sidebar-folder-collapsed="false"`,
		`aria-expanded="true"`,
		`aria-current="page"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("Starred showing a color missing %q: %s", want, html)
		}
	}
	if strings.Count(html, `aria-current="page"`) != 1 {
		t.Fatalf("more than one color marked as shown: %s", html)
	}
}
