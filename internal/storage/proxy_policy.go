package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Which of the administrator's proxies people may choose for their accounts,
// and which one accounts left on Default connect through, are policy
// settings (internal/policy): mail.proxies, a list of proxy ids, and
// mail.default_proxy, one of them or "" for none. A policy's default proxy
// is always one the same policy offers, so the two are set together.
const (
	ProxiesKey      = "mail.proxies"
	DefaultProxyKey = "mail.default_proxy"
)

// ProxyOffer is a policy that offers a proxy, as the proxies page lists
// them.
type ProxyOffer struct {
	PolicyID   string
	PolicyName string
	// DefaultPolicy is set for the Default policy, and Default when the
	// proxy is that policy's default proxy.
	DefaultPolicy bool
	Default       bool
}

// ProxyOffers lists, for each of the administrator's proxies, the policies
// that offer it: the Default policy first, then the others in their order.
func (db *DB) ProxyOffers(ctx context.Context) (map[string][]ProxyOffer, error) {
	rows, err := db.read.QueryContext(ctx, `
		SELECT p.id, p.name, p.is_default, v.value_json, COALESCE(d.value_json, '')
		FROM policy_values v
		JOIN policies p ON p.id = v.policy_id
		LEFT JOIN policy_values d ON d.policy_id = v.policy_id AND d.setting_key = ?
		WHERE v.setting_key = ?
		ORDER BY p.is_default DESC, p.priority`, DefaultProxyKey, ProxiesKey)
	if err != nil {
		return nil, fmt.Errorf("read the policies that offer proxies: %w", err)
	}
	defer rows.Close()
	offers := map[string][]ProxyOffer{}
	for rows.Next() {
		var offer ProxyOffer
		var isDefault int
		var listJSON, defaultJSON string
		if err := rows.Scan(&offer.PolicyID, &offer.PolicyName, &isDefault, &listJSON, &defaultJSON); err != nil {
			return nil, err
		}
		offer.DefaultPolicy = isDefault == 1
		var ids []string
		if err := json.Unmarshal([]byte(listJSON), &ids); err != nil {
			return nil, fmt.Errorf("read %s of the policy %s: %w", ProxiesKey, offer.PolicyID, err)
		}
		var defaultID string
		if defaultJSON != "" {
			_ = json.Unmarshal([]byte(defaultJSON), &defaultID)
		}
		for _, id := range ids {
			offered := offer
			offered.Default = id == defaultID
			offers[id] = append(offers[id], offered)
		}
	}
	return offers, rows.Err()
}

