package message

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// SanitizeHTML makes a message's HTML safe to show in the reader. The HTML is
// parsed the way a browser parses it, and rebuilt without scripts, embedded
// pages, forms, event handlers or dangerous links. Everything it would load
// from the web is marked instead of loaded; RestoreRemoteContent turns it back
// on when the reader allows remote content. The reader's Content-Security-
// Policy enforces the same limits in the browser, so this is the first of two
// layers rather than the only one.
func SanitizeHTML(input []byte) []byte {
	if len(input) == 0 {
		return nil
	}
	return sanitizeHTML(input)
}

func SanitizeOriginalHTML(input []byte) []byte {
	return SanitizeHTML(input)
}

// SanitizeOutgoingHTML cleans HTML the user wrote to send or keep as a
// draft. It drops what SanitizeHTML drops, but remote images and other
// remote content stay as plain web addresses: recipients load them as with
// any message, and blocking them would send the message without them.
func SanitizeOutgoingHTML(input []byte) []byte {
	return RestoreRemoteContent(SanitizeHTML(input), func(remoteURL string) string { return remoteURL })
}

func RewriteCIDReferences(html []byte, cidToURL map[string]string) []byte {
	if len(cidToURL) == 0 {
		return html
	}
	s := string(html)
	for cid, url := range cidToURL {
		s = strings.ReplaceAll(s, `cid:`+cid, url)
	}
	return []byte(s)
}

// Marks left by the sanitizer. An <img> keeps the original format,
// src="" data-remote-src="URL", which saved drafts, signatures and remote
// asset downloads rely on. Other attributes are renamed with a prefix, and a
// CSS url() is given a scheme the browser can't load. removedImageSrcAttr is
// only in bodies saved by older versions; see RestoreUnsavedRemoteImages.
const (
	remoteMarkerAttr    = "data-gofer-remote"
	remoteAttrPrefix    = "data-gofer-remote-"
	remoteCSSURLPrefix  = "gofer-remote:"
	remoteImageSrcAttr  = "data-remote-src"
	removedImageSrcAttr = "data-removed-src"
)

// Elements removed together with everything inside them.
var droppedElements = map[string]bool{
	"script": true, "iframe": true, "frame": true, "frameset": true, "object": true,
	"embed": true, "applet": true, "param": true, "noscript": true, "noembed": true,
	"noframes": true, "template": true, "plaintext": true, "xmp": true, "portal": true,
	"fencedframe": true, "meta": true, "link": true, "base": true,
	// SVG elements that run code or change attributes over time.
	"handler": true, "listener": true, "set": true, "animate": true,
	"animatemotion": true, "animatetransform": true,
}

// Elements removed while their content stays.
var unwrappedElements = map[string]bool{"form": true}

// Attributes removed wherever they appear.
var droppedAttributes = map[string]bool{
	"action": true, "formaction": true, "srcdoc": true, "http-equiv": true, "ping": true,
	"target": true, "codebase": true, "archive": true, "manifest": true, "longdesc": true,
	"profile": true,
}

// Attributes the browser fetches.
var resourceAttributes = map[string]bool{
	"src": true, "background": true, "poster": true, "lowsrc": true, "dynsrc": true, "data": true,
}

// Remote attributes that can be marked and restored. Others are removed.
var restorableRemoteAttributes = map[string]bool{"src": true, "srcset": true, "background": true, "poster": true}

// SVG attributes the browser reads as CSS, whose url() it fetches.
var cssURLAttributes = map[string]bool{
	"clip-path": true, "cursor": true, "fill": true, "filter": true, "marker": true,
	"marker-start": true, "marker-mid": true, "marker-end": true, "mask": true, "stroke": true,
}

func sanitizeHTML(input []byte) []byte {
	var out bytes.Buffer
	if isFullDocument(input) {
		doc, err := html.Parse(bytes.NewReader(input))
		if err != nil {
			return nil
		}
		sanitizeChildren(doc)
		if err := html.Render(&out, doc); err != nil {
			return nil
		}
		return out.Bytes()
	}
	body := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := html.ParseFragment(bytes.NewReader(input), body)
	if err != nil {
		return nil
	}
	for _, n := range nodes {
		body.AppendChild(n)
	}
	sanitizeChildren(body)
	for c := body.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&out, c); err != nil {
			return nil
		}
	}
	return out.Bytes()
}

