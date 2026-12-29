package message

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/emersion/go-message"
	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
	xhtml "golang.org/x/net/html"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

var (
	reHTMLPreviewTag = regexp.MustCompile(`(?is)<\s*/?\s*(?:!doctype|html|head|body|style|script|meta|link|div|span|p|br|table|tbody|thead|tr|td|th|a|img|font|center|blockquote|ul|ol|li)\b[^>]*>`)
	readerWebLinks   = regexp.MustCompile(`(?i)https?://[^\p{Z}\s<>"]+`)
	reCSSBlock       = regexp.MustCompile(`(?is)(?:^|[\s}])(?:body|html|[.#][a-z0-9_-]+|[a-z][a-z0-9_-]*)\s*\{[^}]*\}`)
)

type ParsedMessage struct {
	MessageID   string
	InReplyTo   string
	References  string
	Subject     string
	FromName    string
	FromEmail   string
	To          []Recipient
	CC          []Recipient
	BCC         []Recipient
	DateSent    time.Time
	TextBody    string
	HTMLBody    []byte
	Snippet     string
	Attachments []AttachmentMeta
	Size        int64
	ParseError  error
	// TextError is why a part with text couldn't be read. It is apart from
	// ParseError because the other parts, such as attachments, are fine.
	TextError error
	RawPath   string
}

// Unreadable returns why none of the message's text could be read. It is nil
// when some could, and when the message has no text, such as one that is only
// a file: nothing is wrong with that one.
func (p *ParsedMessage) Unreadable() error {
	if p.TextBody != "" || len(p.HTMLBody) > 0 {
		return nil
	}
	return errors.Join(p.ParseError, p.TextError)
}

type Recipient struct {
	Name  string
	Email string
}

type AttachmentMeta struct {
	Filename    string
	ContentType string
	ContentID   string
	Size        int64
	Inline      bool
	BlobPath    string
}

