package views

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"golang.org/x/net/html"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// In a low window the account wizard's steps get smaller and scroll, and its
// title, buttons and the notice about missing passwords keep their height. The
// rows are set by position, so they have to match the dialog's parts. The
// notice had no row of its own and took the steps', which squashed it and let
// its text run over the form.
func TestAccountWizardStepsAreTheRowThatGivesWay(t *testing.T) {
	const (
		panelRule  = `.account-wizard-dialog [data-slot="dialog-panel"]`
		noticeRule = panelRule + `:has(> [data-edit-account-reconnect-pending]:not([hidden]))`
	)
	edit := models.EditAccountData{AccountID: "acc-1", Provider: "imap", AuthMethod: "plain", EmailAddress: "robin@example.com"}
	imported := edit
	imported.ReconnectPending = true
	imported.ReconnectNeeds = []string{reconnectMail, reconnectCalendar}

	rows := accountWizardRows(t)
	for name, tc := range map[string]struct {
		dialog templ.Component
		notice bool
	}{
		"add":                    {dialog: AddAccountDialog()},
		"edit":                   {dialog: EditAccountDialog(edit)},
		"edit, passwords needed": {dialog: EditAccountDialog(imported), notice: true},
	} {
		t.Run(name, func(t *testing.T) {
			parts := accountWizardParts(t, tc.dialog)
			notice := slices.ContainsFunc(parts, func(n *html.Node) bool { return attr(n, "data-edit-account-reconnect-pending") })
			if notice != tc.notice {
				t.Fatalf("shows the notice = %v, want %v", notice, tc.notice)
			}
			want := rows[panelRule]
			if own, ok := rows[noticeRule]; ok && notice {
				want = own
			}
			if len(want) != len(parts) {
				t.Fatalf("the dialog has %d parts and rows for %d: %q", len(parts), len(want), want)
			}
			for i, part := range parts {
				steps := slices.Contains(strings.Fields(attrValue(part, "class")), "account-wizard-shell")
				if givesWay := want[i] == "minmax(0,1fr)"; givesWay != steps {
					t.Errorf("part %d (%s) gives way = %v, want %v", i+1, attrValue(part, "class"), givesWay, steps)
				}
			}
		})
	}
}

// accountWizardRows lists the row heights that the wizards' own styles set, by
// selector.
func accountWizardRows(t *testing.T) map[string][]string {
	t.Helper()
	var out bytes.Buffer
	if err := AddAccountDialog().Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	_, styles, _ := strings.Cut(out.String(), "<style>")
	styles, _, _ = strings.Cut(styles, "</style>")
	styles = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(styles, "")
	heights := regexp.MustCompile(`grid-template-rows:([^;}]+)`)
	rows := map[string][]string{}
	for _, rule := range regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`).FindAllStringSubmatch(styles, -1) {
		if set := heights.FindStringSubmatch(rule[2]); set != nil {
			rows[strings.TrimSpace(rule[1])] = strings.Fields(set[1])
		}
	}
	return rows
}

// accountWizardParts lists the parts of a wizard that take a row: all but its
// styles, the close button in the corner and what is hidden.
func accountWizardParts(t *testing.T, dialog templ.Component) []*html.Node {
	t.Helper()
	var out bytes.Buffer
	if err := dialog.Render(t.Context(), &out); err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(&out)
	if err != nil {
		t.Fatal(err)
	}
	var panel *html.Node
	for n := range doc.Descendants() {
		if attrValue(n, "data-slot") == "dialog-panel" {
			panel = n
			break
		}
	}
	if panel == nil {
		t.Fatal("the dialog has no panel")
	}
	var parts []*html.Node
	for n := range panel.ChildNodes() {
		if n.Type != html.ElementNode || n.Data == "style" || attrValue(n, "data-slot") == "dialog-close" ||
			attr(n, "hidden") || slices.Contains(strings.Fields(attrValue(n, "class")), "hidden") {
			continue
		}
		parts = append(parts, n)
	}
	return parts
}