// isFullDocument keeps a fragment a fragment, since the reader styles bare
// fragments differently from complete documents.
func isFullDocument(input []byte) bool {
	return bytes.Contains(bytes.ToLower(input), []byte("<html"))
}

func sanitizeChildren(parent *html.Node) {
	for n := parent.FirstChild; n != nil; {
		next := n.NextSibling
		switch n.Type {
		case html.CommentNode:
			parent.RemoveChild(n)
		case html.ElementNode:
			name := strings.ToLower(n.Data)
			switch {
			case droppedElements[name]:
				parent.RemoveChild(n)
			case unwrappedElements[name] && n.Namespace == "":
				sanitizeChildren(n)
				for c := n.FirstChild; c != nil; {
					after := c.NextSibling
					n.RemoveChild(c)
					parent.InsertBefore(c, n)
					c = after
				}
				parent.RemoveChild(n)
			case name == "style":
				sanitizeElement(n)
				sanitizeStyle(n)
			default:
				sanitizeElement(n)
				sanitizeChildren(n)
			}
		}
		n = next
	}
}

// sanitizeStyle cleans the stylesheet in a <style>. In SVG the text can have
// comments and elements in between, which the browser skips. They are removed
// and the text is read as one, so they can't split an address in two.
func sanitizeStyle(n *html.Node) {
	var text strings.Builder
	for c := n.FirstChild; c != nil; c = n.FirstChild {
		if c.Type == html.TextNode {
			text.WriteString(c.Data)
		}
		n.RemoveChild(c)
	}
	css, remote := sanitizeCSS("src", text.String())
	if css != "" {
		n.AppendChild(&html.Node{Type: html.TextNode, Data: css})
	}
	if remote {
		markRemote(n)
	}
}

func sanitizeElement(n *html.Node) {
	name := strings.ToLower(n.Data)
	isHTMLImage := n.Namespace == "" && name == "img"
	attrs := make([]html.Attribute, 0, len(n.Attr))
	remote := false
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		switch {
		case strings.HasPrefix(key, "on"), droppedAttributes[key]:
			continue
		case key == remoteMarkerAttr || key == removedImageSrcAttr:
			// Left by an earlier pass; restoring them loads nothing.
		case key == remoteImageSrcAttr || strings.HasPrefix(key, remoteAttrPrefix):
			// Left by an earlier pass. Kept only when they would restore a
			// web address the reader can choose to load.
			target := strings.TrimPrefix(key, remoteAttrPrefix)
			if key == remoteImageSrcAttr {
				target = "src"
			}
			value, kind := classifyResource(target, a.Val)
			if kind != resourceRemote || !restorableRemoteAttributes[target] || (key == remoteImageSrcAttr && !isHTMLImage) {
				continue
			}
			a.Val = value
			remote = true
		case key == "name" && isHTMLImage:
			// A named <img> shadows document properties the reader's scripts use.
			continue
		case key == "style":
			css, found := sanitizeCSS("src", a.Val)
			a.Val = css
			remote = remote || found
		case cssURLAttributes[key]:
			// As with other SVG images, a remote one is removed.
			css, found := sanitizeCSS("href", a.Val)
			if found {
				continue
			}
			a.Val = css
		case key == "href" && isSVGLink(n):
			// An SVG link keeps only a place in the message: the reading
			// pane can't open it in a new tab without the page it leads
			// to, so it would load inside the message's frame instead.
			if value := cleanURL(a.Val); strings.HasPrefix(value, "#") {
				a = html.Attribute{Key: "href", Val: value}
			} else {
				continue
			}
		case key == "href" && isLinkElement(n):
			value, ok := safeLinkURL(a.Val)
			if !ok {
				continue
			}
			a.Val = value
		case key == "href", key == "srcset", resourceAttributes[key]:
			value, kind := classifyResource(key, a.Val)
			switch kind {
			case resourceDropped:
				continue
			case resourceRemote:
				if a.Namespace != "" || !restorableRemoteAttributes[key] {
					continue
				}
				remote = true
				if isHTMLImage && key == "src" {
					attrs = append(attrs, html.Attribute{Key: "src"}, html.Attribute{Key: remoteImageSrcAttr, Val: value})
					continue
				}
				a = html.Attribute{Key: remoteAttrPrefix + key, Val: value}
			default:
				a.Val = value
			}
		case key == "cite":
			value, ok := safeLinkURL(a.Val)
			if !ok || !isWebURL(value) {
				continue
			}
			a.Val = value
		}
		attrs = append(attrs, a)
	}
	n.Attr = attrs
	if remote {
		markRemote(n)
	}
}

