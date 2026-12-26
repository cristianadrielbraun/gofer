package message

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
	xhtml "golang.org/x/net/html"
)

// digestMaxDepth is how deep ContentDigest follows parts inside parts before
// it takes the message as it is written.
const digestMaxDepth = 20

// ContentDigest returns a short key for what a message says: who wrote it to
// whom, its subject and date, its text and links, and its attachments. Two
// messages with the same digest are the same message, however each server
// that handled it encoded it and whatever headers they added on the way. The
// plain text next to an HTML version of the same text is left out, as Outlook
// writes its own.
//
// A Message-ID can't tell this: mailing lists, some programs and anyone who
// wants to can give it to different messages. What can't be read counts as it
// is written, so messages are taken for different ones when in doubt.
func ContentDigest(raw []byte) string {
	hash := sha256.New()
	add := func(value string) {
		// Each value goes in with its length, so none runs into the next.
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(value)))
		_, _ = hash.Write(size[:])
		_, _ = io.WriteString(hash, value)
	}
	entity, err := message.Read(bytes.NewReader(raw))
	if entity == nil || (err != nil && !digestReadable(err)) {
		add("raw")
		add(string(unixLines(raw)))
		return string(hash.Sum(nil))
	}
	header := mail.Header{Header: entity.Header}
	for _, field := range []string{"From", "To", "Cc"} {
		add(digestAddresses(header, field))
	}
	add(withoutSpace(DecodeHeader(header.Get("Subject"))))
	if date, err := header.Date(); err == nil && !date.IsZero() {
		add(strconv.FormatInt(date.Unix(), 10))
	} else {
		add(strings.TrimSpace(header.Get("Date")))
	}
	parts, err := digestParts(entity, 0)
	if err != nil {
		add("raw")
		_, body, _ := bytes.Cut(unixLines(raw), []byte("\n\n"))
		add(string(body))
		return string(hash.Sum(nil))
	}
	// Outlook gives attachments in another order than they were sent.
	slices.SortStableFunc(parts, func(a, b digestPart) int {
		if a.kind == digestFile && b.kind == digestFile {
			return strings.Compare(a.value, b.value)
		}
		return int(a.kind) - int(b.kind)
	})
	for _, part := range parts {
		if part.value == "" {
			continue
		}
		add(strconv.Itoa(int(part.kind)))
		add(part.value)
	}
	return string(hash.Sum(nil))
}

type digestKind int

const (
	digestText digestKind = iota
	digestHTML
	digestFile
)

type digestPart struct {
	kind  digestKind
	value string
}

var errDigestDepth = errors.New("too many parts inside parts")

// digestReadable reports whether a part that came with this error can still
// be read, only without decoding it.
func digestReadable(err error) bool {
	return message.IsUnknownCharset(err) || message.IsUnknownEncoding(err)
}

// digestParts returns what each part of a message holds.
func digestParts(entity *message.Entity, depth int) ([]digestPart, error) {
	if depth > digestMaxDepth {
		return nil, errDigestDepth
	}
	contentType, params, _ := entity.Header.ContentType()
	if reader := entity.MultipartReader(); reader != nil {
		var parts []digestPart
		for {
			child, err := reader.NextPart()
			// A message cut short wraps io.EOF in another error, and counts
			// as one that can't be read.
			if err == io.EOF {
				break
			}
			if child == nil || (err != nil && !digestReadable(err)) {
				return nil, err
			}
			inside, err := digestParts(child, depth+1)
			if err != nil {
				return nil, err
			}
			parts = append(parts, inside...)
		}
		if contentType == "multipart/alternative" && slices.ContainsFunc(parts, func(p digestPart) bool { return p.kind == digestHTML }) {
			parts = slices.DeleteFunc(parts, func(p digestPart) bool { return p.kind == digestText })
		}
		return parts, nil
	}
	content, err := io.ReadAll(entity.Body)
	if err != nil {
		return nil, err
	}
	disposition, dispositionParams, _ := entity.Header.ContentDisposition()
	named := params["name"] != "" || dispositionParams["filename"] != ""
	if disposition != "attachment" && !named {
		switch contentType {
		case "text/html":
			return []digestPart{{digestHTML, htmlContent(content)}}, nil
		case "text/plain", "":
			return []digestPart{{digestText, withoutSpace(string(content))}}, nil
		}
	}
	if strings.HasPrefix(contentType, "text/") || strings.HasPrefix(contentType, "message/") {
		content = unixLines(content)
	}
	sum := sha256.Sum256(content)
	return []digestPart{{digestFile, string(sum[:])}}, nil
}

// digestAddresses returns the addresses of a header field, without the
// names, which some servers rewrite.
func digestAddresses(header mail.Header, field string) string {
	list, err := header.AddressList(field)
	if err != nil {
		return withoutSpace(header.Get(field))
	}
	addresses := make([]string, 0, len(list))
	for _, address := range list {
		addresses = append(addresses, strings.ToLower(strings.TrimSpace(address.Address)))
	}
	slices.Sort(addresses)
	return strings.Join(addresses, "\n")
}

// htmlContent returns the text of an HTML body and where its links and
// images point, without the markup and styles, which some servers rewrite.
func htmlContent(raw []byte) string {
	var out strings.Builder
	skip := ""
	tokenizer := xhtml.NewTokenizer(bytes.NewReader(raw))
	for {
		switch tokenizer.Next() {
		case xhtml.ErrorToken:
			// The end of the text; the tokenizer reads anything else.
			return out.String()
		case xhtml.TextToken:
			if skip == "" {
				out.WriteString(withoutSpace(string(tokenizer.Text())))
			}
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			token := tokenizer.Token()
			for _, attr := range token.Attr {
				if attr.Key == "href" || attr.Key == "src" {
					out.WriteString("\x00" + withoutSpace(attr.Val) + "\x00")
				}
			}
			if token.Type == xhtml.StartTagToken && (token.Data == "style" || token.Data == "script" || token.Data == "title") {
				skip = token.Data
			}
		case xhtml.EndTagToken:
			if name, _ := tokenizer.TagName(); string(name) == skip {
				skip = ""
			}
		}
	}
}

// withoutSpace leaves out all white space, as servers wrap lines and turn
// spaces into non-breaking ones and back.
func withoutSpace(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, text)
}

func unixLines(raw []byte) []byte {
	return bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
}
