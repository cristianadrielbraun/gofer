package message

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

var sanitizerAttacks = map[string]string{
	"slash-separated handler":   `<img/src=x/onerror=alert(1)>`,
	"svg animation handler":     `<svg><animate onbegin=alert(1) attributeName=x dur=1s></svg>`,
	"entity-encoded scheme":     `<a href="java&#115;cript:alert(1)">x</a>`,
	"unquoted script link":      `<a href=javascript:alert(1)>x</a>`,
	"whitespace in scheme":      "<a href=\"java\nscript:alert(1)\">x</a>",
	"vbscript link":             `<a href="vbscript:msgbox(1)">x</a>`,
	"data html link":            `<a href="data:text/html,<script>alert(1)</script>">x</a>`,
	"nested script":             `<scr<script>ipt>alert(1)</script>`,
	"script":                    `<script>alert(1)</script>`,
	"svg script":                `<svg><script>alert(1)</script></svg>`,
	"svg style breakout":        `<svg><style><img src=x onerror=alert(1)></style></svg>`,
	"math style breakout":       `<math><mtext><table><mglyph><style><img src=x onerror=alert(1)></style></mglyph></table></mtext></math>`,
	"noscript breakout":         `<noscript><p title="</noscript><img src=x onerror=alert(1)>"></noscript>`,
	"iframe srcdoc":             `<iframe srcdoc="<script>alert(1)</script>"></iframe>`,
	"object":                    `<object data="https://track.example/x.swf"></object>`,
	"embed":                     `<embed src="https://track.example/x.swf">`,
	"form":                      `<form action="https://evil.example/"><input name=p><button formaction="https://evil.example/">Go</button></form>`,
	"base":                      `<base href="https://evil.example/">`,
	"meta refresh":              `<meta http-equiv="refresh" content="0;url=https://evil.example">`,
	"stylesheet link":           `<link rel=stylesheet href="https://track.example/a.css">`,
	"comment":                   `<!--<img src=x onerror=alert(1)>-->`,
	"relative link to Gofer":    `<a href="/settings">x</a>`,
	"svg remote image":          `<svg><image href="https://track.example/p.gif"/></svg>`,
	"svg javascript link":       `<svg><a xlink:href="javascript:alert(1)"><text>x</text></a></svg>`,
	"mathml href":               `<math href="javascript:alert(1)"><mi>x</mi></math>`,
	"traversal in Gofer path":   `<img src="/api/inline-content/../../settings">`,
	"encoded traversal":         `<img src="/api/inline-content/%2e%2e/%2e%2e/settings">`,
	"spoofed remote marker":     `<img src="" data-remote-src="javascript:alert(1)">`,
	"spoofed restorable marker": `<div data-gofer-remote-onclick="alert(1)" data-gofer-remote-href="https://evil.example/">x</div>`,
	"named image clobbering":    `<img name="querySelectorAll" src="cid:a">`,
	"link target":               `<a href="https://example.com/" target="_top">x</a>`,
}

