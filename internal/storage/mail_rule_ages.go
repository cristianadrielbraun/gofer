package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mailrules"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

// Rules on the age of mail (models.MailRule.HasAge) act on mail that is
// already there, once it is old enough: Gofer checks each account's mail
// against them once a day. mail_rule_age_checks says when it last did.
const mailRuleAgeChecksTableSQL = `CREATE TABLE IF NOT EXISTS mail_rule_age_checks (
    account_id TEXT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    checked_at DATETIME NOT NULL
)`

// mailRuleAgeCheckEvery is how long after an account's last check it is due
// for the next.
const mailRuleAgeCheckEvery = 24 * time.Hour

// mailRuleAgeEntries is how many messages one check records in the activity
// one by one, those it couldn't change among them; it only counts the rest it
// changed, so a check that goes through thousands leaves room for what other
// rules did.
const mailRuleAgeEntries = 100

// migrateV171ToV172 lets the rules' activity record the daily check of old
// mail, and adds when each account was last checked. SQLite can't change what
// a column takes, so the activity moves to a new table.
func migrateV171ToV172(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 172 {
		return nil
	}
	if err := addMailRuleAgesTx(tx); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 172); err != nil {
		return err
	}
	return tx.Commit()
}

func addMailRuleAgesTx(tx *sql.Tx) error {
	accounts, err := tableExistsTx(tx, "accounts")
	if err != nil {
		return err
	}
	if accounts {
		if _, err := tx.Exec(mailRuleAgeChecksTableSQL); err != nil {
			return err
		}
	}
	runs, err := tableExistsTx(tx, "mail_rule_runs")
	if err != nil {
		return err
	}
	if runs {
		var definition string
		if err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'mail_rule_runs'`).Scan(&definition); err != nil {
			return err
		}
		if !strings.Contains(definition, "'schedule'") {
			columns := `id, user_id, rule_id, rule_name, account_id, message_id, subject, from_email, source, status, detail, created_at`
			for _, statement := range []string{
				`ALTER TABLE mail_rule_runs RENAME TO mail_rule_runs_v171`,
				`DROP INDEX IF EXISTS idx_mail_rule_runs_user`,
				mailRuleRunsTableSQL,
				`INSERT INTO mail_rule_runs (` + columns + `) SELECT ` + columns + ` FROM mail_rule_runs_v171`,
				`DROP TABLE mail_rule_runs_v171`,
			} {
				if _, err := tx.Exec(statement); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// mailRuleAgeSQL holds for a rule in the table named rule with an age
// condition (models.MailRule.HasAge).
func mailRuleAgeSQL(rule string) string {
	return `EXISTS (SELECT 1 FROM json_each(` + rule + `.conditions_json) item WHERE json_extract(item.value, '$.field') = '` + models.MailRuleFieldAge + `')`
}

// BeginMailRuleAgeCheck reports whether an account's mail is due for its
// daily check against its owner's rules on age, and if so, counts it as
// checked at now, so a check that fails or is cut short waits a day like any
// other. An account without such a rule turned on is never due. One that
// was never checked is due a day later: its mail may only be coming in, and
// a rule just turned on has already run on it.
func (db *DB) BeginMailRuleAgeCheck(ctx context.Context, accountID string, now time.Time) (bool, error) {
	var last sqliteNullTime
	err := db.Read().QueryRowContext(ctx, `
		SELECT (SELECT checked_at FROM mail_rule_age_checks c WHERE c.account_id = a.id) FROM accounts a
		WHERE a.id = ? AND COALESCE(a.is_deleting, 0) = 0 AND EXISTS (
			SELECT 1 FROM mail_rules r WHERE r.user_id = a.user_id AND r.enabled = 1 AND `+mailRuleAgeSQL("r")+` AND `+mailRuleWatchesSQL("r", "a.id")+`)`,
		accountID).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A clock set back would otherwise hold checks up until it catches up.
	if last.Valid && last.Time.After(now.Add(-mailRuleAgeCheckEvery)) && !last.Time.After(now) {
		return false, nil
	}
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO mail_rule_age_checks (account_id, checked_at) VALUES (?, ?)
		ON CONFLICT(account_id) DO UPDATE SET checked_at = excluded.checked_at`, accountID, keptContentTime(now)); err != nil {
		return false, err
	}
	return last.Valid, nil
}

