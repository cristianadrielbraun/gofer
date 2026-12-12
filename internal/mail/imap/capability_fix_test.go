package imap

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
)

// A server that offers IMAP4rev1 and IMAP4rev2 shows go-imap IMAP4rev1 and,
// in place of IMAP4rev2, the extensions go-imap would have taken it to bring,
// wherever it lists its capabilities. The rest of the line stays as it was.
func TestQuirksConnHidesIMAP4rev2BesideIMAP4rev1(t *testing.T) {
	for _, tt := range []struct{ in, before, after string }{
		{"* CAPABILITY IMAP4rev1 IMAP4rev2 LITERAL+ UTF8=ACCEPT\r\n", "* CAPABILITY ", "\r\n"},
		{"* CAPABILITY IMAP4rev2 IMAP4rev1 MOVE IDLE\r\n", "* CAPABILITY ", "\r\n"},
		{"* capability imap4rev1 imap4REV2 idle\r\n", "* capability ", "\r\n"},
		{"* OK [CAPABILITY IMAP4rev1 SASL-IR IMAP4rev2 AUTH=PLAIN] Server ready.\r\n", "* OK [CAPABILITY ", "] Server ready.\r\n"},
		{"a2 OK [CAPABILITY IMAP4rev1 IMAP4rev2 MOVE] Logged in\r\n", "a2 OK [CAPABILITY ", "] Logged in\r\n"},
		{"* PREAUTH [CAPABILITY IMAP4rev1 IMAP4rev2] Logged in as alex\r\n", "* PREAUTH [CAPABILITY ", "] Logged in as alex\r\n"},
		{"* CAPABILITY IMAP4rev1 IMAP4rev2\n", "* CAPABILITY ", "\n"},
	} {
		got := filteredEveryWay(t, tt.in)
		if !strings.HasPrefix(got, tt.before) || !strings.HasSuffix(got, tt.after) {
			t.Errorf("filtered %q = %q, want it to start with %q and end with %q", tt.in, got, tt.before, tt.after)
			continue
		}
		was := capSetOf(t, tt.in)
		is := capSetOf(t, got)
		if is.Has(imap.CapIMAP4rev2) {
			t.Errorf("filtered %q = %q, still offers IMAP4rev2", tt.in, got)
		}
		if !is.Has(imap.CapIMAP4rev1) {
			t.Errorf("filtered %q = %q, lost IMAP4rev1", tt.in, got)
		}
		for _, c := range probedCaps {
			if c != imap.CapIMAP4rev2 && was.Has(c) != is.Has(c) {
				t.Errorf("filtered %q = %q: %s was %v, is %v", tt.in, got, c, was.Has(c), is.Has(c))
			}
		}
	}
}

// probedCaps are capabilities go-imap might take IMAP4rev2 to bring, and some
// it doesn't, to check that the filter gives go-imap the same set otherwise.
var probedCaps = []imap.Cap{
	imap.CapIMAP4rev1, imap.CapIMAP4rev2, imap.CapNamespace, imap.CapUnselect, imap.CapUIDPlus,
	imap.CapESearch, imap.CapSearchRes, imap.CapEnable, imap.CapIdle, imap.CapSASLIR,
	imap.CapListExtended, imap.CapListStatus, imap.CapMove, imap.CapLiteralMinus,
	imap.CapLiteralPlus, imap.CapStatusSize, imap.CapChildren, imap.CapUTF8Accept,
	imap.CapCondStore, imap.CapQResync, imap.CapSpecialUse, imap.CapID, imap.CapMetadata,
	imap.CapBinary, imap.CapSort, imap.CapLoginDisabled, imap.AuthCap("PLAIN"),
}

// capSetOf is the capability set go-imap would read from a response line.
func capSetOf(t *testing.T, line string) imap.CapSet {
	t.Helper()
	body := strings.TrimRight(line, "\r\n")
	start, end, ok := capabilityList([]byte(body))
	if !ok {
		t.Fatalf("no capability list in %q", line)
	}
	set := imap.CapSet{}
	for _, c := range strings.Fields(body[start:end]) {
		set[imap.Cap(strings.ToUpper(c))] = struct{}{}
	}
	// go-imap keeps IMAP4rev1 and IMAP4rev2 in their own spelling.
	for _, c := range []imap.Cap{imap.CapIMAP4rev1, imap.CapIMAP4rev2} {
		if _, ok := set[imap.Cap(strings.ToUpper(string(c)))]; ok {
			set[c] = struct{}{}
		}
	}
	return set
}

