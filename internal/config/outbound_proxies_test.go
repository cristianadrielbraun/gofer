package config

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func boolPointer(value bool) *bool { return &value }

// offerProxyOnlyTo takes the proxy with id from the Default policy and
// gives it to userID alone, as their default, with a policy of theirs.
func offerProxyOnlyTo(t *testing.T, db *storage.DB, userID, id string) {
	t.Helper()
	for _, statement := range []string{
		`DELETE FROM policy_values WHERE policy_id = 'default' AND setting_key IN ('mail.proxies', 'mail.default_proxy')`,
		`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES ('just-` + userID + `', 'Just ` + userID + `', 'just ` + userID + `', 0, 10, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('just-` + userID + `', 'mail.proxies', '["` + id + `"]', CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES ('just-` + userID + `', 'mail.default_proxy', '"` + id + `"', CURRENT_TIMESTAMP)`,
		`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('just-` + userID + `', 'user', '` + userID + `', CURRENT_TIMESTAMP)`,
		`INSERT INTO admin_revisions (name, revision) VALUES ('policy', 1) ON CONFLICT (name) DO UPDATE SET revision = revision + 1`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}
}

func stringPointer(s string) *string { return &s }

func TestSaveOutboundProxyValidatesAndEncryptsThePassword(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)

	for _, input := range []OutboundProxyInput{
		{Name: "", Type: "http", Host: "proxy.example.test", Port: 3128},
		{Name: "Office", Type: "https", Host: "proxy.example.test", Port: 3128},
		{Name: "Office", Type: "socks4", Host: "proxy.example.test", Port: 1080},
		{Name: "Office", Type: "http", Host: "http://proxy.example.test", Port: 3128},
		{Name: "Office", Type: "http", Host: "proxy.example.test", Port: 0},
	} {
		if _, err := store.SaveOutboundProxy(ctx, input, "admin"); err == nil {
			t.Errorf("SaveOutboundProxy(%+v) accepted an invalid proxy", input)
		}
	}

	id, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: " Office ", Type: "SOCKS5", Host: "proxy.example.test", Port: 1080,
		Username: "ana", Password: stringPointer("s3cret")}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := db.GetOutboundProxy(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Name != "Office" || saved.Type != netguard.ProxySOCKS5 || saved.Username != "ana" {
		t.Fatalf("saved %+v", saved)
	}
	if len(saved.EncryptedPassword) == 0 || bytes.Contains(saved.EncryptedPassword, []byte("s3cret")) {
		t.Fatal("the proxy password was not stored encrypted")
	}

	// Copied into another proxy's row, the password doesn't decrypt.
	other, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Other", Type: "http", Host: "other.example.test", Port: 3128}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE outbound_proxies SET username = 'ana', encrypted_password = ? WHERE id = ?`, saved.EncryptedPassword, other); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResolveProxyChoice(ctx, "", other); err == nil {
		t.Fatal("a password copied from another proxy decrypted")
	}

	if _, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Office", Type: "http", Host: "x.example.test", Port: 3128}, "admin"); !errors.Is(err, storage.ErrOutboundProxyNameTaken) {
		t.Fatalf("duplicate name error = %v", err)
	}
}

