package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/mailrules"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/google/uuid"
)

// ErrMailRuleOrderChanged means a new rule order didn't name each of the
// owner's rules once: one was added or removed meanwhile.
var ErrMailRuleOrderChanged = errors.New("the rules changed; reload to see them")

// ErrMailRuleFolder means a rule names a folder its account doesn't have.
var ErrMailRuleFolder = errors.New("a folder condition can only name a folder of an account the rule is for")

// ErrMailRuleMissingFolder means a rule can't be turned on: it names a
// folder an import didn't find, and another has to be chosen first.
var ErrMailRuleMissingFolder = errors.New("choose the folders the rule is missing before turning it on")

// mailRuleMissingSQL holds for a rule in the table named rule that names a
// folder an import didn't find: one with neither a role nor an ID
// (models.MailRuleFolderTarget.Missing).
func mailRuleMissingSQL(rule string) string {
	return mailRuleMissingWhereSQL(rule, "")
}

// mailRuleMissingInAccountSQL holds, as mailRuleMissingSQL does, for a rule
// that names a folder an import didn't find in the account given twice as
// its arguments.
func mailRuleMissingInAccountSQL(rule string) string {
	return mailRuleMissingWhereSQL(rule, ` AND json_extract(item.value, '$.folder.account_id') = ?`)
}

func mailRuleMissingWhereSQL(rule, also string) string {
	missing := func(column string) string {
		return `EXISTS (SELECT 1 FROM json_each(` + rule + `.` + column + `) item
			WHERE json_type(item.value, '$.folder') = 'object'
			  AND COALESCE(json_extract(item.value, '$.folder.role'), '') = ''
			  AND COALESCE(json_extract(item.value, '$.folder.folder_id'), '') = ''` + also + `)`
	}
	return `(` + missing("conditions_json") + ` OR ` + missing("actions_json") + `)`
}

// ErrTooManyMailRules means the owner has as many rules as one may.
var ErrTooManyMailRules = fmt.Errorf("you can have at most %d rules", mailrules.MaxRulesPerOwner)

// mailRuleRunsKept is how many activity rows each owner keeps; older ones
// are dropped as new ones come.
const mailRuleRunsKept = 2000

const mailRulesTableSQL = `CREATE TABLE IF NOT EXISTS mail_rules (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    account_id TEXT REFERENCES accounts(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (name != ''),
    enabled INTEGER NOT NULL DEFAULT 1,
    match_all INTEGER NOT NULL DEFAULT 1,
    stop_processing INTEGER NOT NULL DEFAULT 0,
    conditions_json TEXT NOT NULL DEFAULT '[]',
    actions_json TEXT NOT NULL DEFAULT '[]',
    sort_order INTEGER NOT NULL DEFAULT 0,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_mail_rules_user ON mail_rules(user_id, sort_order)`

const mailRulePendingTableSQL = `CREATE TABLE IF NOT EXISTS mail_rule_pending (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    folder_id TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_mail_rule_pending_account ON mail_rule_pending(account_id, message_id)`

const mailRuleRunsTableSQL = `CREATE TABLE IF NOT EXISTS mail_rule_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    rule_id TEXT NOT NULL DEFAULT '',
    rule_name TEXT NOT NULL DEFAULT '',
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    message_id INTEGER NOT NULL DEFAULT 0,
    subject TEXT NOT NULL DEFAULT '',
    from_email TEXT NOT NULL DEFAULT '',
    source TEXT NOT NULL CHECK (source IN ('arrival', 'manual', 'schedule')),
    status TEXT NOT NULL CHECK (status IN ('applied', 'skipped', 'failed')),
    detail TEXT NOT NULL DEFAULT '',
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX IF NOT EXISTS idx_mail_rule_runs_user ON mail_rule_runs(user_id, id)`

