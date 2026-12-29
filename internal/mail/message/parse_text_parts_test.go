package message

import (
	"strings"
	"testing"
	"time"
)

// testParts writes a multipart of the given subtype from its parts, each a
// header and a body.
func testParts(subtype, boundary string, parts ...string) string {
	var b strings.Builder
	b.WriteString("Content-Type: multipart/" + subtype + "; boundary=" + boundary + "\r\n\r\n")
	for _, part := range parts {
		b.WriteString("--" + boundary + "\r\n" + part + "\r\n")
	}
	b.WriteString("--" + boundary + "--\r\n")
	return b.String()
}

// A message can have its text in several parts, such as a letter and the
// footer of a mailing list. None of them may go missing.
func TestParseMessageKeepsEveryTextPart(t *testing.T) {
	const (
		letter  = "Content-Type: text/plain\r\n\r\nLunch on Friday?"
		footer  = "Content-Type: text/plain\r\n\r\nSent to the lunch list"
		blank   = "Content-Type: text/plain\r\n\r\n\r\n"
		broken  = "Content-Type: text/plain\r\nContent-Transfer-Encoding: base64\r\n\r\n%%%%"
		html    = "Content-Type: text/html\r\n\r\n<p>Lunch on Friday?</p>"
		amp     = "Content-Type: text/x-amp-html\r\n\r\n<html amp4email></html>"
		logFile = "Content-Type: text/x-log; name=oven.log\r\nContent-Disposition: inline; filename=oven.log\r\n\r\noven on"
		headers = "Content-Type: text/rfc822-headers\r\n\r\nSubject: Lunch on Friday?"
		image   = "Content-Type: image/png; name=menu.png\r\nContent-Disposition: attachment; filename=menu.png\r\n\r\npng"
	)
	for _, tc := range []struct {
		name, content, text, files string
	}{
		{"a footer", testParts("mixed", "m", letter, footer), "Lunch on Friday?\nSent to the lunch list", ""},
		{"text around a file", testParts("mixed", "m", letter, image, footer), "Lunch on Friday?\nSent to the lunch list", "menu.png"},
		{"an empty part", testParts("mixed", "m", letter, blank), "Lunch on Friday?", ""},
		{"a part that can't be read", testParts("mixed", "m", letter, broken, footer), "Lunch on Friday?\nSent to the lunch list", ""},
		{"the headers of returned mail", testParts("report", "r", letter, headers), "Lunch on Friday?\nSubject: Lunch on Friday?", ""},
		{"a text file", testParts("mixed", "m", letter, logFile), "Lunch on Friday?\noven on", ""},
		{"only a text file", logFile, "oven on", ""},
		{"a text file and a blank text", testParts("mixed", "m", blank, logFile), "oven on", ""},
		{"two versions of the text", testParts("alternative", "a", letter, footer), "Sent to the lunch list", ""},
		{"a version for some mail apps", testParts("alternative", "a", letter, amp, html), "Lunch on Friday?", ""},
		{"versions and a footer", testParts("mixed", "m", testParts("alternative", "a", letter, html), footer), "Lunch on Friday?\nSent to the lunch list", ""},
		{"versions one after the other", testParts("mixed", "m", testParts("alternative", "a", letter, html), testParts("alternative", "b", footer, html)), "Lunch on Friday?\nSent to the lunch list", ""},
		{"a version in several parts", testParts("alternative", "a", testParts("mixed", "m", letter, footer), html), "Lunch on Friday?\nSent to the lunch list", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, _ := parseTestMessage(t, testMailHeader+tc.content)
			if text := strings.ReplaceAll(parsed.TextBody, "\r\n", "\n"); text != tc.text {
				t.Errorf("TextBody = %q, want %q", text, tc.text)
			}
			var files []string
			for _, a := range parsed.Attachments {
				files = append(files, a.Filename)
			}
			if got := strings.Join(files, ","); got != tc.files {
				t.Errorf("files = %q, want %q", got, tc.files)
			}
			if parsed.ParseError != nil {
				t.Errorf("ParseError = %v", parsed.ParseError)
			}
		})
	}

	parsed, _ := parseTestMessage(t, testMailHeader+testParts("mixed", "m", letter, footer))
	if want := "Lunch on Friday? Sent to the lunch list"; parsed.Snippet != want {
		t.Errorf("Snippet = %q, want %q", parsed.Snippet, want)
	}
}

// A message may have any number of tiny parts, so joining them may not go
// through the text again for each one.
func TestTextJoinerTakesManyParts(t *testing.T) {
	const parts = 1_000_000
	var texts textJoiner
	started := time.Now()
	for i := range parts {
		texts.add([]partPlace{{index: 1}, {index: i + 1}}, []byte("a"), true)
	}
	if got := len(texts.text()); got != 2*parts-1 {
		t.Errorf("the text has %d bytes, want %d", got, 2*parts-1)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Errorf("joining %d parts took %v", parts, took)
	}
}
