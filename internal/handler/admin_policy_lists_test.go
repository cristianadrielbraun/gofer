package handler

import (
	"context"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// A server exception setting's row says how many entries it has, however
// few, since the entries are long and the dialog lists them; the allowed
// mail lists still show theirs.
func TestServerExceptionRowsShowHowMany(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		setting *policy.Setting
		entries []string
		want    string
	}{
		{policy.MailUnencryptedServers, []string{"imap://mail.lab.test:143"}, "1 server"},
		{policy.MailPrivateServers, []string{"http://192.168.1.5:8080", "imap://10.0.0.5:993"}, "2 servers"},
		{policy.MailDiscoveryOverHTTP, []string{"lab.example.test", "other.example.test"}, "2 domains"},
		{policy.MailPrivateServers, nil, "None"},
		{policy.MailAllowedServers, []string{"imap.example.test"}, "imap.example.test"},
	} {
		if got := adminPolicyListText(ctx, test.setting, test.entries); got != test.want {
			t.Errorf("%s with %v = %q, want %q", test.setting.Key, test.entries, got, test.want)
		}
	}
}