// Tracking and remote loads that must be marked, never left loadable.
var sanitizerRemoteLoads = map[string]string{
	"img src":         `<img src="https://track.example/p.gif">`,
	"unquoted src":    `<img src=https://track.example/p.gif>`,
	"srcset":          `<img srcset="https://track.example/p.gif 1x">`,
	"background":      `<table background="https://track.example/bg.gif"><tr><td>x</td></tr></table>`,
	"import":          `<style>@import "https://track.example/a.css";</style>`,
	"protocol url":    `<div style="background:url(//track.example/p.gif)">x</div>`,
	"style url":       `<style>body{background:url('https://track.example/p.gif')}</style>`,
	"poster":          `<video poster="https://track.example/p.gif"></video>`,
	"picture source":  `<picture><source srcset="https://track.example/p.gif"><img src="cid:a"></picture>`,
	"image input":     `<input type=image src="https://track.example/p.gif">`,
	"font face":       `<style>@font-face{font-family:x;src:url(https://track.example/f.woff)}</style>`,
	"uppercase http":  `<img src="HTTPS://track.example/p.gif">`,
	"whitespace host": "<img src=\" \thttps://track.example/p.gif\">",

	"escaped url":           `<div style="background:u\72l(https://track.example/p.gif)">x</div>`,
	"escaped address":       `<div style="background:\75 \52 \6c('\68 ttps\3a//track.example/p.gif')">x</div>`,
	"image-set":             `<div style="background:image-set('https://track.example/p.gif' 1x)">x</div>`,
	"prefixed image-set":    `<div style="background:-webkit-image-set(&quot;https://track.example/p.gif&quot; 1x)">x</div>`,
	"escaped image-set":     `<style>p{background:image\2dset("https://track.example/p.gif" type("image/png") 1x)}</style>`,
	"src function":          `<style>p{background:src("https://track.example/p.gif")}</style>`,
	"url with options":      `<style>p{background:url("https://track.example/p.gif" crossorigin(anonymous))}</style>`,
	"unclosed url":          `<style>p{background:url(https://track.example/p.gif</style>`,
	"unclosed quoted url":   `<style>p{background:url("https://track.example/p.gif</style>`,
	"import without space":  `<style>@import"https://track.example/a.css";</style>`,
	"import after comment":  `<style>@import/* a */"https://track.example/a.css";</style>`,
	"escaped import":        `<style>@\69mport 'https://track.example/a.css';</style>`,
	"url after quoted text": `<style>p::after{content:"a) url(b";background:url(https://track.example/p.gif)}</style>`,
	"url after comment":     `<style>p{/* url( " */background:url(https://track.example/p.gif)}</style>`,
	"comment in svg style":  `<svg><style>p{background:u<!-- a -->rl(https://track.example/p.gif)}</style></svg>`,
	"element in svg style":  `<svg><style>p{background:u<g></g>rl(https://track.example/p.gif)}</style></svg>`,
	"mark in the message":   `<div style="background:url(gofer-remote:https://track.example/p.gif)">x</div>`,
}

// assertInert parses the output the way a browser would and fails on anything
// that runs code or loads from the web.
func assertInert(t *testing.T, name, output string) {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(output))
	if err != nil {
		t.Fatalf("%s: parse output: %v", name, err)
	}
	for n := range doc.Descendants() {
		if n.Type == html.TextNode && n.Parent != nil && n.Parent.Data == "style" && strings.Contains(strings.ToLower(n.Data), "url(\"http") {
			t.Errorf("%s: style loads from the web: %q", name, output)
		}
		if n.Type != html.ElementNode {
			continue
		}
		switch strings.ToLower(n.Data) {
		case "script", "iframe", "object", "embed", "form", "base", "meta", "link", "animate", "set", "noscript":
			t.Errorf("%s: kept <%s>: %q", name, n.Data, output)
		}
		for _, a := range n.Attr {
			key, value := strings.ToLower(a.Key), strings.ToLower(cleanURL(a.Val))
			switch {
			case strings.HasPrefix(key, "on"):
				t.Errorf("%s: kept handler %s: %q", name, a.Key, output)
			case strings.Contains(value, "javascript:"), strings.Contains(value, "vbscript:"), strings.HasPrefix(value, "data:text"):
				t.Errorf("%s: kept script URL in %s: %q", name, a.Key, output)
			case (key == "src" || key == "srcset" || key == "background" || key == "poster" || key == "href" && n.Data != "a") && (strings.Contains(value, "track.example") || strings.Contains(value, "..") || strings.Contains(value, "%2e")):
				t.Errorf("%s: %s still loads %q: %q", name, a.Key, a.Val, output)
			case key == "style" && strings.Contains(value, "url(\"http"):
				t.Errorf("%s: style attribute loads from the web: %q", name, output)
			case key == "href" && n.Data == "a" && strings.HasPrefix(value, "/"):
				t.Errorf("%s: kept a link to Gofer's own address: %q", name, output)
			case key == "name" && n.Data == "img", key == "target", key == "formaction", key == "action":
				t.Errorf("%s: kept %s: %q", name, a.Key, output)
			case strings.HasPrefix(key, remoteAttrPrefix) && !restorableRemoteAttributes[strings.TrimPrefix(key, remoteAttrPrefix)]:
				t.Errorf("%s: kept a marker that restores %s: %q", name, a.Key, output)
			}
		}
	}
}