func ParseMessage(ctx context.Context, r io.Reader, blobStore *store.BlobStore, accountID string, localID int64) (*ParsedMessage, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read raw message: %w", err)
	}

	rawPath, err := blobStore.StoreRaw(ctx, accountID, localID, raw)
	if err != nil {
		return nil, fmt.Errorf("store raw: %w", err)
	}

	parsed := &ParsedMessage{
		Size:    int64(len(raw)),
		RawPath: rawPath,
	}

	msgReader, err := CreatePartReader(bytes.NewReader(raw))
	// An unknown charset still leaves a reader that can be used, which
	// ExtractHTMLBody already relies on.
	if err != nil && !message.IsUnknownCharset(err) {
		parsed.ParseError = fmt.Errorf("parse message: %w", err)
		parsed.TextBody = string(raw)
		parsed.Snippet = truncate(string(raw), 200)
		return parsed, nil
	}

	header := msgReader.Header

	parsed.MessageID, _ = header.MessageID()
	parsed.Subject, _ = header.Subject()
	if parsed.Subject == "" {
		parsed.Subject = i18n.NoSubject
	}

	if ids := ParseMessageIDs(header.Get("In-Reply-To")); len(ids) > 0 {
		parsed.InReplyTo = ids[0]
	}
	parsed.References = header.Get("References")

	if date, err := header.Date(); err == nil {
		parsed.DateSent = date
	}

	if fromList, err := header.AddressList("From"); err == nil && len(fromList) > 0 {
		parsed.FromName = DecodeHeader(fromList[0].Name)
		parsed.FromEmail = fromList[0].Address
	}

	if toList, err := header.AddressList("To"); err == nil {
		for _, addr := range toList {
			parsed.To = append(parsed.To, Recipient{Name: DecodeHeader(addr.Name), Email: addr.Address})
		}
	}

	if ccList, err := header.AddressList("Cc"); err == nil {
		for _, addr := range ccList {
			parsed.CC = append(parsed.CC, Recipient{Name: DecodeHeader(addr.Name), Email: addr.Address})
		}
	}

	// Only a copy kept by its sender has Bcc, such as a draft or a sent
	// message.
	if bccList, err := header.AddressList("Bcc"); err == nil {
		for _, addr := range bccList {
			parsed.BCC = append(parsed.BCC, Recipient{Name: DecodeHeader(addr.Name), Email: addr.Address})
		}
	}

	attID := int64(0)
	var texts textJoiner
	for {
		part, err := msgReader.NextPart()
		if err == io.EOF {
			break
		}
		// A part whose charset is unknown can still be read, as the message
		// above can. Stopping here would also lose the parts after it.
		if err != nil && !message.IsUnknownCharset(err) {
			parsed.ParseError = fmt.Errorf("read part: %w", err)
			break
		}

		switch h := part.Header.(type) {
		case *mail.InlineHeader:
			ct, _, _ := h.ContentType()
			content, readErr := io.ReadAll(part.Body)
			if readErr != nil {
				if strings.HasPrefix(ct, "text/") {
					parsed.TextError = fmt.Errorf("read text part: %w", readErr)
				}
				continue
			}

			switch {
			case ct == "text/html":
				// HTML body selection is handled from the MIME tree below. The
				// flat mail.Reader traversal cannot distinguish mixed fragments
				// from alternative representations.
			case ct == "text/calendar":
				// Exchange replies can contain only an unnamed calendar alternative.
				// Keep it downloadable rather than replacing the human-readable body.
				attID++
				filename, _ := (&mail.AttachmentHeader{Header: h.Header}).Filename()
				if filename == "" {
					filename = "calendar.ics"
				}
				bp, storeErr := blobStore.StoreAttachment(ctx, accountID, localID, attID, filename, bytes.NewReader(content))
				if storeErr != nil {
					parsed.ParseError = fmt.Errorf("store calendar attachment: %w", storeErr)
					continue
				}
				parsed.Attachments = append(parsed.Attachments, AttachmentMeta{
					Filename: filename, ContentType: ct, BlobPath: bp, Size: int64(len(content)),
				})
			case strings.HasPrefix(ct, "text/"):
				texts.add(msgReader.places, content, ct == "text/plain")
			default:
				cid := h.Get("Content-Id")
				cid = strings.Trim(cid, "<>")
				attID++
				filename, _ := (&mail.AttachmentHeader{Header: h.Header}).Filename()
				if filename == "" {
					filename = cid
				}
				if filename == "" {
					filename = fmt.Sprintf("attachment-%d", attID)
				}
				bp, storeErr := blobStore.StoreAttachment(ctx, accountID, localID, attID, filename, bytes.NewReader(content))
				if storeErr != nil {
					continue
				}
				parsed.Attachments = append(parsed.Attachments, AttachmentMeta{
					Filename:    filename,
					ContentType: ct,
					ContentID:   cid,
					// Only CID parts are embedded in the body. Other inline
					// dispositions should remain discoverable as attachments.
					Inline:   cid != "",
					BlobPath: bp,
					Size:     int64(len(content)),
				})
			}

		case *mail.AttachmentHeader:
			attID++
			filename, _ := h.Filename()
			ct, _, _ := h.ContentType()
			if filename == "" {
				if ct == "text/calendar" {
					filename = "calendar.ics"
				} else {
					filename = fmt.Sprintf("attachment-%d", attID)
				}
			}
			if ct == "" {
				ct = "application/octet-stream"
			}

			cid := h.Get("Content-Id")
			cid = strings.Trim(cid, "<>")
			isInline := strings.HasPrefix(strings.ToLower(strings.TrimSpace(h.Get("Content-Disposition"))), "inline")
			if ct == "text/calendar" {
				isInline = false
			}

			var sizeBuf countingWriter
			teeReader := io.TeeReader(part.Body, &sizeBuf)

			bp, storeErr := blobStore.StoreAttachment(ctx, accountID, localID, attID, filename, teeReader)
			if storeErr != nil {
				parsed.ParseError = fmt.Errorf("store attachment %s: %w", filename, storeErr)
				continue
			}

			parsed.Attachments = append(parsed.Attachments, AttachmentMeta{
				Filename:    filename,
				ContentType: ct,
				ContentID:   cid,
				Inline:      isInline,
				BlobPath:    bp,
				Size:        sizeBuf.n,
			})
		}
	}

	parsed.TextBody = texts.text()
	parsed.HTMLBody, err = ExtractHTMLBody(bytes.NewReader(raw))
	if err != nil {
		parsed.ParseError = fmt.Errorf("parse HTML body: %w", err)
	}

	if strings.TrimSpace(parsed.TextBody) == "" && len(parsed.HTMLBody) == 0 {
		for _, attachment := range parsed.Attachments {
			if attachment.ContentType == "text/calendar" {
				// Calendar-only messages still need a readable, cacheable body.
				parsed.TextBody = i18n.CalendarOnlyBody
				break
			}
		}
	}
	parsed.Snippet = GenerateSnippet(parsed.TextBody, parsed.HTMLBody)

	return parsed, nil
}

