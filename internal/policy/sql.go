package policy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Some checks need one on/off setting's value for many people at once, or
// for one person inside a query: sign-in, and the Users page's filters.
// These queries take, for each person a named policy reaches, the value of
// the first one in priority order, directly or through their groups, that
// sets the setting to a valid value: the resolver's rule (resolve) for that
// setting, without the Default policy, which the caller combines.

// namedValuesSQL selects (user_id, value_json, policy_id, policy_name) for
// the people the first named policy that sets setting reaches, and that
// policy; forUser keeps only the person in the query's two ? arguments.
func namedValuesSQL(setting *Setting, valid []string, forUser bool) string {
	if !validKey(setting.Key) {
		panic(fmt.Sprintf("policy: %q can't be put in a query", setting.Key))
	}
	direct, grouped := "", ""
	if forUser {
		direct, grouped = " AND a.target_id = ?", " AND m.user_id = ?"
	}
	quoted := make([]string, len(valid))
	for i, value := range valid {
		quoted[i] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return `SELECT ranked.user_id, ranked.value_json, ranked.policy_id, ranked.policy_name FROM (
		SELECT reach.user_id, v.value_json, p.id AS policy_id, p.name AS policy_name,
		       ROW_NUMBER() OVER (PARTITION BY reach.user_id ORDER BY p.priority) AS place
		FROM (
			SELECT a.policy_id, a.target_id AS user_id FROM policy_assignments a WHERE a.target_kind = 'user'` + direct + `
			UNION
			SELECT a.policy_id, m.user_id FROM policy_assignments a
			JOIN directory_group_members m ON a.target_kind = 'group' AND m.group_id = a.target_id` + grouped + `
		) reach
		JOIN policies p ON p.id = reach.policy_id AND p.is_default = 0
		JOIN policy_values v ON v.policy_id = p.id AND v.setting_key = '` + setting.Key + `'
		  AND v.value_json IN (` + strings.Join(quoted, ", ") + `)
	) ranked WHERE ranked.place = 1`
}

// Two-factor sign-in: the policy that decides MFARequired for someone also
// says whether a passkey is enough (MFAPasskeyCounts).
func twoFactorSQL(forUser bool) string {
	return `SELECT named.user_id, named.policy_id, named.policy_name,
		COALESCE(passkey.value_json = 'true', 0) AS passkey_counts
		FROM (` + namedValuesSQL(MFARequired, []string{"true", "false"}, forUser) + `) named
		LEFT JOIN policy_values passkey ON passkey.policy_id = named.policy_id AND passkey.setting_key = '` + MFAPasskeyCounts.Key + `'
		WHERE named.value_json = 'true'`
}

// TwoFactorPoliciesSQL selects (user_id, policy_id, policy_name,
// passkey_counts) for everyone a named policy requires two-factor sign-in
// of: the policy, and whether it lets a passkey be the second step.
func TwoFactorPoliciesSQL() string {
	return twoFactorSQL(false)
}

// TwoFactorForUserSQL selects one row (required, passkey_counts) for the
// person given twice as the query's arguments: whether a named policy
// requires two-factor sign-in of them, and whether it lets a passkey count.
func TwoFactorForUserSQL() string {
	return `SELECT COUNT(*) > 0, COALESCE(MAX(passkey_counts), 0) FROM (` + twoFactorSQL(true) + `)`
}

// OwnProxiesAllowed reports whether the person may save proxies of their
// own and connect through them: the first named policy reaching them that
// says, or else the Default policy's switch. It's read with q, inside the
// caller's transaction when it has one.
func OwnProxiesAllowed(ctx context.Context, q Querier, userID string) (bool, error) {
	var value string
	err := q.QueryRowContext(ctx, `SELECT named.value_json FROM (`+namedValuesSQL(OwnProxies, ownProxyValues, true)+`) named`, userID, userID).Scan(&value)
	if err == nil {
		return value == "true", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("check whether a policy lets someone use their own proxies: %w", err)
	}
	var allowed bool
	if err := q.QueryRowContext(ctx, `SELECT `+peopleAddSQL).Scan(&allowed); err != nil {
		return false, fmt.Errorf("read whether people may add proxies: %w", err)
	}
	return allowed, nil
}

// OwnProxyOwners reports, for everyone who saved proxies of their own,
// whether they may use them, as OwnProxiesAllowed does for one person.
func OwnProxyOwners(ctx context.Context, q Querier) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT owners.owner_user_id, COALESCE(named.value_json = 'true', `+peopleAddSQL+`)
		FROM (SELECT DISTINCT owner_user_id FROM outbound_proxies WHERE owner_user_id IS NOT NULL) owners
		LEFT JOIN (`+namedValuesSQL(OwnProxies, ownProxyValues, false)+`) named ON named.user_id = owners.owner_user_id`)
	if err != nil {
		return nil, fmt.Errorf("check whose policies let them use their own proxies: %w", err)
	}
	defer rows.Close()
	owners := map[string]bool{}
	for rows.Next() {
		var owner string
		var allowed bool
		if err := rows.Scan(&owner, &allowed); err != nil {
			return nil, err
		}
		owners[owner] = allowed
	}
	return owners, rows.Err()
}

// resolvedSQL is the value the resolver gives people for setting, in a
// query, so a sign-in reads it inside its own transaction and the Users
// page for everyone at once. As the resolver's rule: the Default policy's
// value when it's enforced, then the first named policy that reaches them
// and sets it, then the Default policy's, then the built-in default. Only
// values, which are matched as they're stored (Setting.Encode), count.
//
// For everyone, it selects (user_id, value_json, policy_id), where
// policy_id is DefaultID for the Default policy and empty when no policy
// sets it. forUser selects one value_json, for the person given twice as
// the query's arguments.
func resolvedSQL(setting *Setting, values []string, forUser bool) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = "'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	fromDefault := func(column, enforced string) string {
		return `(SELECT d.` + column + ` FROM policy_values d WHERE d.policy_id = '` + DefaultID + `' AND d.setting_key = '` + setting.Key + `'` +
			enforced + ` AND d.value_json IN (` + strings.Join(quoted, ", ") + `))`
	}
	raw, err := setting.Encode(setting.Default())
	if err != nil {
		panic(fmt.Sprintf("policy: %s's default doesn't encode: %v", setting.Key, err))
	}
	builtin := "'" + strings.ReplaceAll(string(raw), "'", "''") + "'"
	if forUser {
		return `SELECT COALESCE(` + fromDefault("value_json", " AND d.enforced = 1") +
			`, (SELECT named.value_json FROM (` + namedValuesSQL(setting, values, true) + `) named), ` +
			fromDefault("value_json", "") + `, ` + builtin + `)`
	}
	return `SELECT u.id AS user_id,
		COALESCE(` + fromDefault("value_json", " AND d.enforced = 1") + `, named.value_json, ` + fromDefault("value_json", "") + `, ` + builtin + `) AS value_json,
		COALESCE(` + fromDefault("policy_id", " AND d.enforced = 1") + `, named.policy_id, ` + fromDefault("policy_id", "") + `, '') AS policy_id
		FROM users u LEFT JOIN (` + namedValuesSQL(setting, values, false) + `) named ON named.user_id = u.id`
}

// signInMethodsSQL is resolvedSQL for the sign-in methods.
func signInMethodsSQL(forUser bool) string {
	return resolvedSQL(SignInMethods, SignInMethods.Subsets(), forUser)
}

// storedOptions are an enum setting's choices as they're stored.
func storedOptions(setting *Setting) []string {
	stored := make([]string, len(setting.Options))
	for i, option := range setting.Options {
		raw, err := json.Marshal(option)
		if err != nil {
			panic(fmt.Sprintf("policy: %s's choice %q doesn't encode: %v", setting.Key, option, err))
		}
		stored[i] = string(raw)
	}
	return stored
}

// sessionLengthsSQL selects the person's idle timeout and session lifetime
// as stored, for the person given four times as the query's arguments.
var sessionLengthsSQL = `SELECT (` + resolvedSQL(SessionIdleTimeout, storedOptions(SessionIdleTimeout), true) + `), (` +
	resolvedSQL(SessionLifetime, storedOptions(SessionLifetime), true) + `)`

// SessionLengths are how long the person's sessions last, as their
// policies say (SessionIdleTimeout, SessionLifetime): idle without use,
// and in all since they signed in. They're read with q, inside the
// caller's transaction when it has one. Someone no policy reaches, or
// unknown, has the built-in lengths.
func SessionLengths(ctx context.Context, q Querier, userID string) (idle, lifetime time.Duration, err error) {
	var idleRaw, lifetimeRaw string
	if err := q.QueryRowContext(ctx, sessionLengthsSQL, userID, userID, userID, userID).Scan(&idleRaw, &lifetimeRaw); err != nil {
		return 0, 0, fmt.Errorf("read how long someone's sessions last: %w", err)
	}
	for _, read := range []struct {
		setting *Setting
		raw     string
		into    *time.Duration
	}{{SessionIdleTimeout, idleRaw, &idle}, {SessionLifetime, lifetimeRaw, &lifetime}} {
		value, err := read.setting.Decode(json.RawMessage(read.raw))
		if err != nil {
			return 0, 0, err
		}
		length, ok := SessionLength(value.(string))
		if !ok {
			return 0, 0, fmt.Errorf("%s: %q isn't a length", read.setting.Key, value)
		}
		*read.into = length
	}
	return idle, lifetime, nil
}

// passwordMinimumSQL selects the person's PasswordMinimumLength as stored,
// for the person given twice as the query's arguments.
var passwordMinimumSQL = resolvedSQL(PasswordMinimumLength, storedRange(PasswordMinimumLength), true)

// storedRange are a whole-number setting's values as they're stored.
func storedRange(setting *Setting) []string {
	stored := make([]string, 0, setting.Max-setting.Min+1)
	for value := setting.Min; value <= setting.Max; value++ {
		stored = append(stored, strconv.Itoa(value))
	}
	return stored
}

// PasswordMinimum is how many characters a new password of the person's
// needs, as their policies say (PasswordMinimumLength), read with q.
// Someone no policy reaches, or unknown, needs the built-in 15.
func PasswordMinimum(ctx context.Context, q Querier, userID string) (int, error) {
	var raw string
	if err := q.QueryRowContext(ctx, passwordMinimumSQL, userID, userID).Scan(&raw); err != nil {
		return 0, fmt.Errorf("read how long someone's password must be: %w", err)
	}
	value, err := PasswordMinimumLength.Decode(json.RawMessage(raw))
	if err != nil {
		return 0, err
	}
	return value.(int), nil
}

// SignInMethodsSQL selects (user_id, value_json, policy_id) for every
// user: the sign-in methods their policies allow, as a stored
// SignInMethods value, and the policy that decides it: DefaultID for the
// Default policy, or empty when no policy sets it.
func SignInMethodsSQL() string { return signInMethodsSQL(false) }

// SignInMethodsForUserSQL selects one value_json, the sign-in methods the
// policies allow the person given twice as the query's arguments.
func SignInMethodsForUserSQL() string { return signInMethodsSQL(true) }

// ParseSignInMethods reads what the queries select.
func ParseSignInMethods(raw string) ([]string, error) {
	value, err := SignInMethods.Decode(json.RawMessage(raw))
	if err != nil {
		return nil, err
	}
	return value.([]string), nil
}

// ownProxyValues are OwnProxies' valid values; peopleAddSQL is the Default
// policy's switch for it (outbound_proxy_policy.people_add).
var ownProxyValues = []string{"true", "false"}

const peopleAddSQL = `EXISTS (SELECT 1 FROM outbound_proxy_policy WHERE singleton = 1 AND people_add = 1)`
