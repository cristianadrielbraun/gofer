package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

func TestMailListTitleNamesTheOpenFolder(t *testing.T) {
	accounts := []models.Account{
		{ID: "home", Folders: []models.Folder{{ID: "home-sent", Name: "Sent", Role: "sent"}}},
		{ID: "work", Folders: []models.Folder{
			{ID: "work-projects", Name: "Projects", Role: "custom", Children: []models.Folder{{ID: "work-bills", Name: "Bills & invoices", Role: "custom"}}},
			{ID: "work-old", Name: "Old lists", Role: "custom", Hidden: true},
		}},
	}
	for _, test := range []struct{ folderID, english, spanish string }{
		{"inbox", "Inbox", "Recibidos"},
		{"scheduled", "Scheduled", "Programados"},
		{"home-sent", "Sent", "Enviados"},
		{"work-projects", "Projects", "Projects"},
		{"work-bills", "Bills &amp; invoices", "Bills &amp; invoices"},
		{"work-old", "Old lists", "Old lists"},
	} {
		for language, want := range map[string]string{"en": test.english, "es": test.spanish} {
			ctx := i18n.WithLocale(context.Background(), i18n.Locale(language))
			var buf bytes.Buffer
			if err := MailListHeader(accounts, test.folderID, 2, models.EmailFilters{}).Render(ctx, &buf); err != nil {
				t.Fatal(err)
			}
			title, _, _ := strings.Cut(buf.String(), "</h2>")
			if !strings.HasSuffix(title, ">"+want) || !strings.Contains(title, `data-mail-folder-default-name="`+want+`"`) {
				t.Errorf("%s in %s: got %s, want the title %q", test.folderID, language, title, want)
			}
		}
	}
}