// mailRuleAgedFolder is a folder rules on age look at, for mail from before
// a time.
type mailRuleAgedFolder struct {
	id     string
	before time.Time
}

// agedFolders are the folders of the account the runner's rules look for old
// mail in, by ID. A shared mailbox's folders are other people's too, so only
// a rule that names one looks at it.
func (r *mailRuleRunner) agedFolders() []mailRuleAgedFolder {
	var folders []mailRuleAgedFolder
	for _, folder := range r.folders {
		aged := mailRuleAgedFolder{id: folder.id}
		for _, rule := range r.rules {
			facts := mailrules.Folder{ID: folder.id, Role: folder.role}
			before, ok := rule.AgedIn(facts, r.now)
			if ok && (!folder.shared || rule.AgedNames(facts)) && before.After(aged.before) {
				aged.before = before
			}
		}
		if !aged.before.IsZero() {
			folders = append(folders, aged)
		}
	}
	slices.SortFunc(folders, func(a, b mailRuleAgedFolder) int { return strings.Compare(a.id, b.id) })
	return folders
}

// agedArrival is the folder a rule on age takes a message out of, as if it
// had arrived there: the one the rule names, or without one, where the
// message is besides the folder the rule moves mail to. A message that is
// already where the rule moves it stays put: Gmail shows a message under a
// label in Archive too, and would show it there again tomorrow.
func (r *mailRuleRunner) agedArrival(rule *mailrules.Rule, m *mailRuleMessage) string {
	named := ""
	for _, folder := range m.facts.Folders {
		if rule.AgedNames(folder) && (named == "" || folder.Role != "archive") {
			named = folder.ID
		}
	}
	for _, action := range rule.Actions {
		target := moveTarget(action)
		if !mailrules.MovesMessage(action.Kind) || r.otherAccount(target) {
			continue
		}
		destination, ok := r.findFolder(target)
		if ok && (named == "" || r.folders[named].role == "archive") && m.shows(destination.id) {
			return destination.id
		}
	}
	if named != "" {
		return named
	}
	for _, folder := range m.facts.Folders {
		if folder.Role != "archive" {
			return folder.ID
		}
	}
	return r.source(m, "")
}

func (m *mailRuleMessage) shows(folderID string) bool {
	return slices.ContainsFunc(m.facts.Folders, func(folder mailrules.Folder) bool { return folder.ID == folderID })
}

// mailRuleAgeCursor is how far a look through an account's old mail has come:
// newest first in each of the folders in turn. The zero value starts.
type mailRuleAgeCursor struct {
	folder, date string
	message      int64
}

// oldMail returns up to limit messages after the cursor in the folders given,
// and the cursor after them. done says there are no more.
func (r *mailRuleRunner) oldMail(ctx context.Context, folders []mailRuleAgedFolder, at mailRuleAgeCursor, limit int) (ids []int64, next mailRuleAgeCursor, done bool, err error) {
	for _, folder := range folders {
		if folder.id < at.folder {
			continue
		}
		if folder.id != at.folder {
			at = mailRuleAgeCursor{folder: folder.id}
		}
		// Each is a range of the list's index, however far the look has come.
		where, args := `message_date < ?`, []any{folder.id, keptContentTime(folder.before)}
		if at.date != "" {
			where, args = `(message_date, message_id) < (?, ?)`, []any{folder.id, at.date, at.message}
		}
		rows, err := r.db.Read().QueryContext(ctx, `
			SELECT message_id, CAST(message_date AS TEXT) FROM message_folder_state
			WHERE folder_id = ? AND is_deleted = 0 AND message_date > '' AND `+where+`
			ORDER BY message_date DESC, message_id DESC LIMIT ?`, append(args, limit-len(ids))...)
		if err != nil {
			return nil, at, false, err
		}
		for rows.Next() {
			if err := rows.Scan(&at.message, &at.date); err != nil {
				rows.Close()
				return nil, at, false, err
			}
			ids = append(ids, at.message)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, at, false, err
		}
		if len(ids) == limit {
			return ids, at, false, nil
		}
	}
	return ids, at, true, nil
}

