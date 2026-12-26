package views

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"golang.org/x/net/html"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

func wizardAttr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

func wizardHasClass(n *html.Node, class string) bool {
	return slices.Contains(strings.Fields(wizardAttr(n, "class")), class)
}

// wizardFind lists the elements under n that match, leaving out what the add
// wizard hides for the kind of account being added (data-add-mode).
func wizardFind(n *html.Node, mode string, match func(*html.Node) bool) []*html.Node {
	var found []*html.Node
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode {
			continue
		}
		if modes := wizardAttr(c, "data-add-mode"); modes != "" && !slices.Contains(strings.Fields(modes), mode) {
			continue
		}
		if match(c) {
			found = append(found, c)
		}
		found = append(found, wizardFind(c, mode, match)...)
	}
	return found
}

func wizardText(n *html.Node, mode string) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		}
	}
	for _, e := range wizardFind(n, mode, func(*html.Node) bool { return true }) {
		for c := e.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.TextNode {
				b.WriteString(c.Data)
			}
		}
	}
	return strings.TrimSpace(b.String())
}

// wizardStepNames reads a step's number, name and description. The sidebar's
// buttons and the band's entries keep the last two in the same kind of box.
func wizardStepNames(t *testing.T, step *html.Node, number string, mode string) string {
	t.Helper()
	boxes := wizardFind(step, mode, func(n *html.Node) bool { return wizardHasClass(n, "min-w-0") })
	if len(boxes) != 1 {
		t.Fatalf("step %s has %d boxes with its name, want 1", number, len(boxes))
	}
	parts := []string{number}
	for c := boxes[0].FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			parts = append(parts, wizardText(c, mode))
		}
	}
	return strings.Join(parts, " | ")
}

// Express names the open step in a band across the top and hides the step's
// own heading, so the band needs an entry for every step an account has, in
// the sidebar's words.
func TestAccountWizardBandNamesEveryStep(t *testing.T) {
	edit := func(provider string) templ.Component {
		return EditAccountDialog(models.EditAccountData{AccountID: "acc-1", Provider: provider, AuthMethod: "plain", EmailAddress: "robin@example.com", IMAPHost: "imap.example.com"})
	}
	german := i18n.WithLocale(context.Background(), "de")
	for name, tc := range map[string]struct {
		ctx      context.Context
		dialog   templ.Component
		mode     string
		mail     int
		incoming string
	}{
		"add IMAP":           {dialog: AddAccountDialog(), mode: "generic", mail: 4, incoming: "1 | Incoming | IMAP settings"},
		"add iCloud":         {dialog: AddAccountDialog(), mode: "icloud", mail: 3, incoming: "1 | Mail sync | App-specific password"},
		"add JMAP":           {dialog: AddAccountDialog(), mode: "jmap", mail: 3, incoming: "1 | Server and login | JMAP"},
		"add IMAP in German": {ctx: german, dialog: AddAccountDialog(), mode: "generic", mail: 4},
		"edit IMAP":          {dialog: edit("imap"), mail: 4, incoming: "1 | Incoming | IMAP settings"},
		"edit iCloud":        {dialog: EditAccountDialog(iCloudEditData()), mail: 3, incoming: "1 | Mail sync | App-specific password"},
		"edit JMAP":          {dialog: edit("jmap"), mail: 3, incoming: "1 | Server and login | JMAP"},
		"edit Gmail":         {dialog: edit("gmail"), mail: 3, incoming: "1 | Mail sync | Gmail API"},
		"edit Outlook":       {dialog: edit("outlook"), mail: 3, incoming: "1 | Mail sync | Microsoft Graph"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := tc.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			var out bytes.Buffer
			if err := tc.dialog.Render(ctx, &out); err != nil {
				t.Fatal(err)
			}
			doc, err := html.Parse(&out)
			if err != nil {
				t.Fatal(err)
			}
			var sidebar, band, open []string
			for _, step := range wizardFind(doc, tc.mode, func(n *html.Node) bool { return wizardAttr(n, "data-account-wizard-step") != "" }) {
				sidebar = append(sidebar, wizardStepNames(t, step, wizardAttr(step, "data-account-wizard-step"), tc.mode))
			}
			for _, step := range wizardFind(doc, tc.mode, func(n *html.Node) bool { return wizardHasClass(n, "account-wizard-band-step") }) {
				number := wizardAttr(step, "data-wizard-section-steps")
				band = append(band, wizardStepNames(t, step, number, tc.mode))
				if wizardAttr(step, "data-active") == "true" {
					open = append(open, number)
				}
				if pictures := wizardFind(step, tc.mode, func(n *html.Node) bool { return n.Data == "svg" }); len(pictures) != 1 {
					t.Errorf("step %s has %d pictures in the band, want 1", number, len(pictures))
				}
			}
			if len(sidebar) != tc.mail+2 {
				t.Fatalf("the sidebar has steps %q, want %d for mail, and contacts and calendar", sidebar, tc.mail)
			}
			if !slices.Equal(band, sidebar) {
				t.Errorf("the band has %q, the sidebar %q", band, sidebar)
			}
			if tc.incoming != "" && band[1] != tc.incoming {
				t.Errorf("the band's second step is %q, want %q", band[1], tc.incoming)
			}
			// The wizard opens on its first step.
			if !slices.Equal(open, []string{"0"}) {
				t.Errorf("the band opens on steps %v, want the first", open)
			}
		})
	}
}