// migrateV131ToV132 adds mail rules, the arrivals waiting for them, the
// record of what they did, and the List-Id of messages, which rules can
// test. There are no rules at first, so mail arrives as before.
func migrateV131ToV132(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 132 {
		return nil
	}
	for _, statement := range []string{mailRulesTableSQL, mailRulePendingTableSQL, mailRuleRunsTableSQL} {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	exists, err := tableExistsTx(tx, "messages")
	if err != nil {
		return err
	}
	if exists {
		present, err := columnExistsTx(tx, "messages", "list_id")
		if err != nil {
			return err
		}
		if !present {
			if _, err := tx.Exec(`ALTER TABLE messages ADD COLUMN list_id TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	if err := markSchemaVersion(tx, 132); err != nil {
		return err
	}
	return tx.Commit()
}

const mailRuleColumns = `id, accounts_chosen, COALESCE((SELECT group_concat(ra.account_id) FROM mail_rule_accounts ra WHERE ra.rule_id = mail_rules.id), ''),
	name, enabled, match_all, stop_processing, conditions_json, actions_json, sort_order, created_at, updated_at,
	COALESCE((SELECT group_concat(rt.tag, char(31)) FROM mail_rule_tags rt WHERE rt.rule_id = mail_rules.id), '')`

func scanMailRule(scan func(...any) error) (models.MailRule, error) {
	var rule models.MailRule
	var conditions, actions, accounts, tags string
	var chosen bool
	var created, updated sqliteNullTime
	if err := scan(&rule.ID, &chosen, &accounts, &rule.Name, &rule.Enabled, &rule.MatchAll, &rule.StopProcessing,
		&conditions, &actions, &rule.SortOrder, &created, &updated, &tags); err != nil {
		return models.MailRule{}, err
	}
	rule.AccountsChosen = chosen
	rule.AccountIDs = splitMailRuleAccounts(accounts)
	slices.Sort(rule.AccountIDs)
	rule.Tags = splitMailRuleTags(tags)
	if err := json.Unmarshal([]byte(conditions), &rule.Conditions); err != nil {
		return models.MailRule{}, fmt.Errorf("rule %s conditions: %w", rule.ID, err)
	}
	if err := json.Unmarshal([]byte(actions), &rule.Actions); err != nil {
		return models.MailRule{}, fmt.Errorf("rule %s actions: %w", rule.ID, err)
	}
	rule.CreatedAt, rule.UpdatedAt = created.Time, updated.Time
	mailrules.GroupConditions(&rule)
	return rule, nil
}

func queryMailRules(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query string, args ...any) ([]models.MailRule, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := []models.MailRule{}
	for rows.Next() {
		rule, err := scanMailRule(rows.Scan)
		if err != nil {
			return nil, err
		}
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

// ListMailRules returns the owner's rules in the order they run.
func (db *DB) ListMailRules(ctx context.Context, userID string) ([]models.MailRule, error) {
	return queryMailRules(ctx, db.Read(), `
		SELECT `+mailRuleColumns+` FROM mail_rules
		WHERE user_id = ? ORDER BY sort_order, created_at, id`, userID)
}

// GetMailRule returns one of the owner's rules, or sql.ErrNoRows.
func (db *DB) GetMailRule(ctx context.Context, userID, ruleID string) (models.MailRule, error) {
	return scanMailRule(db.Read().QueryRowContext(ctx, `
		SELECT `+mailRuleColumns+` FROM mail_rules WHERE user_id = ? AND id = ?`, userID, ruleID).Scan)
}

// SaveMailRuleGuarded checks and stores one of the owner's rules, a new one
// last, and returns it as stored. A folder a rule names by ID must be one of
// the owner's, and a folder a condition names must be in an account the
// rule is for; the folder's account and current name are kept with it, its
// name to find it by should its ID change. Its tags become what rule.Tags
// holds, each spelled as the owner's other rules spell it.
func (db *DB) SaveMailRuleGuarded(ctx context.Context, userID string, rule models.MailRule, guard func(*sql.Tx) error) (models.MailRule, error) {
	if err := mailrules.Validate(&rule); err != nil {
		return models.MailRule{}, err
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return models.MailRule{}, err
	}
	defer tx.Rollback()
	if guard != nil {
		if err := guard(tx); err != nil {
			return models.MailRule{}, err
		}
	}
	saved, err := saveMailRuleTx(ctx, tx, userID, rule)
	if err != nil {
		return models.MailRule{}, err
	}
	if guard != nil {
		if err := guard(tx); err != nil {
			return models.MailRule{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return models.MailRule{}, err
	}
	return saved, nil
}

// ImportMailRulesGuarded adds rules read from a rules file after the
// owner's own, in the order given, all in one change, and returns them as
// stored. Each is checked as mailrules.ValidateImported checks it, so a
// rule may name folders the import didn't find, or be left for no account;
// the folders and accounts it does name must be the owner's, as when a rule
// is saved. Nothing is added when one rule is refused, or when they would
// take the owner past the most rules one may have (ErrTooManyMailRules).
// A rule on the age of mail is added turned off: it could change a lot of the
// mail that is here, so its owner turns it on once they see how much.
func (db *DB) ImportMailRulesGuarded(ctx context.Context, userID string, rules []models.MailRule, guard func(*sql.Tx) error) ([]models.MailRule, error) {
	rules = slices.Clone(rules)
	for i := range rules {
		rules[i].ID = ""
		if err := mailrules.ValidateImported(&rules[i]); err != nil {
			return nil, fmt.Errorf("rule %q: %w", rules[i].Name, err)
		}
		rules[i].Enabled = rules[i].Enabled && !rules[i].HasAge()
	}
	var saved []models.MailRule
	err := db.mailRuleWrite(ctx, guard, func(tx *sql.Tx) error {
		saved = make([]models.MailRule, 0, len(rules))
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_rules WHERE user_id = ?`, userID).Scan(&count); err != nil {
			return err
		}
		if count+len(rules) > mailrules.MaxRulesPerOwner {
			return ErrTooManyMailRules
		}
		for _, rule := range rules {
			stored, err := saveMailRuleTx(ctx, tx, userID, rule)
			if err != nil {
				return fmt.Errorf("rule %q: %w", rule.Name, err)
			}
			saved = append(saved, stored)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// findMissingMailRuleFolders fills in the folders the owners' rules name
// that an import didn't find in one of accounts, from the folders the
// account has now. A folder is found only at the very path the rule names,
// in the account it was in; nothing is guessed. A rule left with no folder
// it is missing is turned on when it was on where it was exported
// (models.MailRuleFolderTarget.TurnOnWhenFound). Nothing is written when no
// rule waits for a folder of these accounts, as is almost always the case.
func (db *DB) findMissingMailRuleFolders(ctx context.Context, accountIDs []string) error {
	for _, accountID := range accountIDs {
		var waiting bool
		if err := db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mail_rules WHERE `+mailRuleMissingInAccountSQL("mail_rules")+`)`,
			accountID, accountID).Scan(&waiting); err != nil {
			return fmt.Errorf("rules waiting for folders of %s: %w", accountID, err)
		}
		if !waiting {
			continue
		}
		if err := db.mailRuleWrite(ctx, nil, func(tx *sql.Tx) error {
			return findMissingMailRuleFoldersTx(ctx, tx, accountID)
		}); err != nil {
			return fmt.Errorf("find rules' folders in %s: %w", accountID, err)
		}
	}
	return nil
}

func findMissingMailRuleFoldersTx(ctx context.Context, tx *sql.Tx, accountID string) error {
	type folder struct{ id, path string }
	found := map[string]folder{}
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(remote_id, ''), name FROM folders
		WHERE account_id = ? AND selectable = 1 AND COALESCE(discovery_state, 'active') = 'active'
		ORDER BY lower(COALESCE(NULLIF(remote_id, ''), name)), id`, accountID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, remote, name string
		if err := rows.Scan(&id, &remote, &name); err != nil {
			rows.Close()
			return err
		}
		// A folder is known by its name on the server, or by its name in
		// Gofer when it has none, as a rules file names it.
		key := remote
		if key == "" {
			key = name
		}
		if _, seen := found[key]; !seen {
			found[key] = folder{id, remote}
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rules, err := queryMailRules(ctx, tx, `SELECT `+mailRuleColumns+` FROM mail_rules WHERE `+mailRuleMissingInAccountSQL("mail_rules"), accountID, accountID)
	if err != nil {
		return err
	}
	for _, rule := range rules {
		changed, turnOn := false, false
		fill := func(target *models.MailRuleFolderTarget, condition bool) {
			if target == nil || !target.Missing() || target.AccountID != accountID {
				return
			}
			// A folder condition only tests folders of accounts the rule
			// is for, as when a rule is saved.
			if condition && !rule.WatchesAccount(accountID) {
				return
			}
			match, ok := found[target.Path]
			if !ok {
				return
			}
			turnOn = turnOn || target.TurnOnWhenFound
			*target = models.MailRuleFolderTarget{FolderID: match.id, Path: match.path, AccountID: accountID}
			changed = true
		}
		for i := range rule.Conditions {
			fill(rule.Conditions[i].Folder, true)
		}
		for i := range rule.Actions {
			fill(rule.Actions[i].Folder, false)
		}
		if !changed {
			continue
		}
		turnOn = turnOn && !rule.MissingFolders() && !rule.HasAge()
		conditions, err := json.Marshal(rule.Conditions)
		if err != nil {
			return err
		}
		actions, err := json.Marshal(rule.Actions)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE mail_rules SET conditions_json = ?, actions_json = ?,
			enabled = CASE WHEN ? THEN 1 ELSE enabled END, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
			string(conditions), string(actions), turnOn, rule.ID); err != nil {
			return fmt.Errorf("rule %s: %w", rule.ID, err)
		}
	}
	return nil
}

// saveMailRuleTx stores a rule already checked, as SaveMailRuleGuarded
// says.
func saveMailRuleTx(ctx context.Context, tx *sql.Tx, userID string, rule models.MailRule) (models.MailRule, error) {
	for _, accountID := range rule.AccountIDs {
		var owned bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0)`,
			accountID, userID).Scan(&owned); err != nil {
			return models.MailRule{}, err
		}
		if !owned {
			return models.MailRule{}, sql.ErrNoRows
		}
	}
	type folderTarget struct {
		target    *models.MailRuleFolderTarget
		condition bool
	}
	targets := make([]folderTarget, 0, len(rule.Conditions)+len(rule.Actions))
	for i := range rule.Conditions {
		targets = append(targets, folderTarget{rule.Conditions[i].Folder, true})
	}
	for i := range rule.Actions {
		targets = append(targets, folderTarget{rule.Actions[i].Folder, false})
	}
	for _, entry := range targets {
		target := entry.target
		if target != nil && target.Missing() && target.AccountID != "" {
			// A folder an import didn't find keeps the account it was in,
			// when that account is here.
			var owned bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0)`,
				target.AccountID, userID).Scan(&owned); err != nil {
				return models.MailRule{}, err
			}
			if !owned {
				return models.MailRule{}, sql.ErrNoRows
			}
		}
		if target == nil || target.FolderID == "" {
			continue
		}
		var path, accountID string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE(f.remote_id, ''), f.account_id FROM folders f JOIN accounts a ON a.id = f.account_id
			WHERE f.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`, target.FolderID, userID).Scan(&path, &accountID)
		if errors.Is(err, sql.ErrNoRows) {
			return models.MailRule{}, ErrMailRuleFolder
		}
		if err != nil {
			return models.MailRule{}, err
		}
		if entry.condition && !rule.WatchesAccount(accountID) {
			return models.MailRule{}, ErrMailRuleFolder
		}
		target.Path, target.AccountID = path, accountID
	}
	if mailrules.CopiesWithinAccount(rule) {
		return models.MailRule{}, mailrules.ErrCopyFolder
	}
	conditions, err := json.Marshal(rule.Conditions)
	if err != nil {
		return models.MailRule{}, err
	}
	actions, err := json.Marshal(rule.Actions)
	if err != nil {
		return models.MailRule{}, err
	}
	if rule.ID == "" {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM mail_rules WHERE user_id = ?`, userID).Scan(&count); err != nil {
			return models.MailRule{}, err
		}
		if count >= mailrules.MaxRulesPerOwner {
			return models.MailRule{}, ErrTooManyMailRules
		}
		rule.ID = "rul_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO mail_rules (id, user_id, accounts_chosen, name, enabled, match_all, stop_processing, conditions_json, actions_json, sort_order)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, (SELECT COALESCE(MAX(sort_order), -1) + 1 FROM mail_rules WHERE user_id = ?))`,
			rule.ID, userID, rule.AccountsChosen, rule.Name, rule.Enabled, rule.MatchAll, rule.StopProcessing, string(conditions), string(actions), userID); err != nil {
			return models.MailRule{}, fmt.Errorf("save rule: %w", err)
		}
	} else {
		result, err := tx.ExecContext(ctx, `
			UPDATE mail_rules SET account_id = NULL, accounts_chosen = ?, name = ?, enabled = ?, match_all = ?, stop_processing = ?,
				conditions_json = ?, actions_json = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND user_id = ?`,
			rule.AccountsChosen, rule.Name, rule.Enabled, rule.MatchAll, rule.StopProcessing, string(conditions), string(actions), rule.ID, userID)
		if err != nil {
			return models.MailRule{}, fmt.Errorf("save rule: %w", err)
		}
		if changed, err := result.RowsAffected(); err != nil {
			return models.MailRule{}, err
		} else if changed == 0 {
			return models.MailRule{}, sql.ErrNoRows
		}
	}
	if err := saveMailRuleAccountsTx(ctx, tx, rule.ID, rule.AccountIDs); err != nil {
		return models.MailRule{}, err
	}
	if err := saveMailRuleTagsTx(ctx, tx, userID, rule.ID, rule.Tags); err != nil {
		return models.MailRule{}, err
	}
	return scanMailRule(tx.QueryRowContext(ctx, `SELECT `+mailRuleColumns+` FROM mail_rules WHERE id = ?`, rule.ID).Scan)
}

