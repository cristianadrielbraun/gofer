package message

import (
	"strings"
	"testing"
)

func TestGenerateSnippetPrefersPlainText(t *testing.T) {
	got := GenerateSnippet("Plain text body", []byte(`<html><body><p>HTML body</p></body></html>`))
	if got != "Plain text body" {
		t.Fatalf("GenerateSnippet() = %q, want %q", got, "Plain text body")
	}
}

func TestGenerateSnippetFallsBackToCleanHTML(t *testing.T) {
	html := []byte(`<!doctype html>
<html>
	<head>
		<style>body { color: red; } .preview { display: none; }</style>
		<script>alert("ignore")</script>
	</head>
	<body>
		<div hidden>Hidden text</div>
		<p>Hello&nbsp;<strong>there</strong>.</p>
		<p>Second line</p>
	</body>
</html>`)

	got := GenerateSnippet("", html)
	want := "Hello there. Second line"
	if got != want {
		t.Fatalf("GenerateSnippet() = %q, want %q", got, want)
	}
}

func TestGenerateSnippetCleansHTMLInPlainTextPart(t *testing.T) {
	text := `<html><head><style>body { color: red; }</style></head><body><p>Real message</p></body></html>`

	got := GenerateSnippet(text, nil)
	want := "Real message"
	if got != want {
		t.Fatalf("GenerateSnippet() = %q, want %q", got, want)
	}
}

func TestGenerateSnippetFallsBackWhenPlainTextIsCSS(t *testing.T) {
	text := `body { color: red; } .wrapper { display: block; }`
	html := []byte(`<html><body><p>Readable body</p></body></html>`)

	got := GenerateSnippet(text, html)
	want := "Readable body"
	if got != want {
		t.Fatalf("GenerateSnippet() = %q, want %q", got, want)
	}
}

func TestPreviewFromHTMLUsesImageAltText(t *testing.T) {
	got := PreviewFromHTML([]byte(`<p>Invoice attached <img src="cid:1" alt="PDF icon"></p>`))
	want := "Invoice attached PDF icon"
	if got != want {
		t.Fatalf("PreviewFromHTML() = %q, want %q", got, want)
	}
}

func TestTextFromHTMLReturnsCompleteVisibleText(t *testing.T) {
	longText := "Searchable opening " + strings.Repeat("content ", 40) + "deepbodytoken"
	html := []byte(`<html><head><style>.hidden { display: none; }</style><script>ignore()</script></head><body><p>` + longText + `</p></body></html>`)

	got := TextFromHTML(html)
	if !strings.Contains(got, "deepbodytoken") {
		t.Fatalf("TextFromHTML() truncated searchable content: %q", got)
	}
	if strings.Contains(got, "display: none") || strings.Contains(got, "ignore()") {
		t.Fatalf("TextFromHTML() included non-visible content: %q", got)
	}
}

func TestParseListID(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"List-Id: Corner Shop offers <offers.corner-shop.example>\r\n\r\n", "Corner Shop offers <offers.corner-shop.example>"},
		{"References: <a@example.test>\r\nList-Id: Corner Shop offers\r\n <offers.corner-shop.example>\r\n\r\n", "Corner Shop offers <offers.corner-shop.example>"},
		{"List-Id: =?UTF-8?Q?Caf=C3=A9_news?= <news.cafe.example>\r\n\r\n", "Café news <news.cafe.example>"},
		{"List-Id: <bare.list.example>\r\n", "<bare.list.example>"},
		{"In-Reply-To: <a@example.test>\r\n\r\n", ""},
	} {
		if got := ParseListID([]byte(tc.raw)); got != tc.want {
			t.Errorf("ParseListID(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestTextForReading(t *testing.T) {
	html := []byte(`<p>First &amp; second<br>Next line</p><ul><li>A list item</li></ul>
		<div hidden>Hidden</div><img src="https://example.test/pixel" alt="Chart">
		<script>ignore()</script><p><a href="https://example.test/confirm">Confirm</a></p>`)
	plain := string(TextForReading("Plain <text>\n  indented", html))
	if !strings.Contains(plain, "Plain &lt;text&gt;\n  indented") || strings.Contains(plain, "Next line") {
		t.Fatalf("plain body = %q", plain)
	}
	fallback := string(TextForReading("", html))
	for _, want := range []string{
		"First &amp; second\nNext line\n- A list item\nChart\nConfirm &lt;",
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

func TestHasUsefulTextPart(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{" \r\n", false},
		{"  YOUR email client does not\n support HTML!  ", false},
		{"Your email client does not support HTML. Here is the agenda.", true},
		{"...", true},
		{"An ordinary text alternative.", true},
	} {
		if got := HasUsefulTextPart(tc.text); got != tc.want {
			t.Errorf("HasUsefulTextPart(%q) = %v, want %v", tc.text, got, tc.want)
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
