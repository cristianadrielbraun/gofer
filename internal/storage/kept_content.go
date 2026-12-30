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

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// An account can have Gofer download its mail ahead of time and keep it on
// disk: the last 30, 90 or 365 days of it, or all of it. accounts.keep_content
// holds the level and folders.keep_content each folder's own choice; see
// models.KeepContent. kept_content_failures remembers the messages that could
// not be downloaded, so they are tried again later and not on every pass.

const keptContentFailuresTableSQL = `CREATE TABLE IF NOT EXISTS kept_content_failures (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    retry_at DATETIME NOT NULL
)`

const keptContentFailuresIndexSQL = `CREATE INDEX IF NOT EXISTS idx_kept_content_failures_account
    ON kept_content_failures(account_id, retry_at)`

// keptAheadTableSQL lists the messages whose content Gofer downloaded on its
// own because of their account's level, and the person hasn't opened since.
// Only that content is removed again when the level no longer keeps it; what
// people open stays as long as accounts.keep_opened says.
const keptAheadTableSQL = `CREATE TABLE IF NOT EXISTS kept_ahead_messages (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE
)`

const keptAheadIndexSQL = `CREATE INDEX IF NOT EXISTS idx_kept_ahead_messages_account
    ON kept_ahead_messages(account_id)`

// openedMessagesTableSQL dates the content on disk that kept_ahead_messages
// doesn't list: opened_at is when the person last opened the message. With
// found set they never did, as far as Gofer knows, and opened_at is when
// Gofer first noticed the content, saved for example because the pointer
// rested on the message or because Gofer sent it. An account whose
// keep_opened isn't "always" removes content by these dates.
const openedMessagesTableSQL = `CREATE TABLE IF NOT EXISTS opened_messages (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    opened_at DATETIME NOT NULL,
    found INTEGER NOT NULL DEFAULT 0
)`

const openedMessagesIndexSQL = `CREATE INDEX IF NOT EXISTS idx_opened_messages_account
    ON opened_messages(account_id, opened_at)`

// folderKeepPresetsTableSQL holds folders' choices about keeping their mail
// that a profile import brought before the account's first sync found the
// folders. A folder is named as mail rules name it: by its name on the
// server, or its name in Gofer when it has none. A choice is given to its
// folder, and removed here, once the folder is synced.
const folderKeepPresetsTableSQL = `CREATE TABLE IF NOT EXISTS folder_keep_content_presets (
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    folder TEXT NOT NULL,
    keep_content TEXT NOT NULL,
    PRIMARY KEY (account_id, folder)
)`

// folderKeepNameSQL is how a folder is named in a profile, as mail rules
// name it.
const folderKeepNameSQL = `COALESCE(NULLIF(f.remote_id, ''), f.name)`

// ErrKeepContentInvalid is a level or folder choice Gofer doesn't offer.
var ErrKeepContentInvalid = errors.New("not a way of keeping mail")

