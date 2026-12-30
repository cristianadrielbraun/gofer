package message

import (
	"bytes"
	stdhtml "html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	xhtml "golang.org/x/net/html"
)

var (
	readerWebLinks = regexp.MustCompile(`(?i)https?://[^\p{Z}\s<>"]+`)
	// readerNoMargin finds a paragraph style without space below it. A list
	// such as "0 0 16px" has some, so the zero has to be the only value.
	readerNoMargin = regexp.MustCompile(`(?i)(?:^|[;\s])margin(?:-bottom)?\s*:\s*0(?:\.0+)?[a-z]*\s*(?:;|!|$)`)
	// readerFooterLine is the line mailing lists and mail apps put above a
	// footer or signature.
	readerFooterLine = regexp.MustCompile(`(?m)^(?:_{5,}|--)[ \t\r]*$`)
)

// The text part is left for the HTML when most of the HTML's words are
// missing from it. These limits keep it when the HTML is not a letter either,
// such as a "View in browser" line around a picture.
const (
	readerMinMissingWords = 2  // fewer missing words are no letter
	readerNoticeWords     = 25 // a text part up to this long can be a mere notice
	readerMaxTextShare    = 3  // a longer one stays from this many times the HTML's words
)

// A table row is shown on one line, with bars between its cells, while its
// cells are short. A cell of several lines may have up to these.
const (
	readerCellLines   = 3
	readerCellLetters = 80
)