// textJoiner puts the text of a message together from its text parts, added in
// order. Parts that follow each other, such as a letter and the footer of a
// mailing list, are joined, and of alternative versions one is chosen.
type textJoiner struct {
	// groups has the message itself, then the multiparts around the part
	// added last, from the outermost.
	groups []textGroup
}

// textGroup is the text of the message or of one multipart so far.
type textGroup struct {
	place partPlace // Of the part added last. The message itself has none.
	text  []byte
	plain bool // Whether text has plain text.
}

// add takes the text of the part at places, which PartReader has after
// NextPart returned it.
func (j *textJoiner) add(places []partPlace, text []byte, plain bool) {
	// The multiparts around this part are those around the last one, up to
	// the first in which the two are in different places.
	same := 0
	for same < len(places) && same+1 < len(j.groups) {
		same++
		if j.groups[same].place != places[same-1] {
			break
		}
	}
	j.leave(same + 1)
	for len(j.groups) < len(places)+1 {
		j.groups = append(j.groups, textGroup{})
	}
	for i, place := range places {
		j.groups[i+1].place = place
	}
	j.groups[len(places)].put(text, plain)
}

// leave gives the text of every group after the first n to the one around it.
func (j *textJoiner) leave(n int) {
	for len(j.groups) > n {
		last := j.groups[len(j.groups)-1]
		j.groups = j.groups[:len(j.groups)-1]
		j.groups[len(j.groups)-1].put(last.text, last.plain)
	}
}

// text returns the text of all parts added.
func (j *textJoiner) text() string {
	if len(j.groups) == 0 {
		return ""
	}
	j.leave(1)
	return string(j.groups[0].text)
}

// put adds the text of one part. Of alternative versions, plain text goes
// before other kinds, and then the last, which is the one the sender prefers.
func (g *textGroup) put(text []byte, plain bool) {
	switch {
	case len(bytes.TrimSpace(text)) == 0:
	case len(g.text) == 0:
		g.text, g.plain = text, plain
	case g.place.alternative:
		if plain || !g.plain {
			g.text, g.plain = text, plain
		}
	default:
		if g.text[len(g.text)-1] != '\n' {
			g.text = append(g.text, '\n')
		}
		g.text, g.plain = append(g.text, text...), g.plain || plain
	}
}

func ExtractHTMLBody(r io.Reader) ([]byte, error) {
	entity, err := readEntity(r)
	if err != nil {
		if !message.IsUnknownCharset(err) {
			return nil, fmt.Errorf("parse message: %w", err)
		}
	}
	return extractHTMLFromEntity(entity, 0)
}

// extractHTMLFromEntity preserves the order of HTML fragments inside mixed
// multiparts while selecting one representation from multipart/alternative.
func extractHTMLFromEntity(entity *message.Entity, depth int) ([]byte, error) {
	disposition, _, _ := entity.Header.ContentDisposition()
	if disposition == "attachment" {
		return nil, nil
	}
	multipartReader := partsReader(entity)
	if multipartReader == nil {
		contentType, _, _ := entity.Header.ContentType()
		if contentType != "text/html" {
			return nil, nil
		}
		content, err := io.ReadAll(entity.Body)
		if err != nil {
			return nil, fmt.Errorf("read HTML part: %w", err)
		}
		return content, nil
	}
	if depth >= maxPartDepth {
		return nil, errPartDepth
	}

	contentType, _, _ := entity.Header.ContentType()
	selectAlternative := contentType == "multipart/alternative"
	var selected []byte
	for {
		part, err := nextEntity(multipartReader)
		if err == io.EOF {
			break
		}
		if err != nil {
			if message.IsUnknownCharset(err) {
				// The part body can still be read, matching mail.Reader behavior.
				if part == nil {
					continue
				}
			} else {
				return selected, fmt.Errorf("read MIME part: %w", err)
			}
		}
		body, err := extractHTMLFromEntity(part, depth+1)
		if len(body) > 0 {
			if selectAlternative {
				// MIME alternatives are ordered from least to most preferred.
				selected = body
			} else {
				if len(selected) > 0 {
					selected = append(selected, '\n')
				}
				selected = append(selected, body...)
			}
		}
		if err != nil {
			return selected, err
		}
	}
	return selected, nil
}