// migrateV167ToV168 adds how much of each account's mail is kept on disk, each
// folder's own choice, and the downloads that failed. Every account starts at
// "when opened", which is how Gofer kept mail before.
func migrateV167ToV168(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 168 {
		return nil
	}
	for _, table := range []string{"accounts", "folders"} {
		exists, err := tableExistsTx(tx, table)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		present, err := columnExistsTx(tx, table, "keep_content")
		if err != nil {
			return err
		}
		if !present {
			if _, err := tx.Exec(`ALTER TABLE ` + table + ` ADD COLUMN keep_content TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	messages, err := tableExistsTx(tx, "messages")
	if err != nil {
		return err
	}
	accounts, err := tableExistsTx(tx, "accounts")
	if err != nil {
		return err
	}
	if messages && accounts {
		for _, statement := range []string{keptContentFailuresTableSQL, keptContentFailuresIndexSQL} {
			if _, err := tx.Exec(statement); err != nil {
				return err
			}
		}
	}
	if err := markSchemaVersion(tx, 168); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateV168ToV169 adds the list of messages Gofer downloaded on its own to
// keep them. Nothing was downloaded that way before, so it starts empty.
func migrateV168ToV169(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 169 {
		return nil
	}
	messages, err := tableExistsTx(tx, "messages")
	if err != nil {
		return err
	}
	accounts, err := tableExistsTx(tx, "accounts")
	if err != nil {
		return err
	}
	if messages && accounts {
		for _, statement := range []string{keptAheadTableSQL, keptAheadIndexSQL} {
			if _, err := tx.Exec(statement); err != nil {
				return err
			}
		}
	}
	if err := markSchemaVersion(tx, 169); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateV169ToV170 adds the folder choices waiting for their folders,
// none at first.
func migrateV169ToV170(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 170 {
		return nil
	}
	accounts, err := tableExistsTx(tx, "accounts")
	if err != nil {
		return err
	}
	if accounts {
		if _, err := tx.Exec(folderKeepPresetsTableSQL); err != nil {
			return err
		}
	}
	if err := markSchemaVersion(tx, 170); err != nil {
		return err
	}
	return tx.Commit()
}

// openedMigrationBatch is how many messages the migration looks at between
// progress lines.
const openedMigrationBatch = 5000

// migrateV170ToV171 adds how long opened mail stays on disk, which is always
// for every account, and when mail was last opened. That wasn't recorded
// before, so mail already on disk counts as opened now: an account that
// removes opened mail waits its whole period from the upgrade on.
func migrateV170ToV171(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 171 {
		return nil
	}
	if err := addOpenedMailTx(tx); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 171); err != nil {
		return err
	}
	return tx.Commit()
}

func addOpenedMailTx(tx *sql.Tx) error {
	accounts, err := tableExistsTx(tx, "accounts")
	if err != nil {
		return err
	}
	if accounts {
		present, err := columnExistsTx(tx, "accounts", "keep_opened")
		if err != nil {
			return err
		}
		if !present {
			if _, err := tx.Exec(`ALTER TABLE accounts ADD COLUMN keep_opened TEXT NOT NULL DEFAULT ''`); err != nil {
				return err
			}
		}
	}
	messages, err := tableExistsTx(tx, "messages")
	if err != nil {
		return err
	}
	if messages && accounts {
		for _, statement := range []string{openedMessagesTableSQL, openedMessagesIndexSQL} {
			if _, err := tx.Exec(statement); err != nil {
				return err
			}
		}
		return dateOpenedMessagesTx(tx, time.Now())
	}
	return nil
}

// dateOpenedMessagesTx dates the mail on disk that the person opened before
// Gofer recorded when: all of it but what Gofer downloaded on its own.
func dateOpenedMessagesTx(tx *sql.Tx, now time.Time) error {
	// Very old databases tested for upgrades lack some of these.
	for _, column := range []struct{ table, name string }{
		{"messages", "account_id"}, {"messages", "raw_path"}, {"messages", "body_text_path"}, {"messages", "body_html_path"},
		{"accounts", "provider"}, {"kept_ahead_messages", "message_id"},
	} {
		ok, err := columnExistsTx(tx, column.table, column.name)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	var total, last int64
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MIN(id), 1) - 1 FROM messages`).Scan(&total, &last); err != nil {
		return err
	}
	started := time.Now()
	var checked, dated int64
	for {
		var upTo sql.NullInt64
		var count int64
		if err := tx.QueryRow(`SELECT MAX(id), COUNT(*) FROM (SELECT id FROM messages WHERE id > ? ORDER BY id LIMIT ?)`, last, openedMigrationBatch).Scan(&upTo, &count); err != nil {
			return err
		}
		if !upTo.Valid {
			break
		}
		result, err := tx.Exec(`INSERT OR IGNORE INTO opened_messages(message_id, account_id, opened_at)
			SELECT m.id, m.account_id, ? FROM messages m JOIN accounts a ON a.id = m.account_id
			WHERE m.id > ? AND m.id <= ? AND a.provider != ? AND `+contentOnDiskSQL+`
			AND NOT EXISTS (SELECT 1 FROM kept_ahead_messages k WHERE k.message_id = m.id)`,
			keptContentTime(now), last, upTo.Int64, localProvider)
		if err != nil {
			return fmt.Errorf("date opened mail: %w", err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		last = upTo.Int64
		checked += count
		dated += changed
		log.Printf("storage: schema 171: checked %d/%d messages for mail on disk", checked, total)
	}
	if total > 0 {
		log.Printf("storage: schema 171: dated %d messages on disk, done in %s", dated, time.Since(started).Round(time.Millisecond))
	}
	return nil
}

// AccountKeepContent is how much of one of the owner's accounts is kept on
// disk. An unknown account is sql.ErrNoRows.
func (db *DB) AccountKeepContent(ctx context.Context, userID, accountID string) (models.KeepContent, error) {
	var stored string
	if err := db.Read().QueryRowContext(ctx, `SELECT keep_content FROM accounts
		WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`, accountID, userID).Scan(&stored); err != nil {
		return models.KeepContentWhenOpened, err
	}
	// A value Gofer doesn't know keeps mail as before rather than more.
	level, _ := models.ParseKeepContent(stored)
	return level, nil
}

// AccountKeepOpened is how long mail opened in one of the owner's accounts
// stays on disk. An unknown account is sql.ErrNoRows.
func (db *DB) AccountKeepOpened(ctx context.Context, userID, accountID string) (models.KeepOpened, error) {
	var stored string
	if err := db.Read().QueryRowContext(ctx, `SELECT keep_opened FROM accounts
		WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`, accountID, userID).Scan(&stored); err != nil {
		return models.KeepOpenedAlways, err
	}
	// A value Gofer doesn't know removes nothing.
	choice, _ := models.ParseKeepOpened(stored)
	return choice, nil
}

// KeepMailChange is what to change about the mail of an account kept on
// disk. A nil field stays as it is.
type KeepMailChange struct {
	Level  *models.KeepContent
	Opened *models.KeepOpened
}

// SetAccountKeepMailGuarded sets how much of one of the owner's accounts is
// kept on disk and how long opened mail stays. A choice Gofer doesn't offer is
// ErrKeepContentInvalid; an unknown account, Local folders, whose mail is
// only on disk, or an account with contacts and calendars only, which has no
// mail, is sql.ErrNoRows.
func (db *DB) SetAccountKeepMailGuarded(ctx context.Context, userID, accountID string, change KeepMailChange, guard func(*sql.Tx) error) error {
	var level, opened sql.NullString
	if change.Level != nil {
		if _, ok := models.ParseKeepContent(string(*change.Level)); !ok {
			return ErrKeepContentInvalid
		}
		level = sql.NullString{String: string(*change.Level), Valid: true}
	}
	if change.Opened != nil {
		if _, ok := models.ParseKeepOpened(string(*change.Opened)); !ok {
			return ErrKeepContentInvalid
		}
		opened = sql.NullString{String: string(*change.Opened), Valid: true}
	}
	return db.updateAccountGuarded(ctx, guard, `UPDATE accounts SET keep_content = COALESCE(?, keep_content),
		keep_opened = COALESCE(?, keep_opened), updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND user_id = ? AND provider NOT IN (?, ?) AND COALESCE(is_deleting, 0) = 0`, level, opened, accountID, userID, localProvider, providers.ProviderDAV)
}

// SetFolderKeepContent sets a folder's own choice about keeping its mail.
// The folder must belong to the owner's account accountID, other than Local
// folders; otherwise it is sql.ErrNoRows. A choice Gofer doesn't offer is
// ErrKeepContentInvalid.
func (db *DB) SetFolderKeepContent(ctx context.Context, userID, accountID, folderID string, choice models.FolderKeepContent) error {
	if _, ok := models.ParseFolderKeepContent(string(choice)); !ok {
		return ErrKeepContentInvalid
	}
	result, err := db.Write().ExecContext(ctx, `UPDATE folders SET keep_content = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND account_id = ? AND account_id IN (SELECT id FROM accounts WHERE user_id = ? AND provider != ? AND COALESCE(is_deleting, 0) = 0)`,
		string(choice), folderID, accountID, userID, localProvider)
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil {
		return err
	} else if changed == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// FolderKeepContent is a folder's own choice about keeping its mail. The
// folder must belong to one of the owner's accounts; otherwise it is
// sql.ErrNoRows.
func (db *DB) FolderKeepContent(ctx context.Context, userID, folderID string) (models.FolderKeepContent, error) {
	var stored string
	if err := db.Read().QueryRowContext(ctx, `SELECT f.keep_content FROM folders f JOIN accounts a ON a.id = f.account_id
		WHERE f.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`, folderID, userID).Scan(&stored); err != nil {
		return models.FolderKeepContentAccount, err
	}
	choice, _ := models.ParseFolderKeepContent(stored)
	return choice, nil
}

// keptContentTime is how dates are compared with messages.date_received and
// kept_content_failures.retry_at, which hold UTC text.
func keptContentTime(at time.Time) string {
	return at.UTC().Format("2006-01-02 15:04:05")
}

// keptContentFolderSQL selects the folders, aliased f, whose mail is kept
// when their account keeps mail: those switched on, and those following the
// account except Spam and Trash.
const keptContentFolderSQL = `(f.keep_content = 'on' OR (f.keep_content = '' AND f.role NOT IN ('spam', 'junk', 'trash') AND f.shared_role NOT IN ('spam', 'junk', 'trash')))`

// keptContentWantedSQL selects the messages, aliased m, of account ? that its
// level keeps: in a folder that keeps mail and received since ?, or any time
// when that is empty.
const keptContentWantedSQL = `m.account_id = ?
	AND EXISTS (SELECT 1 FROM message_folder_state ms JOIN folders f ON f.id = ms.folder_id
		WHERE ms.message_id = m.id AND ms.is_deleted = 0 AND f.account_id = m.account_id AND ` + keptContentFolderSQL + `)
	AND (? = '' OR COALESCE(m.date_received, m.date_sent, m.created_at) >= ?)`

// keptContentStoredSQL is true for a message, aliased m, whose original is
// on disk; its bodies and attachments come from it.
const keptContentStoredSQL = `COALESCE(m.raw_path, '') != ''`

// contentOnDiskSQL is true for a message, aliased m, with any of its content
// on disk: its original, or only its body, as a message opened without
// downloading its original has.
const contentOnDiskSQL = `(COALESCE(m.raw_path, '') != '' OR COALESCE(m.body_text_path, '') != '' OR COALESCE(m.body_html_path, '') != '')`

// MessagesToKeep returns up to limit messages of an account that its level
// keeps but whose content isn't on disk yet, newest first: received since
// since (all mail when it is zero), at most maxBytes big as the server
// reported their size (any size when it is 0), and not waiting to be tried
// again after a failure at now.
func (db *DB) MessagesToKeep(ctx context.Context, accountID string, since time.Time, maxBytes int64, now time.Time, limit int) ([]int64, error) {
	from := ""
	if !since.IsZero() {
		from = keptContentTime(since)
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT m.id FROM messages m
		WHERE `+keptContentWantedSQL+` AND NOT `+keptContentStoredSQL+`
		AND (? = 0 OR m.size_bytes <= ?)
		AND NOT EXISTS (SELECT 1 FROM kept_content_failures k WHERE k.message_id = m.id AND k.retry_at > ?)
		ORDER BY COALESCE(m.date_received, m.date_sent, m.created_at) DESC, m.id DESC
		LIMIT ?`, accountID, from, from, maxBytes, maxBytes, keptContentTime(now), limit)
	if err != nil {
		return nil, fmt.Errorf("list messages to keep: %w", err)
	}
	return scanMessageIDs(rows)
}

func scanMessageIDs(rows *sql.Rows) ([]int64, error) {
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// KeptContentProgress is how far keeping an account's mail has come.
type KeptContentProgress struct {
	// Kept and Wanted count the messages the level keeps that are on disk,
	// and all of them up to the size limit; the bytes are their sizes as
	// the server reported them.
	Kept, Wanted           int
	KeptBytes, WantedBytes int64
	// TooBig counts the messages over the size limit, which aren't
	// downloaded on their own.
	TooBig int
	// Failed counts the messages whose download failed and waits to be
	// tried again.
	Failed int
}

// Done reports whether every message the level keeps, up to the size limit,
// is on disk.
func (p KeptContentProgress) Done() bool { return p.Kept >= p.Wanted }

// KeptContentProgress counts how much of what an account's level keeps is on
// disk, for mail received since since (all mail when zero) and a size limit
// of maxBytes (none when 0).
func (db *DB) KeptContentProgress(ctx context.Context, accountID string, since time.Time, maxBytes int64) (KeptContentProgress, error) {
	from := ""
	if !since.IsZero() {
		from = keptContentTime(since)
	}
	var p KeptContentProgress
	err := db.Read().QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN fits AND stored THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN fits THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN fits AND stored THEN size ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN fits THEN size ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN NOT fits AND NOT stored THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN fits AND NOT stored AND failed THEN 1 ELSE 0 END), 0)
		FROM (SELECT `+keptContentStoredSQL+` AS stored, m.size_bytes AS size,
			(? = 0 OR m.size_bytes <= ?) AS fits,
			EXISTS (SELECT 1 FROM kept_content_failures k WHERE k.message_id = m.id) AS failed
			FROM messages m WHERE `+keptContentWantedSQL+`)`,
		maxBytes, maxBytes, accountID, from, from).Scan(&p.Kept, &p.Wanted, &p.KeptBytes, &p.WantedBytes, &p.TooBig, &p.Failed)
	if err != nil {
		return KeptContentProgress{}, fmt.Errorf("count kept mail: %w", err)
	}
	return p, nil
}

// RecordKeptContentFailure remembers that a message of an account couldn't
// be downloaded, with why, and when to try it again: retryAt gets how many
// times it has failed so far, this time included.
func (db *DB) RecordKeptContentFailure(ctx context.Context, accountID string, messageID int64, reason string, retryAt func(attempts int) time.Time) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var attempts int
	if err := tx.QueryRowContext(ctx, `SELECT attempts FROM kept_content_failures WHERE message_id = ?`, messageID).Scan(&attempts); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	attempts++
	if _, err := tx.ExecContext(ctx, `INSERT INTO kept_content_failures(message_id, account_id, attempts, last_error, retry_at)
		SELECT id, account_id, ?, ?, ? FROM messages WHERE id = ? AND account_id = ?
		ON CONFLICT(message_id) DO UPDATE SET attempts = excluded.attempts, last_error = excluded.last_error, retry_at = excluded.retry_at`,
		attempts, reason, keptContentTime(retryAt(attempts)), messageID, accountID); err != nil {
		return fmt.Errorf("record kept mail failure: %w", err)
	}
	return tx.Commit()
}

// ForgetKeptContentFailure forgets a message's failed downloads, once it is
// on disk or should be tried again now.
func (db *DB) ForgetKeptContentFailure(ctx context.Context, messageID int64) error {
	_, err := db.Write().ExecContext(ctx, `DELETE FROM kept_content_failures WHERE message_id = ?`, messageID)
	return err
}

// MarkKeptAhead lists a message of an account as downloaded by Gofer on its
// own, so its content can be removed again when the level no longer keeps it.
// A message the person opened isn't listed: it is theirs, also when they
// opened it while Gofer was downloading it.
func (db *DB) MarkKeptAhead(ctx context.Context, accountID string, messageID int64) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM opened_messages WHERE message_id = ? AND account_id = ? AND found = 1`, messageID, accountID); err != nil {
		return fmt.Errorf("list mail downloaded ahead: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO kept_ahead_messages(message_id, account_id)
		SELECT m.id, m.account_id FROM messages m WHERE m.id = ? AND m.account_id = ?
		AND NOT EXISTS (SELECT 1 FROM opened_messages op WHERE op.message_id = m.id)`, messageID, accountID); err != nil {
		return fmt.Errorf("list mail downloaded ahead: %w", err)
	}
	return tx.Commit()
}

// openedAgainAfter is how old the date a message was last opened must be
// before opening it again writes a new one. Mail stays for at least 30 days,
// so a day more or less doesn't matter, and most opens only read.
const openedAgainAfter = 24 * time.Hour

// MarkOpened records that the person opened a message at now, and takes it
// off the list of mail Gofer downloaded on its own: from now on it is theirs
// and stays as long as its account keeps opened mail. Local folders keep all
// their mail, so nothing is recorded for them.
func (db *DB) MarkOpened(ctx context.Context, messageID int64, now time.Time) error {
	var recorded bool
	err := db.Read().QueryRowContext(ctx, `SELECT a.provider = ? OR (
			NOT EXISTS (SELECT 1 FROM kept_ahead_messages k WHERE k.message_id = m.id)
			AND EXISTS (SELECT 1 FROM opened_messages op WHERE op.message_id = m.id AND op.found = 0 AND op.opened_at > ?))
		FROM messages m JOIN accounts a ON a.id = m.account_id WHERE m.id = ?`,
		localProvider, keptContentTime(now.Add(-openedAgainAfter)), messageID).Scan(&recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read when a message was opened: %w", err)
	}
	if recorded {
		return nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM kept_ahead_messages WHERE message_id = ?`, messageID); err != nil {
		return fmt.Errorf("record an opened message: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO opened_messages(message_id, account_id, opened_at)
		SELECT id, account_id, ? FROM messages WHERE id = ?
		ON CONFLICT(message_id) DO UPDATE SET opened_at = excluded.opened_at, found = 0`, keptContentTime(now), messageID); err != nil {
		return fmt.Errorf("record an opened message: %w", err)
	}
	return tx.Commit()
}

// keptAheadRemovableSQL leaves out messages, aliased m, whose content must
// stay whatever the level: drafts, and mail waiting to be sent.
const keptAheadRemovableSQL = `NOT EXISTS (SELECT 1 FROM message_folder_state ms JOIN folders f ON f.id = ms.folder_id
		WHERE ms.message_id = m.id AND (ms.is_draft = 1 OR f.role = 'drafts'))
	AND NOT EXISTS (SELECT 1 FROM outgoing_sends o WHERE o.message_id = m.id)
	AND NOT EXISTS (SELECT 1 FROM imap_draft_states d WHERE d.local_message_id = m.id)`

// KeptAheadToRemove returns up to limit messages of an account whose content
// Gofer downloaded on its own and level, at now, no longer keeps: outside
// its window or in a folder that doesn't keep mail, or all of them when the
// level keeps mail only when opened. Drafts and mail waiting to be sent are
// never returned.
func (db *DB) KeptAheadToRemove(ctx context.Context, accountID string, level models.KeepContent, now time.Time, limit int) ([]int64, error) {
	query := `SELECT m.id FROM kept_ahead_messages k JOIN messages m ON m.id = k.message_id
		WHERE k.account_id = ? AND m.account_id = k.account_id AND ` + keptAheadRemovableSQL
	args := []any{accountID}
	if level.KeepsAhead() {
		from := ""
		if since := level.Since(now); !since.IsZero() {
			from = keptContentTime(since)
		}
		query += ` AND NOT (` + keptContentWantedSQL + `)`
		args = append(args, accountID, from, from)
	}
	rows, err := db.Read().QueryContext(ctx, query+` ORDER BY m.id LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list mail to remove from disk: %w", err)
	}
	return scanMessageIDs(rows)
}

// RemoveKeptAheadContent takes the content of messages Gofer downloaded on
// its own off an account: their bodies, original and attachments, and their
// text from search. The messages stay in their folders as before they were
// downloaded, and the files go with the next file cleanup. A message that
// was opened, is a draft or waits to be sent in the meantime is left alone.
// It returns how many messages it changed.
func (db *DB) RemoveKeptAheadContent(ctx context.Context, accountID string, messageIDs []int64) (int, error) {
	return db.removeContent(ctx, messageIDs, `FROM kept_ahead_messages k JOIN messages m ON m.id = k.message_id
		WHERE k.account_id = ? AND m.account_id = k.account_id AND `+keptAheadRemovableSQL, accountID)
}

// removeContent takes the content of those of the messages that removable
// still selects off the disk, and returns how many there were. removable is
// the FROM and WHERE of a query for messages, aliased m, with args.
func (db *DB) removeContent(ctx context.Context, messageIDs []int64, removable string, args ...any) (int, error) {
	if len(messageIDs) == 0 {
		return 0, nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var removed []int64
	for _, id := range messageIDs {
		var still bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 `+removable+` AND m.id = ?)`, append(slices.Clone(args), id)...).Scan(&still); err != nil {
			return 0, err
		}
		if !still {
			continue
		}
		for _, statement := range []string{
			`UPDATE messages SET body_text_path = NULL, body_html_path = NULL, body_html_original_path = NULL, raw_path = NULL, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
			`DELETE FROM attachments WHERE message_id = ?`,
			`DELETE FROM kept_ahead_messages WHERE message_id = ?`,
			`DELETE FROM opened_messages WHERE message_id = ?`,
		} {
			if _, err := tx.ExecContext(ctx, statement, id); err != nil {
				return 0, fmt.Errorf("remove kept mail: %w", err)
			}
		}
		removed = append(removed, id)
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, removed); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(removed), nil
}

// undatedContentBatch bounds how long dating content holds the writer.
const undatedContentBatch = 1000

// DateFoundContent dates, at now, the content of an account's messages that is
// on disk without the person having opened them or Gofer having downloaded
// it to keep it, so that it can be removed after a while too. It only reads
// when there is none.
func (db *DB) DateFoundContent(ctx context.Context, accountID string, now time.Time) error {
	const undated = `FROM messages m WHERE m.account_id = ? AND ` + contentOnDiskSQL + `
		AND NOT EXISTS (SELECT 1 FROM opened_messages op WHERE op.message_id = m.id)
		AND NOT EXISTS (SELECT 1 FROM kept_ahead_messages k WHERE k.message_id = m.id)`
	var found bool
	if err := db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 `+undated+`)`, accountID).Scan(&found); err != nil {
		return fmt.Errorf("look for undated mail on disk: %w", err)
	}
	for found {
		result, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO opened_messages(message_id, account_id, opened_at, found)
			SELECT m.id, m.account_id, ?, 1 `+undated+` LIMIT ?`, keptContentTime(now), accountID, undatedContentBatch)
		if err != nil {
			return fmt.Errorf("date mail on disk: %w", err)
		}
		dated, err := result.RowsAffected()
		if err != nil {
			return err
		}
		found = dated == undatedContentBatch
	}
	return nil
}

// OpenedToRemove is which of an account's opened mail is removed from disk.
type OpenedToRemove struct {
	// Before is the time before which it was last opened.
	Before time.Time
	// Level keeps mail whenever it was opened: received since Since (all of
	// it when zero), up to MaxBytes a message (any size when 0), in a folder
	// that keeps mail.
	Level    models.KeepContent
	Since    time.Time
	MaxBytes int64
}

// openedRemovableSQL selects the messages of account ?, aliased m, that were
// last opened before ? and can be downloaded again. It leaves out drafts,
// mail waiting to be sent, starred mail and mail being moved or deleted.
//
// Only content the mail server can give back is removed: the account syncs
// without errors, and the message has an ID there, or for IMAP a UID in a
// folder whose UIDs are known to be current. Opening a message looks it up in
// any of its IMAP folders, so all of them must do.
const openedRemovableSQL = `FROM opened_messages op JOIN messages m ON m.id = op.message_id JOIN accounts a ON a.id = m.account_id
	WHERE op.account_id = ? AND m.account_id = op.account_id AND op.opened_at < ?
	AND a.email_sync_enabled = 1 AND COALESCE(a.email_sync_error, '') = '' AND COALESCE(a.is_deleting, 0) = 0
	AND ` + contentOnDiskSQL + ` AND ` + keptAheadRemovableSQL + `
	AND NOT EXISTS (SELECT 1 FROM message_folder_state ms WHERE ms.message_id = m.id AND ms.is_starred = 1)
	AND NOT EXISTS (SELECT 1 FROM message_mutations q WHERE q.message_id = m.id AND q.kind IN ('move', 'delete') AND q.status != 'applied')
	AND CASE a.provider
		WHEN 'imap' THEN EXISTS (SELECT 1 FROM message_folder_state ms WHERE ms.message_id = m.id AND ms.is_deleted = 0)
			AND NOT EXISTS (SELECT 1 FROM message_folder_state ms JOIN folders f ON f.id = ms.folder_id WHERE ms.message_id = m.id
				AND (ms.is_deleted = 1 OR COALESCE(ms.remote_uid, 0) <= 0 OR COALESCE(f.uid_validity, 0) = 0 OR COALESCE(f.remote_id, '') = ''))
		WHEN 'local' THEN 0
		ELSE EXISTS (SELECT 1 FROM message_folder_state ms WHERE ms.message_id = m.id AND ms.is_deleted = 0 AND COALESCE(ms.remote_message_id, '') != '')
	END`

// query completes openedRemovableSQL for the mail of an account that which
// selects, with its arguments.
func (which OpenedToRemove) query(accountID string) (string, []any) {
	query, args := openedRemovableSQL, []any{accountID, keptContentTime(which.Before)}
	if which.Level.KeepsAhead() {
		from := ""
		if !which.Since.IsZero() {
			from = keptContentTime(which.Since)
		}
		query += ` AND NOT (` + keptContentWantedSQL + ` AND (? = 0 OR m.size_bytes <= ?))`
		args = append(args, accountID, from, from, which.MaxBytes, which.MaxBytes)
	}
	return query, args
}

// RemoveOpenedContent takes the content of up to limit messages of an
// account that which selects off the disk, those opened longest ago first,
// and returns how many it changed. As with RemoveKeptAheadContent, the
// messages stay in their folders, and the files go with the next file
// cleanup. Starred mail, drafts, mail waiting to be sent, and mail that
// couldn't be downloaded again are left alone.
func (db *DB) RemoveOpenedContent(ctx context.Context, accountID string, which OpenedToRemove, limit int) (int, error) {
	query, args := which.query(accountID)
	rows, err := db.Read().QueryContext(ctx, `SELECT m.id `+query+` ORDER BY op.opened_at, m.id LIMIT ?`, append(slices.Clone(args), limit)...)
	if err != nil {
		return 0, fmt.Errorf("list opened mail to remove from disk: %w", err)
	}
	ids, err := scanMessageIDs(rows)
	if err != nil {
		return 0, fmt.Errorf("list opened mail to remove from disk: %w", err)
	}
	// Each is checked again as it is removed: it may have been opened,
	// starred or moved meanwhile.
	return db.removeContent(ctx, ids, query, args...)
}

// KeptContentEstimate is how much mail an account level would keep: the
// messages up to the size limit and their sizes as the server reported them.
type KeptContentEstimate struct {
	Level    models.KeepContent
	Messages int
	Bytes    int64
}

// KeptContentEstimates gives, for each level that keeps mail ahead of time,
// from the shortest window to everything, how much mail of an account it
// would keep at now, up to maxBytes a message (any size when it is 0).
func (db *DB) KeptContentEstimates(ctx context.Context, accountID string, now time.Time, maxBytes int64) ([]KeptContentEstimate, error) {
	levels := make([]models.KeepContent, 0, len(models.KeepContentDayChoices)+1)
	for _, days := range models.KeepContentDayChoices {
		levels = append(levels, models.KeepContentDays(days))
	}
	levels = append(levels, models.KeepContentAll)
	var columns []string
	var args []any
	for _, level := range levels {
		from := ""
		if since := level.Since(now); !since.IsZero() {
			from = keptContentTime(since)
		}
		columns = append(columns,
			`COALESCE(SUM(CASE WHEN ? = '' OR received >= ? THEN 1 ELSE 0 END), 0)`,
			`COALESCE(SUM(CASE WHEN ? = '' OR received >= ? THEN size ELSE 0 END), 0)`)
		args = append(args, from, from, from, from)
	}
	// Every level's window ends now, so the widest one selects the rows.
	args = append(args, maxBytes, maxBytes, accountID, "", "")
	row := db.Read().QueryRowContext(ctx, `SELECT `+strings.Join(columns, ", ")+`
		FROM (SELECT COALESCE(m.date_received, m.date_sent, m.created_at) AS received, m.size_bytes AS size
			FROM messages m WHERE (? = 0 OR m.size_bytes <= ?) AND `+keptContentWantedSQL+`)`, args...)
	estimates := make([]KeptContentEstimate, len(levels))
	targets := make([]any, 0, 2*len(levels))
	for i, level := range levels {
		estimates[i].Level = level
		targets = append(targets, &estimates[i].Messages, &estimates[i].Bytes)
	}
	if err := row.Scan(targets...); err != nil {
		return nil, fmt.Errorf("estimate kept mail: %w", err)
	}
	return estimates, nil
}

// ForgetKeptContentFailures forgets why an account's messages couldn't be
// downloaded, so the next run tries them all again now.
func (db *DB) ForgetKeptContentFailures(ctx context.Context, accountID string) error {
	_, err := db.Write().ExecContext(ctx, `DELETE FROM kept_content_failures WHERE account_id = ?`, accountID)
	return err
}

// FolderKeptContent counts, for each folder of an account, its mail received
// since since (all mail when zero) up to maxBytes a message (any size when
// it is 0), and how much of that is on disk, by messages and sizes, with
// the folder's own choice.
// Folders without mail are listed with zero counts.
func (db *DB) FolderKeptContent(ctx context.Context, accountID string, since time.Time, maxBytes int64) (map[string]models.FolderKept, error) {
	from := ""
	if !since.IsZero() {
		from = keptContentTime(since)
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT f.id, f.keep_content,
			COUNT(m.id), COALESCE(SUM(CASE WHEN `+keptContentStoredSQL+` THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(m.size_bytes), 0), COALESCE(SUM(CASE WHEN `+keptContentStoredSQL+` THEN m.size_bytes ELSE 0 END), 0)
		FROM folders f
		LEFT JOIN message_folder_state ms ON ms.folder_id = f.id AND ms.is_deleted = 0
		LEFT JOIN messages m ON m.id = ms.message_id AND m.account_id = f.account_id
			AND (? = 0 OR m.size_bytes <= ?)
			AND (? = '' OR COALESCE(m.date_received, m.date_sent, m.created_at) >= ?)
		WHERE f.account_id = ?
		GROUP BY f.id`, maxBytes, maxBytes, from, from, accountID)
	if err != nil {
		return nil, fmt.Errorf("count kept mail by folder: %w", err)
	}
	defer rows.Close()
	kept := make(map[string]models.FolderKept)
	for rows.Next() {
		var id, choice string
		var k models.FolderKept
		if err := rows.Scan(&id, &choice, &k.Wanted, &k.Kept, &k.WantedBytes, &k.KeptBytes); err != nil {
			return nil, err
		}
		k.Choice, _ = models.ParseFolderKeepContent(choice)
		kept[id] = k
	}
	return kept, rows.Err()
}

// FolderKeepContentChoices lists the folders of an account whose choice
// about keeping their mail differs from what their role does anyway, by
// their name in a profile, with the choices still waiting for their folders
// after an import.
func (db *DB) FolderKeepContentChoices(ctx context.Context, accountID string) (map[string]models.FolderKeepContent, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT folder, keep_content FROM folder_keep_content_presets WHERE account_id = ?
		UNION ALL
		SELECT `+folderKeepNameSQL+`, f.keep_content FROM folders f WHERE f.account_id = ? AND f.keep_content != ''`, accountID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	choices := map[string]models.FolderKeepContent{}
	for rows.Next() {
		var folder, stored string
		if err := rows.Scan(&folder, &stored); err != nil {
			return nil, err
		}
		if choice, ok := models.ParseFolderKeepContent(stored); ok && choice != models.FolderKeepContentAccount {
			choices[folder] = choice
		}
	}
	return choices, rows.Err()
}

// PresetFolderKeepContent gives an account the folders' choices about
// keeping their mail that a profile import brings, by their name in the
// profile, in place of the ones it had: every other folder goes back to
// what its role does. Each choice is given to its folder at once, or once a
// sync finds it. A choice Gofer doesn't offer is left out.
func (db *DB) PresetFolderKeepContent(ctx context.Context, accountID string, choices map[string]models.FolderKeepContent) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM folder_keep_content_presets WHERE account_id = ?`, accountID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE folders SET keep_content = '' WHERE account_id = ? AND keep_content != ''`, accountID); err != nil {
		return err
	}
	for folder, choice := range choices {
		if folder == "" || (choice != models.FolderKeepContentOn && choice != models.FolderKeepContentOff) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO folder_keep_content_presets(account_id, folder, keep_content) VALUES (?, ?, ?)
			ON CONFLICT(account_id, folder) DO UPDATE SET keep_content = excluded.keep_content`, accountID, folder, string(choice)); err != nil {
			return err
		}
	}
	if err := applyFolderKeepPresetsTx(ctx, tx, accountID); err != nil {
		return err
	}
	return tx.Commit()
}

