package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
// Only that content is removed again when the level no longer keeps it;
// what people open stays, as it always has.
const keptAheadTableSQL = `CREATE TABLE IF NOT EXISTS kept_ahead_messages (
    message_id INTEGER PRIMARY KEY REFERENCES messages(id) ON DELETE CASCADE,
    account_id TEXT NOT NULL REFERENCES accounts(id) ON DELETE CASCADE
)`

const keptAheadIndexSQL = `CREATE INDEX IF NOT EXISTS idx_kept_ahead_messages_account
    ON kept_ahead_messages(account_id)`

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

// SetAccountKeepContentGuarded sets how much of one of the owner's accounts is
// kept on disk. A level Gofer doesn't offer is ErrKeepContentInvalid; an
// unknown account, Local folders, whose mail is only on disk, or an account
// with contacts and calendars only, which has no mail, is sql.ErrNoRows.
func (db *DB) SetAccountKeepContentGuarded(ctx context.Context, userID, accountID string, level models.KeepContent, guard func(*sql.Tx) error) error {
	if _, ok := models.ParseKeepContent(string(level)); !ok {
		return ErrKeepContentInvalid
	}
	return db.updateAccountGuarded(ctx, guard, `UPDATE accounts SET keep_content = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND user_id = ? AND provider NOT IN (?, ?) AND COALESCE(is_deleting, 0) = 0`, string(level), accountID, userID, localProvider, providers.ProviderDAV)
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

// MessageToKeep is a message whose content an account's level keeps.
type MessageToKeep struct {
	ID int64
	// Opened is set when part of its content is already on disk, so the
	// person has read it before: downloading the rest doesn't make it mail
	// Gofer downloaded on its own.
	Opened bool
}

// contentOnDiskSQL is true for a message, aliased m, with any of its content
// on disk: its original, or only its body, as a message opened without
// downloading its original has.
const contentOnDiskSQL = `(COALESCE(m.raw_path, '') != '' OR COALESCE(m.body_text_path, '') != '' OR COALESCE(m.body_html_path, '') != '')`

// MessagesToKeep returns up to limit messages of an account that its level
// keeps but whose content isn't on disk yet, newest first: received since
// since (all mail when it is zero), at most maxBytes big as the server
// reported their size (any size when it is 0), and not waiting to be tried
// again after a failure at now.
func (db *DB) MessagesToKeep(ctx context.Context, accountID string, since time.Time, maxBytes int64, now time.Time, limit int) ([]MessageToKeep, error) {
	from := ""
	if !since.IsZero() {
		from = keptContentTime(since)
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT m.id, COALESCE(m.body_text_path, m.body_html_path, '') != '' FROM messages m
		WHERE `+keptContentWantedSQL+` AND NOT `+keptContentStoredSQL+`
		AND (? = 0 OR m.size_bytes <= ?)
		AND NOT EXISTS (SELECT 1 FROM kept_content_failures k WHERE k.message_id = m.id AND k.retry_at > ?)
		ORDER BY COALESCE(m.date_received, m.date_sent, m.created_at) DESC, m.id DESC
		LIMIT ?`, accountID, from, from, maxBytes, maxBytes, keptContentTime(now), limit)
	if err != nil {
		return nil, fmt.Errorf("list messages to keep: %w", err)
	}
	defer rows.Close()
	var messages []MessageToKeep
	for rows.Next() {
		var m MessageToKeep
		if err := rows.Scan(&m.ID, &m.Opened); err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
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
func (db *DB) MarkKeptAhead(ctx context.Context, accountID string, messageID int64) error {
	_, err := db.Write().ExecContext(ctx, `INSERT OR IGNORE INTO kept_ahead_messages(message_id, account_id)
		SELECT id, account_id FROM messages WHERE id = ? AND account_id = ?`, messageID, accountID)
	if err != nil {
		return fmt.Errorf("list mail downloaded ahead: %w", err)
	}
	return nil
}

// ForgetKeptAhead takes an opened message off the list of mail Gofer
// downloaded on its own: from now on it is the person's and stays. It only
// writes when the message is listed, since it runs on every open.
func (db *DB) ForgetKeptAhead(ctx context.Context, messageID int64) error {
	var listed bool
	if err := db.Read().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM kept_ahead_messages WHERE message_id = ?)`, messageID).Scan(&listed); err != nil {
		return err
	}
	if !listed {
		return nil
	}
	_, err := db.Write().ExecContext(ctx, `DELETE FROM kept_ahead_messages WHERE message_id = ?`, messageID)
	return err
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

// RemoveKeptAheadContent takes the content of messages Gofer downloaded on
// its own off an account: their bodies, original and attachments, and their
// text from search. The messages stay in their folders as before they were
// downloaded, and the files go with the next file cleanup. A message that
// was opened, is a draft or waits to be sent in the meantime is left alone.
// It returns how many messages it changed.
func (db *DB) RemoveKeptAheadContent(ctx context.Context, accountID string, messageIDs []int64) (int, error) {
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
		var listed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM kept_ahead_messages k JOIN messages m ON m.id = k.message_id
			WHERE k.message_id = ? AND k.account_id = ? AND m.account_id = k.account_id AND `+keptAheadRemovableSQL+`)`, id, accountID).Scan(&listed); err != nil {
			return 0, err
		}
		if !listed {
			continue
		}
		for _, statement := range []string{
			`UPDATE messages SET body_text_path = NULL, body_html_path = NULL, body_html_original_path = NULL, raw_path = NULL, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
			`DELETE FROM attachments WHERE message_id = ?`,
			`DELETE FROM kept_ahead_messages WHERE message_id = ?`,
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