// SetMailRuleEnabledGuarded turns one of the owner's rules on or off. A
// rule that names a folder an import didn't find can't be turned on until
// another is chosen: that is ErrMailRuleMissingFolder.
func (db *DB) SetMailRuleEnabledGuarded(ctx context.Context, userID, ruleID string, enabled bool, guard func(*sql.Tx) error) error {
	return db.mailRuleWrite(ctx, guard, func(tx *sql.Tx) error {
		if enabled {
			var missing bool
			if err := tx.QueryRowContext(ctx, `SELECT `+mailRuleMissingSQL("mail_rules")+` FROM mail_rules WHERE id = ? AND user_id = ?`, ruleID, userID).Scan(&missing); err != nil {
				return err
			}
			if missing {
				return ErrMailRuleMissingFolder
			}
		}
		result, err := tx.ExecContext(ctx, `UPDATE mail_rules SET enabled = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND user_id = ?`, enabled, ruleID, userID)
		return requireOneRow(result, err)
	})
}

// DeleteMailRuleGuarded removes one of the owner's rules. What it did stays
// in the activity.
func (db *DB) DeleteMailRuleGuarded(ctx context.Context, userID, ruleID string, guard func(*sql.Tx) error) error {
	return db.mailRuleWrite(ctx, guard, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `DELETE FROM mail_rules WHERE id = ? AND user_id = ?`, ruleID, userID)
		return requireOneRow(result, err)
	})
}