// An SVG link can lead only to a place in the message: anywhere else would
// open inside the message's frame, as only HTML links open in a new tab. An
// image map's links stay, and open in a new tab like other links.
func TestSanitizeHTMLKeepsSVGLinksInsideTheMessage(t *testing.T) {
	for input, want := range map[string]string{
		`<svg><a xlink:href="https://example.com/"><text>x</text></a></svg>`:      `<svg><a><text>x</text></a></svg>`,
		`<svg><a href="https://example.com/"><text>x</text></a></svg>`:            `<svg><a><text>x</text></a></svg>`,
		`<svg><a href="data:image/svg+xml,&lt;svg/&gt;"><text>x</text></a></svg>`: `<svg><a><text>x</text></a></svg>`,
		`<svg><a xlink:href="#part"><text>x</text></a></svg>`:                     `<svg><a href="#part"><text>x</text></a></svg>`,
		`<map name="m"><area href="https://example.com/" shape="rect"></map>`:     `<map name="m"><area href="https://example.com/" shape="rect"/></map>`,
	} {
		if got := string(SanitizeHTML([]byte(input))); got != want {
			t.Errorf("SanitizeHTML(%s) = %s, want %s", input, got, want)
		}
	}
}

func TestSanitizeHTMLRemovesCode(t *testing.T) {
	for name, input := range sanitizerAttacks {
		out := string(SanitizeHTML([]byte(input)))
		assertInert(t, name, out)
		// Bodies are sanitized again after translation, and a browser may
		// parse the output differently from the input, so a second pass
		// must find nothing to undo either.
		assertInert(t, name+" (second pass)", string(SanitizeHTML([]byte(out))))
	}
}

func TestSanitizeHTMLMarksRemoteContent(t *testing.T) {
	for name, input := range sanitizerRemoteLoads {
		out := string(SanitizeHTML([]byte(input)))
		assertInert(t, name, out)
		if !IsRemoteImagesBlocked(out) {
			t.Errorf("%s: remote content not reported as blocked: %q", name, out)
		}
		restored := string(RestoreRemoteContent([]byte(out), func(u string) string { return u }))
		if !strings.Contains(strings.ToLower(restored), "https://track.example/") || IsRemoteImagesBlocked(strings.ReplaceAll(restored, remoteMarkerAttr+`=""`, "")) {
			t.Errorf("%s: restoring did not bring the remote content back: %q", name, restored)
		}
		var loaded []string
		relayed := string(RestoreRemoteContent([]byte(out), func(u string) string {
			loaded = append(loaded, u)
			return "/relay?n=1&amp=2"
		}))
		if len(loaded) == 0 || strings.Contains(strings.ToLower(relayed), "track.example") || !strings.Contains(relayed, "/relay?n=1&amp") {
			t.Errorf("%s: restoring did not send the remote content through the relay: %q", name, relayed)
		}
		for _, u := range loaded {
			if !strings.HasPrefix(strings.ToLower(u), "https://track.example/") {
				t.Errorf("%s: relay was asked for %q", name, u)
			}
		}
		if again := string(SanitizeHTML([]byte(out))); again != out {
			t.Errorf("%s: second pass changed %q to %q", name, out, again)
		}
	}
}