func TestSaveOutboundProxyKeepsOrReplacesThePassword(t *testing.T) {
	ctx := context.Background()
	_, store := newAccountStoreTestStore(t)
	id, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Office", Type: "http", Host: "proxy.example.test", Port: 3128,
		Username: "ana", Password: stringPointer("first")}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	password := func() string {
		t.Helper()
		p, err := store.ResolveProxyChoice(ctx, "", id)
		if err != nil {
			t.Fatal(err)
		}
		return p.Password
	}

	// Editing other fields without a password keeps the saved one.
	if _, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{ID: id, Name: "Office", Type: "http", Host: "proxy2.example.test", Port: 8080, Username: "ana"}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := password(); got != "first" {
		t.Fatalf("password after an edit = %q, want it kept", got)
	}
	if _, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{ID: id, Name: "Office", Type: "http", Host: "proxy2.example.test", Port: 8080, Username: "ana", Password: stringPointer("second")}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := password(); got != "second" {
		t.Fatalf("password = %q, want the new one", got)
	}
	// Without a username there is no password to send, so none is kept.
	if _, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{ID: id, Name: "Office", Type: "http", Host: "proxy2.example.test", Port: 8080}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := password(); got != "" {
		t.Fatalf("password without a username = %q", got)
	}
	if _, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{ID: "missing", Name: "Ghost", Type: "http", Host: "proxy.example.test", Port: 3128}, "admin"); !errors.Is(err, storage.ErrOutboundProxyNotFound) {
		t.Fatalf("editing a missing proxy error = %v", err)
	}
}

func TestAccountProxyFollowsTheChoiceAndTheDefault(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	account, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("ana@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	resolve := func() *netguard.Proxy {
		t.Helper()
		p, err := store.AccountProxy(ctx, account.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	if p := resolve(); p != nil {
		t.Fatalf("a new account with no default proxy connects through %s", p)
	}

	office, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Office", Type: "http", Host: "office.example.test", Port: 3128, MakeDefault: boolPointer(true)}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	home, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Home", Type: "socks5", Host: "home.example.test", Port: 1080,
		Username: "ana", Password: stringPointer("pw")}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if p := resolve(); p == nil || p.Host != "office.example.test" {
		t.Fatalf("account on the default connects through %v, want the default proxy", p)
	}

	if err := store.SetAccountProxy(ctx, "default", account.ID, home); err != nil {
		t.Fatal(err)
	}
	if p := resolve(); p == nil || p.Host != "home.example.test" || p.Password != "pw" {
		t.Fatalf("account that chose Home connects through %+v", p)
	}

	if err := store.SetAccountProxy(ctx, "default", account.ID, storage.AccountProxyDirect); err != nil {
		t.Fatal(err)
	}
	if p := resolve(); p != nil {
		t.Fatalf("account set to direct connects through %s", p)
	}

	if err := store.SetAccountProxy(ctx, "default", account.ID, "no-such-proxy"); !errors.Is(err, storage.ErrOutboundProxyNotFound) {
		t.Fatalf("choosing a missing proxy error = %v", err)
	}
	if err := store.SetAccountProxy(ctx, "someone-else", account.ID, home); err == nil {
		t.Fatal("another user changed the account's proxy")
	}

	// A deleted proxy leaves its accounts on the default.
	if err := store.SetAccountProxy(ctx, "default", account.ID, home); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteOutboundProxy(ctx, "", home); err != nil {
		t.Fatal(err)
	}
	if p := resolve(); p == nil || p.Host != "office.example.test" {
		t.Fatalf("account whose proxy was deleted connects through %v, want the default", p)
	}

	// Only one proxy is the default at a time.
	branch, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Branch", Type: "http", Host: "branch.example.test", Port: 3128, MakeDefault: boolPointer(true)}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if p := resolve(); p == nil || p.Host != "branch.example.test" {
		t.Fatalf("account on the default connects through %v, want the new default", p)
	}
	if id, err := store.DefaultOutboundProxyID(ctx, ""); err != nil || id != branch || id == office {
		t.Fatalf("default = %q, %v; want Branch, not Office", id, err)
	}
	// Saving a proxy without choosing leaves the default; unticking it
	// leaves none.
	if _, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{ID: office, Name: "Office", Type: "http", Host: "office.example.test", Port: 3129}, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{ID: branch, Name: "Branch", Type: "http", Host: "branch.example.test", Port: 3128, MakeDefault: boolPointer(false)}, "admin"); err != nil {
		t.Fatal(err)
	}
	if p := resolve(); p != nil {
		t.Fatalf("account on the default with no default proxy connects through %s", p)
	}
}

