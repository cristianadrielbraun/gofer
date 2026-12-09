package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

func normalizeMailSecurityHost(value string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
}

func normalizePrivateTargetHost(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "[") && strings.HasSuffix(value, "]") {
		value = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]")
	}
	return normalizeMailSecurityHost(value)
}

// Server exceptions are policy settings (internal/policy): the domains
// whose account settings may be found over plain HTTP, the servers allowed
// without encryption and the servers allowed on private addresses. Each
// server is an entry "protocol://host:port", with an IPv6 host in brackets;
// a domain is its name. They moved there from mail_security_exceptions at
// schema 160 (migrateV159ToV160).
const (
	ServerExceptionsDiscoveryKey   = "mail.discovery_over_http"
	ServerExceptionsUnencryptedKey = "mail.unencrypted_servers"
	ServerExceptionsPrivateKey     = "mail.private_servers"
)

// ErrServerExceptionEntry is a server or domain that isn't one.
var ErrServerExceptionEntry = errors.New("not a server exception")

// ServerExceptionKey is the policy setting holding the exceptions of kind,
// a models.MailSecurityException kind, and whether there is one.
func ServerExceptionKey(kind string) (string, bool) {
	switch kind {
	case models.MailSecurityExceptionHTTPDiscovery:
		return ServerExceptionsDiscoveryKey, true
	case models.MailSecurityExceptionPlaintextTransport:
		return ServerExceptionsUnencryptedKey, true
	case models.MailSecurityExceptionPrivateTarget:
		return ServerExceptionsPrivateKey, true
	}
	return "", false
}

// serverExceptionProtocols are the protocols each kind of server exception
// may name.
var serverExceptionProtocols = map[string][]string{
	models.MailSecurityExceptionPlaintextTransport: {"http", "imap", "smtp"},
	models.MailSecurityExceptionPrivateTarget:      {"http", "https", "imap", "smtp", "proxy"},
}

// ServerExceptionProtocols are the protocols an exception of kind may name,
// in the order they're offered; none for a domain.
func ServerExceptionProtocols(kind string) []string {
	return slices.Clone(serverExceptionProtocols[kind])
}

// ServerExceptionEntry is the entry for a server: "protocol://host:port".
// It isn't checked; NormalizeServerException does that.
func ServerExceptionEntry(protocol, host string, port int) string {
	host = normalizePrivateTargetHost(host)
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return strings.ToLower(strings.TrimSpace(protocol)) + "://" + host + ":" + strconv.Itoa(port)
}

// ParseServerException reads a server entry back into its protocol, host
// (without brackets) and port. An entry that isn't one is
// ErrServerExceptionEntry.
func ParseServerException(entry string) (protocol, host string, port int, err error) {
	protocol, rest, found := strings.Cut(strings.TrimSpace(entry), "://")
	if !found {
		return "", "", 0, ErrServerExceptionEntry
	}
	at := strings.LastIndex(rest, ":")
	if at < 0 {
		return "", "", 0, ErrServerExceptionEntry
	}
	port, err = strconv.Atoi(rest[at+1:])
	if err != nil || port < 1 || port > 65535 {
		return "", "", 0, ErrServerExceptionEntry
	}
	return strings.ToLower(protocol), normalizePrivateTargetHost(rest[:at]), port, nil
}

// NormalizeServerException checks an entry of a kind of exception and
// writes it the one way it's stored: a domain in lower case, or a server
// whose protocol the kind allows, with a host that is a name or an IP
// address and a port from 1 to 65535.
func NormalizeServerException(kind, entry string) (string, error) {
	if kind == models.MailSecurityExceptionHTTPDiscovery {
		// A domain has a dot: a single name can't have an email address.
		domain := normalizeMailSecurityHost(entry)
		if !validMailAllowlistName(domain) || !strings.Contains(domain, ".") {
			return "", ErrServerExceptionEntry
		}
		return domain, nil
	}
	protocol, host, port, err := ParseServerException(entry)
	if err != nil || !slices.Contains(serverExceptionProtocols[kind], protocol) {
		return "", ErrServerExceptionEntry
	}
	// An IPv6 address names no interface: a zone only means something on
	// the machine that wrote it.
	if address, ipErr := netip.ParseAddr(host); ipErr == nil {
		if address.Zone() != "" {
			return "", ErrServerExceptionEntry
		}
	} else if !validMailAllowlistName(host) {
		return "", ErrServerExceptionEntry
	}
	return ServerExceptionEntry(protocol, host, port), nil
}

