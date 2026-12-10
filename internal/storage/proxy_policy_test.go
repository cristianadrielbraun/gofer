package storage

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// policyProxyValue is the JSON policyID stores for key, "" when none.
func policyProxyValue(t *testing.T, db *DB, policyID, key string) string {
	t.Helper()
	var raw string
	err := db.Read().QueryRow(`SELECT value_json FROM policy_values WHERE policy_id = ? AND setting_key = ?`, policyID, key).Scan(&raw)
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		t.Fatal(err)
	}
	return raw
}

// proxyPoliciesMade are the policies the move made, by name, with whom each
// is assigned to.
func proxyPoliciesMade(t *testing.T, db *DB) map[string]string {
	t.Helper()
	rows, err := db.Read().Query(`
		SELECT p.id, p.name, COALESCE(GROUP_CONCAT(a.target_id, ' '), '') FROM policies p
		LEFT JOIN (SELECT * FROM policy_assignments ORDER BY target_id) a ON a.policy_id = p.id AND a.target_kind = 'user'
		WHERE p.is_default = 0 AND p.description = ? GROUP BY p.id ORDER BY p.priority`, proxyPolicyDescription)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	made := map[string]string{}
	for rows.Next() {
		var id, name, people string
		if err := rows.Scan(&id, &name, &people); err != nil {
			t.Fatal(err)
		}
		made[name] = id + "|" + people
	}
	return made
}

// Who each proxy was for moves into policies: everyone's proxies and the
// default into the Default policy, and the people chosen for a proxy, by
// the proxies they could use, into policies of their own. Running it again
// changes nothing.
func TestMigrateV160MovesProxyAccessIntoPolicies(t *testing.T) {
	db := newContactsTestDB(t)
	for _, statement := range []string{
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (160)`,
		`INSERT INTO users (id, username, username_normalized) VALUES ('ana', 'ana', 'ana')`,
		`INSERT INTO users (id, username, username_normalized) VALUES ('ben', 'ben', 'ben')`,
		`INSERT INTO users (id, username, username_normalized) VALUES ('cleo', 'cleo', 'cleo')`,
		`INSERT INTO users (id, username, username_normalized, deletion_pending) VALUES ('gone', 'gone', 'gone', 1)`,
		`INSERT INTO outbound_proxies (id, name, type, host, port, everyone, is_default) VALUES ('office', 'Office', 'http', 'office.example.test', 3128, 1, 1)`,
		`INSERT INTO outbound_proxies (id, name, type, host, port, everyone) VALUES ('lab', 'Lab', 'socks5', 'lab.example.test', 1080, 0)`,
		`INSERT INTO outbound_proxies (id, name, type, host, port, everyone) VALUES ('field', 'Field', 'http', 'field.example.test', 8080, 0)`,
		`INSERT INTO outbound_proxies (id, name, type, host, port, owner_user_id) VALUES ('ana-own', 'Mine', 'http', 'own.example.test', 8080, 'ana')`,
		`INSERT INTO outbound_proxy_users (proxy_id, user_id) VALUES ('lab', 'ana')`,
		`INSERT INTO outbound_proxy_users (proxy_id, user_id) VALUES ('lab', 'ben')`,
		`INSERT INTO outbound_proxy_users (proxy_id, user_id) VALUES ('field', 'ben')`,
		`INSERT INTO outbound_proxy_users (proxy_id, user_id) VALUES ('lab', 'cleo')`,
		`INSERT INTO outbound_proxy_users (proxy_id, user_id) VALUES ('lab', 'gone')`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(statement, err)
		}
	}
	for range 2 {
		if err := migrateV160ToV161(db.Write()); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Write().Exec(`DELETE FROM schema_version WHERE version = 161`); err != nil {
			t.Fatal(err)
		}
	}
	if got := policyProxyValue(t, db, defaultPolicyID, ProxiesKey); got != `["office"]` {
		t.Errorf("Default policy's proxies = %s", got)
	}
	if got := policyProxyValue(t, db, defaultPolicyID, DefaultProxyKey); got != `"office"` {
		t.Errorf("Default policy's default proxy = %s", got)
	}
	made := proxyPoliciesMade(t, db)
	if len(made) != 2 {
		t.Fatalf("policies made = %v, want one for ana and cleo and one for ben", made)
	}
	labID, labPeople, _ := strings.Cut(made["Proxies: Lab"], "|")
	if labPeople != "ana cleo" {
		t.Errorf("Proxies: Lab is assigned to %q, want ana and cleo", labPeople)
	}
	bothID, bothPeople, _ := strings.Cut(made["Proxies: Field and 1 more"], "|")
	if bothPeople != "ben" {
		t.Errorf("Proxies: Field and 1 more is assigned to %q, want ben", bothPeople)
	}
	for id, want := range map[string]string{labID: `["lab","office"]`, bothID: `["field","lab","office"]`} {
		if got := policyProxyValue(t, db, id, ProxiesKey); got != want {
			t.Errorf("policy %s proxies = %s, want %s", id, got, want)
		}
		if got := policyProxyValue(t, db, id, DefaultProxyKey); got != `"office"` {
			t.Errorf("policy %s default proxy = %s, want office", id, got)
		}
	}
	var rows int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM outbound_proxy_users`).Scan(&rows); err != nil || rows != 5 {
		t.Errorf("old table rows = %d, %v; want them kept", rows, err)
	}
	if err := migrateV160ToV161(db.Write()); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 161 {
		t.Errorf("schema version = %d, %v", version, err)
	}
}