// applyFolderKeepPresets gives synced folders the choices waiting for them.
// It only reads for an account with none waiting, so it costs a sync
// almost nothing.
func (db *DB) applyFolderKeepPresets(ctx context.Context, accountIDs []string) error {
	for _, accountID := range accountIDs {
		var waiting bool
		if err := db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM folder_keep_content_presets WHERE account_id = ?)`, accountID).Scan(&waiting); err != nil {
			return fmt.Errorf("folder choices waiting in %s: %w", accountID, err)
		}
		if !waiting {
			continue
		}
		tx, err := db.Write().BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if err := applyFolderKeepPresetsTx(ctx, tx, accountID); err != nil {
			tx.Rollback()
			return fmt.Errorf("give folder choices in %s: %w", accountID, err)
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func applyFolderKeepPresetsTx(ctx context.Context, tx *sql.Tx, accountID string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE folders AS f SET keep_content = p.keep_content
		FROM folder_keep_content_presets p
		WHERE f.account_id = ? AND p.account_id = f.account_id AND p.folder = `+folderKeepNameSQL, accountID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM folder_keep_content_presets
		WHERE account_id = ? AND folder IN (SELECT `+folderKeepNameSQL+` FROM folders f WHERE f.account_id = ?)`, accountID, accountID)
	return err
}

// KeepContentWantsMessage reports whether an account's level, whose period
// starts at since (all mail when zero), keeps a message: it is in a folder
// that keeps mail and at most maxBytes big (any size when 0).
func (db *DB) KeepContentWantsMessage(ctx context.Context, accountID string, msgID int64, since time.Time, maxBytes int64) (bool, error) {
	from := ""
	if !since.IsZero() {
		from = keptContentTime(since)
	}
	var wanted bool
	err := db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages m WHERE m.id = ? AND `+keptContentWantedSQL+`
		AND (? = 0 OR m.size_bytes <= ?))`, msgID, accountID, from, from, maxBytes, maxBytes).Scan(&wanted)
	return wanted, err
}
