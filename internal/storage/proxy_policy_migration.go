package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Who each of the administrator's proxies is for, and which is the default,
// moved into policies at schema 161 (proxy_policy.go):
//
//   - the proxies for everyone became the Default policy's mail.proxies,
//     and the default proxy its mail.default_proxy;
//   - the people a proxy was chosen for are grouped by the proxies they
//     could use, and each group is assigned a policy of its own that offers
//     those, with the default proxy when it's one of them.
//
// Nobody gains or loses a proxy. The columns is_default and everyone, and
// the table outbound_proxy_users, keep their rows for one release, and
// nothing reads them any more. The move happens once, as the allowed mail
// lists' did (mail_list_policy_migration.go): an admin_revisions row records
// it, and a database split from an older shared one moves them when opened.
const (
	proxyAccessMoved = "proxy_access_moved"
	// proxyPolicyDescription is the description of the policies the move
	// makes for the people proxies were chosen for.
	proxyPolicyDescription = "Made when proxies moved into policies: the people this policy is assigned to were chosen for these proxies."
)

// migrateV160ToV161 moves who each proxy is for, and the default proxy,
// into policies.
func migrateV160ToV161(db *sql.DB) error {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 161 {
		return nil
	}
	if err := moveProxyAccessOnce(ctx, tx, time.Now().UTC()); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 161); err != nil {
		return err
	}
	return tx.Commit()
}

