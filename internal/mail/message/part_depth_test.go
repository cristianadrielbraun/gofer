package message

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/store"
)

// nestedMessage has leaf, a part with its headers, inside depth multiparts.
func nestedMessage(depth int, leaf string) []byte {
	var b strings.Builder
	b.WriteString("From: alex@example.com\r\nTo: robin@example.com\r\nSubject: Lunch\r\n")
	for i := range depth {
		fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=b%d\r\n\r\n--b%d\r\n", i, i)
	}
	b.WriteString(leaf + "\r\n")
	for i := depth - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "--b%d--\r\n", i)
	}
	return []byte(b.String())
}

func TestPartsInsidePartsAreReadUpToALimit(t *testing.T) {
	html := "Content-Type: text/html\r\n\r\n<p>Lunch on Friday?</p>"
	armored := "Content-Type: text/plain\r\n\r\n" + pgpMessageBegin + "\r\n\r\nabcd\r\n" + pgpMessageEnd
	reply := "Content-Type: text/calendar; method=REPLY\r\n\r\n" + strings.Join([]string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Example//EN", "METHOD:REPLY", "BEGIN:VEVENT", "UID:lunch@example.com",
		"DTSTAMP:20260105T100000Z", "DTSTART:20260109T120000Z", "SEQUENCE:0", "ORGANIZER:mailto:robin@example.com",
		"ATTENDEE;PARTSTAT=ACCEPTED:mailto:alex@example.com", "END:VEVENT", "END:VCALENDAR"}, "\r\n")
	for _, test := range []struct {
		depth int
		read  bool
	}{{maxPartDepth, true}, {maxPartDepth + 1, false}, {8000, false}} {
		started := time.Now()
		parsed, err := ParseMessage(t.Context(), bytes.NewReader(nestedMessage(test.depth, html)), store.NewBlobStore(t.TempDir()), "account", 1)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(parsed.HTMLBody), "Friday"); got != test.read || errors.Is(parsed.Unreadable(), errPartDepth) == test.read {
			t.Errorf("depth %d: read %t, error %v", test.depth, got, parsed.Unreadable())
		}
		if parsed.Subject != "Lunch" {
			t.Errorf("depth %d: subject %q", test.depth, parsed.Subject)
		}
		if got := PGPMessage(nestedMessage(test.depth, armored)) != nil; got != test.read {
			t.Errorf("depth %d: PGP message found %t", test.depth, got)
		}
		if got, err := ExtractCalendarIncomingReply(nestedMessage(test.depth, reply)); (got != nil) != test.read || errors.Is(err, errPartDepth) == test.read {
			t.Errorf("depth %d: calendar reply %v, %v", test.depth, got, err)
		}
		reader, err := CreatePartReader(bytes.NewReader(nestedMessage(test.depth, html)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reader.NextPart(); (err == nil) != test.read || err == io.EOF {
			t.Errorf("depth %d: first part %v", test.depth, err)
		}
		// Reading every level of the deepest one takes over half a minute.
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("depth %d took %v", test.depth, took)
		}
	}
}

func TestBaseSubjectIsQuickForALongSubject(t *testing.T) {
	const times = 100_000
	for _, subject := range []string{
		strings.Repeat("Re:", times) + " Plans",
		strings.Repeat("[list] ", times) + "Plans",
		"Plans" + strings.Repeat(" (fwd)", times),
		strings.Repeat("[Fwd: ", times) + "Plans" + strings.Repeat("]", times),
		strings.Repeat("回复：", times) + "Plans",
	} {
		started := time.Now()
		if got := BaseSubject(subject); got != "plans" {
			t.Errorf("%.12s…: %d bytes left", subject, len(got))
		}
		if took := time.Since(started); took > 2*time.Second {
			t.Errorf("%.12s… took %v", subject, took)
		}
	}
}