// SetDefaultOutboundProxy makes the administrator's proxy with id the
// Default policy's default proxy, offering it to everyone if it isn't yet,
// or with id "" leaves accounts on Default connecting directly. It's how
// personal mode, which has no administrators, chooses the default; the
// console chooses it on the Policies pages.
func (db *DB) SetDefaultOutboundProxy(ctx context.Context, id, by string) error {
	id = strings.TrimSpace(id)
	by = strings.TrimSpace(by)
	return db.inChangeTx(ctx, func(tx *sql.Tx) (bool, error) {
		current, err := defaultPolicyStringTx(ctx, tx, DefaultProxyKey)
		if err != nil || current == id {
			return false, err
		}
		now := time.Now().UTC()
		if id != "" {
			var admins int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM outbound_proxies WHERE id = ? AND owner_user_id IS NULL`, id).Scan(&admins); err != nil {
				return false, err
			}
			if admins == 0 {
				return false, ErrOutboundProxyNotFound
			}
			offered, err := defaultPolicyListTx(ctx, tx, ProxiesKey)
			if err != nil {
				return false, err
			}
			if !slices.Contains(offered, id) {
				if err := saveDefaultPolicyList(ctx, tx, ProxiesKey, append(offered, id), by, now); err != nil {
					return false, err
				}
			}
		}
		return true, saveDefaultPolicyString(ctx, tx, DefaultProxyKey, id, by, now)
	})
}

// offerProxyToEveryoneTx adds a new proxy of the administrator's to the
// Default policy's proxies, so it's for everyone, as a new one always was.
func offerProxyToEveryoneTx(ctx context.Context, tx *sql.Tx, id, by string, now time.Time) error {
	offered, err := defaultPolicyListTx(ctx, tx, ProxiesKey)
	if err != nil {
		return err
	}
	return saveDefaultPolicyList(ctx, tx, ProxiesKey, append(offered, id), by, now)
}

// withdrawProxyTx takes a deleted proxy out of every policy that offers it
// or makes it the default. A named policy keeps setting both, so its people
// don't get the Default policy's proxies instead: without it, its list may
// be empty and its default none.
func withdrawProxyTx(ctx context.Context, tx *sql.Tx, id string, now time.Time) error {
	type stored struct{ policyID, key, value string }
	rows, err := tx.QueryContext(ctx, `SELECT policy_id, setting_key, value_json FROM policy_values WHERE setting_key IN (?, ?)`, ProxiesKey, DefaultProxyKey)
	if err != nil {
		return fmt.Errorf("read the policies' proxies: %w", err)
	}
	var values []stored
	for rows.Next() {
		var value stored
		if err := rows.Scan(&value.policyID, &value.key, &value.value); err != nil {
			rows.Close()
			return err
		}
		values = append(values, value)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	changed := map[string]bool{}
	for _, value := range values {
		var next any
		switch value.key {
		case ProxiesKey:
			var ids []string
			if err := json.Unmarshal([]byte(value.value), &ids); err != nil {
				return fmt.Errorf("read %s of the policy %s: %w", ProxiesKey, value.policyID, err)
			}
			at := slices.Index(ids, id)
			if at < 0 {
				continue
			}
			next = slices.Delete(ids, at, at+1)
		case DefaultProxyKey:
			var current string
			if err := json.Unmarshal([]byte(value.value), &current); err != nil || current != id {
				continue
			}
			next = ""
		}
		raw, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if value.policyID == defaultPolicyID && (string(raw) == `[]` || string(raw) == `""`) {
			// The Default policy offering none and having no default is the
			// same as it setting nothing.
			_, err = tx.ExecContext(ctx, `DELETE FROM policy_values WHERE policy_id = ? AND setting_key = ?`, value.policyID, value.key)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE policy_values SET value_json = ?, updated_at = ? WHERE policy_id = ? AND setting_key = ?`,
				string(raw), now, value.policyID, value.key)
		}
		if err != nil {
			return fmt.Errorf("take the proxy out of the policy %s: %w", value.policyID, err)
		}
		changed[value.policyID] = true
	}
	if len(changed) == 0 {
		return nil
	}
	for policyID := range changed {
		if _, err := tx.ExecContext(ctx, `UPDATE policies SET updated_at = ?, version = version + 1 WHERE id = ?`, now, policyID); err != nil {
			return fmt.Errorf("update the policy %s: %w", policyID, err)
		}
	}
	return bumpPolicyRevision(ctx, tx)
}

// defaultPolicyStringTx is the Default policy's text value for key, "" when
// it sets none.
func defaultPolicyStringTx(ctx context.Context, tx *sql.Tx, key string) (string, error) {
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT value_json FROM policy_values WHERE policy_id = ? AND setting_key = ?`, defaultPolicyID, key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", key, err)
	}
	var value string
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return "", fmt.Errorf("read %s: %w", key, err)
	}
	return value, nil
}

// saveDefaultPolicyString stores the Default policy's text value for key,
// "" as no value, as saveDefaultPolicyList does a list.
func saveDefaultPolicyString(ctx context.Context, tx *sql.Tx, key, value, by string, now time.Time) error {
	if err := ensureDefaultPolicyTx(ctx, tx, by, now); err != nil {
		return err
	}
	if value == "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM policy_values WHERE policy_id = ? AND setting_key = ?`, defaultPolicyID, key); err != nil {
			return fmt.Errorf("clear %s: %w", key, err)
		}
		return bumpPolicyRevision(ctx, tx)
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO policy_values (policy_id, setting_key, value_json, locked, enforced, updated_at, updated_by)
		VALUES (?, ?, ?, 0, 0, ?, ?)
		ON CONFLICT (policy_id, setting_key) DO UPDATE SET
			value_json = excluded.value_json, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		defaultPolicyID, key, string(raw), now, by); err != nil {
		return fmt.Errorf("save %s: %w", key, err)
	}
	return bumpPolicyRevision(ctx, tx)
}
