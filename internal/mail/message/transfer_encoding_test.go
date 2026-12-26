package message

import (
	"context"
	"encoding/base64"
	"io"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/store"
)

const testMailHeader = "From: Alex <alex@example.com>\r\nTo: sam@example.net\r\nSubject: Lunch on Friday?\r\n" +
	"Message-Id: <lunch@example.com>\r\nMIME-Version: 1.0\r\n"

func parseTestMessage(t *testing.T, raw string) (*ParsedMessage, *store.BlobStore) {
	t.Helper()
	blobs := store.NewBlobStore(t.TempDir())
	parsed, err := ParseMessage(context.Background(), strings.NewReader(raw), blobs, "account", 1)
	if err != nil {
		t.Fatalf("ParseMessage() error = %v", err)
	}
	return parsed, blobs
}

// Senders write the transfer encoding in forms go-message rejects. When the
// value is still exactly one known encoding, the message must open like in
// other mail programs.
func TestParseMessageReadsTransferEncodingTypos(t *testing.T) {
	const plain = "Lunch at noon, caf\u00e9 on the corner."
	const html = "<html><body>Lunch at <b>noon</b>, caf\u00e9 on the corner.</body></html>"
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	qp := func(s string) string { return strings.ReplaceAll(s, "\u00e9", "=C3=A9") }
	single := func(contentType, encoding, body string) string {
		return testMailHeader + "Content-Type: " + contentType + "; charset=utf-8\r\nContent-Transfer-Encoding: " + encoding + "\r\n\r\n" + body + "\r\n"
	}
	alternative := func(encoding, plainBody, htmlBody string) string {
		return testMailHeader + "Content-Type: multipart/alternative; boundary=\"alt\"\r\n\r\n" +
			"--alt\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: " + encoding + "\r\n\r\n" + plainBody + "\r\n" +
			"--alt\r\nContent-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: " + encoding + "\r\n\r\n" + htmlBody + "\r\n" +
			"--alt--\r\n"
	}
	tests := map[string]struct {
		raw, wantText, wantHTML string
	}{
		"8bit;":                   {single("text/plain", "8bit;", plain), plain, ""},
		`"8bit"`:                  {single("text/plain", `"8bit"`, plain), plain, ""},
		"8bit (comment)":          {single("text/plain", "8bit (sent by a list)", plain), plain, ""},
		"8-bit":                   {single("text/plain", "8-bit", plain), plain, ""},
		"base64; charset=utf-8":   {single("text/plain", "base64; charset=utf-8", b64(plain)), plain, ""},
		"quoted_printable;":       {single("text/plain", "quoted_printable;", qp(plain)), plain, ""},
		"folded value":            {single("text/plain", "\r\n 8bit;", plain), plain, ""},
		"HTML only":               {single("text/html", "8bit;", html), "", html},
		"alternative":             {alternative("8bit;", plain, html), plain, html},
		"alternative, LF":         {strings.ReplaceAll(alternative("8bit;", plain, html), "\r\n", "\n"), plain, html},
		"alternative, base64":     {alternative(`"base64"`, b64(plain), b64(html)), plain, html},
		"alternative, folded QP;": {alternative("\r\n\tquoted-printable;", qp(plain), qp(html)), plain, html},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			parsed, _ := parseTestMessage(t, test.raw)
			if parsed.ParseError != nil {
				t.Fatalf("ParseError = %v", parsed.ParseError)
			}
			if got := strings.TrimSpace(parsed.TextBody); got != test.wantText {
				t.Errorf("TextBody = %q, want %q", got, test.wantText)
			}
			if got := strings.TrimSpace(string(parsed.HTMLBody)); got != test.wantHTML {
				t.Errorf("HTMLBody = %q, want %q", got, test.wantHTML)
			}
		})
	}
}

