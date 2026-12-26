package views

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

var (
	mailHeaderName = regexp.MustCompile(`<span class="mail-view-field-label hidden" data-mail-field="(\w+)">([^<]+)</span>`)
	mailHeaderLine = regexp.MustCompile(`class="mail-view-field[ "][^>]*data-mail-field="(\w+)"`)
)

// mailHeaderNames lists the names of a header's lines in order. Express puts a
// name beside its line by their field, so every name needs exactly one line.
func mailHeaderNames(t *testing.T, ctx context.Context, header templ.Component) string {
	t.Helper()
	var out bytes.Buffer
	if err := header.Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	var names, named, lines []string
	for _, m := range mailHeaderName.FindAllStringSubmatch(out.String(), -1) {
		named = append(named, m[1])
		names = append(names, m[2])
	}
	for _, m := range mailHeaderLine.FindAllStringSubmatch(out.String(), -1) {
		lines = append(lines, m[1])
	}
	if strings.Join(named, " ") != strings.Join(lines, " ") {
		t.Fatalf("the names are for %v, the lines are %v", named, lines)
	}
	return strings.Join(names, " ")
}

// Express shows the names of a message's header lines, "From:", "To:" and so
// on, for the lines the message has and no others.
func TestMessageHeaderNamesItsLines(t *testing.T) {
	ctx := context.Background()
	alex := models.Contact{Name: "Alex Rivera", Email: "alex@example.com"}
	sam := models.Contact{Name: "Sam Lee", Email: "sam@example.com"}
	jordan := models.Contact{Name: "Jordan Park", Email: "jordan@example.com"}
	plain := &models.Email{ID: "1", Subject: "Lunch on Friday?", From: alex, To: []models.Contact{sam}}
	full := &models.Email{ID: "2", Subject: "Lunch on Friday?", From: alex, To: []models.Contact{sam, jordan}, CC: []models.Contact{jordan}, BCC: []models.Contact{sam}}
	item := &models.ThreadItem{ID: "2", From: alex, To: full.To, CC: full.CC, BCC: full.BCC, FolderName: "Inbox", Labels: []models.Label{{Name: "Travel"}, {Name: "Work"}}}

	for name, tc := range map[string]struct {
		ctx    context.Context
		header templ.Component
		want   string
	}{
		"message":                      {ctx, MailViewSender(plain), "From: To: Date: Subject:"},
		"message with every line":      {ctx, MailViewSender(full), "From: To: Cc: Bcc: Date: Subject:"},
		"message in German":            {i18n.WithLocale(ctx, "de"), MailViewSender(full), "Von: An: CC: BCC: Datum: Betreff:"},
		"conversation":                 {ctx, MailViewThreadItemSender(full, item), "From: Folder: Tags: To: Cc: Bcc: Date:"},
		"conversation, sender only":    {ctx, MailViewThreadItemSender(full, &models.ThreadItem{ID: "3", From: alex}), "From: Date:"},
		"while the message is loading": {ctx, MailViewLoading(), "From: To: Date: Subject:"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := mailHeaderNames(t, tc.ctx, tc.header); got != tc.want {
				t.Fatalf("header names = %q, want %q", got, tc.want)
			}
		})
	}
}