// A default proxy only chosen people could use stays theirs: the Default
// policy, which also decides for work that belongs to nobody, gets none.
func TestMigrateV160KeepsAChosenDefaultForItsPeople(t *testing.T) {
	db := newContactsTestDB(t)
	for _, statement := range []string{
		`DELETE FROM schema_version`,
		`INSERT INTO schema_version (version) VALUES (160)`,
		`INSERT INTO users (id, username, username_normalized) VALUES ('ana', 'ana', 'ana')`,
		`INSERT INTO outbound_proxies (id, name, type, host, port, everyone, is_default) VALUES ('lab', 'Lab', 'http', 'lab.example.test', 3128, 0, 1)`,
		`INSERT INTO outbound_proxy_users (proxy_id, user_id) VALUES ('lab', 'ana')`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateV160ToV161(db.Write()); err != nil {
		t.Fatal(err)
	}
	if got := policyProxyValue(t, db, defaultPolicyID, DefaultProxyKey) + policyProxyValue(t, db, defaultPolicyID, ProxiesKey); got != "" {
		t.Errorf("Default policy's proxies = %q, want none", got)
	}
	id, people, _ := strings.Cut(proxyPoliciesMade(t, db)["Proxies: Lab"], "|")
	if people != "ana" || policyProxyValue(t, db, id, DefaultProxyKey) != `"lab"` || policyProxyValue(t, db, id, ProxiesKey) != `["lab"]` {
		t.Errorf("ana's policy %q: proxies %s, default %s", people, policyProxyValue(t, db, id, ProxiesKey), policyProxyValue(t, db, id, DefaultProxyKey))
	}
}

// A copy made from an older database, with its own proxies, moves who they
// are for when it's opened; nothing is recorded while there's nothing to
// move.
func TestCopiedProxyAccessMovesWhenOpened(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofer.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	var moved int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM admin_revisions WHERE name = ?`, proxyAccessMoved).Scan(&moved); err != nil || moved != 0 {
		t.Fatalf("a move was recorded with nothing to move: %d, %v", moved, err)
	}
	if _, err := db.Write().Exec(`INSERT INTO outbound_proxies (id, name, type, host, port, everyone, is_default) VALUES ('copied', 'Copied', 'http', 'proxy.example.test', 3128, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if db, err = New(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if got := policyProxyValue(t, db, defaultPolicyID, DefaultProxyKey); got != `"copied"` {
		t.Errorf("copied default proxy after opening = %s", got)
	}
}

// A new proxy of the administrator's is offered to everyone; deleting one
// takes it out of every policy, a named policy keeping an empty list so
// its people don't get the Default policy's proxies instead.
func TestProxiesJoinAndLeaveThePolicies(t *testing.T) {
	db := newContactsTestDB(t)
	ctx := context.Background()
	for _, id := range []string{"office", "lab"} {
		if err := db.SaveOutboundProxy(ctx, OutboundProxy{ID: id, Name: id, Type: "http", Host: id + ".example.test", Port: 3128}, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	// Changing a proxy doesn't offer it again.
	if err := db.SaveOutboundProxy(ctx, OutboundProxy{ID: "office", Name: "Office", Type: "http", Host: "office.example.test", Port: 3129}, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(defaultPolicyList(t, db, ProxiesKey), " "); got != "lab office" {
		t.Fatalf("Default policy's proxies = %q", got)
	}
	if err := db.SetDefaultOutboundProxy(ctx, "lab", "admin"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, created_by, updated_at, updated_by, version)
			VALUES ('lab-team', 'Lab team', 'lab team', 0, 1, CURRENT_TIMESTAMP, '', CURRENT_TIMESTAMP, '', 1)`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, locked, enforced, updated_at, updated_by)
			VALUES ('lab-team', 'mail.proxies', '["lab"]', 0, 0, CURRENT_TIMESTAMP, '')`,
		`INSERT INTO policy_values (policy_id, setting_key, value_json, locked, enforced, updated_at, updated_by)
			VALUES ('lab-team', 'mail.default_proxy', '"lab"', 0, 0, CURRENT_TIMESTAMP, '')`,
	} {
		if _, err := db.Write().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	offers, err := db.ProxyOffers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := offers["lab"]; len(got) != 2 || !got[0].DefaultPolicy || !got[0].Default || got[1].PolicyName != "Lab team" || !got[1].Default {
		t.Errorf("lab's offers = %+v", got)
	}
	if err := db.DeleteOutboundProxy(ctx, "", "lab"); err != nil {
		t.Fatal(err)
	}
	if got := policyProxyValue(t, db, defaultPolicyID, ProxiesKey); got != `["office"]` {
		t.Errorf("Default policy's proxies after deleting lab = %s", got)
	}
	if got := policyProxyValue(t, db, defaultPolicyID, DefaultProxyKey); got != "" {
		t.Errorf("Default policy's default proxy after deleting lab = %s, want none", got)
	}
	var list []string
	if err := json.Unmarshal([]byte(policyProxyValue(t, db, "lab-team", ProxiesKey)), &list); err != nil || len(list) != 0 {
		t.Errorf("Lab team's proxies after deleting lab = %v, %v; want an empty list", list, err)
	}
	if got := policyProxyValue(t, db, "lab-team", DefaultProxyKey); got != `""` {
		t.Errorf("Lab team's default proxy after deleting lab = %s, want none", got)
	}
	var version int
	if err := db.Read().QueryRow(`SELECT version FROM policies WHERE id = 'lab-team'`).Scan(&version); err != nil || version != 2 {
		t.Errorf("Lab team's version = %d, %v; want it raised", version, err)
	}
}