// AddServerException adds entry to the Default policy's exceptions of
// kind. One that's there already changes nothing.
func (db *DB) AddServerException(ctx context.Context, kind, entry, by string) error {
	return db.changeDefaultServerExceptions(ctx, kind, entry, true, by)
}

// AddHTTPDiscoveryException lets everyone in the Default policy find the
// account settings of domain over plain HTTP.
func (db *DB) AddHTTPDiscoveryException(ctx context.Context, domain, by string) error {
	return db.changeDefaultServerExceptions(ctx, models.MailSecurityExceptionHTTPDiscovery, domain, true, by)
}

// AddPlaintextTransportException lets everyone in the Default policy reach
// a server without encryption.
func (db *DB) AddPlaintextTransportException(ctx context.Context, protocol, host string, port int, by string) error {
	return db.changeDefaultServerExceptions(ctx, models.MailSecurityExceptionPlaintextTransport, ServerExceptionEntry(protocol, host, port), true, by)
}

// AddPrivateTargetException lets everyone in the Default policy reach a
// server on a private address.
func (db *DB) AddPrivateTargetException(ctx context.Context, protocol, host string, port int, by string) error {
	return db.changeDefaultServerExceptions(ctx, models.MailSecurityExceptionPrivateTarget, ServerExceptionEntry(protocol, host, port), true, by)
}

// RemoveServerException takes entry off the Default policy's exceptions of
// kind. One that isn't there changes nothing.
func (db *DB) RemoveServerException(ctx context.Context, kind, entry, by string) error {
	return db.changeDefaultServerExceptions(ctx, kind, entry, false, by)
}

// changeDefaultServerExceptions adds entry to the Default policy's
// exceptions of kind, or takes it off, as internal/policy saves a value:
// sorted, without repeats, with the policy's version and revision moved on.
// It's how personal mode, which has no administrators, changes them; the
// console changes them through the policies.
func (db *DB) changeDefaultServerExceptions(ctx context.Context, kind, entry string, add bool, by string) error {
	key, ok := ServerExceptionKey(kind)
	if !ok {
		return fmt.Errorf("unknown kind of server exception %q", kind)
	}
	entry, err := NormalizeServerException(kind, entry)
	if err != nil {
		return err
	}
	return db.inChangeTx(ctx, func(tx *sql.Tx) (bool, error) {
		entries, err := defaultPolicyListTx(ctx, tx, key)
		if err != nil {
			return false, err
		}
		at := slices.Index(entries, entry)
		switch {
		case add && at < 0:
			entries = append(entries, entry)
		case !add && at >= 0:
			entries = slices.Delete(entries, at, at+1)
		default:
			return false, nil
		}
		return true, saveDefaultPolicyList(ctx, tx, key, entries, strings.TrimSpace(by), time.Now().UTC())
	})
}

