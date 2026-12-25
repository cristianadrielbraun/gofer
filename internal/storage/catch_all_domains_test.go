package storage

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

func TestParseCatchAllDomains(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
		bad  string
	}{
		{text: "", want: []string{}},
		{text: "Example.org, example.com\nexample.org", want: []string{"example.com", "example.org"}},
		{text: "*@example.com; @mail.example.net example.com.", want: []string{"example.com", "mail.example.net"}},
		{text: "xn--bcher-kva.example", want: []string{"xn--bcher-kva.example"}},
		{text: "example.com localhost", bad: "localhost"},
		{text: "alex@example.com", bad: "alex@example.com"},
		{text: "-example.com", bad: "-example.com"},
		{text: "exa_mple.com", bad: "exa_mple.com"},
	} {
		got, bad, err := ParseCatchAllDomains(c.text)
		if c.bad != "" {
			if !errors.Is(err, ErrCatchAllDomainInvalid) || bad != c.bad {
				t.Errorf("%q: got %v, %q, %v; want %q refused", c.text, got, bad, err, c.bad)
			}
			continue
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%q: got %v, %v; want %v", c.text, got, err, c.want)
		}
	}
	many := ""
	for i := range MaxCatchAllDomains + 1 {
		many += string(rune('a'+i)) + ".example "
	}
	if _, _, err := ParseCatchAllDomains(many); !errors.Is(err, ErrTooManyCatchAllDomains) {
		t.Fatalf("%d domains: %v, want ErrTooManyCatchAllDomains", MaxCatchAllDomains+1, err)
	}
}

// Chosen domains belong to one account of one owner, and replies use them
// only where the account's way of sending takes any address. A JMAP account
// uses the domains its server reports instead.
func TestReplyCatchAllDomains(t *testing.T) {
	db := newFolderThreadTestDB(t)
	ctx := t.Context()
	for _, query := range []string{
		`INSERT INTO users(id, username, username_normalized) VALUES ('other', 'other', 'other')`,
		`UPDATE accounts SET provider = 'imap' WHERE id = 'acct'`,
		`INSERT INTO accounts(id, user_id, provider, email_address) VALUES ('gmail', 'reader', 'gmail', 'alex@gmail.example')`,
		`INSERT INTO accounts(id, user_id, provider, email_address) VALUES ('jmap', 'reader', 'jmap', 'alex@example.org')`,
	} {
		if _, err := db.Write().ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetChosenCatchAllDomainsGuarded(ctx, "other", "acct", []string{"example.com"}, nil); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("another owner's account: %v, want sql.ErrNoRows", err)
	}
	for _, account := range []string{"acct", "gmail", "jmap"} {
		if err := db.SetChosenCatchAllDomainsGuarded(ctx, "reader", account, []string{"example.com", "example.net"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetChosenCatchAllDomainsGuarded(ctx, "reader", "acct", []string{"example.com"}, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ChosenCatchAllDomains(ctx, "other", "acct"); err != nil || len(got) != 0 {
		t.Fatalf("read by another owner: %v, %v", got, err)
	}
	want := map[string][]string{"acct": {"example.com"}, "gmail": nil, "jmap": nil}
	for account, domains := range want {
		if got, err := db.ReplyCatchAllDomains(ctx, "reader", account); err != nil || !slices.Equal(got, domains) {
			t.Errorf("%s: reply domains %v, %v; want %v", account, got, err, domains)
		}
	}
	if err := db.ReplaceProviderIdentities(ctx, "jmap", []models.Identity{{Email: "*@example.org", ProviderIdentityID: "wild"}}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ReplyCatchAllDomains(ctx, "reader", "jmap"); err != nil || !slices.Equal(got, []string{"example.org"}) {
		t.Fatalf("jmap with a reported domain: %v, %v; want [example.org]", got, err)
	}
	if err := db.SetChosenCatchAllDomainsGuarded(ctx, "reader", "acct", nil, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ReplyCatchAllDomains(ctx, "reader", "acct"); err != nil || len(got) != 0 {
		t.Fatalf("after clearing: %v, %v", got, err)
	}
}

func TestCatchAllDomainsMigrationAddsTheEmptyTableOnce(t *testing.T) {
	db := sharedMigrationFixture(t)
	migrationFixtureSQL(t, db, `DROP TABLE account_catch_all_domains;
		DELETE FROM schema_version; INSERT INTO schema_version(version) VALUES(166)`)
	for range 2 {
		if err := migrateV166ToV167(db.Write()); err != nil {
			t.Fatal(err)
		}
	}
	var version, rows int
	if err := db.Read().QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != 167 {
		t.Fatalf("upgraded schema = %d (%v), want 167", version, err)
	}
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM account_catch_all_domains`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("catch-all domains = %d (%v), want an empty table", rows, err)
	}
	if err := db.SetChosenCatchAllDomainsGuarded(t.Context(), "alice", "alice-mail", []string{"example.com"}, nil); err != nil {
		t.Fatal(err)
	}
	if got, err := db.ChosenCatchAllDomains(t.Context(), "alice", "alice-mail"); err != nil || !slices.Equal(got, []string{"example.com"}) {
		t.Fatalf("after migrating: %v, %v", got, err)
	}
}