func markRemote(n *html.Node) {
	for _, a := range n.Attr {
		if a.Key == remoteMarkerAttr {
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: remoteMarkerAttr})
}

// isLinkElement reports whether n is an HTML link, which the reading pane
// opens in a new tab.
func isLinkElement(n *html.Node) bool {
	name := strings.ToLower(n.Data)
	return n.Namespace == "" && (name == "a" || name == "area")
}

func isSVGLink(n *html.Node) bool {
	return n.Namespace == "svg" && strings.ToLower(n.Data) == "a"
}

// cleanURL strips what browsers ignore before reading a URL's scheme, so
// "java\nscript:" can't slip past a prefix check.
func cleanURL(value string) string {
	value = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, value)
	return strings.TrimFunc(value, func(r rune) bool { return r <= ' ' })
}

func isWebURL(value string) bool {
	lower := strings.ToLower(value)
	return strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://")
}

// safeLinkURL keeps links that leave the message for the web, mail, a phone
// number, an inline part, or a place in the message. Anything else, including
// script URLs and paths on Gofer's own address, is dropped.
func safeLinkURL(value string) (string, bool) {
	value = cleanURL(value)
	lower := strings.ToLower(value)
	switch {
	case strings.HasPrefix(value, "#"):
		return value, true
	case strings.HasPrefix(value, "//"):
		return "https:" + value, true
	case isWebURL(value), strings.HasPrefix(lower, "mailto:"), strings.HasPrefix(lower, "tel:"), strings.HasPrefix(lower, "cid:"):
		return value, true
	}
	return "", false
}

// Gofer rewrites inline parts and saved remote images to these paths, and
// some bodies are sanitized again after that, as when they are translated.
var goferContentPaths = []string{"/api/inline-content/", "/api/remote-assets/", "/api/attachments/", "/compose/attachments/"}