// A server that offers only one of the two keeps its list as it is, and
// IMAP4rev2 outside a capability list, such as in a folder name, a server's
// text or a message, is never touched.
func TestQuirksConnKeepsIMAP4rev2Elsewhere(t *testing.T) {
	body := "Subject: Lunch on Friday?\r\n\r\n* CAPABILITY IMAP4rev1 IMAP4rev2\r\n"
	server := strings.Join([]string{
		"* OK [CAPABILITY IMAP4rev2 AUTH=PLAIN] ready",
		"* CAPABILITY IMAP4rev2 MOVE",
		"* CAPABILITY IMAP4rev1 MOVE",
		"* OK [ALERT] IMAP4rev1 IMAP4rev2",
		"* OK Supports IMAP4rev1 IMAP4rev2",
		`* LIST (\HasNoChildren) "/" "IMAP4rev1 IMAP4rev2"`,
		"* 1 FETCH (UID 4 BODY[] {" + strconv.Itoa(len(body)) + "}\r\n" + body + ")",
		"a1 OK [READ-WRITE] IMAP4rev1 IMAP4rev2",
		"",
	}, "\r\n")
	if got := filteredEveryWay(t, server); got != server {
		t.Fatalf("filter changed the responses:\n%q\nwant\n%q", got, server)
	}
}

// Through a whole connection: a server still on IMAP4rev1 gets a folder name
// with "ü" in modified UTF-7, as it expects, and not as raw UTF-8, which
// servers such as Dovecot 2.4 refuse with "Invalid mailbox name". A server
// that offers only IMAP4rev2 still gets UTF-8.
func TestFolderNamesGoAsTheServerReadsThem(t *testing.T) {
	for _, tt := range []struct {
		caps, want, notWant string
	}{
		{caps: "IMAP4rev1 IMAP4rev2 AUTH=PLAIN", want: `"Entw&APw-rfe"`, notWant: "Entwürfe"},
		{caps: "IMAP4rev1 AUTH=PLAIN", want: `"Entw&APw-rfe"`, notWant: "Entwürfe"},
		{caps: "IMAP4rev2 AUTH=PLAIN", want: "Entwürfe", notWant: "&APw-"},
	} {
		t.Run(tt.caps, func(t *testing.T) {
			cfg, recorder := startScriptedIMAPServer(t, tt.caps)
			client, err := NewClient(context.Background(), cfg, "secret")
			if err != nil {
				t.Fatalf("NewClient() error = %v", err)
			}
			defer client.Close()
			// The scripted server answers for INBOX whatever is asked, so only
			// what the client sent matters here.
			_, _, _ = client.FolderStatus(context.Background(), "Entwürfe")

			sent := recorder.String()
			if !strings.Contains(sent, tt.want) || strings.Contains(sent, tt.notWant) {
				t.Fatalf("client sent:\n%s\nwant %s, not %s", sent, tt.want, tt.notWant)
			}
		})
	}
}

// The extensions put in IMAP4rev2's place are ones go-imap itself takes it to
// bring, so the filter never promises go-imap more than it assumed already.
func TestIMAP4rev2ImpliesMatchesGoIMAP(t *testing.T) {
	rev2 := imap.CapSet{imap.CapIMAP4rev2: {}}
	for _, c := range imap4rev2Implies {
		if !rev2.Has(imap.Cap(c)) {
			t.Errorf("go-imap does not take IMAP4rev2 to bring %s", c)
		}
	}
	for _, c := range probedCaps {
		if c == imap.CapIMAP4rev2 || !rev2.Has(c) {
			continue
		}
		found := false
		for _, implied := range imap4rev2Implies {
			found = found || imap.Cap(implied) == c
		}
		if !found {
			t.Errorf("go-imap takes IMAP4rev2 to bring %s, which the filter leaves out", c)
		}
	}
}
