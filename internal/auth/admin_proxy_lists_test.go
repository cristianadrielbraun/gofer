package auth

import (
	"errors"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A policy's proxies change one at a time, with its default always one it
// offers: taking the default off leaves none, and making one the default
// offers it. Only the administrator's proxies can be offered.
func TestAPolicysProxiesAndDefaultChangeTogether(t *testing.T) {
	manager, session := newGroupsManager(t)
	ctx := t.Context()
	for _, p := range []storage.OutboundProxy{
		{ID: "office", Name: "Office", Type: "http", Host: "office.example.test", Port: 3128},
		{ID: "lab", Name: "Lab", Type: "socks5", Host: "lab.example.test", Port: 1080},
	} {
		if err := manager.db.SaveOutboundProxy(ctx, p, "administrator"); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.db.SaveOutboundProxy(ctx, storage.OutboundProxy{ID: "ines-own", Name: "Mine", Type: "http", Host: "own.example.test", Port: 8080, OwnerUserID: "ines"}, "ines"); err != nil {
		t.Fatal(err)
	}
	change := func(policyID, value string, op MailListOp) error {
		return manager.ChangeProxyList(ctx, ProxyListChange{ActorUserID: "administrator", ActorSessionID: session.ID, PolicyID: policyID, Value: value, Op: op, Impact: PolicyImpactChoice{Confirmed: true}})
	}
	stored := func(policyID string, setting *policy.Setting) string {
		t.Helper()
		values, err := policy.Values(ctx, manager.db.Read(), policyID)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range values {
			if value.Key == setting.Key {
				return string(value.JSON)
			}
		}
		return ""
	}
	expect := func(policyID, proxies, defaultProxy string) {
		t.Helper()
		if got := stored(policyID, policy.MailProxies); got != proxies {
			t.Fatalf("%s offers %s, want %s", policyID, got, proxies)
		}
		if got := stored(policyID, policy.MailDefaultProxy); got != defaultProxy {
			t.Fatalf("%s's default proxy = %s, want %s", policyID, got, defaultProxy)
		}
	}
	if err := manager.ChangeProxyList(ctx, ProxyListChange{ActorUserID: "ines", ActorSessionID: "s", Value: "office", Op: MailListAdd}); !errors.Is(err, ErrAdministratorRequired) {
		t.Fatalf("a webmail user changes the proxies = %v", err)
	}

	// New proxies are already offered by the Default policy.
	expect(policy.DefaultID, `["lab","office"]`, "")
	if err := change("", "lab", ProxyListDefault); err != nil {
		t.Fatal(err)
	}
	expect(policy.DefaultID, `["lab","office"]`, `"lab"`)
	if err := change("", "lab", MailListRemove); err != nil {
		t.Fatal(err)
	}
	expect(policy.DefaultID, `["office"]`, "")
	for _, refused := range []string{"ines-own", "nowhere"} {
		if err := change("", refused, MailListAdd); !errors.Is(err, ErrProxyUnknown) {
			t.Fatalf("offering %s = %v", refused, err)
		}
		if err := change("", refused, ProxyListDefault); !errors.Is(err, ErrProxyUnknown) {
			t.Fatalf("making %s the default = %v", refused, err)
		}
	}
	// Making one the default offers it; no default, then none offered,
	// is the Default policy setting nothing.
	if err := change("", "lab", ProxyListDefault); err != nil {
		t.Fatal(err)
	}
	expect(policy.DefaultID, `["lab","office"]`, `"lab"`)
	if err := change("", "", ProxyListDefault); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"lab", "office"} {
		if err := change("", id, MailListRemove); err != nil {
			t.Fatal(err)
		}
	}
	expect(policy.DefaultID, "", "")

	// A named policy leaves both to the others until it sets them; set,
	// offering none, its people connect directly.
	field, err := manager.CreatePolicy(ctx, CreatePolicyOptions{ActorUserID: "administrator", ActorSessionID: session.ID, Name: "Field"})
	if err != nil {
		t.Fatal(err)
	}
	if err := change(field.ID, "", MailListSet); err != nil {
		t.Fatal(err)
	}
	expect(field.ID, `[]`, `""`)
	if err := change(field.ID, "office", ProxyListDefault); err != nil {
		t.Fatal(err)
	}
	expect(field.ID, `["office"]`, `"office"`)
	if err := change(field.ID, "office", MailListRemove); err != nil {
		t.Fatal(err)
	}
	expect(field.ID, `[]`, `""`)
	if err := change(field.ID, "", MailListClear); err != nil {
		t.Fatal(err)
	}
	expect(field.ID, "", "")
	if err := change(field.ID, "lab", MailListAdd); err != nil {
		t.Fatal(err)
	}
	expect(field.ID, `["lab"]`, `""`)
	if err := change(field.ID, "lab", "move"); err == nil {
		t.Fatal("an unknown change went through")
	}
}
