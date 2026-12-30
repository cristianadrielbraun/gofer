package views

import (
	"context"
	"io"
	"regexp"
	"strings"

	"github.com/a-h/templ"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
)

var linkedTextURL = regexp.MustCompile(`(?i)https?://[^\s<>"']+`)

// linkedText writes plain text with its web addresses as links, each showing
// the address it opens. It's written here and not in a templ, which would
// add spaces around the links.
func linkedText(text string) templ.Component {
	return templ.ComponentFunc(func(_ context.Context, w io.Writer) error {
		var out strings.Builder
		rest := 0
		for _, at := range linkedTextURL.FindAllStringIndex(text, -1) {
			shown := trimLinkedURL(text[at[0]:at[1]])
			href := calendar.SafeMeetingURL(shown)
			if href == "" {
				continue
			}
			out.WriteString(templ.EscapeString(text[rest:at[0]]))
			out.WriteString(`<a href="` + templ.EscapeString(href) + `" target="_blank" rel="noopener noreferrer" class="break-all underline underline-offset-4">` + templ.EscapeString(shown) + `</a>`)
			rest = at[0] + len(shown)
		}
		out.WriteString(templ.EscapeString(text[rest:]))
		_, err := io.WriteString(w, out.String())
		return err
	})
}

// trimLinkedURL takes off the punctuation of the sentence around an
// address, such as the comma after it. A closing parenthesis stays when the
// address has the one that opens it.
func trimLinkedURL(address string) string {
	for address != "" {
		last := address[len(address)-1]
		if strings.IndexByte(".,;:!?", last) < 0 && (last != ')' || strings.Count(address, ")") <= strings.Count(address, "(")) {
			break
		}
		address = address[:len(address)-1]
	}
	return address
}
