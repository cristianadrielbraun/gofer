package message

import (
	stdhtml "html"
	"strings"
	"testing"
)

func TestTextForReading(t *testing.T) {
	html := []byte(`<p>First &amp; second<br>Next line</p><ul><li>A list item</li></ul>
		<div hidden>Hidden</div><img src="https://example.test/pixel" alt="Chart">
		<script>ignore()</script><p><a href="https://example.test/confirm">Confirm</a></p>`)
	plain := string(TextForReading("First <and> second\n  Next line\nA list item\nConfirm", html))
	if !strings.Contains(plain, "First &lt;and&gt; second\n  Next line\n") || strings.Contains(plain, "Chart") {
		t.Fatalf("plain body = %q", plain)
	}
	fallback := string(TextForReading("", html))
	for _, want := range []string{
		"First &amp; second\nNext line\n\n- A list item\n\nChart\n\nConfirm &lt;",
		`<a href="https://example.test/confirm" target="_blank" rel="noopener noreferrer">https://example.test/confirm</a>&gt;`,
	} {
		if !strings.Contains(fallback, want) {
			t.Fatalf("HTML fallback lost %q: %q", want, fallback)
		}
	}
	for _, excluded := range []string{"Hidden", "ignore()", "<img", "https://example.test/pixel"} {
		if strings.Contains(fallback, excluded) {
			t.Errorf("HTML fallback includes %q: %q", excluded, fallback)
		}
	}
}

func TestTextForReadingHTMLTablesAndLinks(t *testing.T) {
	rich := []byte(`<table>
		<tr><th>Item</th><th>Quantity</th><th>Note</th></tr>
		<tr><td>Oranges<br>large</td><td></td><td>Ripe</td></tr>
		<tr hidden><td>Hidden row</td></tr>
	</table>
	<a href="https://actual.example/path?x=1&amp;y=2!">https://label.example/</a>
	<a href="javascript:alert(1)">Unsafe target</a>
	<a href="//example.test/offsite">Relative target</a>
	<img src="https://example.test/pixel" alt="Receipt"><p>&amp;lt;literal&amp;gt;</p>`)
	got := string(TextForReading("  Your email client does not support HTML.  ", rich))
	for _, want := range []string{
		"Item | Quantity | Note\nOranges large |  | Ripe",
		`href="https://label.example/" target="_blank" rel="noopener noreferrer">https://label.example/</a>`,
		`href="https://actual.example/path?x=1&amp;y=2!" target="_blank" rel="noopener noreferrer">https://actual.example/path?x=1&amp;y=2!</a>`,
		"Unsafe target",
		"Relative target",
		"Receipt",
		"&amp;lt;literal&amp;gt;",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("HTML fallback lost %q: %q", want, got)
		}
	}
	for _, excluded := range []string{"does not support HTML", "javascript:", "//example.test/offsite", "https://example.test/pixel", "Hidden row"} {
		if strings.Contains(got, excluded) {
			t.Errorf("HTML fallback includes %q: %q", excluded, got)
		}
	}
}

func TestTextForReadingNestedTableRows(t *testing.T) {
	rich := []byte(`<table>
		<tr><td>
			<p>Newsletter title</p>
			<table>
				<tr><th>Item</th><th>Price</th></tr>
				<tr><td>Button</td><td>$3</td></tr>
			</table>
			<p>Newsletter ending</p>
		</td></tr>
		<tr><td><p>First paragraph</p><p>Second paragraph</p></td></tr>
		<tr><td><ul><li>First list item</li><li>Second list item</li></ul></td></tr>
		<tr><td><h2>Heading</h2><div>First block</div><div>Last block</div></td></tr>
	</table>`)
	got := string(TextForReading("", rich))
	want := "Newsletter title\n\nItem | Price\nButton | $3\n\nNewsletter ending\n\n" +
		"First paragraph\n\nSecond paragraph\n\n- First list item\n- Second list item\n\nHeading\n\nFirst block\nLast block"
	if !strings.Contains(got, want) {
		t.Fatalf("newsletter lost row, paragraph or list boundaries: %q", got)
	}
}

