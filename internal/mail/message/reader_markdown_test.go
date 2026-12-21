package message

import (
	"strings"
	"testing"
)

func TestRenderReaderMarkdownFormatting(t *testing.T) {
	input := `<!DOCTYPE html><html><head><style>p { color: red }</style></head>
<body><h2>Weekly update</h2><p style="color: red"><a href="https://example.com/">Project</a></p>
<ul><li>First item</li></ul>
<table><tr><th>Owner</th></tr><tr><td>Riley</td></tr></table>
<script>hiddenScript()</script></body></html>`
	got, err := RenderReaderMarkdown(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<h2>Weekly update</h2>`, `<a href="https://example.com/">Project</a>`, `<li>First item</li>`, `<th>Owner</th>`, `<td>Riley</td>`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	for _, unwanted := range []string{"hiddenScript", "color: red", "<style", "<script"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("unexpected %q in %s", unwanted, got)
		}
	}
}

func TestRenderReaderMarkdownImagesUseReaderPolicy(t *testing.T) {
	input := `<p><img alt="Menu [Monday]" data-remote-src="https://example.com/menu(a).png?a=1&amp;b=2" srcset="https://example.com/other.png 2x">
<img alt="Logo" src="cid:logo@example.com"><img alt="Old mail" data-removed-src="https://example.com/old.png">
![injected](https://example.com/untrusted.png)</p>`
	body := RewriteCIDReferences(SanitizeHTML([]byte(input)), map[string]string{
		"logo@example.com": "/api/inline-content/123/logo@example.com",
	})
	rendered, err := RenderReaderMarkdown(string(body))
	if err != nil {
		t.Fatal(err)
	}
	blocked := SanitizeHTML([]byte(rendered))
	if got := strings.Count(string(blocked), "<img "); got != 3 {
		t.Fatalf("got %d images in %s", got, blocked)
	}
	for _, want := range []string{`alt="Menu [Monday]"`, `data-remote-src="https://example.com/menu(a).png?a=1&amp;b=2"`, `src="/api/inline-content/123/logo@example.com"`, `data-removed-src="https://example.com/old.png"`} {
		if !strings.Contains(string(blocked), want) {
			t.Errorf("missing %q in %s", want, blocked)
		}
	}
	restored := RestoreRemoteContent(blocked, func(remoteURL string) string {
		return "/remote-image?url=" + remoteURL
	})
	if !strings.Contains(string(restored), `src="/remote-image?url=https://example.com/menu(a).png?a=1&amp;b=2"`) {
		t.Errorf("original remote image was not restored through the proxy: %s", restored)
	}
}

func TestRenderReaderMarkdownPlainFallback(t *testing.T) {
	got, err := RenderReaderMarkdown("<pre># Heading\n&lt;script&gt;\n![alt](https://example.com/image.png)</pre>")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "# Heading\n&lt;script&gt;\n![alt](https://example.com/image.png)") || strings.Contains(got, "<img ") {
		t.Errorf("plain text did not remain literal: %s", got)
	}
}
