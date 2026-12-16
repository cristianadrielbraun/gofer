package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// A catch-all domain is one where every address belongs to the account, as
// with a custom domain whose server delivers mail for any address to it. A
// reply to a message sent to such an address is sent from that address. The
// domains a provider reports itself are kept apart, as a sync state of the
// account (CatchAllIdentityDomains); these are the ones chosen in Gofer.
const accountCatchAllDomainsTableSQL = `CREATE TABLE IF NOT EXISTS account_catch_all_domains (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    domain TEXT NOT NULL,
    PRIMARY KEY (account_id, domain)
)`

// MaxCatchAllDomains keeps the list to what a person would type.
const MaxCatchAllDomains = 20

// ErrCatchAllDomainInvalid is a chosen catch-all domain that is not a domain
// name.
var ErrCatchAllDomainInvalid = errors.New("not a domain name")

// ErrTooManyCatchAllDomains is a list of chosen catch-all domains longer than
// MaxCatchAllDomains.
var ErrTooManyCatchAllDomains = errors.New("too many catch-all domains")

// ParseCatchAllDomains reads domains separated by commas, spaces or lines,
// as typed, and returns them lowercased, sorted and once each. An address
// such as *@example.com or @example.com stands for its domain. A word that
// is not a domain name is returned with ErrCatchAllDomainInvalid.
func ParseCatchAllDomains(text string) ([]string, string, error) {
	domains := []string{}
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
		domain := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(word, "*"), "@"), "."))
		if !validCatchAllDomain(domain) {
			return nil, word, ErrCatchAllDomainInvalid
		}
		if !slices.Contains(domains, domain) {
			domains = append(domains, domain)
		}
	}
	if len(domains) > MaxCatchAllDomains {
		return nil, "", ErrTooManyCatchAllDomains
	}
	slices.Sort(domains)
	return domains, "", nil
}

// validCatchAllDomain reports whether domain is a domain name of at least
// two labels, each of letters, digits and inner hyphens. Names in other
// scripts are written in their xn-- form.
func validCatchAllDomain(domain string) bool {
	if len(domain) > 253 {
		return false
	}
	labels := strings.Split(domain, ".")
	if len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}

// ChosenCatchAllDomains returns the catch-all domains chosen in Gofer for one
// of the owner's accounts, sorted. An unknown account has none.
func (db *DB) ChosenCatchAllDomains(ctx context.Context, userID, accountID string) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT d.domain FROM account_catch_all_domains d
		JOIN accounts a ON a.id = d.account_id
		WHERE a.user_id = ? AND a.id = ? ORDER BY d.domain`, userID, accountID)
	if err != nil {
		return nil, fmt.Errorf("load catch-all domains: %w", err)
	}
	defer rows.Close()
	domains := []string{}
	for rows.Next() {
		var domain string
		if err := rows.Scan(&domain); err != nil {
			return nil, err
		}
		domains = append(domains, domain)
	}
	return domains, rows.Err()
}

// SetChosenCatchAllDomainsGuarded replaces the catch-all domains chosen for
// one of the owner's accounts with domains, as ParseCatchAllDomains returns
// them; none clears them. An unknown account is sql.ErrNoRows.
func (db *DB) SetChosenCatchAllDomainsGuarded(ctx context.Context, userID, accountID string, domains []string, guard func(*sql.Tx) error) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}
	var owned int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`, accountID, userID).Scan(&owned); err != nil {
		return err
	}
	if owned == 0 {
		return sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM account_catch_all_domains WHERE account_id = ?`, accountID); err != nil {
		return fmt.Errorf("clear catch-all domains: %w", err)
	}
	for _, domain := range domains {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO account_catch_all_domains (account_id, domain) VALUES (?, ?)`, accountID, domain); err != nil {
			return fmt.Errorf("save catch-all domain: %w", err)
		}
	}
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReplyCatchAllDomains returns the catch-all domains replies of one of the
// owner's accounts use: the ones its provider reports, for a provider that
// sends only from the addresses it lists, or else the ones chosen in Gofer,
// for an account whose way of sending takes any address. Gmail, which sends
// only from its own list, has none. An unknown account has none.
func (db *DB) ReplyCatchAllDomains(ctx context.Context, userID, accountID string) ([]string, error) {
	var provider string
	err := db.Read().QueryRowContext(ctx, `SELECT provider FROM accounts WHERE id = ? AND user_id = ?`, accountID, userID).Scan(&provider)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	reported, err := catchAllIdentityDomains(ctx, db.Read(), accountID)
	if err != nil {
		return nil, err
	}
	switch providers.AccountFromRule(provider, "", reported).Kind {
	case models.FromDomains:
		return reported, nil
	case models.FromUnknown:
		return db.ChosenCatchAllDomains(ctx, userID, accountID)
	}
	return nil, nil
}

// migrateV166ToV167 adds the catch-all domains chosen for accounts. None is
// chosen yet, so replies are sent as before.
func migrateV166ToV167(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 167 {
		return nil
	}
	if _, err := tx.Exec(accountCatchAllDomainsTableSQL); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 167); err != nil {
		return err
	}
	return tx.Commit()
}
