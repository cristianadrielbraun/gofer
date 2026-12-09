package policy

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Server exceptions let people's accounts reach servers Gofer otherwise
// refuses. Each list replaces the Default policy's for the people a policy
// applies to, as every list does: it doesn't add to it. An empty list
// allows nothing beyond the usual rules.
const maxServerExceptions = 1000

// MailDiscoveryOverHTTP are the domains whose account settings may be found
// over plain HTTP when someone adds an account.
var MailDiscoveryOverHTTP = StringList(Spec{
	Key: storage.ServerExceptionsDiscoveryKey, Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.discovery_over_http", Help: "admin.policy.setting.discovery_over_http.help",
}, func(entry string) (string, error) {
	return storage.NormalizeServerException(models.MailSecurityExceptionHTTPDiscovery, entry)
}, maxServerExceptions)

// MailUnencryptedServers are the HTTP, IMAP and SMTP servers accounts may
// reach without encryption, each "protocol://host:port".
var MailUnencryptedServers = StringList(Spec{
	Key: storage.ServerExceptionsUnencryptedKey, Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.unencrypted_servers", Help: "admin.policy.setting.unencrypted_servers.help",
}, func(entry string) (string, error) {
	return storage.NormalizeServerException(models.MailSecurityExceptionPlaintextTransport, entry)
}, maxServerExceptions)

// MailPrivateServers are the HTTP, HTTPS, IMAP and SMTP servers, and the
// proxies people add for themselves, that may be on a private address,
// each "protocol://host:port".
var MailPrivateServers = StringList(Spec{
	Key: storage.ServerExceptionsPrivateKey, Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.private_servers", Help: "admin.policy.setting.private_servers.help",
}, func(entry string) (string, error) {
	return storage.NormalizeServerException(models.MailSecurityExceptionPrivateTarget, entry)
}, maxServerExceptions)

// ServerExceptionSetting is the setting holding the exceptions of kind, a
// models.MailSecurityException kind, and whether there is one.
func ServerExceptionSetting(kind string) (*Setting, bool) {
	switch kind {
	case models.MailSecurityExceptionHTTPDiscovery:
		return MailDiscoveryOverHTTP, true
	case models.MailSecurityExceptionPlaintextTransport:
		return MailUnencryptedServers, true
	case models.MailSecurityExceptionPrivateTarget:
		return MailPrivateServers, true
	}
	return nil, false
}

// ServerExceptions are the exceptions as they apply to one person.
type ServerExceptions struct {
	discovery, unencrypted, private []string
}

// ServerExceptionsOf is the exceptions effective sets.
func ServerExceptionsOf(effective *Effective) ServerExceptions {
	return ServerExceptions{
		discovery:   effective.Strings(MailDiscoveryOverHTTP),
		unencrypted: effective.Strings(MailUnencryptedServers),
		private:     effective.Strings(MailPrivateServers),
	}
}

// ServerExceptionsForUser returns the exceptions as they apply to the
// person with userID, from the policies in db, the central database. With
// no userID, for work that belongs to nobody such as avatar lookups, it's
// the Default policy's.
func ServerExceptionsForUser(ctx context.Context, db *storage.DB, userID string) (ServerExceptions, error) {
	cache := mailCache(db)
	var effective *Effective
	var err error
	if userID = strings.TrimSpace(userID); userID == "" {
		effective, err = cache.ForInstance(ctx)
	} else {
		effective, err = cache.ForUser(ctx, userID)
	}
	if err != nil {
		return ServerExceptions{}, fmt.Errorf("work out the server exceptions: %w", err)
	}
	return ServerExceptionsOf(effective), nil
}

// HTTPDiscovery reports whether the account settings of domain may be found
// over plain HTTP.
func (exceptions ServerExceptions) HTTPDiscovery(domain string) bool {
	normalized, err := storage.NormalizeServerException(models.MailSecurityExceptionHTTPDiscovery, domain)
	return err == nil && slices.Contains(exceptions.discovery, normalized)
}

// PlaintextTransport reports whether a server may be reached without
// encryption.
func (exceptions ServerExceptions) PlaintextTransport(protocol, host string, port int) bool {
	return slices.Contains(exceptions.unencrypted, storage.ServerExceptionEntry(protocol, host, port))
}

// PrivateTarget reports whether a server may be on a private address.
func (exceptions ServerExceptions) PrivateTarget(protocol, host string, port int) bool {
	return slices.Contains(exceptions.private, storage.ServerExceptionEntry(protocol, host, port))
}

// PlaintextTransportAllowed reports whether the person with userID may reach
// a server without encryption, from the policies in db.
func PlaintextTransportAllowed(ctx context.Context, db *storage.DB, userID, protocol, host string, port int) (bool, error) {
	exceptions, err := ServerExceptionsForUser(ctx, db, userID)
	return err == nil && exceptions.PlaintextTransport(protocol, host, port), err
}

// PrivateTargetAllowed reports whether the person with userID may reach a
// server on a private address, from the policies in db.
func PrivateTargetAllowed(ctx context.Context, db *storage.DB, userID, protocol, host string, port int) (bool, error) {
	exceptions, err := ServerExceptionsForUser(ctx, db, userID)
	return err == nil && exceptions.PrivateTarget(protocol, host, port), err
}

// HTTPDiscoveryAllowed reports whether the person with userID may find the
// account settings of domain over plain HTTP, from the policies in db.
func HTTPDiscoveryAllowed(ctx context.Context, db *storage.DB, userID, domain string) (bool, error) {
	exceptions, err := ServerExceptionsForUser(ctx, db, userID)
	return err == nil && exceptions.HTTPDiscovery(domain), err
}

// ServerExceptionEntries are every exception any policy sets, by kind, each
// once, sorted: what the Security overview and personal mode's Exceptions
// list show.
func ServerExceptionEntries(ctx context.Context, q Querier) (map[string][]string, error) {
	entries := map[string][]string{}
	for _, kind := range []string{models.MailSecurityExceptionHTTPDiscovery, models.MailSecurityExceptionPlaintextTransport, models.MailSecurityExceptionPrivateTarget} {
		setting, _ := ServerExceptionSetting(kind)
		rows, err := q.QueryContext(ctx, `SELECT value_json FROM policy_values WHERE setting_key = ?`, setting.Key)
		if err != nil {
			return nil, fmt.Errorf("read the server exceptions: %w", err)
		}
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				rows.Close()
				return nil, fmt.Errorf("read the server exceptions: %w", err)
			}
			if decoded, err := setting.Decode([]byte(raw)); err == nil {
				entries[kind] = append(entries[kind], decoded.([]string)...)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("read the server exceptions: %w", err)
		}
		slices.Sort(entries[kind])
		entries[kind] = slices.Compact(entries[kind])
	}
	return entries, nil
}
