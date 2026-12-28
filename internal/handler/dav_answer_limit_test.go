package handler

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

// fillerReader gives size bytes of an answer that never says anything.
type fillerReader struct{ size, read int }

func (r *fillerReader) Read(p []byte) (int, error) {
	if r.read >= r.size {
		return 0, io.EOF
	}
	n := copy(p, strings.Repeat(" ", min(len(p), 1<<16, r.size-r.read)))
	r.read += n
	return n, nil
}

func TestDAVAnswerIsReadOnlySoFar(t *testing.T) {
	filler := &fillerReader{size: 2 * davMultiStatusMaxBytes}
	if _, err := decodeDAVMultiStatus(filler); !errors.Is(err, errDAVAnswerTooLarge) || filler.read > davMultiStatusMaxBytes+1<<20 {
		t.Errorf("a long answer: %v after %d MiB", err, filler.read>>20)
	}
	const open, end = `<multistatus xmlns="DAV:">`, `</multistatus>`
	empty := open + strings.Repeat("<response><propstat/></response>", davMultiStatusMaxTags/3) + end
	if _, err := decodeDAVMultiStatus(strings.NewReader(empty)); !errors.Is(err, errDAVAnswerTooLarge) {
		t.Errorf("an answer of empty tags: %v", err)
	}
	// Not valid XML, and five times the size once its ampersands are escaped.
	loose := open + strings.Repeat("&", davMultiStatusMaxBytes/5+1) + end
	if _, err := decodeDAVMultiStatus(strings.NewReader(loose)); !errors.Is(err, errDAVAnswerTooLarge) {
		t.Errorf("an answer of ampersands: %v", err)
	}
}

func TestDAVAnswerWithALargeAddressBook(t *testing.T) {
	var answer strings.Builder
	answer.WriteString(`<multistatus xmlns="DAV:" xmlns:card="urn:ietf:params:xml:ns:carddav">`)
	for i := range 50000 {
		fmt.Fprintf(&answer, `<response><href>/book/%d.vcf</href><propstat><prop><getetag>"1"</getetag><card:address-data>BEGIN:VCARD&#13;
FN:Alex & Sam&#13;
END:VCARD</card:address-data></prop><status>HTTP/1.1 200 OK</status></propstat></response>`, i)
	}
	answer.WriteString(`</multistatus>`)
	multi, err := decodeDAVMultiStatus(strings.NewReader(answer.String()))
	if err != nil || len(multi.Responses) != 50000 || !strings.Contains(multi.Responses[49999].PropStats[0].Prop.AddressData, "Alex & Sam") {
		t.Fatalf("%d contacts, %v", len(multi.Responses), err)
	}
}
