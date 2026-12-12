package imap

import (
	"bytes"
)

// A server that offers both IMAP4rev1 and IMAP4rev2, as Dovecot 2.4 and
// Stalwart do, speaks IMAP4rev1 until the client sends ENABLE IMAP4rev2, which
// Gofer never does. In IMAP4rev1 a folder name with letters such as "ä" goes
// in modified UTF-7. go-imap sends folder names as raw UTF-8 as soon as the
// server offers IMAP4rev2, enabled or not, and such a server then refuses
// every folder with one of those letters, for instance with "BAD [CLIENTBUG]
// Invalid mailbox name".
//
// So the filter takes IMAP4rev2 out of a capability list that also names
// IMAP4rev1. go-imap also reads IMAP4rev2 as a promise of NAMESPACE, IDLE,
// MOVE and other extensions, which Gofer relies on with these servers, such
// as for Stalwart's shared folders; those take its place, so only the folder
// names change. A server that offers only IMAP4rev2 keeps it. Remove this
// once go-imap only sends UTF-8 folder names when IMAP4rev2 or UTF8=ACCEPT is
// enabled (https://github.com/emersion/go-imap/issues/790).

var (
	capabilityDataPrefix = []byte("* CAPABILITY ")
	capabilityCodePrefix = []byte("[CAPABILITY ")
	capIMAP4rev1         = []byte("IMAP4rev1")
	capIMAP4rev2         = []byte("IMAP4rev2")

	// imap4rev2Implies is what go-imap takes IMAP4rev2 to bring with it
	// (imap4rev2Caps in its capability.go).
	imap4rev2Implies = []string{"NAMESPACE", "UNSELECT", "UIDPLUS", "ESEARCH", "SEARCHRES", "ENABLE", "IDLE", "SASL-IR", "LIST-EXTENDED", "LIST-STATUS", "MOVE", "LITERAL-", "STATUS=SIZE", "CHILDREN"}
)

// hideIMAP4rev2 replaces IMAP4rev2 in a capability list that also names
// IMAP4rev1 with the extensions go-imap takes it to bring that the list
// doesn't name already. The list is a CAPABILITY response, or a CAPABILITY
// code in a greeting or a tagged reply. It reports false for any other line.
func hideIMAP4rev2(line []byte) ([]byte, bool) {
	body := bytes.TrimSuffix(line, []byte("\n"))
	body = bytes.TrimSuffix(body, []byte("\r"))
	start, end, ok := capabilityList(body)
	if !ok {
		return nil, false
	}
	caps := bytes.Fields(body[start:end])
	var rev1, rev2 bool
	for _, c := range caps {
		rev1 = rev1 || bytes.EqualFold(c, capIMAP4rev1)
		rev2 = rev2 || bytes.EqualFold(c, capIMAP4rev2)
	}
	if !rev1 || !rev2 {
		return nil, false
	}
	var kept [][]byte
	for _, c := range caps {
		if !bytes.EqualFold(c, capIMAP4rev2) {
			kept = append(kept, c)
		}
	}
	for _, implied := range imap4rev2Implies {
		listed := false
		for _, c := range caps {
			listed = listed || bytes.EqualFold(c, []byte(implied))
		}
		if !listed {
			kept = append(kept, []byte(implied))
		}
	}
	fixed := make([]byte, 0, len(line))
	fixed = append(fixed, body[:start]...)
	fixed = append(fixed, bytes.Join(kept, []byte(" "))...)
	fixed = append(fixed, body[end:]...)
	return append(fixed, line[len(body):]...), true
}

// capabilityList finds where the capabilities of a response line start and
// end: after "* CAPABILITY ", or inside a "[CAPABILITY ...]" code that follows
// a response's tag and status, as in "* OK [CAPABILITY ...] ready" or
// "a1 OK [CAPABILITY ...] Logged in".
func capabilityList(body []byte) (start, end int, ok bool) {
	if hasPrefixFold(body, capabilityDataPrefix) {
		return len(capabilityDataPrefix), len(body), true
	}
	tag, rest, ok := bytes.Cut(body, []byte(" "))
	if !ok || len(tag) == 0 {
		return 0, 0, false
	}
	status, code, ok := bytes.Cut(rest, []byte(" "))
	if !ok || !isConditionStatus(status) || !hasPrefixFold(code, capabilityCodePrefix) {
		return 0, 0, false
	}
	bracket := bytes.IndexByte(code, ']')
	if bracket < 0 {
		return 0, 0, false
	}
	start = len(tag) + 1 + len(status) + 1 + len(capabilityCodePrefix)
	return start, start + bracket - len(capabilityCodePrefix), true
}

// isConditionStatus reports whether word is the status of a response that
// can carry a response code.
func isConditionStatus(word []byte) bool {
	for _, status := range []string{"OK", "NO", "BAD", "PREAUTH", "BYE"} {
		if bytes.EqualFold(word, []byte(status)) {
			return true
		}
	}
	return false
}

func hasPrefixFold(b, prefix []byte) bool {
	return len(b) >= len(prefix) && bytes.EqualFold(b[:len(prefix)], prefix)
}