func TestSanitizeHTMLKeepsOrdinaryMail(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"formatting", `<p class="intro" style="color:#333;font-size:14px">Hello <b>there</b>, <i>friend</i></p>`, `<p class="intro" style="color:#333;font-size:14px">Hello <b>there</b>, <i>friend</i></p>`},
		{"layout table", `<table width="600" cellpadding="0" bgcolor="#ffffff" align="center"><tr><td valign="top">x</td></tr></table>`, `<table width="600" cellpadding="0" bgcolor="#ffffff" align="center"><tbody><tr><td valign="top">x</td></tr></tbody></table>`},
		{"web link", `<a href="https://example.com/a?b=1&amp;c=2">x</a>`, `<a href="https://example.com/a?b=1&amp;c=2">x</a>`},
		{"mail and phone links", `<a href="mailto:ana@example.com">m</a><a href="tel:+100">t</a><a href="#top">j</a>`, `<a href="mailto:ana@example.com">m</a><a href="tel:+100">t</a><a href="#top">j</a>`},
		{"inline part", `<img src="cid:logo@example" alt="Logo" width="120">`, `<img src="cid:logo@example" alt="Logo" width="120"/>`},
		{"embedded image", `<img src="data:image/png;base64,iVBORw0KGgo=">`, `<img src="data:image/png;base64,iVBORw0KGgo="/>`},
		{"gofer inline path", `<img src="/api/inline-content/7/logo%20one">`, `<img src="/api/inline-content/7/logo%20one"/>`},
		{"style element", `<style>.a > .b{color:red}</style><p class="a">x</p>`, `<style>.a > .b{color:red}</style><p class="a">x</p>`},
		{"svg case", `<svg viewBox="0 0 10 10"><linearGradient id="g"></linearGradient></svg>`, `<svg viewBox="0 0 10 10"><linearGradient id="g"></linearGradient></svg>`},
		{"form content kept", `<form><p>Reply by mail</p></form>`, `<p>Reply by mail</p>`},
	} {
		if got := string(SanitizeHTML([]byte(tc.input))); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// CSS that can't be marked as remote content is dropped, and allowing remote
// content doesn't bring it back.
func TestSanitizeHTMLDropsCSSItCannotMark(t *testing.T) {
	relay := func(remoteURL string) string { return "/relay" }
	for _, tc := range []struct{ name, input, want, allowed string }{
		{"mark on another address", `<p style="background:url(gofer-remote:javascript:x)">x</p>`,
			`<p style="background:url(&#34;&#34;)">x</p>`, `<p style="background: ">x</p>`},
		{"mark on an inline part", `<p style="background:url('gofer-remote:cid:a')">x</p>`,
			`<p style="background:url(&#34;&#34;)">x</p>`, `<p style="background: ">x</p>`},
		{"mark in text", `<style>p{content:"gofer-remote:https://track.example/"}</style>`,
			`<style>p{content:""}</style>`, `<style>p{content:""}</style>`},
		{"image-set with a variable", `<p style="--a:'https://track.example/p.gif';background:image-set(var(--a) 1x)">x</p>`,
			`<p style="--a:&#39;https://track.example/p.gif&#39;;background:url(&#34;&#34;)">x</p>`, `<p style="--a:&#39;https://track.example/p.gif&#39;;background: ">x</p>`},
		{"address with a quote", `<style>p{background:url(https://track.example/\22)}</style>`,
			`<style>p{background:url("")}</style>`, `<style>p{background: }</style>`},
		{"address with a line break", `<style>p{background:url("https://track.example/\c url(https://track.example/p.gif)")}</style>`,
			`<style>p{background:url("")}</style>`, `<style>p{background: }</style>`},
		{"address that ends the style", `<style>p{background:url("https://track.example/\3c/style>")}</style>`,
			`<style data-gofer-remote="">p{background:url("gofer-remote:https://track.example/%3C/style>")}</style>`, `<style>p{background:url("/relay")}</style>`},
		{"svg attribute", `<svg><rect mask="url(https://track.example/p.svg#a)" fill="u\72l(https://track.example/p.svg#b)" stroke="url(#c)"></rect></svg>`,
			`<svg><rect stroke="url(&#34;#c&#34;)"></rect></svg>`, `<svg><rect stroke="url(&#34;#c&#34;)"></rect></svg>`},
		{"address joined by a dropped one", `<p style="background:uurl('')rl(https://track.example/p.gif)">x</p><p style="background:uurl(&quot;&quot;)rl(https://track.example/p.gif)">x</p>`,
			`<p style="background:uurl(&#39;&#39;)rl(https://track.example/p.gif)">x</p><p style="background:uurl(&#34;&#34;)rl(https://track.example/p.gif)">x</p>`,
			`<p style="background:uurl(&#39;&#39;)rl(https://track.example/p.gif)">x</p><p style="background:u rl(https://track.example/p.gif)">x</p>`},
	} {
		out := SanitizeHTML([]byte(tc.input))
		if string(out) != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, out, tc.want)
		}
		if again := SanitizeHTML(out); !bytes.Equal(again, out) {
			t.Errorf("%s: second pass changed %q to %q", tc.name, out, again)
		}
		allowed := strings.ReplaceAll(string(RestoreRemoteContent(out, relay)), ` data-gofer-remote=""`, "")
		if allowed != tc.allowed {
			t.Errorf("%s, with remote content:\n got %q\nwant %q", tc.name, allowed, tc.allowed)
		}
	}
}

