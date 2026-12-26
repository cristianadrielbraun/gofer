package views

import (
	"bytes"
	"testing"

	"github.com/a-h/templ"
	"github.com/cristianadrielbraun/gofer/internal/models"
	htmlnode "golang.org/x/net/html"
)

// On phones the reader covers the list whenever one of its children lacks
// data-mail-view-empty (input.css and mobile-nav.js), so with no contact open
// every child must carry it. The loading skeleton's template once sat in the
// reader, which kept the empty pane over the contact list. It still has to
// come with the page and with a switch to Contacts, where app.js finds it.
func TestContactsReaderWithNothingOpenHoldsOnlyTheEmptyPane(t *testing.T) {
	for name, page := range map[string]templ.Component{
		"page":   ContactsPage(nil, nil, nil, false, false, models.ContactFilters{}, 0, nil, nil),
		"switch": ContactsAppPartial(nil, nil, nil, nil, false, false, models.ContactFilters{}, 0, nil),
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := page.Render(t.Context(), &out); err != nil {
				t.Fatal(err)
			}
			doc, err := htmlnode.Parse(&out)
			if err != nil {
				t.Fatal(err)
			}
			var readers, skeletons []*htmlnode.Node
			var walk func(*htmlnode.Node)
			walk = func(n *htmlnode.Node) {
				if n.Type == htmlnode.ElementNode {
					if hasHTMLAttr(n, "data-mail-reader") {
						readers = append(readers, n)
					}
					if n.Data == "template" && hasHTMLAttr(n, "data-contact-detail-skeleton") {
						skeletons = append(skeletons, n)
					}
				}
				for c := n.FirstChild; c != nil; c = c.NextSibling {
					walk(c)
				}
			}
			walk(doc)
			if len(readers) != 1 {
				t.Fatalf("found %d readers, want 1", len(readers))
			}
			for c := readers[0].FirstChild; c != nil; c = c.NextSibling {
				if c.Type == htmlnode.ElementNode && !hasHTMLAttr(c, "data-mail-view-empty") {
					t.Errorf("reader child <%s> has no data-mail-view-empty, so phones cover the list with it", c.Data)
				}
			}
			if len(skeletons) != 1 {
				t.Errorf("found %d contact skeleton templates, want 1", len(skeletons))
			}
		})
	}
}

func hasHTMLAttr(node *htmlnode.Node, key string) bool {
	for _, attr := range node.Attr {
		if attr.Key == key {
			return true
		}
	}
	return false
}
