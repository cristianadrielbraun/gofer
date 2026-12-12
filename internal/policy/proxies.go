package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Which of the administrator's proxies people may choose for their
// accounts, and the one accounts left on Default connect through. A policy
// sets both together: its default proxy is one it offers, or none. Work
// that belongs to nobody, such as avatar lookups, uses the Default
// policy's default proxy.
const maxProxies = 1000

var errProxyID = errors.New("not a proxy")

// cleanProxyID checks a proxy's id as policies store it; whether a proxy
// has it is checked when the policy is changed.
func cleanProxyID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == storage.AccountProxyDirect || len(id) > 100 {
		return "", errProxyID
	}
	return id, nil
}

// MailProxies are the ids of the administrator's proxies people may choose
// for their accounts. None by default.
var MailProxies = StringList(Spec{
	Key: storage.ProxiesKey, Category: CategorySecurity, Kind: KindSecurity,
	Label: "admin.policy.setting.proxies", Help: "admin.policy.setting.proxies.help",
}, cleanProxyID, maxProxies)

// MailDefaultProxy is the id of the proxy accounts left on Default connect
// through, one of the policy's MailProxies, or "" to connect directly. It's
// changed with MailProxies.
var MailDefaultProxy = Text(Spec{
	Key: storage.DefaultProxyKey, Category: CategorySecurity, Kind: KindSecurity, Companion: true,
	Label: "admin.policy.setting.default_proxy", Help: "admin.policy.setting.default_proxy.help",
}, func(id string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", nil
	}
	return cleanProxyID(id)
})

// Proxies are the administrator's proxies as they apply to one person.
type Proxies struct {
	// Offered are the ids of the proxies they may choose, and Default the
	// one their accounts on Default use, "" for none.
	Offered []string
	Default string
}

// Offers reports whether the person may use the proxy with id.
func (proxies Proxies) Offers(id string) bool {
	return slices.Contains(proxies.Offered, id)
}

// ProxiesOf is the proxies effective sets. A default proxy the same
// person isn't offered, which a policy can't set but an older value might
// say, is none.
func ProxiesOf(effective *Effective) Proxies {
	proxies := Proxies{Offered: effective.Strings(MailProxies), Default: effective.String(MailDefaultProxy)}
	if !proxies.Offers(proxies.Default) {
		proxies.Default = ""
	}
	return proxies
}

// ProxiesForUser returns the proxies as they apply to the person with
// userID, from the policies in db, the central database. With no userID,
// for work that belongs to nobody, it's the Default policy's.
func ProxiesForUser(ctx context.Context, db *storage.DB, userID string) (Proxies, error) {
	cache := mailCache(db)
	var effective *Effective
	var err error
	if userID = strings.TrimSpace(userID); userID == "" {
		effective, err = cache.ForInstance(ctx)
	} else {
		effective, err = cache.ForUser(ctx, userID)
	}
	if err != nil {
		return Proxies{}, fmt.Errorf("work out the proxies: %w", err)
	}
	return ProxiesOf(effective), nil
}