func isGoferContentPath(value string) bool {
	if strings.Contains(value, "..") || strings.Contains(strings.ToLower(value), "%2e") || strings.ContainsAny(value, `\?#`) {
		return false
	}
	for _, prefix := range goferContentPaths {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

type resourceKind int

const (
	resourceDropped resourceKind = iota
	resourceLocal
	resourceRemote
)

var safeDataImage = regexp.MustCompile(`(?i)^data:image/(?:png|jpe?g|gif|webp|bmp|svg\+xml)[;,]`)

func classifyResource(key, value string) (string, resourceKind) {
	if key == "srcset" {
		return classifySrcset(value)
	}
	value = cleanURL(value)
	lower := strings.ToLower(value)
	switch {
	case value == "":
		return value, resourceLocal
	case strings.HasPrefix(lower, "cid:"), safeDataImage.MatchString(value), isGoferContentPath(value):
		return value, resourceLocal
	case key == "href" && strings.HasPrefix(value, "#"):
		return value, resourceLocal
	case strings.HasPrefix(value, "//"):
		return "https:" + value, resourceRemote
	case isWebURL(value):
		return value, resourceRemote
	}
	return "", resourceDropped
}

// A srcset is remote if any of its candidates is; candidates that are neither
// remote nor inline parts drop the whole attribute.
func classifySrcset(value string) (string, resourceKind) {
	kind := resourceLocal
	for _, candidate := range strings.Split(value, ",") {
		fields := strings.Fields(candidate)
		if len(fields) == 0 {
			continue
		}
		_, k := classifyResource("src", fields[0])
		switch k {
		case resourceDropped:
			return "", resourceDropped
		case resourceRemote:
			kind = resourceRemote
		}
	}
	return strings.TrimSpace(value), kind
}

// What a CSS block does with the strings directly inside it.
type cssBlockKind int

const (
	cssPlain   cssBlockKind = iota // Strings are text.
	cssAddress                     // The first string is the function's address.
	cssImages                      // Every string is an image's address.
)

// CSS functions that load the addresses written in them.
var cssResourceFunctions = map[string]cssBlockKind{
	"url": cssAddress, "src": cssAddress,
	"image-set": cssImages, "-webkit-image-set": cssImages, "image": cssImages,
}

// cssBlock is a CSS function or bracket that is still open.
type cssBlock struct {
	kind     cssBlockKind
	closer   byte
	start    int    // Where it starts in the output.
	address  string // The address of a cssAddress.
	indirect bool   // A cssImages that takes an address from elsewhere.
}

// maxCSSNesting is far deeper than any real stylesheet goes. One that goes
// deeper is cut there, so a message can't make Gofer keep millions of open
// brackets in memory.
const maxCSSNesting = 256

// sanitizeCSS marks the remote addresses in CSS, drops the ones that lead
// anywhere but an inline part or embedded image, and removes "<" so a
// stylesheet can't close its own element in SVG content. key is the attribute
// whose rules the addresses follow; see classifyResource.
//
// It splits the CSS into the same pieces as a browser, so an address is found
// however it is written, as with escapes or a comment in the middle. Browsers
// don't agree on every odd case. So that none of them finds an address where
// this saw only text, comments are emptied and strings can't hold anything
// that reads like a function or an at-rule.
func sanitizeCSS(key, css string) (string, bool) {
	css = strings.ReplaceAll(css, "<", "")
	out := make([]byte, 0, len(css))
	blocks := []cssBlock{{}}
	finish := func(b cssBlock) {
		if b.kind == cssAddress {
			out = append(out[:b.start], markCSSAddress(key, b.address)...)
		} else if b.indirect {
			out = append(out[:b.start], `url("")`...)
		}
	}
	afterName, afterImport := false, false
	for i := 0; i < len(css) && len(blocks) <= maxCSSNesting; {
		if strings.HasPrefix(css[i:], "/*") {
			out = append(out, "/**/"...)
			if end := strings.Index(css[i+2:], "*/"); end >= 0 {
				i += end + 4
			} else {
				i = len(css)
			}
			afterName = false
			continue
		}
		if isCSSSpace(css[i]) {
			out = append(out, css[i])
			i++
			afterName = false
			continue
		}
		start, named, imported := i, afterName, afterImport
		afterName, afterImport = false, false
		block := &blocks[len(blocks)-1]
		switch c := css[i]; {
		case c == '"' || c == '\'':
			var value string
			value, i = readCSSString(css, i)
			switch {
			case imported || block.kind == cssImages:
				if named {
					// Without it, the name before the string would join "url".
					out = append(out, "/**/"...)
				}
				out = append(out, markCSSAddress(key, value)...)
			case block.kind == cssAddress && block.address == "":
				block.address = value
			case strings.HasPrefix(value, remoteCSSURLPrefix):
				out = append(out, `""`...)
			default:
				out = append(out, plainCSSString(css[start:i])...)
			}
		case c == '@' || c == '#':
			var name string
			name, i = readCSSName(css, i+1)
			out = append(out, css[start:i]...)
			afterName = true
			afterImport = c == '@' && strings.EqualFold(name, "import")
		case isCSSNameByte(c) || isCSSEscape(css, i):
			var name string
			name, i = readCSSName(css, i)
			if i == len(css) || css[i] != '(' {
				out = append(out, css[start:i]...)
				afterName = true
				break
			}
			i++
			name = strings.ToLower(name)
			if name == "url" && !startsCSSString(css[i:]) {
				var value string
				value, i = readCSSURL(css, i)
				out = append(out, markCSSAddress(key, value)...)
				break
			}
			kind := cssResourceFunctions[name]
			if block.kind == cssImages && kind == cssPlain && !isCSSImagePart(name) {
				block.indirect = true
			}
			blocks = append(blocks, cssBlock{kind: kind, closer: ')', start: len(out)})
			out = append(out, css[start:i]...)
		default:
			out = append(out, c)
			i++
			switch c {
			case '(':
				blocks = append(blocks, cssBlock{closer: ')'})
			case '[':
				blocks = append(blocks, cssBlock{closer: ']'})
			case '{':
				blocks = append(blocks, cssBlock{closer: '}'})
			case block.closer:
				finish(*block)
				blocks = blocks[:len(blocks)-1]
			}
		}
	}
	// The browser closes what the CSS left open.
	for _, b := range slices.Backward(blocks) {
		finish(b)
	}
	return string(out), bytes.Contains(out, []byte(`url("`+remoteCSSURLPrefix))
}

// markCSSAddress returns the url() for an address in CSS: marked when it is
// remote, and empty when it can't be used. An address that already has the
// mark, as when a body is sanitized again, keeps it only if it is remote.
func markCSSAddress(key, address string) string {
	unmarked, marked := strings.CutPrefix(address, remoteCSSURLPrefix)
	value, kind := classifyResource(key, unmarked)
	unsafe := func(r rune) bool { return r < ' ' || r == 0x7f || r == '"' || r == '\\' }
	if kind == resourceDropped || marked && kind != resourceRemote || strings.ContainsFunc(value, unsafe) {
		return `url("")`
	}
	value = strings.ReplaceAll(value, "<", "%3C")
	if kind == resourceRemote {
		value = remoteCSSURLPrefix + value
	}
	return `url("` + value + `")`
}

// isCSSImagePart reports whether a function in an image-set() is part of the
// set itself. Any other, such as var(), stands for something written
// elsewhere, which can be an address.
func isCSSImagePart(name string) bool {
	return name == "type" || name == "calc" || strings.HasSuffix(name, "gradient") || strings.HasSuffix(name, "cross-fade")
}

var cssStringParts = regexp.MustCompile(`(?s)\\.|[(@]`)

// plainCSSString returns a CSS string with the same text, where "(" and "@"
// are written as escapes.
func plainCSSString(quoted string) string {
	return cssStringParts.ReplaceAllStringFunc(quoted, func(part string) string {
		switch part[len(part)-1] {
		case '(':
			return `\28 `
		case '@':
			return `\40 `
		}
		return part
	})
}

func isCSSNewline(c byte) bool {
	return c == '\n' || c == '\r' || c == '\f'
}

func isCSSSpace(c byte) bool {
	return c == ' ' || c == '\t' || isCSSNewline(c)
}

// isCSSNameByte reports whether c can be part of a name. Digits count even at
// the start: "1url(" is a number and its unit, not a url(). So does a zero
// byte, which browsers replace with a character that can be in a name.
func isCSSNameByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' ||
		c == '-' || c == '_' || c == 0 || c >= utf8.RuneSelf
}

// isCSSEscape reports whether an escape starts at i.
func isCSSEscape(css string, i int) bool {
	return css[i] == '\\' && (i+1 == len(css) || !isCSSNewline(css[i+1]))
}

func startsCSSString(css string) bool {
	css = strings.TrimLeft(css, " \t\n\r\f")
	return css != "" && (css[0] == '"' || css[0] == '\'')
}

// The readCSS functions below return what is written at i, with its escapes
// decoded, and where the text after it starts.

func readCSSEscape(css string, i int) (rune, int) {
	i++
	value, digits := rune(0), 0
	for ; i < len(css) && digits < 6; i++ {
		digit := strings.IndexByte("0123456789abcdef", css[i]|0x20)
		if digit < 0 || css[i] < '0' {
			break
		}
		value = value<<4 | rune(digit)
		digits++
	}
	if digits == 0 {
		r, size := utf8.DecodeRuneInString(css[i:])
		return r, i + size
	}
	if strings.HasPrefix(css[i:], "\r\n") {
		i += 2
	} else if i < len(css) && isCSSSpace(css[i]) {
		i++
	}
	if value == 0 || !utf8.ValidRune(value) {
		value = utf8.RuneError
	}
	return value, i
}

func readCSSName(css string, i int) (string, int) {
	var name strings.Builder
	for i < len(css) {
		if isCSSEscape(css, i) {
			var r rune
			r, i = readCSSEscape(css, i)
			name.WriteRune(r)
		} else if isCSSNameByte(css[i]) {
			name.WriteByte(css[i])
			i++
		} else {
			break
		}
	}
	return name.String(), i
}

// A string ends at its quote, or before a line break that isn't escaped.
func readCSSString(css string, i int) (string, int) {
	quote := css[i]
	var value strings.Builder
	for i++; i < len(css) && !isCSSNewline(css[i]); {
		switch {
		case css[i] == quote:
			return value.String(), i + 1
		case isCSSEscape(css, i):
			var r rune
			r, i = readCSSEscape(css, i)
			value.WriteRune(r)
		case css[i] == '\\':
			i++
			if strings.HasPrefix(css[i:], "\r\n") {
				i++
			}
			i++
		default:
			value.WriteByte(css[i])
			i++
		}
	}
	return value.String(), i
}

// readCSSURL reads an address without quotes, from after "url(" to after its
// ")". One the browser wouldn't take, as with a space or quote in it, is
// empty.
func readCSSURL(css string, i int) (string, int) {
	var value strings.Builder
	valid, ended := true, false
	for i < len(css) && css[i] != ')' {
		switch c := css[i]; {
		case isCSSSpace(c):
			ended = value.Len() > 0
			i++
			continue
		case isCSSEscape(css, i):
			var r rune
			r, i = readCSSEscape(css, i)
			value.WriteRune(r)
		default:
			valid = valid && c != '"' && c != '\'' && c != '(' && c != '\\'
			value.WriteByte(c)
			i++
		}
		valid = valid && !ended
	}
	if !valid {
		value.Reset()
	}
	return value.String(), min(i+1, len(css))
}

var restoreCSSURL = regexp.MustCompile(`url\("` + remoteCSSURLPrefix + `([^"]*)"\)`)

// RestoreRemoteContent turns marked remote content back on, with every web
// address passed through load, which returns the address the reader's browser
// should fetch instead. Gofer uses it to send remote content through its own
// server, so the sender never sees the reader's address.
func RestoreRemoteContent(input []byte, load func(remoteURL string) string) []byte {
	if len(input) == 0 {
		return input
	}
	restoreCSS := func(css string) string {
		css = restoreCSSURL.ReplaceAllStringFunc(css, func(match string) string {
			return `url("` + load(restoreCSSURL.FindStringSubmatch(match)[1]) + `")`
		})
		// Dropped addresses, and remote ones in bodies sanitized before remote
		// CSS was marked, are empty url()s. The space keeps the text on both
		// sides from joining into something else, such as a url().
		return strings.ReplaceAll(css, `url("")`, ` `)
	}
	restore := func(n *html.Node) {
		switch n.Type {
		case html.TextNode:
			if n.Parent != nil && n.Parent.Type == html.ElementNode && n.Parent.Data == "style" {
				n.Data = restoreCSS(n.Data)
			}
			return
		case html.ElementNode:
		default:
			return
		}
		attrs := n.Attr[:0]
		for _, a := range n.Attr {
			switch {
			case a.Key == remoteImageSrcAttr:
				attrs = slices.DeleteFunc(attrs, func(b html.Attribute) bool { return b.Key == "src" })
				a = html.Attribute{Key: "src", Val: load(a.Val)}
			case a.Key == "src" && a.Val == "" && hasAttr(n, remoteImageSrcAttr):
				continue
			case strings.HasPrefix(a.Key, remoteAttrPrefix):
				key := strings.TrimPrefix(a.Key, remoteAttrPrefix)
				if !restorableRemoteAttributes[key] {
					break
				}
				if key == "srcset" {
					a = html.Attribute{Key: key, Val: restoreSrcset(a.Val, load)}
				} else {
					a = html.Attribute{Key: key, Val: load(a.Val)}
				}
			case a.Key == "style":
				a.Val = restoreCSS(a.Val)
			}
			attrs = append(attrs, a)
		}
		n.Attr = attrs
	}
	var out bytes.Buffer
	if isFullDocument(input) {
		doc, err := html.Parse(bytes.NewReader(input))
		if err != nil {
			return input
		}
		for n := range doc.Descendants() {
			restore(n)
		}
		if err := html.Render(&out, doc); err != nil {
			return input
		}
		return out.Bytes()
	}
	body := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := html.ParseFragment(bytes.NewReader(input), body)
	if err != nil {
		return input
	}
	for _, n := range nodes {
		body.AppendChild(n)
	}
	for n := range body.Descendants() {
		restore(n)
	}
	for c := body.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&out, c); err != nil {
			return input
		}
	}
	return out.Bytes()
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func restoreSrcset(value string, load func(string) string) string {
	candidates := strings.Split(value, ",")
	for i, candidate := range candidates {
		fields := strings.Fields(candidate)
		if len(fields) == 0 {
			continue
		}
		if _, kind := classifyResource("src", fields[0]); kind == resourceRemote {
			fields[0] = load(fields[0])
		}
		candidates[i] = strings.Join(fields, " ")
	}
	return strings.Join(candidates, ", ")
}