func TestTextForReadingComparesAlternatives(t *testing.T) {
	const article = "The weekly report covers the team meeting, the delivery schedule, and the people who will handle the remaining tasks."
	const footer = "List settings and unsubscribe instructions."
	for _, plain := range []string{"This is an HTML email.", footer} {
		t.Run(plain, func(t *testing.T) {
			body := string(TextForReading(plain, []byte("<p>"+article+"</p><p>"+footer+"</p>")))
			if !strings.Contains(body, article) {
				t.Fatalf("HTML has substantial content missing from the plain alternative: %q", body)
			}
		})
	}

	rich := []byte(`<p><a href="https://example.test/` + strings.Repeat("tracking", 100) + `">Read</a></p>
		<p hidden>` + strings.Repeat("hidden", 100) + `</p>`)
	plain := "The next meeting is on Friday."
	body := string(TextForReading(plain, rich))
	if !strings.Contains(body, plain) || strings.Contains(body, "tracking") {
		t.Fatalf("invisible HTML and URL annotations displaced the plain alternative: %q", body)
	}
}

func TestTextForReadingPreservesInlineAndPreformattedSpacing(t *testing.T) {
	rich := []byte("<p>Hel<b>lo</b> <em>wor</em>ld!</p><pre>  first\n\n    second\n<code>last</code></pre><p>After</p>" +
		`<p>See<a href="https://example.test"> details</a>.</p><p><a href="https://example.test">Details<br></a>Next</p>`)
	body := string(TextForReading("", rich))
	const want = "Hello world!\n\n  first\n\n    second\nlast\n\nAfter"
	if !strings.Contains(body, want) || !strings.Contains(body, "See details &lt;<a") || !strings.Contains(body, "</a>&gt;\nNext") {
		t.Fatalf("text reader lost inline or preformatted whitespace: %q", body)
	}
}

func TestTextForReadingPlainLinksStayUnambiguous(t *testing.T) {
	got := string(TextForReading("(https://example.test/wiki/Page_(topic)).\nhttps://user@other.test/ and https://example.test/path?one=1&two=2.", nil))
	for _, want := range []string{
		`href="https://example.test/wiki/Page_(topic)" target="_blank" rel="noopener noreferrer">https://example.test/wiki/Page_(topic)</a>).`,
		"\nhttps://user@other.test/ and ",
		`href="https://example.test/path?one=1&amp;two=2" target="_blank" rel="noopener noreferrer">https://example.test/path?one=1&amp;two=2</a>.`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Plain reader lost %q: %q", want, got)
		}
	}
	if body := TextForReading(" \r\n", []byte("<p hidden>Hidden</p>")); len(body) != 0 {
		t.Errorf("Empty body = %q, want none", body)
	}
}

// readerLines returns the text shown for an HTML message, without the frame's
// markup.
func readerLines(plain, rich string) string {
	text := string(TextForReading(plain, []byte(rich)))
	text = strings.TrimSuffix(text[strings.Index(text, ">")+1:], "</pre>")
	return stdhtml.UnescapeString(text)
}

