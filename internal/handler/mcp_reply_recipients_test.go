package handler

import (
	"net/mail"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func TestMCPReplyRecipientsCheck(t *testing.T) {
	own := map[string]bool{"owner@example.com": true, "support@example.com": true}
	person := func(name, email string) models.Contact { return models.Contact{Name: name, Email: email} }
	fromAlex := &models.Email{From: person("Alex Field", "alex@example.net"),
		To: []models.Contact{person("", "Owner@Example.com"), person("Casey", "casey@example.net")},
		CC: []models.Contact{person("", "support@example.com"), person("Dana", "dana@example.net")}}
	sentByOwner := &models.Email{From: person("", "owner@example.com"),
		To: []models.Contact{person("Blake", "blake@example.net"), person("", "support@example.com")},
		CC: []models.Contact{person("", "dana@example.net")}}

	for _, tc := range []struct {
		name     string
		original *models.Email
		replyAll bool
		callerCC []string
		declared []string
		refused  string // a part of the refusal, or "" when accepted
	}{
		{"the sender", fromAlex, false, nil, []string{"alex@example.net"}, ""},
		{"a name and another case", fromAlex, false, nil, []string{"ALEX <Alex@EXAMPLE.net>"}, ""},
		{"the same address twice", fromAlex, false, nil, []string{"alex@example.net", "Alex Field <ALEX@example.net>"}, ""},
		{"someone else", fromAlex, false, nil, []string{"blake@example.net"}, "alex@example.net"},
		{"a recipient the reply does not reach", fromAlex, false, nil, []string{"alex@example.net", "casey@example.net"}, "alex@example.net"},
		{"none", fromAlex, false, nil, []string{}, "alex@example.net"},
		{"left out", fromAlex, false, nil, nil, "alex@example.net"},
		{"not an address", fromAlex, false, nil, []string{"alex"}, "is not one address. recipients must be exactly the addresses this reply goes to: alex@example.net"},
		{"two addresses in one entry", fromAlex, false, nil, []string{"alex@example.net, blake@example.net"}, "not one address"},
		{"everyone but the user", fromAlex, true, nil, []string{"alex@example.net", "casey@example.net", "dana@example.net"}, ""},
		{"everyone, the user's own addresses too", fromAlex, true, nil, []string{"alex@example.net", "casey@example.net", "dana@example.net", "owner@example.com", "Support <SUPPORT@example.com>"}, ""},
		{"everyone but one in Cc", fromAlex, true, nil, []string{"alex@example.net", "casey@example.net"}, "dana@example.net"},
		{"everyone and a stranger", fromAlex, true, nil, []string{"alex@example.net", "casey@example.net", "dana@example.net", "eve@example.org"}, "alex@example.net, casey@example.net, dana@example.net"},
		{"the user's own message goes to its To", sentByOwner, false, nil, []string{"blake@example.net", "support@example.com"}, ""},
		{"the user's own message, not to its To", sentByOwner, false, nil, []string{"owner@example.com"}, "blake@example.net, support@example.com"},
		{"the user's own message to all", sentByOwner, true, nil, []string{"blake@example.net", "support@example.com", "dana@example.net"}, ""},
		// The caller's own cc is declared in cc, so recipients may leave it out.
		{"with the caller's cc", fromAlex, false, []string{"Eve <eve@example.org>"}, []string{"alex@example.net"}, ""},
		{"with the caller's cc named too", fromAlex, false, []string{"eve@example.org"}, []string{"alex@example.net", "EVE@example.org"}, ""},
		{"the caller's cc is not the sender", fromAlex, false, []string{"eve@example.org"}, []string{"eve@example.org"}, "alex@example.net"},
		{"the caller's cc covers a computed one", fromAlex, true, []string{"dana@example.net"}, []string{"alex@example.net", "casey@example.net"}, ""},
		{"a caller's cc that is not an address", fromAlex, false, []string{"<<<"}, []string{"alex@example.net"}, "cc:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			to, cc := mcpReplyRecipients(tc.original, own, tc.replyAll)
			err := mcpCheckReplyRecipients(tc.declared, to, cc, tc.callerCC, own)
			switch {
			case tc.refused == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Fatalf("got %v, want a refusal naming %q", err, tc.refused)
			}
		})
	}
}

func TestMCPReplyRecipientsWorkedOut(t *testing.T) {
	own := map[string]bool{"owner@example.com": true}
	original := &models.Email{From: models.Contact{Name: "Alex Field", Email: "alex@example.net"},
		To: []models.Contact{{Email: "owner@example.com"}, {Email: "alex@example.net"}, {Name: "Casey", Email: "casey@example.net"}},
		CC: []models.Contact{{Email: "OWNER@example.com"}, {Email: "dana@example.net"}}}
	to, cc := mcpReplyRecipients(original, own, true)
	if strings.Join(to, "|") != `"Alex Field" <alex@example.net>|"Casey" <casey@example.net>` || strings.Join(cc, "|") != "dana@example.net" {
		t.Fatalf("to %q cc %q", to, cc)
	}
	to, cc = mcpReplyRecipients(original, own, false)
	if strings.Join(to, "|") != `"Alex Field" <alex@example.net>` || cc != nil {
		t.Fatalf("to %q cc %q", to, cc)
	}
}

// An address that holds a comma stays one address, so a reply doesn't also go
// to the address a sender hid in theirs.
func TestMCPReplyKeepsAQuotedAddressWhole(t *testing.T) {
	original := &models.Email{From: models.Contact{Email: "sam@example.org, x@example.net"}}
	to, cc := mcpReplyRecipients(original, nil, false)
	if len(to) != 1 || to[0] != `"sam@example.org, x"@example.net` {
		t.Fatalf("to %q", to)
	}
	if err := mcpCheckReplyRecipients(to, to, cc, nil, nil); err != nil {
		t.Fatal(err)
	}
	err := mcpCheckReplyRecipients([]string{"sam@example.org", "x@example.net"}, to, cc, nil, nil)
	if err == nil || !strings.Contains(err.Error(), `"sam@example.org, x"@example.net`) {
		t.Fatalf("two addresses for one: %v", err)
	}
}

func TestMCPReplyRecipientsUnreadableOriginal(t *testing.T) {
	if err := mcpCheckReplyRecipients([]string{"alex@example.net"}, []string{""}, nil, nil, nil); err == nil {
		t.Fatal("accepted a reply with no address to go to")
	}
	if err := mcpCheckReplyRecipients([]string{"alex@example.net"}, []string{"<<<"}, nil, nil, nil); err == nil {
		t.Fatal("accepted a reply whose addresses can't be read")
	}
}

// An address Gofer sends to but net/mail would not read is named as it is.
func TestMCPMatchRecipientsBareAddress(t *testing.T) {
	if _, err := mail.ParseAddress("alex..field@example.net"); err == nil {
		t.Fatal("the fixture must be an address net/mail refuses")
	}
	if err := mcpMatchRecipients([]string{" Alex..Field@example.net"}, []string{"alex..field@example.net"}, nil, "this reply goes to"); err != nil {
		t.Fatal(err)
	}
	if err := mcpMatchRecipients([]string{"blake..field@example.net"}, []string{"alex..field@example.net"}, nil, "this reply goes to"); err == nil || !strings.Contains(err.Error(), "alex..field@example.net") {
		t.Fatalf("got %v", err)
	}
}
