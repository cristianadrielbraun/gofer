package handler

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// Each level of parts inside parts is read again by every one around it, so
// thousands of them must be given up on early.
func TestDeeplyNestedMessagesAreGivenUpOnEarly(t *testing.T) {
	const depth = 8000
	var b strings.Builder
	b.WriteString("From: alex@example.com\r\nTo: robin@example.com\r\nSubject: Lunch\r\n")
	for i := range depth {
		fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=b%d\r\n\r\n--b%d\r\n", i, i)
	}
	b.WriteString("Content-Type: text/plain\r\n\r\nLunch on Friday?\r\n")
	for i := depth - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "--b%d--\r\n", i)
	}
	raw := []byte(b.String())
	for name, read := range map[string]func() bool{
		"events shown with a message": func() bool { return len(mailCalendarEvents(raw, []string{"robin@example.com"}, time.UTC)) == 0 },
		"invitation": func() bool {
			_, err := readMailInvitation(raw, "lunch@example.com", []string{"robin@example.com"}, false)
			return err != nil
		},
		"import into Outlook": func() bool { _, _, err := outlookMessageJSON(mailImportMessage{Raw: raw}); return err != nil },
	} {
		started := time.Now()
		if !read() {
			t.Errorf("%s: the message was read", name)
		}
		if took := time.Since(started); took > 2*time.Second {
			t.Errorf("%s: took %v", name, took)
		}
	}
}