func IsRemoteImagesBlocked(html string) bool {
	return strings.Contains(html, remoteImageSrcAttr) || strings.Contains(html, remoteMarkerAttr) || strings.Contains(html, remoteCSSURLPrefix)
}

// savedRemoteImage matches the images that RewriteToLocalAssets pointed at
// their saved copies.
var savedRemoteImage = regexp.MustCompile(`\ssrc="(/api/remote-assets/[^"]*")`)

// HasRemoteContent reports whether a sanitized body has remote content,
// blocked or saved with the message.
func HasRemoteContent(body []byte) bool {
	return IsRemoteImagesBlocked(string(body)) || savedRemoteImage.Match(body)
}

// HideSavedRemoteContent marks the remote images saved with a message as
// blocked, for a message whose sender was blocked after they were saved.
func HideSavedRemoteContent(body []byte) []byte {
	return savedRemoteImage.ReplaceAll(body, []byte(` src="" `+remoteImageSrcAttr+`="$1`))
}

var reExtractRemoteSrcs = regexp.MustCompile(`(?i)data-remote-src=["']([^"']+)["']`)

// ExtractRemoteURLs lists the marked remote images to download, decoded from
// their HTML attribute form.
func ExtractRemoteURLs(body string) []string {
	matches := reExtractRemoteSrcs.FindAllStringSubmatch(body, -1)
	seen := make(map[string]bool)
	var urls []string
	for _, m := range matches {
		url := html.UnescapeString(m[1])
		if len(m) > 1 && !seen[url] {
			seen[url] = true
			urls = append(urls, url)
		}
	}
	return urls
}

