package views

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// A managed installation's administrator sees the policies that offer each
// proxy, with links to them, and where to change both proxy settings, but
// no default choice on the proxies' forms: policies choose it. A person's
// own panel has none of that.
func TestOutboundProxiesPanelForAdministratorsAndPeople(t *testing.T) {
	proxies := []models.OutboundProxyView{
		{ID: "office", Name: "Office", Type: "http", Host: "proxy.example.test", Port: 3128, IsDefault: true, OfferedBy: []models.OutboundProxyOffer{
			{Name: "Default policy", Href: "/admin/policies/default", Default: true},
			{Name: "Lab team", Href: "/admin/policies/lab-team"},
		}},
		{ID: "lab", Name: "Lab", Type: "socks5", Host: "lab.example.test", Port: 1080},
	}
	admin := renderForTest(t, func(out *bytes.Buffer) error {
		return OutboundProxiesPanel(models.MailSecurityAdminData{ActionBase: "/admin/security", Proxies: proxies, ProxyPolicies: true, CSRFTokens: map[string]string{}}).Render(context.Background(), out)
	})
	admin = strings.Join(strings.Fields(admin), " ")
	for _, want := range []string{`data-admin-own-proxies-policy`, `href="/admin/policies/default/settings/mail.own_proxies"`, "Change in Policies",
		`data-admin-proxies-policy`, `href="/admin/policies/default/settings/mail.proxies"`,
		"Offered by:", `href="/admin/policies/default"`, ">Default policy</a> (default)", `href="/admin/policies/lab-team"`, ">Lab team</a>",
		"No policy offers it", "It&#39;s taken out of Default policy, Lab team"} {
		if !strings.Contains(admin, want) {
			t.Fatalf("administrator's panel missing %q", want)
		}
	}
	if strings.Contains(admin, `name="default"`) {
		t.Fatal("the administrator's proxy forms choose the default, which policies do")
	}
	own := renderForTest(t, func(out *bytes.Buffer) error {
		return OutboundProxiesPanel(models.MailSecurityAdminData{ActionBase: "/settings/security", Proxies: proxies[:1], OwnProxies: true, CSRFTokens: map[string]string{}}).Render(context.Background(), out)
	})
	if !strings.Contains(own, "Your proxies") || !strings.Contains(own, `action="/settings/security/proxies"`) {
		t.Fatal("a person's panel isn't theirs")
	}
	for _, unwanted := range []string{`name="default"`, "data-admin-own-proxies-policy", "data-admin-proxies-policy", "Offered by"} {
		if strings.Contains(own, unwanted) {
			t.Fatalf("a person's panel has %q", unwanted)
		}
	}
}

// Adding a proxy changes nothing by itself: the form doesn't offer it as the
// default unless asked to, even when it's the first.
func TestNewOutboundProxyIsNotTheDefault(t *testing.T) {
	html := renderForTest(t, func(out *bytes.Buffer) error {
		return OutboundProxiesPanel(models.MailSecurityAdminData{ActionBase: "/admin/security", CSRFTokens: map[string]string{}}).Render(context.Background(), out)
	})
	if !strings.Contains(html, `name="default"`) || strings.Contains(html, `name="default" value="yes" checked`) {
		t.Fatal("the first proxy's form makes it the default unasked")
	}
}
