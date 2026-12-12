package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// ErrProxyUnknown is a proxy that isn't one of the administrator's.
var ErrProxyUnknown = errors.New("no proxy of the administrator's has that id")

// ProxyListDefault makes Value, one of the proxies the policy offers, its
// default proxy, or with Value "" leaves accounts on Default connecting
// directly.
const ProxyListDefault MailListOp = "default"

// ProxyListChange changes the proxies a policy offers, and its default
// proxy, which go together: Op adds a proxy, takes one off (its default too
// when it's that one), makes one the default, or on a named policy sets
// both, offering none, or leaves both to the policies after it.
type ProxyListChange struct {
	ActorUserID    string
	ActorSessionID string
	// PolicyID is the policy; the Default one when empty.
	PolicyID string
	Value    string
	Op       MailListOp
	// Impact answers for what the change takes from people.
	Impact PolicyImpactChoice
}

// ChangeProxyList makes a change to a policy's proxies. A change that
// changes nothing, such as adding a proxy it offers, isn't made. On the
// Default policy, offering none and having no default proxy is setting
// neither.
func (m *Manager) ChangeProxyList(ctx context.Context, change ProxyListChange) error {
	policyID := strings.TrimSpace(change.PolicyID)
	if policyID == "" {
		policyID = policy.DefaultID
	}
	value := strings.TrimSpace(change.Value)
	switch change.Op {
	case MailListAdd, MailListRemove, ProxyListDefault, MailListSet, MailListClear:
	default:
		return fmt.Errorf("unknown change %q to the proxies", change.Op)
	}
	return m.changePolicies(ctx, change.ActorUserID, change.ActorSessionID, func(tx *sql.Tx, actorUserID, actorSessionID string, now time.Time) error {
		current, err := policy.Get(ctx, tx, policyID)
		if err != nil {
			return err
		}
		values, err := policy.Values(ctx, tx, policyID)
		if err != nil {
			return err
		}
		offered, defaultID, set := []string{}, "", false
		for _, stored := range values {
			switch stored.Key {
			case policy.MailProxies.Key:
				set = true
				if decoded, err := policy.MailProxies.Decode(stored.JSON); err == nil {
					offered = slices.Clone(decoded.([]string))
				}
			case policy.MailDefaultProxy.Key:
				if decoded, err := policy.MailDefaultProxy.Decode(stored.JSON); err == nil {
					defaultID = decoded.(string)
				}
			}
		}
		if (change.Op == MailListAdd || (change.Op == ProxyListDefault && value != "")) && !slices.Contains(offered, value) {
			// Only a proxy of the administrator's, not one someone saved
			// for themselves.
			var known int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbound_proxies WHERE id = ? AND owner_user_id IS NULL`, value).Scan(&known); err != nil {
				return err
			}
			if known == 0 {
				return ErrProxyUnknown
			}
		}
		next, nextDefault, nextSet := slices.Clone(offered), defaultID, set
		switch change.Op {
		case MailListAdd:
			if !slices.Contains(next, value) {
				next = append(next, value)
			}
			nextSet = true
		case MailListRemove:
			next = slices.DeleteFunc(next, func(id string) bool { return id == value })
			if nextDefault == value {
				nextDefault = ""
			}
		case ProxyListDefault:
			// The default is always one it offers.
			if value != "" && !slices.Contains(next, value) {
				next = append(next, value)
			}
			nextDefault, nextSet = value, true
		case MailListSet:
			if current.Default {
				return nil
			}
			nextSet = true
		case MailListClear:
			next, nextDefault, nextSet = nil, "", false
		}
		slices.Sort(next)
		if nextSet == set && slices.Equal(next, offered) && nextDefault == defaultID {
			return nil
		}
		changes := []policy.ValueChange{{Key: policy.MailProxies.Key}, {Key: policy.MailDefaultProxy.Key}}
		// The Default policy's "none" is no value; a named policy's is a
		// value, so the policies after it don't decide.
		if nextSet && !(current.Default && len(next) == 0 && nextDefault == "") {
			if changes[0].JSON, err = policy.MailProxies.Encode(next); err != nil {
				return err
			}
			if !(current.Default && nextDefault == "") {
				if changes[1].JSON, err = json.Marshal(nextDefault); err != nil {
					return err
				}
			}
		}
		return guardPolicyImpact(ctx, tx, change.Impact, func() error {
			_, err := m.setPolicyValuesTx(ctx, tx, actorUserID, actorSessionID, now, policyID, current.Version, changes)
			return err
		})
	})
}