// An account set to use a proxy that can't be read fails to connect rather
// than connecting directly.
func TestAccountProxyNeverFallsBackToDirectOnErrors(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	id, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Office", Type: "http", Host: "proxy.example.test", Port: 3128,
		Username: "ana", Password: stringPointer("pw"), MakeDefault: boolPointer(true)}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE outbound_proxies SET encrypted_password = X'0102' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	for _, choice := range []string{id, storage.AccountProxyDefault} {
		if p, err := store.ResolveProxyChoice(ctx, "", choice); err == nil {
			t.Fatalf("ResolveProxyChoice(%q) = %v with an unreadable password, want an error", choice, p)
		}
	}
}

// Loading an account to connect fills in its proxy, as does sending through
// one of its identities' own servers; loading it for settings works even when
// the proxy can't be read, so the choice can still be changed.
func TestAccountConfigsCarryTheAccountProxy(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)
	account, err := store.CreateAccount(ctx, "default", secureAccountStoreTestRequest("ana@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := store.GetConfig(ctx, account.ID)
	if err != nil || cfg.Proxy != nil {
		t.Fatalf("GetConfig without proxies = %+v, %v; want a direct connection", cfg, err)
	}
	id, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Office", Type: "socks5", Host: "proxy.example.test", Port: 1080,
		Username: "ana", Password: stringPointer("pw")}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetAccountProxy(ctx, "default", account.ID, id); err != nil {
		t.Fatal(err)
	}
	cfg, err = store.GetConfig(ctx, account.ID)
	if err != nil || cfg.Proxy == nil || cfg.Proxy.Host != "proxy.example.test" || cfg.Proxy.Password != "pw" {
		t.Fatalf("GetConfig = %+v, %v; want the Office proxy", cfg, err)
	}
	identity, err := store.IdentitySMTPConfig(ctx, models.Identity{AccountID: account.ID, Email: "ana@example.com", SMTPHost: "smtp.example.com", SMTPPort: 465, SMTPTLSMode: "tls"})
	if err != nil || identity.Proxy == nil || identity.Proxy.Host != "proxy.example.test" {
		t.Fatalf("IdentitySMTPConfig = %+v, %v; want the account's proxy", identity, err)
	}
	edit, err := store.GetEditData(ctx, account.ID)
	if err != nil || edit.ProxyID != id {
		t.Fatalf("GetEditData proxy = %q, %v; want %q", edit.ProxyID, err, id)
	}

	if _, err := db.Write().ExecContext(ctx, `UPDATE outbound_proxies SET encrypted_password = X'0102' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if cfg, err := store.GetConfig(ctx, account.ID); err == nil {
		t.Fatalf("GetConfig with an unreadable proxy = %+v, want an error", cfg)
	}
	if _, err := store.GetSettingsConfig(ctx, account.ID); err != nil {
		t.Fatalf("GetSettingsConfig with an unreadable proxy: %v", err)
	}
}

// Accounts in a person's own database use the central saved proxies.
func TestUserAccountSnapshotsCarryTheAccountProxy(t *testing.T) {
	_, _, accounts, owners := newServiceAccountFixture(t)
	id, err := accounts.base.SaveOutboundProxy(t.Context(), OutboundProxyInput{Name: "Office", Type: "http", Host: "proxy.example.test", Port: 3128}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	alice := owners["alice"].ID
	if err := accounts.WithAccountForUser(t.Context(), "alice", alice, func(local *AccountStore, _ *storage.DB) error {
		return local.SetAccountProxy(t.Context(), "alice", alice, id)
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := serviceSnapshotFor(t, accounts, "alice", alice).SMTPConfig(t.Context())
	if err != nil || cfg.Proxy == nil || cfg.Proxy.Host != "proxy.example.test" {
		t.Fatalf("alice's SMTPConfig = %+v, %v; want the Office proxy", cfg, err)
	}
	cfg, err = serviceSnapshotFor(t, accounts, "bob", owners["bob"].ID).SMTPConfig(t.Context())
	if err != nil || cfg.Proxy != nil {
		t.Fatalf("bob's SMTPConfig = %+v, %v; want a direct connection", cfg, err)
	}
	var loaded *models.AccountConfig
	if err := accounts.WithAccountForUser(t.Context(), "alice", alice, func(local *AccountStore, _ *storage.DB) error {
		var err error
		loaded, err = local.GetConfig(t.Context(), alice)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if loaded.Proxy == nil || loaded.Proxy.Host != "proxy.example.test" {
		t.Fatalf("alice's GetConfig proxy = %v", loaded.Proxy)
	}
}

// A person's own proxies need the administrator's leave, a public address,
// and are theirs alone; an administrator's proxy can be for chosen people,
// and a default for chosen people means a direct connection for the others.
func TestOutboundProxiesForPeople(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO users (id, username, username_normalized, name) VALUES
		('ana', 'ana', 'ana', 'Ana'), ('ben', 'ben', 'ben', 'Ben')`); err != nil {
		t.Fatal(err)
	}
	own := OutboundProxyInput{Name: "Mine", Type: "socks5", Host: "8.8.8.8", Port: 1080, OwnerUserID: "ana"}
	if _, err := store.SaveOutboundProxy(ctx, own, "ana"); !errors.Is(err, ErrOwnOutboundProxiesOff) {
		t.Fatalf("own proxy while not allowed: %v", err)
	}
	if err := db.SetPeopleMayAddOutboundProxies(ctx, true); err != nil {
		t.Fatal(err)
	}
	private := own
	private.Host = "127.0.0.1"
	if _, err := store.SaveOutboundProxy(ctx, private, "ana"); err == nil || !strings.Contains(err.Error(), "public address") {
		t.Fatalf("own proxy on a private address: %v", err)
	}
	mine, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Mine", Type: "socks5", Host: "8.8.8.8", Port: 1080, OwnerUserID: "ana", MakeDefault: boolPointer(true)}, "ana")
	if err != nil {
		t.Fatal(err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "ana", mine); err != nil || proxy == nil || !proxy.PublicOnly {
		t.Fatalf("ana's own proxy = %+v, %v; want it, public only", proxy, err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "ben", mine); err != nil || proxy != nil {
		t.Fatalf("ben through ana's proxy = %+v, %v; want direct", proxy, err)
	}
	if name, _ := store.DefaultOutboundProxyName(ctx, "ana"); name != "" {
		t.Fatalf("ana's own proxy became the default %q", name)
	}

	office, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Office", Type: "http", Host: "10.0.0.2", Port: 3128}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	// Office only for ana, and her default: a policy of hers offers it,
	// and the Default policy doesn't.
	offerProxyOnlyTo(t, db, "ana", office)
	if proxy, err := store.ResolveProxyChoice(ctx, "ana", ""); err != nil || proxy == nil || proxy.Host != "10.0.0.2" || proxy.PublicOnly {
		t.Fatalf("ana on the default = %+v, %v; want Office", proxy, err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "ben", ""); err != nil || proxy != nil {
		t.Fatalf("ben on a default that isn't his = %+v, %v; want direct", proxy, err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "ben", office); err != nil || proxy != nil {
		t.Fatalf("ben choosing Office = %+v, %v; want direct", proxy, err)
	}
	// Work for nobody in particular takes the Default policy's default,
	// which a proxy only for ana can't be.
	if proxy, err := store.ResolveProxyChoice(ctx, "", ""); err != nil || proxy != nil {
		t.Fatalf("shared work on the default = %+v, %v; want direct", proxy, err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "", office); err != nil || proxy == nil {
		t.Fatalf("shared work choosing Office = %+v, %v; want Office", proxy, err)
	}
	listed, err := store.OutboundProxiesForUser(ctx, "ben")
	if err != nil || len(listed) != 0 {
		t.Fatalf("ben is offered %+v, %v", listed, err)
	}
	listed, err = store.OutboundProxiesForUser(ctx, "ana")
	if err != nil || len(listed) != 2 {
		t.Fatalf("ana is offered %+v, %v; want Office and her own", listed, err)
	}

	// Choosing a proxy someone may not use is refused.
	seedAccountStoreTestUser(t, ctx, db)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('ben-mail', 'ben', 'imap', 'ben@example.test')`); err != nil {
		t.Fatal(err)
	}
	for _, choice := range []string{office, mine} {
		if err := store.SetAccountProxy(ctx, "ben", "ben-mail", choice); !errors.Is(err, storage.ErrOutboundProxyNotFound) {
			t.Fatalf("ben chose %s: %v", choice, err)
		}
	}

	// Stopping people from adding their own leaves them unused.
	if err := db.SetPeopleMayAddOutboundProxies(ctx, false); err != nil {
		t.Fatal(err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "ana", mine); err != nil || proxy == nil || proxy.Host != "10.0.0.2" {
		t.Fatalf("ana's own proxy after people were stopped = %+v, %v; want her default", proxy, err)
	}
}

// A named policy says whether the people it reaches may save proxies of
// their own and use them, before the Default policy's switch; taking it
// away leaves their proxies saved, unused.
func TestOwnOutboundProxiesFollowThePolicies(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Write().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(query, err)
		}
	}
	exec(`INSERT INTO users (id, username, username_normalized, name) VALUES ('ana', 'ana', 'ana', 'Ana'), ('ben', 'ben', 'ben', 'Ben')`)
	exec(`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, updated_at) VALUES
		('travel', 'Travel', 'travel', 0, 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
		('locked', 'Locked', 'locked', 0, 2, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	exec(`INSERT INTO policy_values (policy_id, setting_key, value_json, updated_at) VALUES
		('travel', 'mail.own_proxies', 'true', CURRENT_TIMESTAMP), ('locked', 'mail.own_proxies', 'false', CURRENT_TIMESTAMP)`)
	exec(`INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES ('field', 'Field', 'field', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	exec(`INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('field', 'ana', CURRENT_TIMESTAMP)`)
	exec(`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('travel', 'group', 'field', CURRENT_TIMESTAMP)`)

	// The Default policy's switch is off: Travel lets ana, through her
	// group, and nothing lets ben.
	for person, want := range map[string]bool{"ana": true, "ben": false, "": false} {
		if allowed, err := store.PeopleMayAddOutboundProxiesFor(ctx, person); err != nil || allowed != want {
			t.Fatalf("%q may add own proxies = %v, %v; want %v", person, allowed, err, want)
		}
	}
	mine, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Mine", Type: "socks5", Host: "8.8.8.8", Port: 1080, OwnerUserID: "ana"}, "ana")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{Name: "Mine", Type: "socks5", Host: "8.8.4.4", Port: 1080, OwnerUserID: "ben"}, "ben"); !errors.Is(err, ErrOwnOutboundProxiesOff) {
		t.Fatalf("ben's own proxy without a policy that allows it: %v", err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "ana", mine); err != nil || proxy == nil || proxy.Host != "8.8.8.8" {
		t.Fatalf("ana through her own proxy = %+v, %v", proxy, err)
	}
	seedAccountStoreTestUser(t, ctx, db)
	exec(`INSERT INTO accounts (id, user_id, provider, email_address) VALUES ('ana-mail', 'ana', 'imap', 'ana@example.test')`)
	if err := store.SetAccountProxy(ctx, "ana", "ana-mail", mine); err != nil {
		t.Fatal(err)
	}

	// The switch on: Locked, put before Travel and on ana herself, takes it
	// away from her; ben gets it from the Default policy.
	if err := db.SetPeopleMayAddOutboundProxies(ctx, true); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE policies SET priority = 3 WHERE id = 'travel'`)
	exec(`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES ('locked', 'user', 'ana', CURRENT_TIMESTAMP)`)
	for person, want := range map[string]bool{"ana": false, "ben": true} {
		if allowed, err := store.PeopleMayAddOutboundProxiesFor(ctx, person); err != nil || allowed != want {
			t.Fatalf("%q may add own proxies = %v, %v; want %v", person, allowed, err, want)
		}
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "ana", mine); err != nil || proxy != nil {
		t.Fatalf("ana through her own proxy while Locked = %+v, %v; want direct", proxy, err)
	}
	if listed, err := store.OutboundProxiesForUser(ctx, "ana"); err != nil || len(listed) != 0 {
		t.Fatalf("ana is offered %+v, %v while Locked", listed, err)
	}
	if err := store.SetAccountProxy(ctx, "ana", "ana-mail", mine); !errors.Is(err, storage.ErrOutboundProxyNotFound) {
		t.Fatalf("ana choosing her own proxy while Locked: %v", err)
	}
	if kept, err := store.ListOwnOutboundProxies(ctx, "ana"); err != nil || len(kept) != 1 {
		t.Fatalf("ana's saved proxies while Locked = %+v, %v; want hers kept", kept, err)
	}
}

// A person's own proxy on the local network needs an administrator's Proxy
// private target exception for that exact host and port, and stops being
// reachable when the exception is revoked.
func TestOwnOutboundProxiesOnTheLocalNetwork(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO users (id, username, username_normalized, name) VALUES ('ana', 'ana', 'ana', 'Ana')`); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPeopleMayAddOutboundProxies(ctx, true); err != nil {
		t.Fatal(err)
	}
	lan := OutboundProxyInput{Name: "Home", Type: "http", Host: "192.168.1.5", Port: 3128, OwnerUserID: "ana"}
	if _, err := store.SaveOutboundProxy(ctx, lan, "ana"); err == nil || !strings.Contains(err.Error(), "Proxy private target exception") {
		t.Fatalf("unapproved LAN proxy: %v", err)
	}
	if err := db.AddPrivateTargetException(ctx, "proxy", "192.168.1.5", 3128, "admin"); err != nil {
		t.Fatal(err)
	}
	other := lan
	other.Port = 8080
	if _, err := store.SaveOutboundProxy(ctx, other, "ana"); err == nil {
		t.Fatal("an exception for port 3128 approved port 8080")
	}
	id, err := store.SaveOutboundProxy(ctx, lan, "ana")
	if err != nil {
		t.Fatal(err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "ana", id); err != nil || proxy == nil || proxy.PublicOnly {
		t.Fatalf("approved LAN proxy = %+v, %v; want it reachable", proxy, err)
	}
	if err := db.RemoveServerException(ctx, models.MailSecurityExceptionPrivateTarget, "proxy://192.168.1.5:3128", "admin"); err != nil {
		t.Fatal(err)
	}
	if proxy, err := store.ResolveProxyChoice(ctx, "ana", id); err != nil || proxy == nil || !proxy.PublicOnly {
		t.Fatalf("LAN proxy after its exception was revoked = %+v, %v; want it public only", proxy, err)
	}
}

func TestAccountGroupProxyThreeStateInheritance(t *testing.T) {
	ctx := context.Background()
	db, store := newAccountStoreTestStore(t)
	seedAccountStoreTestUser(t, ctx, db)

	_, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{
		Name: "Default", Type: "http", Host: "198.51.100.1", Port: 3128, MakeDefault: boolPointer(true),
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	parentProxy, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{
		Name: "ParentProxy", Type: "socks5", Host: "198.51.100.2", Port: 1080,
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	childProxy, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{
		Name: "ChildProxy", Type: "http", Host: "198.51.100.3", Port: 8080,
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	accProxy, err := store.SaveOutboundProxy(ctx, OutboundProxyInput{
		Name: "AccountProxy", Type: "socks5", Host: "198.51.100.4", Port: 1080,
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}

	parentGroup, err := db.CreateAccountGroup(ctx, "default", "", "Parent", parentProxy)
	if err != nil {
		t.Fatal(err)
	}
	childGroup, err := db.CreateAccountGroup(ctx, "default", parentGroup.ID, "Child", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, email_address, group_id, proxy_id)
		VALUES ('acc-1', 'default', 'imap', 'acc1@example.test', ?, '')
	`, childGroup.ID); err != nil {
		t.Fatal(err)
	}

	// 1. Account "" + Child "" -> inherits ParentProxy.
	got, err := store.AccountProxy(ctx, "acc-1")
	if err != nil || got == nil || got.Host != "198.51.100.2" {
		t.Fatalf("inherited parent group proxy = %+v, %v; want 198.51.100.2", got, err)
	}

	// 2. Child overrides with ChildProxy -> Account "" inherits ChildProxy.
	if err := db.SetAccountGroupProxyChoice(ctx, "default", childGroup.ID, childProxy); err != nil {
		t.Fatal(err)
	}
	got, err = store.AccountProxy(ctx, "acc-1")
	if err != nil || got == nil || got.Host != "198.51.100.3" {
		t.Fatalf("inherited child group proxy = %+v, %v; want 198.51.100.3", got, err)
	}

	// 3. Child forces "direct" -> Account "" connects directly even with ParentProxy and Default.
	if err := db.SetAccountGroupProxyChoice(ctx, "default", childGroup.ID, storage.AccountProxyDirect); err != nil {
		t.Fatal(err)
	}
	got, err = store.AccountProxy(ctx, "acc-1")
	if err != nil || got != nil {
		t.Fatalf("inherited child direct = %+v, %v; want nil (direct)", got, err)
	}

	// 4. Account overrides with AccountProxy -> overrides Child "direct".
	if err := store.SetAccountProxy(ctx, "default", "acc-1", accProxy); err != nil {
		t.Fatal(err)
	}
	got, err = store.AccountProxy(ctx, "acc-1")
	if err != nil || got == nil || got.Host != "198.51.100.4" {
		t.Fatalf("explicit account proxy = %+v, %v; want 198.51.100.4", got, err)
	}

	// 5. All "" in chain -> falls back to the policy's default proxy.
	if err := store.SetAccountProxy(ctx, "default", "acc-1", ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountGroupProxyChoice(ctx, "default", childGroup.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountGroupProxyChoice(ctx, "default", parentGroup.ID, ""); err != nil {
		t.Fatal(err)
	}
	got, err = store.AccountProxy(ctx, "acc-1")
	if err != nil || got == nil || got.Host != "198.51.100.1" {
		t.Fatalf("fallback to default proxy = %+v, %v; want 198.51.100.1", got, err)
	}

	// 6. Deleted group proxy falls through to ancestor / default.
	if err := db.SetAccountGroupProxyChoice(ctx, "default", childGroup.ID, childProxy); err != nil {
		t.Fatal(err)
	}
	if err := db.SetAccountGroupProxyChoice(ctx, "default", parentGroup.ID, parentProxy); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteOutboundProxy(ctx, "", childProxy); err != nil {
		t.Fatal(err)
	}
	got, err = store.AccountProxy(ctx, "acc-1")
	if err != nil || got == nil || got.Host != "198.51.100.2" {
		t.Fatalf("deleted child proxy fallback = %+v, %v; want parent 198.51.100.2", got, err)
	}

	// An inherited proxy no longer offered to the owner falls through to
	// their policy's default, just as a proxy on the account would.
	offerProxyOnlyTo(t, db, "default", accProxy)
	got, err = store.AccountProxy(ctx, "acc-1")
	if err != nil || got == nil || got.Host != "198.51.100.4" {
		t.Fatalf("unavailable group proxy fallback = %+v, %v; want policy default 198.51.100.4", got, err)
	}
}