// SetMailRulesEnabledGuarded turns the owner's rules named by ids on or off,
// all in one change, and reports how many it turned on or off. An ID that
// names none of the owner's rules, such as one deleted meanwhile, is
// skipped, and so is a rule to turn on that names a folder an import didn't
// find, or one on the age of mail, which is turned on by itself, after seeing
// what it would change.
func (db *DB) SetMailRulesEnabledGuarded(ctx context.Context, userID string, ids []string, enabled bool, guard func(*sql.Tx) error) (int, error) {
	return db.mailRulesWrite(ctx, guard, ids, func(tx *sql.Tx, id string) (sql.Result, error) {
		return tx.ExecContext(ctx, `UPDATE mail_rules SET enabled = ?, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND user_id = ? AND (? = 0 OR enabled = 1 OR NOT (`+mailRuleMissingSQL("mail_rules")+` OR `+mailRuleAgeSQL("mail_rules")+`))`, enabled, id, userID, enabled)
	})
}

// DeleteMailRulesGuarded removes the owner's rules named by ids, all in one
// change, and reports how many it removed. An ID that names none of the
// owner's rules is skipped. What the rules did stays in the activity.
func (db *DB) DeleteMailRulesGuarded(ctx context.Context, userID string, ids []string, guard func(*sql.Tx) error) (int, error) {
	return db.mailRulesWrite(ctx, guard, ids, func(tx *sql.Tx, id string) (sql.Result, error) {
		return tx.ExecContext(ctx, `DELETE FROM mail_rules WHERE id = ? AND user_id = ?`, id, userID)
	})
}