func GenerateSnippet(text string, html []byte) string {
	preview := PreviewFromText(text)
	if preview != "" && !looksLikeMarkup(preview) {
		return preview
	}
	if htmlPreview := PreviewFromHTML(html); htmlPreview != "" {
		return htmlPreview
	}
	return preview
}

func PreviewFromText(text string) string {
	text = normalizePreviewText(text)
	if text == "" {
		return ""
	}
	if reHTMLPreviewTag.MatchString(text) {
		if preview := PreviewFromHTML([]byte(text)); preview != "" {
			return preview
		}
	}
	text = normalizePreviewText(reCSSBlock.ReplaceAllString(text, " "))
	return truncate(text, 200)
}

func PreviewFromHTML(raw []byte) string {
	return truncate(TextFromHTML(raw), 200)
}

// TextFromHTML extracts the complete visible text from an HTML message body.
// Unlike PreviewFromHTML, it does not truncate the result, so it is suitable
// for full-text indexing.
func TextFromHTML(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	doc, err := xhtml.Parse(bytes.NewReader(raw))
	if err != nil {
		return ""
	}
	var buf strings.Builder
	appendHTMLText(doc, &buf)
	return strings.TrimSpace(buf.String())
}

// HasUsefulTextPart reports whether the plain alternative has something to read.
func HasUsefulTextPart(plain string) bool {
	text := strings.Join(strings.Fields(plain), " ")
	if text == "" {
		return false
	}
	text = strings.TrimFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r)
	})
	return !strings.EqualFold(text, "Your email client does not support HTML")
}

// TextForReading returns an escaped, wrapping text body for the reader frame.
func TextForReading(plain string, rich []byte) []byte {
	if len(rich) != 0 {
		if doc, err := xhtml.Parse(bytes.NewReader(rich)); err == nil {
			var reader readerText
			reader.appendNode(doc, false)
			plainLength := readerTextLength(plain)
			// A short placeholder or footer can be the only plain alternative.
			// Require a substantial difference before replacing readable text.
			if reader.body.Len() != 0 && (!HasUsefulTextPart(plain) ||
				reader.visible >= 2*plainLength && reader.visible-plainLength >= 32) {
				plain = reader.body.String()
			}
		}
	}
	if strings.TrimSpace(plain) == "" {
		return nil
	}
	return []byte(`<pre style="white-space:pre-wrap;overflow-wrap:anywhere;font:inherit;margin:0">` +
		linkReaderText(plain) + "</pre>")
}

func readerTextLength(text string) int {
	length := 0
	for _, r := range text {
		if !unicode.IsSpace(r) && !unicode.Is(unicode.Cf, r) {
			length++
		}
	}
	return length
}

func linkReaderText(text string) string {
	var out strings.Builder
	start := 0
	for _, match := range readerWebLinks.FindAllStringIndex(text, -1) {
		first, last := match[0], match[1]
		previous, _ := utf8.DecodeLastRuneInString(text[:first])
		if first != 0 && !unicode.IsSpace(previous) && !strings.ContainsRune(`<([{"'`, previous) {
			continue
		}
		addr := text[first:last]
		if previous != '<' || last == len(text) || text[last] != '>' {
			addr = trimReaderLinkPunctuation(addr)
		}
		if !isReaderWebLink(addr) {
			continue
		}
		out.WriteString(stdhtml.EscapeString(text[start:first]))
		escaped := stdhtml.EscapeString(addr)
		out.WriteString(`<a href="` + escaped + `" target="_blank" rel="noopener noreferrer">` + escaped + "</a>")
		start = first + len(addr)
	}
	out.WriteString(stdhtml.EscapeString(text[start:]))
	return out.String()
}

func trimReaderLinkPunctuation(addr string) string {
	parens := strings.Count(addr, ")") - strings.Count(addr, "(")
	brackets := strings.Count(addr, "]") - strings.Count(addr, "[")
	braces := strings.Count(addr, "}") - strings.Count(addr, "{")
	return strings.TrimRightFunc(addr, func(r rune) bool {
		switch r {
		case '.', ',', ':', ';', '!', '?', '\'':
			return true
		case ')':
			parens--
			return parens >= 0
		case ']':
			brackets--
			return brackets >= 0
		case '}':
			braces--
			return braces >= 0
		default:
			return false
		}
	})
}