// countOldMail counts the mail oldMail goes through.
func (r *mailRuleRunner) countOldMail(ctx context.Context, folders []mailRuleAgedFolder) (int, error) {
	total := 0
	for _, folder := range folders {
		var count int
		if err := r.db.Read().QueryRowContext(ctx, `
			SELECT COUNT(*) FROM message_folder_state WHERE folder_id = ? AND is_deleted = 0 AND message_date > '' AND message_date < ?`,
			folder.id, keptContentTime(folder.before)).Scan(&count); err != nil {
			return 0, err
		}
		total += count
	}
	return total, nil
}

// loadNewest dates messages by the newest message of their conversation in
// the account, for age conditions. Copies that are gone don't count.
func (r *mailRuleRunner) loadNewest(ctx context.Context, messages map[int64]*mailRuleMessage) error {
	threads := map[string][]*mailRuleMessage{}
	var args []any
	for _, m := range messages {
		m.facts.Now, m.facts.Newest = r.now, m.date.Time
		if m.thread == "" {
			continue
		}
		if threads[m.thread] == nil {
			args = append(args, m.thread)
		}
		threads[m.thread] = append(threads[m.thread], m)
	}
	if len(args) == 0 {
		return nil
	}
	rows, err := r.db.Read().QueryContext(ctx, `
		SELECT m.thread_id, MAX(COALESCE(NULLIF(m.date_received, ''), NULLIF(m.date_sent, ''), m.created_at)) FROM messages m
		WHERE m.account_id = ? AND m.thread_id IN (`+sqlPlaceholders(len(args))+`)
		  AND EXISTS (SELECT 1 FROM message_folder_state s WHERE s.message_id = m.id AND s.is_deleted = 0)
		GROUP BY m.thread_id`, append([]any{r.accountID}, args...)...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var thread string
		var newest sqliteNullTime
		if err := rows.Scan(&thread, &newest); err != nil {
			return err
		}
		for _, m := range threads[thread] {
			if newest.Time.After(m.facts.Newest) {
				m.facts.Newest = newest.Time
			}
		}
	}
	return rows.Err()
}

// MailRuleAgeCheck is a check of an account's mail against its owner's rules
// on age, as far as it has come. Now is when it started.
type MailRuleAgeCheck struct {
	Now time.Time
	// Done is set once all the mail was looked at.
	Done bool
	// Changed and Failed count the messages rules changed and failed to.
	Changed int
	Failed  int

	at       mailRuleAgeCursor
	recorded int
	// more counts, by rule, the messages changed after the first ones, which
	// the activity has one by one.
	more map[string]int
}