// defaultPolicyListTx is the Default policy's list for key, empty when it
// sets none.
func defaultPolicyListTx(ctx context.Context, tx *sql.Tx, key string) ([]string, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT value_json FROM policy_values WHERE policy_id = ? AND setting_key = ?`, defaultPolicyID, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	var entries []string
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	return entries, nil
}

// saveDefaultPolicyList stores the Default policy's list for key, making
// the policy's row when there's none yet, and an empty list as no value.
func saveDefaultPolicyList(ctx context.Context, tx *sql.Tx, key string, entries []string, by string, now time.Time) error {
	if err := ensureDefaultPolicyTx(ctx, tx, by, now); err != nil {
		return err
	}
	entries = slices.Clone(entries)
	slices.Sort(entries)
	entries = slices.Compact(entries)
	if len(entries) == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM policy_values WHERE policy_id = ? AND setting_key = ?`, defaultPolicyID, key); err != nil {
			return fmt.Errorf("clear %s: %w", key, err)
		}
	} else if err := setMovedPolicyValue(ctx, tx, defaultPolicyID, key, entries, now); err != nil {
		return err
	} else if _, err := tx.ExecContext(ctx, `UPDATE policy_values SET updated_by = ? WHERE policy_id = ? AND setting_key = ?`, by, defaultPolicyID, key); err != nil {
		return err
	}
	return bumpPolicyRevision(ctx, tx)
}

// ensureDefaultPolicyTx makes the Default policy's row when there's none,
// or moves its version on.
func ensureDefaultPolicyTx(ctx context.Context, tx *sql.Tx, by string, now time.Time) error {
	result, err := tx.ExecContext(ctx, `UPDATE policies SET updated_at = ?, updated_by = ?, version = version + 1 WHERE id = ?`, now, by, defaultPolicyID)
	if err != nil {
		return fmt.Errorf("update the Default policy: %w", err)
	}
	if updated, err := result.RowsAffected(); err != nil || updated > 0 {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO policies (id, name, name_normalized, is_default, priority, created_at, created_by, updated_at, updated_by, version)
		VALUES (?, ?, ?, 1, NULL, ?, ?, ?, ?, 1)`,
		defaultPolicyID, defaultPolicyName, defaultPolicyNameNormalized, now, by, now, by); err != nil {
		return fmt.Errorf("save the Default policy: %w", err)
	}
	return nil
}

// bumpPolicyRevision tells the policies' caches that a policy changed.
func bumpPolicyRevision(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO admin_revisions (name, revision) VALUES ('policy', 1)
		ON CONFLICT (name) DO UPDATE SET revision = revision + 1`); err != nil {
		return fmt.Errorf("bump the policy revision: %w", err)
	}
	return nil
}

// TransportAccounts lists every account's servers, for matching them with
// server exceptions (MailSecurityExceptionUsedBy).
func (db *DB) TransportAccounts(ctx context.Context) ([]DiagnosticTransportAccount, error) {
	return db.listTransportAccounts(ctx, "")
}

// MailSecurityExceptionUsedBy reports whether an account connects through an
// exception's endpoint. A private target is used by every account on that
// server whatever its connection security; a plaintext exception only by
// unencrypted ones. HTTP and HTTPS exceptions match JMAP accounts by their
// session URL's scheme, host and port.
func MailSecurityExceptionUsedBy(item models.MailSecurityException, account DiagnosticTransportAccount) bool {
	if item.Kind != models.MailSecurityExceptionPlaintextTransport && item.Kind != models.MailSecurityExceptionPrivateTarget {
		return false
	}
	private := item.Kind == models.MailSecurityExceptionPrivateTarget
	switch item.Protocol {
	case "imap":
		return account.IMAPHost == item.Host && account.IMAPPort == item.Port && (private || account.IMAPTLSMode == "plaintext")
	case "smtp":
		return account.SMTPHost == item.Host && account.SMTPPort == item.Port && (private || account.SMTPTLSMode == "plaintext")
	case "http", "https":
		// The JMAP server, and the CardDAV and CalDAV servers, go over HTTP.
		for _, address := range []string{account.JMAPSessionURL, account.CardDAVURL, account.CalDAVURL} {
			if address == "" {
				continue
			}
			endpoint, err := jmap.ParseEndpoint(address)
			if err == nil && endpoint.Scheme == item.Protocol && endpoint.Host == item.Host && endpoint.Port == item.Port {
				return true
			}
		}
	}
	return false
}
