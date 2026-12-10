package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// A shared mailbox's identity the server gave no answer for says why for
// each provider: a JMAP server that won't let the login send from the
// mailbox sends from the login's own account, and an unreachable SMTP server
// just couldn't be asked.
func TestSharedIdentityUnknownSenderSaysWhy(t *testing.T) {
	identity := models.Identity{ID: "support", Email: "support@example.com", SharedMailbox: "support@example.com", SharedState: "active", SenderCheck: "unknown"}
	for provider, want := range map[string]string{
		"jmap": `data-account-identity-sender-check="own-account"`,
		"imap": `data-account-identity-sender-check="unknown"`,
	} {
		var out bytes.Buffer
		data := models.AccountIdentitiesData{Account: models.Account{ID: "work", Provider: provider}}
		if err := accountIdentitySharedStatus(data, identity).Render(context.Background(), &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("%s: missing %s in %s", provider, want, out.String())
		}
	}
	var out bytes.Buffer
	data := models.AccountIdentitiesData{Account: models.Account{ID: "work", Provider: "jmap"}}
	if err := accountIdentitySharedStatus(data, identity).Render(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "goes out through your own account") {
		t.Errorf("JMAP text missing: %s", out.String())
	}
}
