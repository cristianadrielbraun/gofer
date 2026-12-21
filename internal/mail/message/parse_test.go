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
	if !strings.Contains(fallback, "First &amp; second\nNext line\n- A list item\nChart\nConfirm &lt;https://example.test/confirm&gt;") {
		t.Fatalf("HTML fallback lost readable text: %q", fallback)
	}
	for _, excluded := range []string{"Hidden", "ignore()", "<img", "https://example.test/pixel", "<a"} {
		if strings.Contains(fallback, excluded) {
			t.Errorf("HTML fallback includes %q: %q", excluded, fallback)
		}
	}
}