// CheckMailRuleAges does the next step of a check: it looks at up to limit
// messages old enough for one of the owner's rules on age and applies those
// rules to them, in their order. Rules without an age condition take no part.
// Messages in skip are left alone. It returns the folders that changed.
func (db *DB) CheckMailRuleAges(ctx context.Context, accountID string, check *MailRuleAgeCheck, skip map[int64]bool, limit int) ([]FolderRef, error) {
	runner, err := db.newMailRuleRunner(ctx, accountID, nil)
	if err != nil {
		return nil, err
	}
	if runner != nil {
		runner.rules = slices.DeleteFunc(runner.rules, func(rule *mailrules.Rule) bool { return !rule.HasAge() })
	}
	if runner == nil || len(runner.rules) == 0 {
		check.Done = true
		return nil, nil
	}
	runner.now, runner.aged, runner.applied, runner.quietFailures = check.Now, true, map[string]int{}, true
	ids, next, done, err := runner.oldMail(ctx, runner.agedFolders(), check.at, limit)
	if err != nil {
		return nil, fmt.Errorf("find old mail: %w", err)
	}
	messages, err := runner.loadMessages(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("load old mail: %w", err)
	}
	outcome := newMailRuleOutcome()
	defer func() {
		if runner.transfers {
			announceMailRuleTransfers(runner.owner)
		}
		if runner.recorded {
			if err := pruneMailRuleRuns(ctx, db.Write(), runner.owner); err != nil {
				log.Printf("mail rules: prune activity of %s: %v", accountID, err)
			}
		}
	}()
	for _, id := range ids {
		m := messages[id]
		if skip[id] || !slices.ContainsFunc(runner.rules, func(rule *mailrules.Rule) bool { return runner.wouldChange(rule, m, "") }) {
			continue
		}
		runner.quiet = check.recorded >= mailRuleAgeEntries
		failed := runner.failed
		clear(runner.applied)
		result, err := runner.run(ctx, id, "", models.MailRuleTriggerSchedule)
		if err != nil {
			return refsOf(accountID, outcome), err
		}
		outcome.add(result)
		check.Failed += runner.failed - failed
		if !runner.quiet {
			check.recorded += runner.failed - failed
		}
		if len(runner.applied) > 0 {
			check.Changed++
		}
		for ruleID := range runner.applied {
			if !runner.quiet {
				check.recorded++
				continue
			}
			if check.more == nil {
				check.more = map[string]int{}
			}
			check.more[ruleID]++
		}
	}
	check.at, check.Done = next, done
	if done {
		for ruleID, n := range check.more {
			detail := mailrules.EncodeNotes(mailrules.CountNote("more_checked", n))
			if err := db.RecordMailRuleRunSummary(ctx, runner.owner, ruleID, accountID, models.MailRuleTriggerSchedule, detail, n); err != nil {
				return refsOf(accountID, outcome), err
			}
		}
	}
	return refsOf(accountID, outcome), nil
}

// MailRuleAgeScan is a look through the mail the daily check would for one
// rule, as far as it has come. The zero value starts.
type MailRuleAgeScan struct {
	account string
	at      mailRuleAgeCursor
	started bool
	found   map[int64]bool
}

// ScanMailRuleAges looks at the next limit messages that are old enough for a
// rule on age, turned on or not, in every account it is for, and finds those
// the daily check would change, without changing them. Accounts allow refuses
// are left out, when allow is set.
func (db *DB) ScanMailRuleAges(ctx context.Context, userID, ruleID string, allow func(accountID string) bool, scan *MailRuleAgeScan, limit int) (MailRuleScanStep, error) {
	step := MailRuleScanStep{Matches: []int64{}, Done: true}
	_, targets, err := db.mailRuleRunTargets(ctx, userID, ruleID, MailRuleRunScope{Aged: true}, allow)
	if err != nil {
		return step, err
	}
	accounts := make([]string, 0, len(targets))
	for account := range targets {
		accounts = append(accounts, account)
	}
	slices.Sort(accounts)
	if !scan.started {
		scan.started, scan.found = true, map[int64]bool{}
		for _, account := range accounts {
			runner := targets[account].runner
			count, err := runner.countOldMail(ctx, runner.agedFolders())
			if err != nil {
				return step, err
			}
			step.Total += count
		}
	}
	for _, account := range accounts {
		if account < scan.account {
			continue
		}
		if account != scan.account {
			scan.account, scan.at = account, mailRuleAgeCursor{}
		}
		runner := targets[account].runner
		ids, next, done, err := runner.oldMail(ctx, runner.agedFolders(), scan.at, limit-step.Scanned)
		if err != nil {
			return step, err
		}
		messages, err := runner.loadMessages(ctx, ids)
		if err != nil {
			return step, err
		}
		step.Scanned += len(ids)
		scan.at = next
		for _, id := range ids {
			// A message in several folders comes up in each.
			if !scan.found[id] && runner.wouldChange(runner.rules[0], messages[id], "") {
				scan.found[id] = true
				step.Matches = append(step.Matches, id)
			}
		}
		if !done || step.Scanned >= limit {
			step.Done = false
			return step, nil
		}
	}
	return step, nil
}

func refsOf(accountID string, outcome MailRuleOutcome) []FolderRef {
	refs := make([]FolderRef, 0, len(outcome.Folders))
	for folderID := range outcome.Folders {
		refs = append(refs, FolderRef{AccountID: accountID, FolderID: folderID})
	}
	return refs
}