// TextForReading returns a message as escaped text for the reader frame, with
// its web addresses as links. It uses the text part, or the HTML when there is
// no text part or the text part does not have what the HTML says, such as
// "This is an HTML email." or only a mailing list's footer. A message without
// any text gives nil.
func TextForReading(plain string, rich []byte) []byte {
	if len(rich) != 0 {
		if doc, err := xhtml.Parse(bytes.NewReader(rich)); err == nil {
			if strings.TrimSpace(plain) == "" || textPartLacksHTML(plain, doc) {
				var reader readerText
				reader.appendNode(doc, false)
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

// textPartLacksHTML reports whether most of what the HTML says is missing from
// the text part. It compares their words, as a short letter can be shorter
// than the notice or footer sent as its text part.
func textPartLacksHTML(plain string, doc *xhtml.Node) bool {
	prose := readerText{proseOnly: true}
	prose.appendNode(doc, false)
	rich := readerWords(prose.body.String())
	words := readerWords(plain)
	missing := 0
	for word := range rich {
		if !words[word] {
			missing++
		}
	}
	if missing*2 <= len(rich) {
		return false
	}
	if footer := readerFooterLine.FindStringIndex(plain); footer != nil && len(readerWords(plain[:footer[0]])) == 0 {
		return true
	}
	return missing >= readerMinMissingWords && (len(words) <= readerNoticeWords || len(words) < readerMaxTextShare*len(rich))
}

// readerWords returns the different words of text, without web addresses.
// Scripts written without spaces count each character as a word.
func readerWords(text string) map[string]bool {
	words := make(map[string]bool)
	for _, word := range quoteWords(readerWebLinks.ReplaceAllString(text, " ")) {
		start := 0
		for i, r := range word {
			if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar) {
				if start < i {
					words[word[start:i]] = true
				}
				start = i + utf8.RuneLen(r)
				words[word[i:start]] = true
			}
		}
		if start < len(word) {
			words[word[start:]] = true
		}
	}
	return words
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

// readerGap is the space to leave before the next text, from least to most.
type readerGap int

const (
	readerNoGap readerGap = iota
	readerSpace
	readerNewLine
	readerBlankLine
)

// readerText turns HTML into text. It collapses HTML whitespace across inline
// elements and writes a gap only when text follows, so block boundaries leave
// no trailing space and never more than one blank line.
type readerText struct {
	body    strings.Builder
	leading readerGap // the gap before the first text, for the text around a link
	pending readerGap
	bullet  string // a list item's dash, written together with its first text
	// spacedLine is set on a line that has only a non-breaking space so far,
	// which mail apps write for an empty line.
	spacedLine bool
	visible    int
	// proseOnly leaves out what isn't written text: the descriptions of
	// images and the addresses added to links.
	proseOnly bool
	columns   map[*xhtml.Node]map[int]bool
}

func (text *readerText) gap(gap readerGap) {
	if text.bullet == "" {
		text.pending = max(text.pending, gap)
	}
}

// newLine ends the current line, which becomes a blank one when it only had a
// non-breaking space.
func (text *readerText) newLine() {
	if text.spacedLine {
		text.gap(readerBlankLine)
	}
	text.gap(readerNewLine)
	text.spacedLine = false
}

// lineBreak ends the current line. On a line without text it leaves a blank one.
func (text *readerText) lineBreak() {
	if text.pending >= readerNewLine {
		text.gap(readerBlankLine)
	}
	text.newLine()
}

func (text *readerText) flushSeparator() {
	written := text.body.String()
	if written == "" {
		text.leading = text.pending
	} else {
		lines := len(written) - len(strings.TrimRight(written[max(len(written)-2, 0):], "\n")) - max(len(written)-2, 0)
		switch text.pending {
		case readerSpace:
			if last := written[len(written)-1]; lines == 0 && last != ' ' && last != '\t' {
				text.body.WriteByte(' ')
			}
		case readerNewLine, readerBlankLine:
			for ; lines < int(text.pending-readerSpace); lines++ {
				text.body.WriteByte('\n')
			}
		}
	}
	text.pending = readerNoGap
	text.spacedLine = false
	text.body.WriteString(text.bullet)
	text.bullet = ""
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
		for _, r := range value {
			if !unicode.IsSpace(r) {
				text.visible++
			}
		}
		return
	}
	for _, r := range value {
		betweenWords := text.pending != readerNoGap || text.body.Len() == 0
		switch {
		case r == '\u00a0' && text.pending >= readerNewLine:
			text.spacedLine = true
		case unicode.IsSpace(r):
			text.gap(readerSpace)
		case betweenWords && isReaderFiller(r):
		default:
			text.flushSeparator()
			text.body.WriteRune(r)
			text.visible++
		}
	}
}

// isReaderFiller reports the invisible characters newsletters repeat to push
// their first lines out of the message list's preview. Inside a word they can
// matter, for example in an emoji or in Persian.
func isReaderFiller(r rune) bool {
	switch r {
	case '\u00ad', '\u034f', '\u200b', '\u200c', '\u200d', '\u2060', '\ufeff':
		return true
	}
	return false
}

func (text *readerText) appendNode(n *xhtml.Node, preformatted bool) {
	if n.Type == xhtml.TextNode {
		text.appendText(n.Data, preformatted)
		return
	}
	block := false
	around := readerNewLine
	if n.Type == xhtml.ElementNode {
		if shouldSkipPreviewElement(n.Data) || elementHiddenFromPreview(n) {
			return
		}
		switch n.Data {
		case "br":
			if preformatted {
				text.write("\n")
			} else {
				text.lineBreak()
			}
			return
		case "img":
			if !text.proseOnly {
				alt, _ := htmlAttr(n, "alt")
				text.appendText(alt, preformatted)
			}
			return
		case "tr":
			if !preformatted && text.appendRow(n) {
				return
			}
		case "td", "th":
			if !preformatted && !readerHasContent(n) {
				return
			}
		case "a":
			if href, _ := htmlAttr(n, "href"); !text.proseOnly && isReaderWebLink(strings.TrimSpace(href)) {
				text.appendLink(n, strings.TrimSpace(href), preformatted)
				return
			}
		case "pre":
			preformatted = true
		}
		block = isPreviewBlockElement(n.Data)
		if block {
			around = readerBlockGap(n)
			text.newLine()
			text.gap(around)
		}
		if n.Data == "li" && !preformatted {
			text.bullet = "- "
		}
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		text.appendNode(child, preformatted)
	}
	if n.Type == xhtml.ElementNode && n.Data == "li" {
		text.bullet = ""
	}
	if block {
		text.newLine()
		text.gap(around)
	}
}

// readerBlockGap returns the gap a block has above and below it. Paragraphs
// have a blank line, except the ones mail apps write for every single line.
func readerBlockGap(n *xhtml.Node) readerGap {
	inList := false
	if n.Parent != nil {
		switch n.Parent.Data {
		case "li", "ul", "ol":
			inList = true
		}
	}
	switch n.Data {
	case "p":
		class, _ := htmlAttr(n, "class")
		style, _ := htmlAttr(n, "style")
		if inList || strings.Contains(strings.ToLower(class), "mso") || readerNoMargin.MatchString(style) {
			return readerNewLine
		}
		return readerBlankLine
	case "ul", "ol":
		if inList {
			return readerNewLine
		}
		return readerBlankLine
	case "blockquote", "dl", "figure", "h1", "h2", "h3", "h4", "h5", "h6", "hr", "pre":
		return readerBlankLine
	}
	return readerNewLine
}

// readerHasContent reports whether n shows any text or web address.
func readerHasContent(n *xhtml.Node) bool {
	switch n.Type {
	case xhtml.TextNode:
		return strings.ContainsFunc(n.Data, func(r rune) bool { return !unicode.IsSpace(r) && !isReaderFiller(r) })
	case xhtml.ElementNode:
		if shouldSkipPreviewElement(n.Data) || elementHiddenFromPreview(n) {
			return false
		}
		switch n.Data {
		case "img":
			alt, _ := htmlAttr(n, "alt")
			return strings.TrimSpace(alt) != ""
		case "a":
			if href, _ := htmlAttr(n, "href"); isReaderWebLink(strings.TrimSpace(href)) {
				return true
			}
		}
	}
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if readerHasContent(child) {
			return true
		}
	}
	return false
}

// readerHasLayout reports whether n holds elements that need lines of their
// own, which makes its row part of the message's layout.
func readerHasLayout(n *xhtml.Node) bool {
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		if child.Type != xhtml.ElementNode || shouldSkipPreviewElement(child.Data) || elementHiddenFromPreview(child) {
			continue
		}
		switch child.Data {
		case "blockquote", "h1", "h2", "h3", "h4", "h5", "h6", "ol", "pre", "table", "ul":
			return true
		}
		if readerHasLayout(child) {
			return true
		}
	}
	return false
}

// eachReaderCell calls visit with the visible cells of row, the column each
// starts in and how many it spans.
func eachReaderCell(row *xhtml.Node, visit func(cell *xhtml.Node, column, span int)) {
	column := 0
	for cell := row.FirstChild; cell != nil; cell = cell.NextSibling {
		if cell.Type != xhtml.ElementNode || cell.Data != "td" && cell.Data != "th" || elementHiddenFromPreview(cell) {
			continue
		}
		span := 1
		value, _ := htmlAttr(cell, "colspan")
		if n, err := strconv.Atoi(strings.TrimSpace(value)); err == nil && n > 1 {
			span = min(n, 1000)
		}
		visit(cell, column, span)
		column += span
	}
}

// usedColumns returns the columns of row's table that have content in any
// row. The others are only there for spacing. A cell that spans several columns
// does not say which of them it is for.
func (text *readerText) usedColumns(row *xhtml.Node) map[int]bool {
	table := row.Parent
	if table != nil && table.Data != "table" && table.Parent != nil {
		table = table.Parent
	}
	if used, ok := text.columns[table]; ok {
		return used
	}
	used := make(map[int]bool)
	addRow := func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "tr" && !elementHiddenFromPreview(n) {
			eachReaderCell(n, func(cell *xhtml.Node, column, span int) {
				if span == 1 && !used[column] && readerHasContent(cell) {
					used[column] = true
				}
			})
		}
	}
	for part := table.FirstChild; part != nil; part = part.NextSibling {
		addRow(part)
		if part.Data == "tbody" || part.Data == "thead" || part.Data == "tfoot" {
			for child := part.FirstChild; child != nil; child = child.NextSibling {
				addRow(child)
			}
		}
	}
	if text.columns == nil {
		text.columns = make(map[*xhtml.Node]map[int]bool)
	}
	text.columns[table] = used
	return used
}