// The transfer encoding is undone before the charset is converted, as for a
// value go-message accepts.
func TestParseMessageDecodesTransferEncodingTypoBeforeCharset(t *testing.T) {
	latin2 := base64.StdEncoding.EncodeToString([]byte("Pozv\xe1nka na obed"))
	raw := testMailHeader + "Content-Type: text/plain; charset=iso-8859-2\r\nContent-Transfer-Encoding: base64;\r\n\r\n" + latin2 + "\r\n"
	parsed, _ := parseTestMessage(t, raw)
	if parsed.ParseError != nil || strings.TrimSpace(parsed.TextBody) != "Pozv\u00e1nka na obed" {
		t.Fatalf("TextBody = %q, ParseError = %v", parsed.TextBody, parsed.ParseError)
	}
}

// A mixed message with a nested alternative and an attachment, all with a
// typo, is read whole. The saved message and the stored attachment stay
// exactly as received.
func TestParseMessageReadsMixedMessageWithTransferEncodingTypos(t *testing.T) {
	payload := "--alt\r\nContent-Transfer-Encoding: 8bit;\r\n\r\nnot a part\r\n"
	for name, eol := range map[string]string{"CRLF": "\r\n", "LF": "\n"} {
		t.Run(name, func(t *testing.T) {
			raw := strings.ReplaceAll(testMailHeader+"Content-Type: multipart/mixed; boundary=\"mix\"\r\nContent-Transfer-Encoding: 8bit;\r\n\r\n"+
				"--mix\r\nContent-Type: multipart/alternative; boundary=\"alt\"\r\n\r\n"+
				"--alt\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit;\r\n\r\nSee the menu.\r\n"+
				"--alt\r\nContent-Type: text/html; charset=utf-8\r\nContent-Transfer-Encoding: 8BIT (as sent);\r\n\r\n<p>See the menu.</p>\r\n"+
				"--alt--\r\n", "\r\n", eol) +
				"--mix" + eol + "Content-Type: application/octet-stream" + eol + "Content-Disposition: attachment; filename=\"menu.bin\"" + eol +
				"Content-Transfer-Encoding: base64;" + eol + eol + base64.StdEncoding.EncodeToString([]byte(payload)) + eol +
				"--mix--" + eol
			parsed, blobs := parseTestMessage(t, raw)
			if parsed.ParseError != nil {
				t.Fatalf("ParseError = %v", parsed.ParseError)
			}
			if got := strings.TrimSpace(parsed.TextBody); got != "See the menu." {
				t.Errorf("TextBody = %q", got)
			}
			if got := strings.TrimSpace(string(parsed.HTMLBody)); got != "<p>See the menu.</p>" {
				t.Errorf("HTMLBody = %q", got)
			}
			saved, err := ReadSavedMessage(context.Background(), parsed.RawPath)
			if err != nil || string(saved) != raw {
				t.Fatalf("the saved message differs from the received one (err %v)", err)
			}
			if len(parsed.Attachments) != 1 || parsed.Attachments[0].Filename != "menu.bin" {
				t.Fatalf("Attachments = %+v", parsed.Attachments)
			}
			reader, err := blobs.ReadAttachment(parsed.Attachments[0].BlobPath)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			if stored, _ := io.ReadAll(reader); string(stored) != payload {
				t.Fatalf("stored attachment = %q, want %q", stored, payload)
			}
		})
	}
}

// A value that is not exactly one known encoding is not guessed at: the part
// stays unread and the error is reported, as before.
func TestParseMessageLeavesUnknownTransferEncodingsAlone(t *testing.T) {
	for _, encoding := range []string{"x-gzip64", "8bit base64", "base64.custom", "=?utf-8?Q?8bit?=", "8(note)bit", "8bit (never closed"} {
		t.Run(encoding, func(t *testing.T) {
			raw := testMailHeader + "Content-Type: multipart/alternative; boundary=\"alt\"\r\n\r\n" +
				"--alt\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: " + encoding + "\r\n\r\nSee the menu.\r\n" +
				"--alt--\r\n"
			parsed, _ := parseTestMessage(t, raw)
			if parsed.ParseError == nil || !strings.Contains(parsed.ParseError.Error(), "unhandled encoding") {
				t.Errorf("ParseError = %v, want an unhandled encoding", parsed.ParseError)
			}
			if parsed.TextBody != "" || len(parsed.HTMLBody) != 0 {
				t.Errorf("TextBody = %q, HTMLBody = %q, want both empty", parsed.TextBody, parsed.HTMLBody)
			}
		})
	}
}