func TestSanitizeHTMLKeepsOrdinaryCSS(t *testing.T) {
	for _, css := range []string{
		`p{font-family:'Segoe UI',"Helvetica Neue",sans-serif;width:calc(100% - (2 * 10px))}`,
		`.md\:w-1\/2{width:50%}.\31 0{color:#fff}`,
		`li::before{content:"\201C \"a\" \\"}q{quotes:'\'' "'"}`,
		`@media only screen and (max-width:600px){.col{width:100%!important}}`,
		`u + .body a[href^="tel:"],a:not([class*='btn']){color:inherit}`,
		`@font-face{font-family:x;src:local("x"),url("cid:font@example") format("woff");unicode-range:U+0000-00FF,U+26}`,
		`p{background:url("data:image/png;base64,iVBORw0KGgo=") no-repeat,linear-gradient(red,blue)}`,
		`p{background:image-set(url("cid:a@example") 1x,url("cid:b@example") 2x)}`,
		`@namespace "http://www.w3.org/1999/xhtml";p{color:red}`,
	} {
		want := `<style>` + css + `</style>`
		if got := string(SanitizeHTML([]byte(want))); got != want {
			t.Errorf("changed ordinary CSS:\n got %s\nwant %s", got, want)
		}
	}
	// Text that reads like a function stays the same text, written as escapes.
	got := string(SanitizeHTML([]byte(`<style>/* a */a::after{content:"(\(@" attr(href) ")"}</style>`)))
	if want := `<style>/**/a::after{content:"\28 \28 \40 " attr(href) ")"}</style>`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestSanitizeHTMLCutsEndlessCSSNesting(t *testing.T) {
	out := SanitizeHTML([]byte(`<style>p{color:red}` + strings.Repeat("(", 1<<20) + `</style><p>x</p>`))
	if len(out) > 1000 || !bytes.Contains(out, []byte(`p{color:red}`)) || !bytes.HasSuffix(out, []byte(`<p>x</p>`)) {
		t.Fatalf("got %d bytes: %.200q", len(out), out)
	}
}

func TestSanitizeHTMLKeepsDocumentShape(t *testing.T) {
	fragment := string(SanitizeHTML([]byte(`<p>Hi</p>`)))
	if strings.Contains(fragment, "<html") || strings.Contains(fragment, "<body") {
		t.Fatalf("fragment became a document: %q", fragment)
	}
	doc := string(SanitizeHTML([]byte(`<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN" "http://www.w3.org/TR/xhtml1/DTD/xhtml1-transitional.dtd"><html><head><title>Note</title><style>p{margin:0}</style></head><body bgcolor="#eeeeee"><p>Hi</p></body></html>`)))
	for _, want := range []string{`<!DOCTYPE html PUBLIC "-//W3C//DTD XHTML 1.0 Transitional//EN"`, `<style>p{margin:0}</style>`, `<body bgcolor="#eeeeee">`} {
		if !strings.Contains(doc, want) {
			t.Fatalf("document lost %q: %q", want, doc)
		}
	}
}

func TestRemoteImageDownloadsUseDecodedAddresses(t *testing.T) {
	out := SanitizeHTML([]byte(`<img src="https://images.example/p.png?a=1&amp;b=2">`))
	urls := ExtractRemoteURLs(string(out))
	if len(urls) != 1 || urls[0] != "https://images.example/p.png?a=1&b=2" {
		t.Fatalf("ExtractRemoteURLs = %q", urls)
	}
	local := RewriteToLocalAssets(out, map[string]string{urls[0]: "/api/remote-assets/1/0123456789abcdef.png"})
	if !bytes.Contains(local, []byte(`src="/api/remote-assets/1/0123456789abcdef.png"`)) || bytes.Contains(local, []byte(remoteImageSrcAttr)) {
		t.Fatalf("RewriteToLocalAssets = %q", local)
	}
}

// Blocking a sender hides the images saved with their mail as well, and they
// show from their copies once they are loaded again.
func TestSavedRemoteImagesCanBeHiddenAgain(t *testing.T) {
	const copied = "/api/remote-assets/1/0123456789abcdef.png"
	out := SanitizeHTML([]byte(`<p>Lunch on Friday?</p><img src="https://images.example/menu.png" alt="Menu"><img src="cid:sun@example.com">`))
	saved := RewriteToLocalAssets(out, map[string]string{"https://images.example/menu.png": copied})
	// Bodies saved by older versions have no mark on the image.
	unmarked := bytes.ReplaceAll(saved, []byte(` `+remoteMarkerAttr+`=""`), nil)
	for _, body := range [][]byte{saved, unmarked} {
		if !bytes.Contains(body, []byte(` src="`+copied)) || !HasRemoteContent(body) {
			t.Fatalf("saved image not seen as remote content that shows: %s", body)
		}
		hidden := HideSavedRemoteContent(body)
		if !bytes.Contains(hidden, []byte(remoteImageSrcAttr+`="`+copied)) || bytes.Contains(hidden, []byte(` src="`+copied)) {
			t.Fatalf("saved image still shows: %s", hidden)
		}
	}
	if want := HideSavedRemoteContent(out); !bytes.Equal(want, out) {
		t.Fatalf("a message with nothing saved changed: %s", want)
	}
	if HasRemoteContent(SanitizeHTML([]byte(`<p>Lunch on Friday?</p><img src="cid:sun@example.com">`))) {
		t.Fatal("a message's own image counts as remote content")
	}
}

// An image that could not be downloaded when remote content was saved must
// still load through Gofer, and older bodies that marked it removed load it
// again once restored.
func TestRemoteImagesNotSavedStillLoad(t *testing.T) {
	relay := func(remoteURL string) string { return "/relay/" + remoteURL }
	out := SanitizeHTML([]byte(`<p>Lunch on Friday?</p><img src="https://images.example/menu.png"><img src="https://cdn.example/signature.png" alt="Alex">`))
	saved := RewriteToLocalAssets(out, map[string]string{"https://images.example/menu.png": "/api/remote-assets/1/0123456789abcdef.png"})
	shown := string(RestoreRemoteContent(saved, relay))
	if !strings.Contains(shown, `src="/api/remote-assets/1/0123456789abcdef.png"`) {
		t.Fatalf("saved image not shown from its copy: %s", shown)
	}
	if !strings.Contains(shown, `src="/relay/https://cdn.example/signature.png"`) {
		t.Fatalf("image that was not saved no longer loads: %s", shown)
	}

	old := []byte(`<p>Lunch on Friday?</p><img src="/api/remote-assets/1/0123456789abcdef.png"><img src="" data-removed-src="https://cdn.example/signature.png" alt="Alex">`)
	restored, changed := RestoreUnsavedRemoteImages(old)
	if !changed {
		t.Fatal("older body not changed")
	}
	if got := string(RestoreRemoteContent(restored, relay)); !strings.Contains(got, `src="/relay/https://cdn.example/signature.png"`) || strings.Contains(got, "data-removed-src") {
		t.Fatalf("older body still hides the image: %s", got)
	}
	if again, changed := RestoreUnsavedRemoteImages(restored); changed || !bytes.Equal(again, restored) {
		t.Fatalf("restored body changed again: %s", again)
	}
}

func TestSanitizeOutgoingHTMLKeepsRemoteImages(t *testing.T) {
	got := string(SanitizeOutgoingHTML([]byte(`<p>Hi</p><img src="https://example.com/logo.png" alt="Logo"><img src="cid:part1@example.com"><img src="x" onerror="alert(1)"><script>alert(1)</script>`)))
	if !strings.Contains(got, `src="https://example.com/logo.png"`) {
		t.Fatalf("remote image src not kept: %s", got)
	}
	if strings.Contains(got, "data-remote-src") {
		t.Fatalf("remote image still blocked: %s", got)
	}
	if !strings.Contains(got, `src="cid:part1@example.com"`) {
		t.Fatalf("inline part reference not kept: %s", got)
	}
	if css := string(SanitizeOutgoingHTML([]byte(`<style>p{background:url(https://example.com/a.png)}b{background:image-set("https://example.com/b.png" 2x)}</style>`))); !strings.Contains(css, `url("https://example.com/a.png")`) || !strings.Contains(css, `image-set(url("https://example.com/b.png") 2x)`) {
		t.Fatalf("remote images in CSS not kept: %s", css)
	}
	if strings.Contains(got, "onerror") || strings.Contains(got, "<script") {
		t.Fatalf("unsafe markup kept: %s", got)
	}
}

// The compose editor's formatting reaches the recipient: alignment, indents,
// lines, colors, sizes, headings and tables.
func TestSanitizeOutgoingHTMLKeepsComposeFormatting(t *testing.T) {
	parts := []string{
		`<div style="text-align: center;">Centered</div>`,
		`<blockquote style="margin: 0 0 0 40px; border: none; padding: 0px;">Indented</blockquote>`,
		`<span style="color: rgb(220, 38, 38); background-color: rgb(254, 240, 138); font-size: 18px">Marked</span>`,
		`<font color="#ff0000" size="5">Large</font>`,
		`<h2>Heading</h2>`,
		`<td style="border: 1px solid #ccc; padding: 4px">Cell</td>`,
	}
	out := string(SanitizeOutgoingHTML([]byte(strings.Join(parts[:5], "") + `<hr><table><tr>` + parts[5] + `</tr></table>`)))
	for _, part := range parts {
		if !strings.Contains(out, part) {
			t.Errorf("sanitized HTML lost %s:\n%s", part, out)
		}
	}
	if !strings.Contains(out, "<hr/>") {
		t.Errorf("sanitized HTML lost the line:\n%s", out)
	}
}