// appendRow writes a row of data on one line and reports whether it did. It
// leaves a row with a single cell, or with cells that need lines of their own,
// to be written like any other block: newsletters use those for their layout.
// An empty row is a blank line.
func (text *readerText) appendRow(row *xhtml.Node) bool {
	if !readerHasContent(row) {
		text.newLine()
		text.gap(readerBlankLine)
		return true
	}
	filled := 0
	eachReaderCell(row, func(cell *xhtml.Node, _, _ int) {
		if readerHasContent(cell) {
			filled++
		}
	})
	if filled < 2 || readerHasLayout(row) {
		return false
	}
	used := text.usedColumns(row)
	var cells []string
	visible := 0
	long := false
	eachReaderCell(row, func(cell *xhtml.Node, column, _ int) {
		if !used[column] && !readerHasContent(cell) {
			return
		}
		reader := readerText{proseOnly: text.proseOnly}
		reader.appendNode(cell, false)
		value := reader.body.String()
		lines := len(strings.FieldsFunc(value, func(r rune) bool { return r == '\n' }))
		long = long || lines > readerCellLines || lines > 1 && reader.visible > readerCellLetters
		cells = append(cells, strings.Join(strings.Fields(value), " "))
		visible += reader.visible
	})
	if long {
		return false
	}
	text.newLine()
	text.write(strings.Join(cells, " | "))
	text.newLine()
	text.visible += visible
	return true
}

func (text *readerText) appendLink(n *xhtml.Node, href string, preformatted bool) {
	var label readerText
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		label.appendNode(child, preformatted)
	}
	text.gap(label.leading)
	if label.body.String() != href {
		text.write(label.body.String())
	}
	text.visible += label.visible
	// Show the exact destination even when the visible label is another
	// address. The added one is left out of the cell lengths.
	text.gap(readerSpace)
	text.write("<" + href + ">")
	text.gap(label.pending)
}
