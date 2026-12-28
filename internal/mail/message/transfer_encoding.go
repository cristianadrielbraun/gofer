package message

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"regexp"
	"strings"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
	"github.com/emersion/go-message/textproto"
)

var (
	// reEncodingToken matches a value that is one token, with at most stray
	// blanks, dots or commas after it.
	reEncodingToken = regexp.MustCompile(`^([A-Za-z0-9_-]+)[\s.,]*$`)
	// knownEncodings maps what senders write to what go-message accepts.
	knownEncodings = map[string]string{
		"7bit": "7bit", "7-bit": "7bit",
		"8bit": "8bit", "8-bit": "8bit",
		"binary":           "binary",
		"quoted-printable": "quoted-printable", "quotedprintable": "quoted-printable", "quoted_printable": "quoted-printable",
		"base64": "base64",
	}
)

// stripHeaderComments replaces RFC 5322 comments, which can nest and escape,
// with a blank, so that a comment never joins the words around it. A comment
// that is never closed is not one, and s is returned as it is.
func stripHeaderComments(s string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && depth > 0 && i+1 < len(s):
			i++
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
			if depth == 0 {
				b.WriteByte(' ')
			}
		case depth == 0:
			b.WriteByte(c)
		}
	}
	if depth > 0 {
		return s
	}
	return b.String()
}

// cleanTransferEncoding returns the encoding to read a part with when its
// Content-Transfer-Encoding value is written in a form go-message rejects
// ("8bit;", "\"base64\"", "8-bit", "7bit (note)", "base64; charset=utf-8"),
// but is exactly one known encoding once comments, quotes and parameters are
// dropped. It returns "" for a value go-message already accepts, and for one
// that is not exactly one known encoding: such a part stays unread, as before,
// because guessing could show a body decoded the wrong way.
func cleanTransferEncoding(value string) string {
	// An empty value, and one in the form go-message accepts, is the common
	// case and needs no more work.
	if lower := strings.ToLower(value); knownEncodings[lower] == lower {
		return ""
	}
	cleaned := stripHeaderComments(value)
	if i := strings.IndexByte(cleaned, ';'); i >= 0 {
		cleaned = cleaned[:i]
	}
	m := reEncodingToken.FindStringSubmatch(strings.Trim(cleaned, " \t\"'"))
	if m == nil {
		return ""
	}
	return knownEncodings[strings.ToLower(m[1])]
}

// newEntity is message.New, except that a Content-Transfer-Encoding value
// with a typo is read as the encoding it names (see cleanTransferEncoding).
// The fix goes into a copy of the header, before go-message decodes the body,
// so that the transfer encoding is undone before the charset is converted.
func newEntity(h textproto.Header, body io.Reader) (*message.Entity, error) {
	if enc := cleanTransferEncoding(h.Get("Content-Transfer-Encoding")); enc != "" {
		h = h.Copy()
		h.Set("Content-Transfer-Encoding", enc)
	}
	return message.New(message.Header{Header: h}, body)
}

// readEntity is message.Read with the fix of newEntity. message.Read starts to
// decode the body as soon as it has the header, so when the header needs the
// fix, it is read again from the bytes message.Read took from r.
func readEntity(r io.Reader) (*message.Entity, error) {
	rec := &recordingReader{r: r}
	e, err := message.Read(rec)
	taken := rec.stop()
	if e == nil || cleanTransferEncoding(e.Header.Get("Content-Transfer-Encoding")) == "" {
		return e, err
	}
	br := bufio.NewReader(io.MultiReader(bytes.NewReader(taken), r))
	h, headerErr := textproto.ReadHeader(br)
	if headerErr != nil {
		return e, err
	}
	return newEntity(h, br)
}

// recordingReader keeps what is read through it until stop is called.
type recordingReader struct {
	r       io.Reader
	taken   []byte
	stopped bool
}

func (r *recordingReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if !r.stopped {
		r.taken = append(r.taken, p[:n]...)
	}
	return n, err
}

