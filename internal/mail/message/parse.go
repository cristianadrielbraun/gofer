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

	msgReader, err := createPartReader(bytes.NewReader(raw))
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
			case ct == "text/plain":
				parsed.TextBody = string(content)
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
				parsed.TextBody = string(content)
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

func ExtractHTMLBody(r io.Reader) ([]byte, error) {
	entity, err := readEntity(r)
	if err != nil {
		if !message.IsUnknownCharset(err) {
			return nil, fmt.Errorf("parse message: %w", err)
		}
	}
	return extractHTMLFromEntity(entity)
}

// extractHTMLFromEntity preserves the order of HTML fragments inside mixed
// multiparts while selecting one representation from multipart/alternative.
func extractHTMLFromEntity(entity *message.Entity) ([]byte, error) {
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
		body, err := extractHTMLFromEntity(part)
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
	appendHTMLText(doc, &buf, false)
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
	if !HasUsefulTextPart(plain) && len(rich) != 0 {
		doc, err := xhtml.Parse(bytes.NewReader(rich))
		if err == nil {
			var buf strings.Builder
			appendHTMLText(doc, &buf, true)
			var lines []string
			for _, line := range strings.Split(buf.String(), "\n") {
				if line = strings.TrimSpace(line); line != "" {
					lines = append(lines, line)
				}
			}
			if len(lines) != 0 {
				plain = strings.Join(lines, "\n")
			}
		}
	}
	if strings.TrimSpace(plain) == "" {
		return nil
	}
	return []byte(`<pre style="white-space:pre-wrap;overflow-wrap:anywhere;font:inherit;margin:0">` +
		linkReaderText(plain) + "</pre>")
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

func appendReaderTableRow(n *xhtml.Node, buf *strings.Builder) {
	var cells []string
	hasText := false
	for cell := n.FirstChild; cell != nil; cell = cell.NextSibling {
		if cell.Type != xhtml.ElementNode || (cell.Data != "td" && cell.Data != "th") || elementHiddenFromPreview(cell) {
			continue
		}
		var text strings.Builder
		appendHTMLText(cell, &text, true)
		value := strings.Join(strings.Fields(text.String()), " ")
		cells = append(cells, value)
		hasText = hasText || value != ""
	}
	if hasText {
		buf.WriteByte('\n')
		buf.WriteString(strings.Join(cells, " | "))
		buf.WriteByte('\n')
	}
}

func appendReaderLink(n *xhtml.Node, buf *strings.Builder) {
	var label strings.Builder
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		appendHTMLText(child, &label, true)
	}
	text := strings.TrimSpace(label.String())
	href, _ := htmlAttr(n, "href")
	href = strings.TrimSpace(href)
	if !isReaderWebLink(href) {
		writeHTMLTextToken(buf, text, true)
		return
	}
	if text != href {
		writeHTMLTextToken(buf, text, true)
	}
	// Keep the full destination visible, including when the label is a
	// different address. The angle brackets mark its exact boundaries.
	buf.WriteString(" <" + href + ">")
}

func appendHTMLText(n *xhtml.Node, buf *strings.Builder, reader bool) {
	if n == nil {
		return
	}

	if n.Type == xhtml.TextNode {
		writeHTMLTextToken(buf, n.Data, reader)
		return
	}

	separator := byte(' ')
	if reader {
		separator = '\n'
	}
	if n.Type == xhtml.ElementNode {
		name := strings.ToLower(n.Data)
		if shouldSkipPreviewElement(name) || elementHiddenFromPreview(n) {
			return
		}
		if reader {
			switch name {
			case "tr":
				appendReaderTableRow(n, buf)
				return
			case "a":
				appendReaderLink(n, buf)
				return
			}
		}
		if name == "br" {
			buf.WriteByte(separator)
			return
		}
		if name == "img" {
			alt, _ := htmlAttr(n, "alt")
			writeHTMLTextToken(buf, alt, reader)
		}
		if isPreviewBlockElement(name) {
			buf.WriteByte(separator)
		}
		if reader && name == "li" {
			buf.WriteString("-")
		}
	}

	for c := n.FirstChild; c != nil; c = c.NextSibling {
		appendHTMLText(c, buf, reader)
	}

	if n.Type == xhtml.ElementNode && isPreviewBlockElement(strings.ToLower(n.Data)) {
		buf.WriteByte(separator)
	}
}

func writeHTMLTextToken(buf *strings.Builder, s string, reader bool) {
	if reader {
		// The HTML parser has already decoded entities in this text.
		s = strings.Join(strings.Fields(s), " ")
	} else {
		s = normalizePreviewText(s)
	}
	if s == "" {
		return
	}
	if buf.Len() > 0 && !startsWithPunctuation(s) {
		buf.WriteByte(' ')
	}
	buf.WriteString(s)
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