func isReaderWebLink(addr string) bool {
	if !isWebURL(addr) || strings.ContainsAny(addr, `\<>"`) || strings.ContainsFunc(addr, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}) {
		return false
	}
	parsed, err := url.Parse(addr)
	return err == nil && parsed.Hostname() != "" && parsed.User == nil
}

// readerText collapses HTML whitespace across inline elements. A separator is
// written only when text follows, so block boundaries leave no trailing space.
type readerText struct {
	body    strings.Builder
	leading byte
	pending byte
	visible int
}

func (text *readerText) newLine() {
	text.pending = '\n'
}

func (text *readerText) space() {
	if text.pending == 0 {
		text.pending = ' '
	}
}

func (text *readerText) flushSeparator() {
	if text.body.Len() == 0 {
		text.leading = text.pending
	} else if text.pending != 0 {
		last := text.body.String()[text.body.Len()-1]
		if last != '\n' && (text.pending != ' ' || last != ' ' && last != '\t') {
			text.body.WriteByte(text.pending)
		}
	}
	text.pending = 0
}

func (text *readerText) write(textPart string) {
	if textPart != "" {
		text.flushSeparator()
		text.body.WriteString(textPart)
	}
}

func (text *readerText) appendText(value string, preformatted bool) {
	if preformatted {
		text.write(value)
		text.visible += readerTextLength(value)
		return
	}
	for _, r := range value {
		if unicode.IsSpace(r) {
			text.space()
			continue
		}
		text.flushSeparator()
		text.body.WriteRune(r)
		if !unicode.Is(unicode.Cf, r) {
			text.visible++
		}
	}
}

func (text *readerText) appendNode(n *xhtml.Node, preformatted bool) {
	if n.Type == xhtml.TextNode {
		text.appendText(n.Data, preformatted)
		return
	}
	block := false
	if n.Type == xhtml.ElementNode {
		if shouldSkipPreviewElement(n.Data) || elementHiddenFromPreview(n) {
			return
		}
		switch n.Data {
		case "br":
			if preformatted {
				text.write("\n")
			} else {
				text.newLine()
			}
			return
		case "img":
			alt, _ := htmlAttr(n, "alt")
			text.appendText(alt, preformatted)
			return
		case "tr":
			if !preformatted && text.appendSimpleRow(n) {
				return
			}
		case "a":
			if href, _ := htmlAttr(n, "href"); isReaderWebLink(strings.TrimSpace(href)) {
				text.appendLink(n, strings.TrimSpace(href), preformatted)
				return
			}
		case "pre":
			preformatted = true
		}
		block = isPreviewBlockElement(n.Data)
		if block {
			text.newLine()
		}
		if n.Data == "li" && !preformatted {
			text.write("- ")
		}
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		text.appendNode(child, preformatted)
	}
	if block {
		text.newLine()
	}
}

// Layout rows must keep the structure of their descendants. Only a simple
// data row can be shown as one line of cells separated by vertical bars.
func readerCellHasBlocks(n *xhtml.Node) bool {
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if child.Type != xhtml.ElementNode || shouldSkipPreviewElement(child.Data) || elementHiddenFromPreview(child) {
			continue
		}
		if (child.Data != "br" && isPreviewBlockElement(child.Data)) || readerCellHasBlocks(child) {
			return true
		}
	}
	return false
}

func (text *readerText) appendSimpleRow(row *xhtml.Node) bool {
	var cells []string
	visible := 0
	hasText := false
	for cell := row.FirstChild; cell != nil; cell = cell.NextSibling {
		if cell.Type != xhtml.ElementNode || (cell.Data != "td" && cell.Data != "th") || elementHiddenFromPreview(cell) {
			continue
		}
		if readerCellHasBlocks(cell) {
			return false
		}
		var reader readerText
		reader.appendNode(cell, false)
		value := strings.Join(strings.Fields(reader.body.String()), " ")
		cells = append(cells, value)
		visible += reader.visible
		hasText = hasText || value != ""
	}
	if hasText {
		text.newLine()
		text.write(strings.Join(cells, " | "))
		text.newLine()
		text.visible += visible
	}
	return true
}

