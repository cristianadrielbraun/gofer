package mailauth

import (
	"slices"
	"strings"
	"testing"
)

func TestGrantAllowsSMTP(t *testing.T) {
	for granted, want := range map[string]bool{
		"": false,
		microsoftGraphMailScope + " " + microsoftGraphIMAPScope + " " + microsoftGraphMailboxSettingsScope: false,
		microsoftGraphMailScope + " " + microsoftGraphSMTPScope:                                            true,
		microsoftGraphMailScope + " " + microsoftSMTPScope:                                                 true,
		"mail.readwrite smtp.send":                                                                         true,
		"Mail.ReadWrite HTTPS://GRAPH.MICROSOFT.COM/SMTP.SEND":                                             true,
		"Mail.ReadWrite SMTP.SendAsApp":                                                                    false,
	} {
		if got := grantAllowsSMTP(granted); got != want {
			t.Errorf("grantAllowsSMTP(%q) = %v, want %v", granted, got, want)
		}
	}
}

// Allowing SMTP sending adds that one permission to what a device sign-in
// asks, under Graph's name, since Microsoft refuses to redeem a device code
// whose scopes name two services (AADSTS70011).
func TestMicrosoftSMTPDeviceSignInAddsOnlySMTPUnderGraph(t *testing.T) {
	base, smtp := microsoftDeviceSignInScopes(), microsoftSMTPDeviceSignInScopes()
	if !slices.Equal(smtp, append(slices.Clone(base), microsoftGraphSMTPScope)) {
		t.Fatalf("SMTP device scopes = %q, want %q and %s", smtp, base, microsoftGraphSMTPScope)
	}
	if slices.Contains(base, microsoftGraphSMTPScope) {
		t.Fatalf("a plain device sign-in asks for SMTP sending: %q", base)
	}
	for _, scope := range smtp {
		if strings.Contains(scope, "://") && !strings.HasPrefix(scope, "https://graph.microsoft.com/") {
			t.Errorf("SMTP device scopes name another service's %q", scope)
		}
	}
}