func TestTextForReadingFindsLettersMissingFromTheTextPart(t *testing.T) {
	const listFooter = "_______________________________________________\r\nClub mailing list -- club@lists.example.com\r\n" +
		"To unsubscribe send an email to club-leave@lists.example.com\r\nhttps://lists.example.com/club/\r\n"
	const letter = "The hall is closed on Thursday, so we meet at the library."
	const longText = letter + " Bring the red, green, blue, white, black and yellow forms along with every spare key, two lamps, some paper, pens, tape, plates and cups for lunch."
	for _, tc := range []struct {
		name, plain, rich, want string
	}{
		{"short letter behind a notice", "This is an HTML email.", "<p>Lunch on Friday?</p>", "Lunch on Friday?"},
		{"letter behind a list footer", listFooter, "<p>" + letter + "</p>", letter},
		{"two words behind a list footer", listFooter, "<p>Sounds good!</p>", "Sounds good!"},
		{"letter without spaces", "This is an HTML email.", "<p>星期五一起吃午饭吗？</p>", "星期五一起吃午饭吗？"},
		{"same letter in both", letter + "\n--\nAlex", "<p>" + letter + "</p><p>Alex</p>", letter + "\n--\nAlex"},
		{"letter sent as a picture", letter, `<img src="cid:a" alt="A picture of our letter for all members"><p>Unsubscribe</p>`, letter},
		{"long text beside a short HTML line", longText, "<p>View this message in your browser</p>", longText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := readerLines(tc.plain, tc.rich); got != tc.want {
				t.Errorf("shown text = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTextForReadingKeepsTheSendersLines(t *testing.T) {
	for _, tc := range []struct {
		name, rich, want string
	}{
		{"line breaks in a layout cell", "<table><tr><td>Hello Sam,<br><br>Your parcel is on its way.<br>It arrives on Monday.</td></tr></table>",
			"Hello Sam,\n\nYour parcel is on its way.\nIt arrives on Monday."},
		{"paragraphs", "<h1>News</h1><p>One</p>\n<p>Two<br></p><br><br><br><p>Three</p>", "News\n\nOne\n\nTwo\n\nThree"},
		{"a block for every line", "<div>Hi Sam,</div><div><br></div><div>Lunch?<br></div><div>Alex</div>", "Hi Sam,\n\nLunch?\nAlex"},
		{"a paragraph for every line", `<p class="MsoNormal">Hi Sam,</p><p class="MsoNormal">&nbsp;</p><p class="MsoNormal">Lunch?</p><p style="margin: 0">Alex</p>`,
			"Hi Sam,\n\nLunch?\nAlex"},
		{"a paragraph with space below", `<p style="margin:0 0 16px">One</p><p style="margin:0 0 16px">Two</p>`, "One\n\nTwo"},
		{"paragraphs in a list", "<p>Bring:</p><ul><li><p>Forms</p></li><li></li><li>Keys<ul><li>Hall</li></ul></li></ul><p>Thanks</p>",
			"Bring:\n\n- Forms\n- Keys\n- Hall\n\nThanks"},
		{"characters that only fill the preview", "<div>\u200c\u00a0\u200c\u00a0\u200c</div><p>Ma\u200cny</p>", "Ma\u200cny"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := readerLines("", tc.rich); got != tc.want {
				t.Errorf("shown text = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTextForReadingTellsDataRowsFromLayout(t *testing.T) {
	const long = "This story is far too long to share a line with the one beside it, as nobody could tell where one ends and the next begins."
	for _, tc := range []struct {
		name, rich, want string
	}{
		{"paragraphs in cells", `<table><tr><td><p>Item</p></td><td><p>Price</p></td></tr><tr><td><p>Lamp</p><p>Size M</p></td><td><div>$20</div></td></tr></table>`,
			"Item | Price\nLamp Size M | $20"},
		{"empty cells and corner", "<table><thead><tr><th></th><th>May</th><th>June</th></tr></thead><tbody><tr><td>Rent</td><td></td><td>$5</td></tr></tbody></table>",
			"| May | June\nRent |  | $5"},
		{"spacing columns", `<table><tr><td width="20">&nbsp;</td><td>Lamp</td><td>&nbsp;</td><td>$20</td></tr><tr><td colspan="3">Total</td><td>$20</td></tr></table>`,
			"Lamp | $20\nTotal | $20"},
		{"spacing around one column", `<table><tr><td>&nbsp;</td><td>Hello Sam,</td><td>&nbsp;</td></tr><tr><td height="20"></td></tr><tr><td></td><td>Bye</td></tr></table>`,
			"Hello Sam,\n\nBye"},
		{"two stories side by side", "<table><tr><td>One<br>" + long + "</td><td>Two<br>" + long + "</td></tr></table>",
			"One\n" + long + "\nTwo\n" + long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.TrimSpace(readerLines("", tc.rich)); got != tc.want {
				t.Errorf("shown text = %q, want %q", got, tc.want)
			}
		})
	}
}