func (text *readerText) appendLink(n *xhtml.Node, href string, preformatted bool) {
	var label readerText
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		label.appendNode(child, preformatted)
	}
	switch label.leading {
	case ' ':
		text.space()
	case '\n':
		text.newLine()
	}
	if label.body.String() != href {
		text.write(label.body.String())
	}
	text.visible += label.visible
	// Show the exact destination even when the visible label is another URL.
	// The added address is excluded from the text-length comparison.
	text.space()
	text.write("<" + href + ">")
	switch label.pending {
	case ' ':
		text.space()
	case '\n':
		text.newLine()
	}
}

func appendHTMLText(n *xhtml.Node, buf *strings.Builder) {
	if n == nil {
		return
	}

	if n.Type == xhtml.TextNode {
		writeHTMLTextToken(buf, n.Data)
		return
	}

	if n.Type == xhtml.ElementNode {
		name := strings.ToLower(n.Data)
		if shouldSkipPreviewElement(name) || elementHiddenFromPreview(n) {
			return
		}
		if name == "br" {
			buf.WriteByte(' ')
			return
		}
		if name == "img" {
			alt, _ := htmlAttr(n, "alt")
			writeHTMLTextToken(buf, alt)
		}
		if isPreviewBlockElement(name) {
			buf.WriteByte(' ')
		}
	}

	for child := n.FirstChild; child != nil; child = child.NextSibling {
		appendHTMLText(child, buf)
	}

	if n.Type == xhtml.ElementNode && isPreviewBlockElement(strings.ToLower(n.Data)) {
		buf.WriteByte(' ')
	}
}

func writeHTMLTextToken(buf *strings.Builder, value string) {
	text := normalizePreviewText(value)
	if text == "" {
		return
	}
	if buf.Len() > 0 && !startsWithPunctuation(text) {
		buf.WriteByte(' ')
	}
	buf.WriteString(text)
}

func startsWithPunctuation(s string) bool {
	for _, r := range s {
		switch r {
		case '.', ',', ':', ';', '!', '?', ')', ']', '}':
			return true
		default:
			return false
		}
	}
	return false
}

func shouldSkipPreviewElement(name string) bool {
	switch name {
	case "head", "style", "script", "noscript", "template", "svg", "meta", "link", "title":
		return true
	default:
		return false
	}
}

func elementHiddenFromPreview(n *xhtml.Node) bool {
	if _, ok := htmlAttr(n, "hidden"); ok {
		return true
	}
	if attr, ok := htmlAttr(n, "aria-hidden"); ok && strings.EqualFold(attr, "true") {
		return true
	}
	style, _ := htmlAttr(n, "style")
	style = strings.ToLower(style)
	return strings.Contains(style, "display:none") || strings.Contains(style, "display: none") || strings.Contains(style, "visibility:hidden") || strings.Contains(style, "visibility: hidden")
}

func htmlAttr(n *xhtml.Node, key string) (string, bool) {
	for _, attr := range n.Attr {
		if strings.EqualFold(attr.Key, key) {
			return attr.Val, true
		}
	}
	return "", false
}

func isPreviewBlockElement(name string) bool {
	switch name {
	case "address", "article", "aside", "blockquote", "body", "br", "center", "dd", "div", "dl", "dt", "fieldset", "figcaption", "figure", "footer", "form", "h1", "h2", "h3", "h4", "h5", "h6", "header", "hr", "li", "main", "nav", "ol", "p", "pre", "section", "table", "tbody", "td", "tfoot", "th", "thead", "tr", "ul":
		return true
	default:
		return false
	}
}

func looksLikeMarkup(s string) bool {
	return reHTMLPreviewTag.MatchString(s) || reCSSBlock.MatchString(s)
}

func normalizePreviewText(s string) string {
	s = stdhtml.UnescapeString(s)
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = strings.ReplaceAll(s, "\u200b", "")
	return strings.Join(strings.Fields(s), " ")
}

func truncate(s string, maxLen int) string {
	s = normalizePreviewText(s)
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return string(runes[:maxLen])
}

func init() {
	_ = message.CharsetReader
}

type countingWriter struct {
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n := len(p)
	c.n += int64(n)
	return n, nil
}
