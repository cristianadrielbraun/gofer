package config

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A proxy's password is bound to the proxy, the way an account's passwords
// are bound to the account, so it doesn't decrypt in another proxy's row.
const passwordKindProxy = "proxy"

// ErrOwnOutboundProxiesOff means the administrator doesn't let people save
// proxies for their own accounts.
var ErrOwnOutboundProxiesOff = errors.New("your Gofer administrator doesn't let people add their own proxies")

// OutboundProxyInput is a proxy as someone entered it.
type OutboundProxyInput struct {
	// ID is empty for a new proxy.
	ID       string
	Name     string
	Type     string
	Host     string
	Port     int
	Username string
	// Password nil keeps the saved password of an existing proxy; any other
	// value replaces it, and "" removes it.
	Password *string
	// MakeDefault, when set, makes an administrator's proxy the Default
	// policy's default proxy, or stops it being that. It's how personal
	// mode, which has no Policies page, chooses the default; nil leaves it.
	MakeDefault *bool
	// OwnerUserID is the person saving a proxy for their own accounts, or ""
	// for an administrator's proxy. A person's proxy can't be the default
	// and must have a public address.
	OwnerUserID string
}

// SaveOutboundProxy validates and saves a proxy, and returns its id. Only
// "http" and "socks5" proxies are accepted. A new administrator's proxy is
// offered to everyone: it joins the Default policy's proxies.
func (s *AccountStore) SaveOutboundProxy(ctx context.Context, input OutboundProxyInput, createdBy string) (string, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return "", errors.New("proxy name is required")
	}
	if len(name) > 100 {
		return "", errors.New("proxy name can be at most 100 characters")
	}
	owner := strings.TrimSpace(input.OwnerUserID)
	if owner != "" {
		allowed, err := s.PeopleMayAddOutboundProxiesFor(ctx, owner)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", ErrOwnOutboundProxiesOff
		}
	}
	id := strings.TrimSpace(input.ID)
	existing := storage.OutboundProxy{}
	if id != "" {
		var err error
		if existing, err = s.policyDB.GetOutboundProxy(ctx, id); err != nil {
			return "", err
		}
		if existing.OwnerUserID != owner {
			return "", storage.ErrOutboundProxyNotFound
		}
	} else {
		id = storage.NewOutboundProxyID()
	}

	password := ""
	keepPassword := input.Password == nil && len(existing.EncryptedPassword) > 0
	if input.Password != nil {
		password = *input.Password
	} else if keepPassword {
		var err error
		if password, err = s.decryptPassword("", id, passwordKindProxy, existing.EncryptedPassword); err != nil {
			return "", fmt.Errorf("read saved proxy password: %w", err)
		}
	}
	username := strings.TrimSpace(input.Username)
	if username == "" {
		// A password alone is never sent, so none is kept.
		password = ""
	}
	proxy := netguard.Proxy{Type: strings.ToLower(strings.TrimSpace(input.Type)), Host: strings.TrimSpace(input.Host), Port: input.Port,
		Username: username, Password: password}
	if err := proxy.Validate(); err != nil {
		return "", err
	}
	if owner != "" {
		// Checked again on every connection; this tells the person now.
		approved, err := policy.PrivateTargetAllowed(ctx, s.policyDB, owner, "proxy", proxy.Host, proxy.Port)
		if err != nil {
			return "", fmt.Errorf("check proxy private target exception: %w", err)
		}
		if !approved {
			private, err := netguard.IsPrivateHost(ctx, proxy.Host)
			if err != nil {
				return "", fmt.Errorf("look up proxy host %s: %w", proxy.Host, err)
			}
			if private {
				return "", fmt.Errorf("proxy %s:%d is on a private network; a proxy for your own accounts needs a public address, or an administrator's Proxy private target exception for that host and port", proxy.Host, proxy.Port)
			}
		}
	}

	row := storage.OutboundProxy{ID: id, Name: name, Type: proxy.Type, Host: proxy.Host, Port: proxy.Port,
		Username: proxy.Username, OwnerUserID: owner}
	if password != "" {
		encrypted, err := s.encryptPassword("", id, passwordKindProxy, password)
		if err != nil {
			return "", err
		}
		row.EncryptedPassword = encrypted
	}
	if err := s.policyDB.SaveOutboundProxy(ctx, row, createdBy); err != nil {
		return "", err
	}
	if input.MakeDefault != nil && owner == "" {
		current, err := s.DefaultOutboundProxyID(ctx, "")
		if err != nil {
			return "", err
		}
		switch {
		case *input.MakeDefault && current != id:
			err = s.policyDB.SetDefaultOutboundProxy(ctx, id, createdBy)
		case !*input.MakeDefault && current == id:
			err = s.policyDB.SetDefaultOutboundProxy(ctx, "", createdBy)
		}
		if err != nil {
			return "", fmt.Errorf("choose the default proxy: %w", err)
		}
	}
	return id, nil
}