// mailRulesWrite runs write for each of ids, once each, in one transaction,
// and counts the rules it changed.
func (db *DB) mailRulesWrite(ctx context.Context, guard func(*sql.Tx) error, ids []string, write func(*sql.Tx, string) (sql.Result, error)) (int, error) {
	changed := 0
	err := db.mailRuleWrite(ctx, guard, func(tx *sql.Tx) error {
		changed = 0
		seen := map[string]bool{}
		for _, id := range ids {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			result, err := write(tx, id)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			changed += int(n)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return changed, nil
}

// SetMailRuleOrderGuarded puts the owner's rules in the order of ids, which
// must name each of them once; otherwise it is ErrMailRuleOrderChanged.
func (db *DB) SetMailRuleOrderGuarded(ctx context.Context, userID string, ids []string, guard func(*sql.Tx) error) error {
	return db.mailRuleWrite(ctx, guard, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM mail_rules WHERE user_id = ?`, userID)
		if err != nil {
			return err
		}
		known := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			known[id] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ids) != len(known) {
			return ErrMailRuleOrderChanged
		}
		for i, id := range ids {
			if !known[id] {
				return ErrMailRuleOrderChanged
			}
			delete(known, id)
			if _, err := tx.ExecContext(ctx, `UPDATE mail_rules SET sort_order = ? WHERE id = ? AND user_id = ?`, i, id, userID); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *DB) mailRuleWrite(ctx context.Context, guard func(*sql.Tx) error, write func(*sql.Tx) error) error {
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
	if err := write(tx); err != nil {
		return err
	}
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func requireOneRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ListMailRuleRuns returns what the owner's rules did, newest first.
func (db *DB) ListMailRuleRuns(ctx context.Context, userID string, limit int) ([]models.MailRuleRun, error) {
	runs, _, err := db.ListMailRuleActivity(ctx, userID, MailRuleActivityFilter{Limit: limit})
	return runs, err
}

// MailRuleActivityFilter picks the entries of the rules' activity to show:
// one rule's only when RuleID is set, failures only, and at most Limit.
type MailRuleActivityFilter struct {
	RuleID     string
	FailedOnly bool
	Limit      int
}

// ListMailRuleActivity returns what the owner's rules did, newest first, as
// filtered, with whether there are more entries, and for each message a
// folder it shows in now.
func (db *DB) ListMailRuleActivity(ctx context.Context, userID string, filter MailRuleActivityFilter) ([]models.MailRuleRun, bool, error) {
	if filter.Limit <= 0 || filter.Limit > mailRuleRunsKept {
		filter.Limit = mailRuleRunsKept
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT r.id, r.rule_id, r.rule_name, r.account_id, r.message_id, r.subject, r.from_email, r.source, r.status, r.detail, r.created_at,
			COALESCE((SELECT s.folder_id FROM message_folder_state s JOIN messages m ON m.id = s.message_id
				WHERE s.message_id = r.message_id AND m.account_id = r.account_id AND s.is_deleted = 0 ORDER BY s.folder_id LIMIT 1), '')
		FROM mail_rule_runs r
		WHERE r.user_id = ? AND (? = '' OR r.rule_id = ?) AND (? = 0 OR r.status = ?)
		ORDER BY r.id DESC LIMIT ?`,
		userID, filter.RuleID, filter.RuleID, filter.FailedOnly, models.MailRuleRunFailed, filter.Limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	runs := []models.MailRuleRun{}
	for rows.Next() {
		var run models.MailRuleRun
		var created sqliteNullTime
		if err := rows.Scan(&run.ID, &run.RuleID, &run.RuleName, &run.AccountID, &run.MessageID, &run.Subject, &run.FromEmail,
			&run.Trigger, &run.Status, &run.Detail, &created, &run.FolderID); err != nil {
			return nil, false, err
		}
		run.CreatedAt = created.Time
		runs = append(runs, run)
	}
	more := len(runs) > filter.Limit
	if more {
		runs = runs[:filter.Limit]
	}
	return runs, more, rows.Err()
}

// ClearMailRuleRunsGuarded forgets what the owner's rules did.
func (db *DB) ClearMailRuleRunsGuarded(ctx context.Context, userID string, guard func(*sql.Tx) error) error {
	return db.mailRuleWrite(ctx, guard, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM mail_rule_runs WHERE user_id = ?`, userID)
		return err
	})
}

func recordMailRuleRun(ctx context.Context, db *sql.DB, userID string, run models.MailRuleRun) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO mail_rule_runs (user_id, rule_id, rule_name, account_id, message_id, subject, from_email, source, status, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		userID, run.RuleID, run.RuleName, run.AccountID, run.MessageID, run.Subject, run.FromEmail, run.Trigger, run.Status, run.Detail)
	return err
}

func pruneMailRuleRuns(ctx context.Context, db *sql.DB, userID string) error {
	_, err := db.ExecContext(ctx, `
		DELETE FROM mail_rule_runs WHERE user_id = ? AND id <= (
			SELECT id FROM mail_rule_runs WHERE user_id = ? ORDER BY id DESC LIMIT 1 OFFSET ?)`,
		userID, userID, mailRuleRunsKept)
	return err
}

// markMailRuleArrivalTx sets a message that just arrived aside for its
// owner's rules, if any rule could act on it.
func markMailRuleArrivalTx(ctx context.Context, tx *sql.Tx, messageID int64, accountID, folderID string) error {
	_, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO mail_rule_pending (message_id, account_id, folder_id)
		SELECT ?, ?, ? WHERE EXISTS (
			SELECT 1 FROM mail_rules r JOIN accounts a ON a.user_id = r.user_id
			WHERE a.id = ? AND r.enabled = 1 AND `+mailRuleWatchesSQL("r", "a.id")+`)`,
		messageID, accountID, folderID, accountID)
	return err
}

// ListMailRuleFolderChoices returns, for each of the owner's accounts, the
// folders a rule can name, by name.
func (db *DB) ListMailRuleFolderChoices(ctx context.Context, userID string) (map[string][]models.MailRuleFolderChoice, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT f.account_id, f.id, f.name, COALESCE(f.remote_id, ''), f.role FROM folders f JOIN accounts a ON a.id = f.account_id
		WHERE a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0 AND COALESCE(f.discovery_state, 'active') = 'active' AND f.selectable = 1
		  AND `+sharedMailboxOnSQL("f")+`
		ORDER BY lower(COALESCE(NULLIF(f.remote_id, ''), f.name)), f.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	choices := map[string][]models.MailRuleFolderChoice{}
	for rows.Next() {
		var accountID string
		var folder models.MailRuleFolderChoice
		if err := rows.Scan(&accountID, &folder.ID, &folder.Name, &folder.Path, &folder.Role); err != nil {
			return nil, err
		}
		choices[accountID] = append(choices[accountID], folder)
	}
	return choices, rows.Err()
}