// Express shows a Cancel button beside both wizards' Back and Next. It stays
// out of the steps' own buttons, which the wizards swap and lay out per step.
func TestAccountWizardFootersEndWithCancel(t *testing.T) {
	for id, dialog := range map[string]templ.Component{
		"add-account-dialog":  AddAccountDialog(),
		"edit-account-dialog": EditAccountDialog(models.EditAccountData{AccountID: "acc-1", Provider: "imap", EmailAddress: "robin@example.com"}),
	} {
		var out bytes.Buffer
		if err := dialog.Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		doc, err := html.Parse(&out)
		if err != nil {
			t.Fatal(err)
		}
		cancels := wizardFind(doc, "generic", func(n *html.Node) bool {
			return slices.ContainsFunc(n.Attr, func(a html.Attribute) bool { return a.Key == "data-wizard-cancel" })
		})
		if len(cancels) != 1 {
			t.Fatalf("%s has %d Cancel buttons, want 1", id, len(cancels))
		}
		cancel := cancels[0]
		if got := wizardAttr(cancel, "data-templ-dialog-close"); got != id {
			t.Errorf("%s: Cancel closes %q", id, got)
		}
		if got := wizardText(cancel, "generic"); got != "Cancel" {
			t.Errorf("%s: Cancel says %q", id, got)
		}
		// Its box hides it in the other styles and on phones.
		if box := cancel.Parent; !wizardHasClass(box, "hidden") || !wizardHasClass(box.Parent, "account-wizard-card-footer") {
			t.Errorf("%s: Cancel is not in a hidden box of its own in the footer", id)
		}
	}
}

// The Next buttons of the add wizard always work, so pressing one can say what
// is missing, and its password fields start out empty: dots in one look like a
// password that is already there.
func TestAddAccountWizardSaysWhatIsMissing(t *testing.T) {
	ctx := i18n.WithLocale(context.Background(), "en")
	var out bytes.Buffer
	if err := AddAccountDialog().Render(ctx, &out); err != nil {
		t.Fatal(err)
	}
	doc, err := html.Parse(&out)
	if err != nil {
		t.Fatal(err)
	}
	footers := wizardFind(doc, "generic", func(n *html.Node) bool {
		return slices.Contains([]string{"0", "1", "2"}, wizardAttr(n, "data-wizard-footer-step"))
	})
	if len(footers) != 3 {
		t.Fatalf("%d footers for the account's own steps, want 3", len(footers))
	}
	for i, footer := range footers {
		buttons := wizardFind(footer, "generic", func(n *html.Node) bool { return n.Data == "button" })
		next := buttons[len(buttons)-1]
		if got, want := wizardAttr(next, "data-on-click"), fmt.Sprintf(`["wizardNext",%d]`, i+1); got != want {
			t.Errorf("Next of step %d runs %s, want %s", i, got, want)
		}
		if slices.ContainsFunc(next.Attr, func(a html.Attribute) bool { return a.Key == "disabled" }) {
			t.Errorf("Next of step %d is disabled", i)
		}
	}
	passwords := wizardFind(doc, "generic", func(n *html.Node) bool {
		return n.Data == "input" && wizardAttr(n, "type") == "password"
	})
	if len(passwords) != 2 {
		t.Fatalf("%d password fields, want IMAP's and SMTP's", len(passwords))
	}
	for _, field := range passwords {
		if hint := wizardAttr(field, "placeholder"); hint != "" {
			t.Errorf("%s has the placeholder %q", wizardAttr(field, "name"), hint)
		}
	}
}
