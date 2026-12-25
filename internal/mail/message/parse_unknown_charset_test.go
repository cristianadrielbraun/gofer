package message

import (
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/store"
)

// A charset name go-message does not know must not turn the whole message,
// headers included, into the body.
func TestParseMessageReadsSinglePartWithUnknownCharset(t *testing.T) {
	const headers = "From: Alex <alex@example.com>\r\nTo: sam@example.net\r\nSubject: Lunch on Friday?\r\nMessage-Id: <4@example.com>\r\nMIME-Version: 1.0\r\n"
	tests := []struct {
		name, contentType, body string
		wantText, wantHTML      string
	}{
		{"plain", "text/plain; charset=x-no-such-charset", "See you at noon.\r\n", "See you at noon.", ""},
		{"html", "text/html; charset=x-no-such-charset", "<p>See you at noon.</p>\r\n", "", "<p>See you at noon.</p>"},
		{"known charset is still converted", "text/plain; charset=iso-8859-2", "Caf\xe8\r\n", "Caf\u010d", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := headers + "Content-Type: " + tt.contentType + "\r\nContent-Transfer-Encoding: 8bit\r\n\r\n" + tt.body
			parsed, err := ParseMessage(context.Background(), strings.NewReader(raw), store.NewBlobStore(t.TempDir()), "account", 1)
			if err != nil {
				t.Fatalf("ParseMessage() error = %v", err)
			}
			if parsed.ParseError != nil {
				t.Fatalf("ParseError = %v, want nil", parsed.ParseError)
			}
			if parsed.Subject != "Lunch on Friday?" || parsed.FromEmail != "alex@example.com" {
				t.Fatalf("Subject = %q, FromEmail = %q, want the header fields", parsed.Subject, parsed.FromEmail)
			}
			if got := strings.TrimSpace(parsed.TextBody); got != tt.wantText {
				t.Fatalf("TextBody = %q, want %q", got, tt.wantText)
			}
			if got := strings.TrimSpace(string(parsed.HTMLBody)); got != tt.wantHTML {
				t.Fatalf("HTMLBody = %q, want %q", got, tt.wantHTML)
			}
		})
	}
}

// A part with an unknown charset is shown as it is, and the parts after it,
// attachments included, are read too.
func TestParseMessageReadsPartsWithUnknownCharset(t *testing.T) {
	const headers = "From: Alex <alex@example.com>\r\nTo: sam@example.net\r\nSubject: Lunch on Friday?\r\nMessage-Id: <6@example.com>\r\nMIME-Version: 1.0\r\n"
	const plain = "Content-Type: text/plain; charset=x-no-such-charset\r\nContent-Transfer-Encoding: base64\r\n\r\nU2VlIHlvdSBhdCBub29uLg==\r\n"
	const html = "Content-Type: text/html; charset=x-no-such-charset\r\n\r\n<p>See you at noon.</p>\r\n"
	const menu = "Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=menu.pdf\r\nContent-Transfer-Encoding: base64\r\n\r\naGVsbG8=\r\n"
	tests := []struct {
		name, raw, wantHTML string
		wantAttachments     int
	}{
		{"attachment after the text", headers + "Content-Type: multipart/mixed; boundary=mix\r\n\r\n--mix\r\n" + plain + "--mix\r\n" + menu + "--mix--\r\n", "", 1},
		{"text and HTML", headers + "Content-Type: multipart/alternative; boundary=alt\r\n\r\n--alt\r\n" + plain + "--alt\r\n" + html + "--alt--\r\n", "<p>See you at noon.</p>", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed, err := ParseMessage(context.Background(), strings.NewReader(tt.raw), store.NewBlobStore(t.TempDir()), "account", 1)
			if err != nil {
				t.Fatalf("ParseMessage() error = %v", err)
			}
			if parsed.ParseError != nil {
				t.Errorf("ParseError = %v, want nil", parsed.ParseError)
			}
			if got := strings.TrimSpace(parsed.TextBody); got != "See you at noon." {
				t.Errorf("TextBody = %q", got)
			}
			if got := strings.TrimSpace(string(parsed.HTMLBody)); got != tt.wantHTML {
				t.Errorf("HTMLBody = %q, want %q", got, tt.wantHTML)
			}
			if len(parsed.Attachments) != tt.wantAttachments {
				t.Errorf("Attachments = %+v, want %d", parsed.Attachments, tt.wantAttachments)
			}
		})
	}
}

// Only the unknown-charset error is ignored. A message go-message cannot read
// for another reason still falls back to its raw text, as before.
func TestParseMessageKeepsRawFallbackForOtherReadErrors(t *testing.T) {
	raw := "From: Alex <alex@example.com>\r\nTo: sam@example.net\r\nSubject: Lunch on Friday?\r\nMessage-Id: <5@example.com>\r\n" +
		"MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: x-no-such-encoding\r\n\r\nSee you at noon.\r\n"
	parsed, err := ParseMessage(context.Background(), strings.NewReader(raw), store.NewBlobStore(t.TempDir()), "account", 1)
	if err != nil {
		t.Fatalf("ParseMessage() error = %v", err)
	}
	if parsed.ParseError == nil || !strings.Contains(parsed.TextBody, "Subject: Lunch on Friday?") {
		t.Fatalf("ParseError = %v, TextBody = %q, want the raw fallback", parsed.ParseError, parsed.TextBody)
	}
}