func (r *recordingReader) stop() []byte {
	taken := r.taken
	r.taken, r.stopped = nil, true
	return taken
}

// partsReader returns a reader of the parts of e, or nil when e is not a
// multipart, like e.MultipartReader, whose reader returns parts already
// decoded. Its parts are read with nextEntity.
func partsReader(e *message.Entity) *textproto.MultipartReader {
	mediaType, params, _ := e.Header.ContentType()
	if !strings.HasPrefix(mediaType, "multipart/") {
		return nil
	}
	return textproto.NewMultipartReader(e.Body, params["boundary"])
}

// nextEntity returns the next part of mr, like the NextPart method of a
// message.MultipartReader, with the fix of newEntity.
func nextEntity(mr *textproto.MultipartReader) (*message.Entity, error) {
	p, err := mr.NextPart()
	if err != nil {
		return nil, err
	}
	return newEntity(p.Header, p)
}

// maxPartDepth is how many parts inside parts are read. Every level is read
// again by each one around it, so a small message with thousands of them would
// take minutes. Real mail has a handful.
const maxPartDepth = 50

var errPartDepth = errors.New("the message has too many parts inside parts")

// PartReader returns the parts of a message the way mail.Reader does: the
// same parts in the same order, with the same header types and errors. It
// differs in reading a part whose Content-Transfer-Encoding has a typo, where
// mail.Reader stops (see newEntity), and in stopping with an error at parts
// more than maxPartDepth deep.
type PartReader struct {
	Header  mail.Header
	single  *message.Entity
	readers []*textproto.MultipartReader
	places  []partPlace
}

// partPlace is where a part is inside one multipart.
type partPlace struct {
	// alternative is whether the parts of the multipart are versions of the
	// same content, of which a reader shows one.
	alternative bool
	index       int
}

// CreatePartReader is mail.CreateReader for a PartReader. With an unknown
// charset it returns an error and a PartReader that can be used.
func CreatePartReader(r io.Reader) (*PartReader, error) {
	e, err := readEntity(r)
	if err != nil && !message.IsUnknownCharset(err) {
		return nil, err
	}
	pr := &PartReader{Header: mail.Header{Header: e.Header}}
	if mr := partsReader(e); mr != nil {
		pr.enter(e, mr)
	} else {
		pr.single = e
	}
	return pr, err
}

// enter makes the parts of e, which mr reads, the next ones.
func (r *PartReader) enter(e *message.Entity, mr *textproto.MultipartReader) {
	mediaType, _, _ := e.Header.ContentType()
	r.readers = append(r.readers, mr)
	r.places = append(r.places, partPlace{alternative: mediaType == "multipart/alternative"})
}

// NextPart is mail.Reader.NextPart.
func (r *PartReader) NextPart() (*mail.Part, error) {
	if e := r.single; e != nil {
		r.single = nil
		return mailPart(e), nil
	}
	for len(r.readers) > 0 {
		e, err := nextEntity(r.readers[len(r.readers)-1])
		if err == io.EOF {
			r.readers = r.readers[:len(r.readers)-1]
			r.places = r.places[:len(r.places)-1]
			continue
		}
		if err != nil && !message.IsUnknownCharset(err) {
			return nil, err
		}
		r.places[len(r.places)-1].index++
		if mr := partsReader(e); mr != nil {
			if len(r.readers) >= maxPartDepth {
				return nil, errPartDepth
			}
			r.enter(e, mr)
			continue
		}
		return mailPart(e), err
	}
	return nil, io.EOF
}

// mailPart gives e the header type mail.Reader would give it.
func mailPart(e *message.Entity) *mail.Part {
	t, _, _ := e.Header.ContentType()
	disp, _, _ := e.Header.ContentDisposition()
	if disp == "inline" || (disp != "attachment" && strings.HasPrefix(t, "text/")) {
		return &mail.Part{Header: &mail.InlineHeader{Header: e.Header}, Body: e.Body}
	}
	return &mail.Part{Header: &mail.AttachmentHeader{Header: e.Header}, Body: e.Body}
}
