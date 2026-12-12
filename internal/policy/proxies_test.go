package policy

import (
	"strings"
	"testing"
)

// A person's default proxy is one they're offered: a stored default
// outside their proxies, which the console can't save, is none.
func TestProxiesOfKeepsTheDefaultAmongTheOffered(t *testing.T) {
	for _, test := range []struct {
		offered      []string
		defaultProxy string
		want         string
	}{
		{[]string{"lab", "office"}, "lab", "lab"},
		{[]string{"office"}, "lab", ""},
		{nil, "lab", ""},
		{[]string{"office"}, "", ""},
	} {
		effective := &Effective{values: map[string]Resolved{
			MailProxies.Key:      {Value: test.offered},
			MailDefaultProxy.Key: {Value: test.defaultProxy},
		}}
		proxies := ProxiesOf(effective)
		if proxies.Default != test.want || strings.Join(proxies.Offered, " ") != strings.Join(test.offered, " ") {
			t.Errorf("offered %v with default %q = %+v, want default %q", test.offered, test.defaultProxy, proxies, test.want)
		}
	}
	// None offered, and no default, unless a policy says.
	empty := resolve(resolveInput{policies: []Policy{unsavedDefault()}, settings: Settings()})
	if proxies := ProxiesOf(empty); len(proxies.Offered) != 0 || proxies.Default != "" {
		t.Errorf("built in proxies = %+v, want none", proxies)
	}
}
