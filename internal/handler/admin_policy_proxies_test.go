package handler

import (
	"net/url"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The Policies pages choose which proxies people can pick and which is the
// default, by name; each person's accounts follow their policies, and the
// proxies page says which policies offer each proxy.
func TestPoliciesChooseWhoUsesEachProxy(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`UPDATE users SET status='active' WHERE id='bob'; UPDATE sessions SET step_up_at=CURRENT_TIMESTAMP,step_up_method='totp' WHERE user_id='administrator'`); err != nil {
		t.Fatal(err)
	}
	ctx := davTestContext(t)
	for _, p := range []storage.OutboundProxy{
		{ID: "office", Name: "Office", Type: "http", Host: "office.example.test", Port: 3128},
		{ID: "lab", Name: "Lab", Type: "socks5", Host: "lab.example.test", Port: 1080},
	} {
		if err := f.system.SaveOutboundProxy(ctx, p, "administrator"); err != nil {
			t.Fatal(err)
		}
	}
	// The console reads proxies from the central accounts, as the managed
	// server sets it up.
	store := f.h.proxyStore()
	if store == nil {
		t.Fatal("no proxy store")
	}
	f.admin.accountStore = store
	defaultHost := func(owner string) string {
		t.Helper()
		proxy, err := store.ResolveProxyChoice(ctx, owner, storage.AccountProxyDefault)
		if err != nil {
			t.Fatal(err)
		}
		if proxy == nil {
			return "direct"
		}
		return proxy.Host
	}
	changed := func(path string, form url.Values, notice string) {
		t.Helper()
		dialog := f.request(path)
		if dialog.Code != 200 {
			t.Fatal(path, dialog.Code, dialog.Body.String())
		}
		response := ownedSecurityPost(t, f, dialog.Body.String(), path, form)
		if response.Code != 303 || response.Header().Get("Location") != path || adminFlashFailed(t, response) {
			t.Fatal(path, form, response.Code, response.Header(), response.Body.String())
		}
		if got := adminFlashMessage(t, response); notice != "" && !strings.Contains(got, notice) {
			t.Fatalf("%s %v says %q, want %q", path, form, got, notice)
		}
	}
	proxies := views.AdminPolicySettingPath(policy.MailProxies.Key)

	dialog := f.request(proxies).Body.String()
	for _, want := range []string{`data-admin-list-entry="office"`, ">Office<", ">Lab<", "data-admin-proxy-make-default"} {
		if !strings.Contains(dialog, want) {
			i := strings.Index(dialog, "data-admin-policy-list=")
			if i < 0 {
				i = 0
			}
			t.Fatalf("the Default policy's proxies dialog is missing %q: %s", want, dialog[i:min(len(dialog), i+2500)])
		}
	}
	if strings.Contains(dialog, "data-admin-proxy-no-default") || strings.Contains(dialog, "data-admin-list-add") {
		t.Fatal("the dialog shows a default, or proxies to add, when every proxy is offered and none is the default")
	}
	if got := defaultHost("alice"); got != "direct" {
		t.Fatalf("alice with no default proxy connects through %s", got)
	}

	changed(proxies, url.Values{"op": {"default"}, "value": {"lab"}}, "Lab is now the default proxy")
	if got := defaultHost("alice"); got != "lab.example.test" {
		t.Fatalf("alice on the Default policy's default connects through %s", got)
	}
	if got := defaultHost(""); got != "lab.example.test" {
		t.Fatalf("work for nobody connects through %s, want the Default policy's default", got)
	}

	// A policy for bob offers Office alone, as his default.
	office, err := f.manager.CreatePolicy(ctx, auth.CreatePolicyOptions{ActorUserID: "administrator", ActorSessionID: f.session.ID, Name: "Office only"})
	if err != nil {
		t.Fatal(err)
	}
	officeProxies := views.AdminNamedPolicySettingPath(office.ID, policy.MailProxies.Key)
	if body := f.request(officeProxies).Body.String(); !strings.Contains(body, "data-admin-policy-list-unset") {
		t.Fatal("a new policy's proxies aren't left to the others")
	}
	changed(officeProxies, url.Values{"op": {"set"}}, "")
	if body := f.request(officeProxies).Body.String(); !strings.Contains(body, "data-admin-list-add") || !strings.Contains(body, `value="office"`) {
		t.Fatal("a policy offering none has no proxies to add")
	}
	changed(officeProxies, url.Values{"op": {"add"}, "value": {"office"}}, "People can now pick Office")
	changed(officeProxies, url.Values{"op": {"default"}, "value": {"office"}}, "")
	if _, err := f.manager.AssignPolicy(ctx, auth.ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: f.session.ID, PolicyID: office.ID,
		Targets: []policy.Target{{Kind: policy.TargetUser, ID: "bob"}}, Impact: auth.PolicyImpactChoice{Confirmed: true}}); err != nil {
		t.Fatal(err)
	}
	if got := defaultHost("bob"); got != "office.example.test" {
		t.Fatalf("bob connects through %s, want his policy's Office", got)
	}
	if listed, err := store.OutboundProxiesForUser(ctx, "bob"); err != nil || len(listed) != 1 || listed[0].ID != "office" {
		t.Fatalf("bob can pick %+v, %v; want Office alone", listed, err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "bob", "lab"); err != nil || proxy == nil || proxy.Host != "office.example.test" {
		t.Fatalf("bob choosing Lab, which his policy doesn't offer, = %+v, %v; want his default", proxy, err)
	}

	page := strings.Join(strings.Fields(f.request("/admin/security").Body.String()), " ")
	for _, want := range []string{"Offered by:", ">Default policy</a> (default)", ">Office only</a> (default)", `href="/admin/policies/default/settings/mail.proxies"`} {
		if !strings.Contains(page, want) {
			i := strings.Index(page, "Offered by")
			t.Fatalf("the proxies page is missing %q: %s", want, page[max(i, 0):min(len(page), max(i, 0)+1500)])
		}
	}
	if strings.Contains(page, `name="default"`) || strings.Contains(page, "/people\"") {
		t.Fatal("the proxies page still chooses the default or people itself")
	}
	// The page is Proxies alone, under that name.
	if !strings.Contains(page, `data-admin-navigation-label="Proxies"`) || strings.Contains(page, "Mail security") ||
		strings.Contains(page, "data-admin-allowlist") || strings.Contains(page, "mail-security-tabs") {
		t.Fatal("the Proxies page still has the allowed servers, or another name")
	}

	// Taking the default off leaves none; a proxy that isn't one of the
	// administrator's is refused.
	changed(proxies, url.Values{"op": {"remove"}, "value": {"lab"}}, "People can no longer pick Lab")
	if got := defaultHost("alice"); got != "direct" {
		t.Fatalf("alice after the default was taken off connects through %s", got)
	}
	refused := ownedSecurityPost(t, f, f.request(proxies).Body.String(), proxies, url.Values{"op": {"add"}, "value": {"nowhere"}})
	if body := refused.Body.String(); refused.Code != 400 || !strings.Contains(body, "That proxy no longer exists.") {
		t.Fatal("an unknown proxy was offered", refused.Code, body)
	}

	// Deleting Office takes it out of bob's policy, which keeps offering
	// none rather than the Default policy's.
	if err := store.DeleteOutboundProxy(ctx, "", "office"); err != nil {
		t.Fatal(err)
	}
	if got := defaultHost("bob"); got != "direct" {
		t.Fatalf("bob after Office was deleted connects through %s", got)
	}
	if body := f.request(views.AdminPolicyPath(office.ID, views.AdminPolicyTabSecurity)).Body.String(); !strings.Contains(body, "Proxies people can pick") {
		t.Fatal("the policy's Security tab doesn't list its proxies")
	}
}