// moveCopiedProxyAccess moves who the proxies are for when a split copied
// them from an older shared database, the first time the copy is opened.
func moveCopiedProxyAccess(db *sql.DB) error {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := moveProxyAccessOnce(ctx, tx, time.Now().UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

// moveProxyAccessOnce moves who the proxies are for unless that was done
// already. With no proxy of the administrator's, nothing is recorded, so a
// copy made into this database later still moves.
func moveProxyAccessOnce(ctx context.Context, tx *sql.Tx, now time.Time) error {
	var moved int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM admin_revisions WHERE name = ?`, proxyAccessMoved).Scan(&moved); err != nil {
		return err
	}
	if moved > 0 {
		return nil
	}
	found, err := moveProxyAccessIntoPolicies(ctx, tx, now)
	if err != nil {
		return fmt.Errorf("move who the proxies are for into policies: %w", err)
	}
	if !found {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO admin_revisions (name, revision) VALUES (?, 1)`, proxyAccessMoved)
	return err
}

type movedProxy struct {
	id, name            string
	everyone, isDefault bool
}

// moveProxyAccessIntoPolicies writes the proxies' availability and the
// default into the policies, in tx, and says whether there was a proxy of
// the administrator's to move.
func moveProxyAccessIntoPolicies(ctx context.Context, tx *sql.Tx, now time.Time) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, name, everyone, is_default FROM outbound_proxies WHERE owner_user_id IS NULL ORDER BY name COLLATE NOCASE, id`)
	if err != nil {
		return false, fmt.Errorf("read the proxies: %w", err)
	}
	proxies := map[string]movedProxy{}
	var everyone []string
	defaultID := ""
	for rows.Next() {
		var p movedProxy
		if err := rows.Scan(&p.id, &p.name, &p.everyone, &p.isDefault); err != nil {
			rows.Close()
			return false, err
		}
		proxies[p.id] = p
		if p.everyone {
			everyone = append(everyone, p.id)
		}
		if p.isDefault {
			defaultID = p.id
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(proxies) == 0 {
		return false, nil
	}

	if len(everyone) > 0 {
		if err := ensureDefaultPolicyTx(ctx, tx, "", now); err != nil {
			return false, err
		}
		if err := setMovedPolicyValue(ctx, tx, defaultPolicyID, ProxiesKey, everyone, now); err != nil {
			return false, err
		}
		if slices.Contains(everyone, defaultID) {
			if err := setMovedPolicyString(ctx, tx, defaultPolicyID, DefaultProxyKey, defaultID, now); err != nil {
				return false, err
			}
		}
	}
	if defaultID != "" && !slices.Contains(everyone, defaultID) {
		// Work that belongs to nobody, such as avatar lookups, went through
		// it; the Default policy can only make a proxy it offers everyone
		// the default, so that work now connects directly.
		log.Printf("storage: the default proxy %q was only for chosen people; it stays their default, and work that belongs to no account now connects directly until the Default policy has a default proxy", proxies[defaultID].name)
	}

	// The people each proxy was chosen for, among those a policy can be
	// assigned to.
	rows, err = tx.QueryContext(ctx, `
		SELECT c.user_id, c.proxy_id FROM outbound_proxy_users c
		JOIN outbound_proxies p ON p.id = c.proxy_id AND p.owner_user_id IS NULL AND p.everyone = 0
		JOIN users u ON u.id = c.user_id
		WHERE u.user_type = 'webmail' AND u.deletion_pending = 0
		ORDER BY c.user_id, c.proxy_id`)
	if err != nil {
		return false, fmt.Errorf("read who the proxies were chosen for: %w", err)
	}
	chosen := map[string][]string{}
	for rows.Next() {
		var userID, proxyID string
		if err := rows.Scan(&userID, &proxyID); err != nil {
			rows.Close()
			return false, err
		}
		chosen[userID] = append(chosen[userID], proxyID)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	// People chosen for the same proxies share one policy.
	groups := map[string][]string{}
	for userID, ids := range chosen {
		key := strings.Join(ids, "\n")
		groups[key] = append(groups[key], userID)
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		ids := strings.Split(key, "\n")
		if err := createMovedProxyPolicy(ctx, tx, proxies, ids, everyone, defaultID, groups[key], now); err != nil {
			return false, err
		}
	}
	return true, bumpPolicyRevision(ctx, tx)
}

// createMovedProxyPolicy makes the policy for the people chosen for the
// proxies with ids: it offers those and everyone's, with the default proxy
// when it's one of them, and comes last in the order.
func createMovedProxyPolicy(ctx context.Context, tx *sql.Tx, proxies map[string]movedProxy, ids, everyone []string, defaultID string, people []string, now time.Time) error {
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		names = append(names, strings.Join(strings.Fields(proxies[id].name), " "))
	}
	sort.Strings(names)
	label := "Proxies: " + names[0]
	if len(names) > 1 {
		label += fmt.Sprintf(" and %d more", len(names)-1)
	}
	if utf8.RuneCountInString(label) > 90 {
		// Room for a number when the name is taken.
		label = string([]rune(label)[:89]) + "…"
	}
	name, err := freeMovedPolicyName(ctx, tx, label)
	if err != nil {
		return err
	}
	var last int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(priority), 0) FROM policies WHERE is_default = 0`).Scan(&last); err != nil {
		return err
	}
	policyID := uuid.NewString()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO policies (id, name, name_normalized, description, is_default, priority, created_at, created_by, updated_at, updated_by, version)
		VALUES (?, ?, ?, ?, 0, ?, ?, '', ?, '', 1)`,
		policyID, name, movedPolicyNameNormalized(name), proxyPolicyDescription, last+1, now, now); err != nil {
		return fmt.Errorf("create the policy %s: %w", name, err)
	}
	offered := append(slices.Clone(everyone), ids...)
	slices.Sort(offered)
	if err := setMovedPolicyValue(ctx, tx, policyID, ProxiesKey, slices.Compact(offered), now); err != nil {
		return err
	}
	// It sets the default too, as a list and its default go together: the
	// default proxy when they could use it, and none otherwise, as before.
	chosenDefault := ""
	if slices.Contains(offered, defaultID) {
		chosenDefault = defaultID
	}
	if err := setMovedPolicyString(ctx, tx, policyID, DefaultProxyKey, chosenDefault, now); err != nil {
		return err
	}
	for _, userID := range people {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at, created_by)
			VALUES (?, 'user', ?, ?, '')`, policyID, userID, now); err != nil {
			return fmt.Errorf("assign the policy %s: %w", name, err)
		}
	}
	return nil
}

func setMovedPolicyString(ctx context.Context, tx *sql.Tx, policyID, key, value string, now time.Time) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO policy_values (policy_id, setting_key, value_json, locked, enforced, updated_at, updated_by)
		VALUES (?, ?, ?, 0, 0, ?, '')
		ON CONFLICT (policy_id, setting_key) DO UPDATE SET
			value_json = excluded.value_json, locked = 0, enforced = 0, updated_at = excluded.updated_at, updated_by = ''`,
		policyID, key, string(raw), now); err != nil {
		return fmt.Errorf("save %s: %w", key, err)
	}
	return nil
}