// RewriteToLocalAssets points each remote image saved in urlToLocal at its
// saved copy. An image that is not there, because it could not be
// downloaded, stays marked as remote, so the reader still loads it through
// Gofer once remote content is allowed and it can work on a later try.
func RewriteToLocalAssets(body []byte, urlToLocal map[string]string) []byte {
	s := string(body)
	for remoteURL, localPath := range urlToLocal {
		for _, form := range []string{html.EscapeString(remoteURL), remoteURL} {
			s = strings.ReplaceAll(s, `src="" data-remote-src="`+form+`"`, `src="`+localPath+`"`)
			s = strings.ReplaceAll(s, `src='' data-remote-src='`+form+`'`, `src='`+localPath+`'`)
			s = strings.ReplaceAll(s, `data-remote-src="`+form+`"`, `src="`+localPath+`"`)
			s = strings.ReplaceAll(s, `data-remote-src='`+form+`'`, `src='`+localPath+`'`)
		}
	}
	return []byte(s)
}

// RestoreUnsavedRemoteImages undoes the mark that older versions of Gofer
// gave the remote images they could not save with a message's remote
// content. Nothing could load those images again, not even allowing remote
// content once more. They become ordinary remote images, which the reader
// loads like the others. It reports whether body changed.
func RestoreUnsavedRemoteImages(body []byte) ([]byte, bool) {
	if !bytes.Contains(body, []byte(removedImageSrcAttr+"=")) {
		return body, false
	}
	// Older versions renamed the attribute in the rendered HTML, so the
	// reverse rename gives back exactly the marks they started from.
	out := bytes.ReplaceAll(body, []byte(removedImageSrcAttr+`="`), []byte(remoteImageSrcAttr+`="`))
	out = bytes.ReplaceAll(out, []byte(removedImageSrcAttr+`='`), []byte(remoteImageSrcAttr+`='`))
	return out, !bytes.Equal(out, body)
}