// ListOutboundProxies returns the administrator's proxies. Their passwords
// stay encrypted.
func (s *AccountStore) ListOutboundProxies(ctx context.Context) ([]storage.OutboundProxy, error) {
	return s.policyDB.ListOutboundProxies(ctx)
}

// ListOwnOutboundProxies returns the proxies a person saved for their own
// accounts.
func (s *AccountStore) ListOwnOutboundProxies(ctx context.Context, userID string) ([]storage.OutboundProxy, error) {
	return s.policyDB.ListOwnOutboundProxies(ctx, userID)
}

// OutboundProxiesForUser returns the proxies a person's accounts may use:
// the administrator's their policies offer them, and their own only while
// their policies let them.
func (s *AccountStore) OutboundProxiesForUser(ctx context.Context, userID string) ([]storage.OutboundProxy, error) {
	offered, err := policy.ProxiesForUser(ctx, s.policyDB, userID)
	if err != nil {
		return nil, err
	}
	admins, err := s.policyDB.ListOutboundProxies(ctx)
	if err != nil {
		return nil, err
	}
	var proxies []storage.OutboundProxy
	for _, p := range admins {
		if offered.Offers(p.ID) {
			proxies = append(proxies, p)
		}
	}
	if strings.TrimSpace(userID) == "" {
		return proxies, nil
	}
	own, err := s.PeopleMayAddOutboundProxiesFor(ctx, userID)
	if err != nil || !own {
		return proxies, err
	}
	theirs, err := s.policyDB.ListOwnOutboundProxies(ctx, userID)
	if err != nil {
		return nil, err
	}
	proxies = append(proxies, theirs...)
	slices.SortStableFunc(proxies, func(a, b storage.OutboundProxy) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return proxies, nil
}

// PeopleMayAddOutboundProxies reports whether the Default policy lets
// people save proxies for their own accounts: the switch on the Mail
// security page.
func (s *AccountStore) PeopleMayAddOutboundProxies(ctx context.Context) (bool, error) {
	return s.policyDB.PeopleMayAddOutboundProxies(ctx)
}

// PeopleMayAddOutboundProxiesFor reports whether the person may save
// proxies for their own accounts and connect through them: their policies
// say, or the Default policy's switch. Nobody in particular may not.
func (s *AccountStore) PeopleMayAddOutboundProxiesFor(ctx context.Context, userID string) (bool, error) {
	if strings.TrimSpace(userID) == "" {
		return false, nil
	}
	return policy.OwnProxiesAllowed(ctx, s.policyDB.Read(), userID)
}

// outboundProxyAvailable reports whether the person's accounts may use p:
// one of the administrator's that their policies offer them, or their own
// while their policies let them. An empty owner is work for nobody in
// particular, which may use any of the administrator's proxies.
func outboundProxyAvailable(ctx context.Context, db *storage.DB, p storage.OutboundProxy, owner string) (bool, error) {
	if p.OwnerUserID != "" {
		if p.OwnerUserID != owner || strings.TrimSpace(owner) == "" {
			return false, nil
		}
		return policy.OwnProxiesAllowed(ctx, db.Read(), owner)
	}
	if strings.TrimSpace(owner) == "" {
		return true, nil
	}
	offered, err := policy.ProxiesForUser(ctx, db, owner)
	return err == nil && offered.Offers(p.ID), err
}

// DefaultOutboundProxyID is the id of the proxy owner's accounts on Default
// connect through, from their policies, or "" when they connect directly.
// An empty owner is work for nobody in particular: the Default policy's.
func (s *AccountStore) DefaultOutboundProxyID(ctx context.Context, owner string) (string, error) {
	offered, err := policy.ProxiesForUser(ctx, s.policyDB, owner)
	if err != nil {
		return "", err
	}
	return offered.Default, nil
}

// defaultOutboundProxy is the saved proxy owner's accounts on Default
// connect through, and false when they connect directly. A default proxy
// that was deleted is none.
func (s *AccountStore) defaultOutboundProxy(ctx context.Context, owner string) (storage.OutboundProxy, bool, error) {
	id, err := s.DefaultOutboundProxyID(ctx, owner)
	if err != nil || id == "" {
		return storage.OutboundProxy{}, false, err
	}
	saved, err := s.policyDB.GetOutboundProxy(ctx, id)
	if errors.Is(err, storage.ErrOutboundProxyNotFound) {
		return storage.OutboundProxy{}, false, nil
	}
	if err != nil {
		return storage.OutboundProxy{}, false, err
	}
	return saved, true, nil
}

// DeleteOutboundProxy removes a proxy of ownerUserID's, or of the
// administrator's when it is "". Accounts that chose it connect as on the
// default afterwards.
func (s *AccountStore) DeleteOutboundProxy(ctx context.Context, ownerUserID, id string) error {
	return s.policyDB.DeleteOutboundProxy(ctx, ownerUserID, id)
}

// AccountProxy returns the proxy the account connects through, or nil for a
// direct connection.
func (s *AccountStore) AccountProxy(ctx context.Context, accountID string) (*netguard.Proxy, error) {
	owner, chain, err := s.db.GetAccountProxyChain(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("read account proxy: %w", err)
	}
	return s.ResolveProxyChain(ctx, owner, chain...)
}

// ResolveProxyChoice returns the proxy a choice of owner's means: none for
// storage.AccountProxyDirect, the saved proxy for its id, and otherwise
// their policies' default proxy, or none when there is no default. A proxy
// that was deleted, or that owner may no longer use, falls back to the
// default. An empty owner is work for nobody in particular, which may use
// any of the administrator's proxies and has the Default policy's default.
//
// A proxy that can't be read is an error, never a direct connection: an
// account set to use a proxy must not quietly connect without it.
func (s *AccountStore) ResolveProxyChoice(ctx context.Context, owner, choice string) (*netguard.Proxy, error) {
	return s.ResolveProxyChain(ctx, owner, choice)
}

// ResolveProxyChain resolves an account or group's chain of proxy choices from
// most specific to outermost group: "" inherits the next choice in the chain,
// "direct" stops inheritance and connects directly, and a deleted or
// unavailable proxy falls back up the chain before reaching the default proxy.
func (s *AccountStore) ResolveProxyChain(ctx context.Context, owner string, choices ...string) (*netguard.Proxy, error) {
	match, err := matchProxyChoice(ctx, s.policyDB, owner, choices)
	if err != nil || match.direct {
		return nil, err
	}
	if match.found {
		return s.openOutboundProxy(ctx, match.saved)
	}
	saved, ok, err := s.defaultOutboundProxy(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("read default proxy: %w", err)
	}
	if !ok {
		return nil, nil
	}
	return s.openOutboundProxy(ctx, saved)
}

// ResolveProxyChainName returns the name of the saved proxy that choices
// resolve to for owner, or "" when they resolve to a direct connection.
func (s *AccountStore) ResolveProxyChainName(ctx context.Context, owner string, choices ...string) (string, error) {
	match, err := matchProxyChoice(ctx, s.policyDB, owner, choices)
	if err != nil || match.direct {
		return "", err
	}
	if match.found {
		return match.saved.Name, nil
	}
	return s.DefaultOutboundProxyName(ctx, owner)
}

// ResolveProxyChainChoice returns the choice owner connects with:
// storage.AccountProxyDirect, the id of an available proxy, or
// storage.AccountProxyDefault when the chain falls through to the
// owner's policy default. Diagnostics need only the central database,
// not an account store that can open the proxy's password.
func ResolveProxyChainChoice(ctx context.Context, db *storage.DB, owner string, choices []string) (string, error) {
	match, err := matchProxyChoice(ctx, db, owner, choices)
	if err != nil {
		return "", err
	}
	switch {
	case match.direct:
		return storage.AccountProxyDirect, nil
	case match.found:
		return match.saved.ID, nil
	default:
		return storage.AccountProxyDefault, nil
	}
}

// proxyChoiceMatch is a chain's decision before the owner's policy default.
type proxyChoiceMatch struct {
	direct bool
	found  bool
	saved  storage.OutboundProxy
}

// matchProxyChoice walks choices from most specific to outermost. An empty
// choice inherits the next one, "direct" stops, and a missing or unavailable
// proxy is skipped.
func matchProxyChoice(ctx context.Context, db *storage.DB, owner string, choices []string) (proxyChoiceMatch, error) {
	for _, raw := range choices {
		choice := strings.TrimSpace(raw)
		switch choice {
		case storage.AccountProxyDefault:
			continue
		case storage.AccountProxyDirect:
			return proxyChoiceMatch{direct: true}, nil
		}
		saved, err := db.GetOutboundProxy(ctx, choice)
		if errors.Is(err, storage.ErrOutboundProxyNotFound) {
			continue
		}
		if err != nil {
			return proxyChoiceMatch{}, fmt.Errorf("read proxy: %w", err)
		}
		available, err := outboundProxyAvailable(ctx, db, saved, owner)
		if err != nil {
			return proxyChoiceMatch{}, fmt.Errorf("check proxy: %w", err)
		}
		if available {
			return proxyChoiceMatch{found: true, saved: saved}, nil
		}
	}
	return proxyChoiceMatch{}, nil
}

// openOutboundProxy reads a saved proxy to connect through. A person's own
// proxy may only be reached on a private address that an administrator
// approved with a Proxy private target exception.
func (s *AccountStore) openOutboundProxy(ctx context.Context, saved storage.OutboundProxy) (*netguard.Proxy, error) {
	proxy := &netguard.Proxy{Type: saved.Type, Host: saved.Host, Port: saved.Port, Username: saved.Username}
	if saved.OwnerUserID != "" {
		approved, err := policy.PrivateTargetAllowed(ctx, s.policyDB, saved.OwnerUserID, "proxy", saved.Host, saved.Port)
		if err != nil {
			return nil, fmt.Errorf("proxy %q: check private target exception: %w", saved.Name, err)
		}
		proxy.PublicOnly = !approved
	}
	if len(saved.EncryptedPassword) > 0 {
		password, err := s.decryptPassword("", saved.ID, passwordKindProxy, saved.EncryptedPassword)
		if err != nil {
			return nil, fmt.Errorf("proxy %q: read password: %w", saved.Name, err)
		}
		proxy.Password = password
	}
	if err := proxy.Validate(); err != nil {
		return nil, fmt.Errorf("proxy %q: %w", saved.Name, err)
	}
	return proxy, nil
}

// SetAccountProxy records the proxy choice of the owner's account:
// storage.AccountProxyDefault, storage.AccountProxyDirect, or the id of a
// proxy the owner may use.
func (s *AccountStore) SetAccountProxy(ctx context.Context, userID, accountID, choice string) error {
	choice = strings.TrimSpace(choice)
	if err := s.CheckProxyChoice(ctx, userID, choice); err != nil {
		return err
	}
	return s.db.SetAccountProxyChoice(ctx, userID, accountID, choice)
}

// CheckProxyChoice refuses a proxy choice the owner may not make: the id of a
// proxy that doesn't exist or isn't available to them.
func (s *AccountStore) CheckProxyChoice(ctx context.Context, owner, choice string) error {
	choice = strings.TrimSpace(choice)
	if choice == storage.AccountProxyDefault || choice == storage.AccountProxyDirect {
		return nil
	}
	saved, err := s.policyDB.GetOutboundProxy(ctx, choice)
	if err != nil {
		return err
	}
	available, err := outboundProxyAvailable(ctx, s.policyDB, saved, owner)
	if err != nil {
		return err
	}
	if !available {
		return storage.ErrOutboundProxyNotFound
	}
	return nil
}

// ProxyChoice returns the proxy a choice of owner's means, refusing one they
// may not make, for work done before their account exists.
func (s *AccountStore) ProxyChoice(ctx context.Context, owner, choice string) (*netguard.Proxy, error) {
	return s.ProxyChoiceWithGroup(ctx, owner, choice)
}

// ProxyChoiceWithGroup is ProxyChoice when the account being added sits inside
// a group whose proxy chain Choice "" inherits from.
func (s *AccountStore) ProxyChoiceWithGroup(ctx context.Context, owner, choice string, groupChain ...string) (*netguard.Proxy, error) {
	choice = strings.TrimSpace(choice)
	if err := s.CheckProxyChoice(ctx, owner, choice); err != nil {
		return nil, err
	}
	chain := append([]string{choice}, groupChain...)
	return s.ResolveProxyChain(ctx, owner, chain...)
}

// AccountProxyForUser is AccountProxy for an account in its owner's own
// database.
func (s *UserAccountStore) AccountProxyForUser(ctx context.Context, owner, accountID string) (*netguard.Proxy, error) {
	var proxy *netguard.Proxy
	err := s.WithAccountForUser(ctx, owner, accountID, func(local *AccountStore, _ *storage.DB) error {
		var err error
		proxy, err = local.AccountProxy(ctx, accountID)
		return err
	})
	return proxy, err
}

// ResolveProxyChoice is AccountStore.ResolveProxyChoice with the central
// saved proxies, for an account that doesn't exist yet.
func (s *UserAccountStore) ResolveProxyChoice(ctx context.Context, owner, choice string) (*netguard.Proxy, error) {
	return s.base.ResolveProxyChoice(ctx, owner, choice)
}

// DefaultOutboundProxyName is the name of the default proxy as it applies to
// owner, or "" when their accounts on the default connect directly.
func (s *AccountStore) DefaultOutboundProxyName(ctx context.Context, owner string) (string, error) {
	saved, ok, err := s.defaultOutboundProxy(ctx, owner)
	if err != nil || !ok {
		return "", err
	}
	return saved.Name, nil
}

// Proxies is the account store of the central saved proxies, for work on
// them that belongs to no one account.
func (s *UserAccountStore) Proxies() *AccountStore {
	return s.base
}
