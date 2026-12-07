package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"
)

// userHealthTableSQL is the table of health snapshots: one row per person,
// in the system database, with counts, times and sizes about their mail and
// never its content, correspondents, folder names or error text.
const userHealthTableSQL = `
CREATE TABLE IF NOT EXISTS user_health (
    user_id TEXT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    accounts INTEGER NOT NULL DEFAULT 0,
    accounts_failing INTEGER NOT NULL DEFAULT 0,
    last_sync_at DATETIME,
    refused_mailboxes INTEGER NOT NULL DEFAULT 0,
    outgoing_pending INTEGER NOT NULL DEFAULT 0,
    outgoing_failed INTEGER NOT NULL DEFAULT 0,
    mail_ops_pending INTEGER NOT NULL DEFAULT 0,
    mail_ops_failed INTEGER NOT NULL DEFAULT 0,
    contact_sync_errors INTEGER NOT NULL DEFAULT 0,
    calendar_sync_errors INTEGER NOT NULL DEFAULT 0,
    db_bytes INTEGER NOT NULL DEFAULT 0,
    file_bytes INTEGER NOT NULL DEFAULT 0,
    storage_at DATETIME,
    collected_at DATETIME,
    collect_failed_at DATETIME
);
`

// migrateV157ToV158 adds the health snapshots. The table starts empty: the
// health collector fills a row for everyone on its first run.
func migrateV157ToV158(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 158 {
		return nil
	}
	if _, err := tx.Exec(userHealthTableSQL); err != nil {
		return fmt.Errorf("create the health snapshots: %w", err)
	}
	if err := markSchemaVersion(tx, 158); err != nil {
		return err
	}
	return tx.Commit()
}

// UserHealth is one person's health snapshot. The counts and LastSyncAt
// come from their mail; DBBytes and FileBytes are what their data takes on
// disk, measured at StorageAt. CollectedAt is when the row was last written
// from their store, and CollectFailedAt when reading it last failed, which
// leaves the rest as it was.
type UserHealth struct {
	UserID             string
	Accounts           int
	AccountsFailing    int
	LastSyncAt         *time.Time
	RefusedMailboxes   int
	OutgoingPending    int
	OutgoingFailed     int
	MailOpsPending     int
	MailOpsFailed      int
	ContactSyncErrors  int
	CalendarSyncErrors int
	DBBytes            int64
	FileBytes          int64
	StorageAt          *time.Time
	CollectedAt        *time.Time
	CollectFailedAt    *time.Time
}

// UserHealthReading is what one person's store says about their health:
// the counts, the mailboxes the allowed mail lists check, the IDs of every
// account whose files are kept (Local folders too), and the size of their
// database file with its write-ahead log, 0 when they share one database.
type UserHealthReading struct {
	Health     UserHealth
	Mailboxes  []AdminMailbox
	AccountIDs []string
	DBBytes    int64
}

// readUserHealth reads owner's counts from db.
func (db *DB) readUserHealth(ctx context.Context, owner string) (UserHealthReading, error) {
	reading := UserHealthReading{Health: UserHealth{UserID: owner}}
	var err error
	if reading.Mailboxes, err = db.ListAdminMailboxes(ctx, owner); err != nil {
		return reading, fmt.Errorf("list mail accounts: %w", err)
	}
	health := &reading.Health
	health.Accounts = len(reading.Mailboxes)
	for _, mailbox := range reading.Mailboxes {
		if mailbox.SyncEnabled && mailbox.SyncError != "" {
			health.AccountsFailing++
		}
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT id FROM accounts WHERE user_id = ? AND COALESCE(is_deleting, 0) = 0`, owner)
	if err != nil {
		return reading, fmt.Errorf("list account IDs: %w", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return reading, err
		}
		reading.AccountIDs = append(reading.AccountIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return reading, err
	}
	var lastSync sql.NullString
	if err := db.Read().QueryRowContext(ctx, `
		SELECT
			(SELECT MAX(MAX(COALESCE(f.last_incremental_sync_at, ''), COALESCE(f.last_full_sync_at, '')))
				FROM folders f JOIN accounts a ON a.id = f.account_id
				WHERE a.user_id = ? AND a.provider != 'local' AND COALESCE(a.is_deleting, 0) = 0),
			(SELECT COUNT(*) FROM outgoing_sends o JOIN accounts a ON a.id = o.account_id
				WHERE a.user_id = ? AND o.status IN (?, ?)),
			(SELECT COUNT(*) FROM outgoing_sends o JOIN accounts a ON a.id = o.account_id
				WHERE a.user_id = ? AND o.status IN (?, ?)),
			(SELECT COUNT(*) FROM account_contact_sync_configs
				WHERE user_id = ? AND enabled = 1 AND last_error != ''),
			(SELECT COUNT(*) FROM calendar_sync_state st JOIN calendar_sources s ON s.id = st.source_id
				WHERE s.user_id = ? AND s.is_deleted = 0 AND st.state = 'failed')`,
		owner,
		owner, OutgoingSendPending, OutgoingSendSending,
		owner, OutgoingSendFailed, OutgoingSendAmbiguous,
		owner, owner,
	).Scan(&lastSync, &health.OutgoingPending, &health.OutgoingFailed, &health.ContactSyncErrors, &health.CalendarSyncErrors); err != nil {
		return reading, fmt.Errorf("count outgoing mail and sync errors: %w", err)
	}
	if at, ok := parseSQLiteDateTime(lastSync.String); ok {
		health.LastSyncAt = &at
	}
	operations, err := db.ListMailOperationsAdminStatusForUser(ctx, owner)
	if err != nil {
		return reading, fmt.Errorf("count mail operations: %w", err)
	}
	health.MailOpsFailed = operations.ActionRequired
	health.MailOpsPending = operations.Total - operations.ActionRequired
	return reading, nil
}

// ReadUserHealth reads owner's health from the one database everyone
// shares.
func (db *DB) ReadUserHealth(ctx context.Context, owner string) (UserHealthReading, error) {
	return db.readUserHealth(ctx, owner)
}

// ReadUserHealth reads owner's health from their own store, with the size
// of its file. Someone who never had a store has nothing to read: an empty
// reading. Only webmail users who aren't being deleted are read.
func (r *AccountRouting) ReadUserHealth(ctx context.Context, owner string) (UserHealthReading, error) {
	reading := UserHealthReading{Health: UserHealth{UserID: owner}}
	var allowed bool
	if err := r.System().Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND user_type='webmail'
  AND is_admin=0 AND deletion_pending=0)`, owner).Scan(&allowed); err != nil || !allowed {
		return reading, err
	}
	path := r.stores.userPath(owner)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return reading, nil
	}
	err := r.withUserStore(ctx, owner, true, func(db *DB) error {
		var err error
		reading, err = db.readUserHealth(ctx, owner)
		return err
	})
	if err != nil {
		return reading, err
	}
	reading.DBBytes = DatabaseFileBytes(path)
	return reading, nil
}

// DatabaseFileBytes is what the database at path takes on disk, with its
// write-ahead log; a file that isn't there counts as nothing.
func DatabaseFileBytes(path string) int64 {
	var total int64
	for _, file := range []string{path, path + "-wal"} {
		if info, err := os.Stat(file); err == nil {
			total += info.Size()
		}
	}
	return total
}

// AccountOwner is the person the account with id belongs to, whatever
// state it's in, or "" for an account Gofer has no record of.
func (r *AccountRouting) AccountOwner(ctx context.Context, id string) (string, error) {
	var owner string
	err := r.System().Read().QueryRowContext(ctx, `SELECT user_id FROM gofer_account_directory WHERE account_id = ?`, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return owner, err
}

// ListUserHealth reads every health snapshot, by person.
func (db *DB) ListUserHealth(ctx context.Context) (map[string]UserHealth, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT user_id, accounts, accounts_failing, last_sync_at, refused_mailboxes,
		outgoing_pending, outgoing_failed, mail_ops_pending, mail_ops_failed, contact_sync_errors, calendar_sync_errors,
		db_bytes, file_bytes, storage_at, collected_at, collect_failed_at FROM user_health`)
	if err != nil {
		return nil, fmt.Errorf("read the health snapshots: %w", err)
	}
	defer rows.Close()
	snapshots := map[string]UserHealth{}
	for rows.Next() {
		var health UserHealth
		var lastSync, storage, collected, failed sql.NullTime
		if err := rows.Scan(&health.UserID, &health.Accounts, &health.AccountsFailing, &lastSync, &health.RefusedMailboxes,
			&health.OutgoingPending, &health.OutgoingFailed, &health.MailOpsPending, &health.MailOpsFailed,
			&health.ContactSyncErrors, &health.CalendarSyncErrors, &health.DBBytes, &health.FileBytes,
			&storage, &collected, &failed); err != nil {
			return nil, fmt.Errorf("read a health snapshot: %w", err)
		}
		health.LastSyncAt, health.StorageAt = nullTimePointer(lastSync), nullTimePointer(storage)
		health.CollectedAt, health.CollectFailedAt = nullTimePointer(collected), nullTimePointer(failed)
		snapshots[health.UserID] = health
	}
	return snapshots, rows.Err()
}

func nullTimePointer(value sql.NullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	at := value.Time.UTC()
	return &at
}

// SaveUserHealth writes snapshots, each replacing the person's row, in one
// transaction. A person deleted meanwhile is skipped.
func (db *DB) SaveUserHealth(ctx context.Context, snapshots []UserHealth) error {
	if len(snapshots) == 0 {
		return nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, health := range snapshots {
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_health (user_id, accounts, accounts_failing, last_sync_at, refused_mailboxes,
			outgoing_pending, outgoing_failed, mail_ops_pending, mail_ops_failed, contact_sync_errors, calendar_sync_errors,
			db_bytes, file_bytes, storage_at, collected_at, collect_failed_at)
			SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM users WHERE id = ?)
			ON CONFLICT(user_id) DO UPDATE SET accounts = excluded.accounts, accounts_failing = excluded.accounts_failing,
				last_sync_at = excluded.last_sync_at, refused_mailboxes = excluded.refused_mailboxes,
				outgoing_pending = excluded.outgoing_pending, outgoing_failed = excluded.outgoing_failed,
				mail_ops_pending = excluded.mail_ops_pending, mail_ops_failed = excluded.mail_ops_failed,
				contact_sync_errors = excluded.contact_sync_errors, calendar_sync_errors = excluded.calendar_sync_errors,
				db_bytes = excluded.db_bytes, file_bytes = excluded.file_bytes, storage_at = excluded.storage_at,
				collected_at = excluded.collected_at, collect_failed_at = excluded.collect_failed_at`,
			health.UserID, health.Accounts, health.AccountsFailing, timeArg(health.LastSyncAt), health.RefusedMailboxes,
			health.OutgoingPending, health.OutgoingFailed, health.MailOpsPending, health.MailOpsFailed,
			health.ContactSyncErrors, health.CalendarSyncErrors, health.DBBytes, health.FileBytes,
			timeArg(health.StorageAt), timeArg(health.CollectedAt), timeArg(health.CollectFailedAt), health.UserID); err != nil {
			return fmt.Errorf("save %s's health snapshot: %w", health.UserID, err)
		}
	}
	return tx.Commit()
}

func timeArg(at *time.Time) any {
	if at == nil {
		return nil
	}
	return at.UTC()
}

// UserHealthSummary adds up the health snapshots of the people the collector
// reads (webmail users who aren't administrators or being deleted), for the
// console's System health page.
type UserHealthSummary struct {
	People int
	// NotChecked is the people without a snapshot yet; CollectFailing those
	// whose store couldn't be read the last time.
	NotChecked     int
	CollectFailing int
	Accounts       int
	// AccountsFailing, RefusedMailboxes, OutgoingPending and OutgoingFailed
	// are totals; the People* counts are the people with any.
	AccountsFailing       int
	PeopleFailing         int
	RefusedMailboxes      int
	OutgoingPending       int
	OutgoingFailed        int
	PeopleOutgoingFailing int
	// MailOpsPending and MailOpsFailed are mail operations waiting and
	// needing attention; PeopleMailOpsFailing the people with any failed.
	MailOpsPending       int
	MailOpsFailed        int
	PeopleMailOpsFailing int
	// ContactSyncErrors is accounts whose contacts don't sync, and
	// PeopleContactsFailing the people with any.
	ContactSyncErrors     int
	PeopleContactsFailing int
	DBBytes               int64
	FileBytes             int64
	// OldestCollectedAt is the oldest snapshot, and OldestStorageAt the
	// oldest measurement of files on disk; nil when there's none.
	OldestCollectedAt *time.Time
	OldestStorageAt   *time.Time
}

// SummarizeUserHealth adds up every snapshot in one query.
func (db *DB) SummarizeUserHealth(ctx context.Context) (UserHealthSummary, error) {
	var summary UserHealthSummary
	var collected, storage sql.NullString
	err := db.Read().QueryRowContext(ctx, `SELECT
		COUNT(*),
		COALESCE(SUM(h.user_id IS NULL), 0),
		COALESCE(SUM(h.collect_failed_at IS NOT NULL AND (h.collected_at IS NULL OR h.collect_failed_at > h.collected_at)), 0),
		COALESCE(SUM(h.accounts), 0),
		COALESCE(SUM(h.accounts_failing), 0),
		COALESCE(SUM(h.accounts_failing > 0), 0),
		COALESCE(SUM(h.refused_mailboxes), 0),
		COALESCE(SUM(h.outgoing_pending), 0),
		COALESCE(SUM(h.outgoing_failed), 0),
		COALESCE(SUM(h.outgoing_failed > 0), 0),
		COALESCE(SUM(h.mail_ops_pending), 0),
		COALESCE(SUM(h.mail_ops_failed), 0),
		COALESCE(SUM(h.mail_ops_failed > 0), 0),
		COALESCE(SUM(h.contact_sync_errors), 0),
		COALESCE(SUM(h.contact_sync_errors > 0), 0),
		COALESCE(SUM(h.db_bytes), 0),
		COALESCE(SUM(h.file_bytes), 0),
		MIN(h.collected_at),
		MIN(h.storage_at)
		FROM users u LEFT JOIN user_health h ON h.user_id = u.id
		WHERE u.user_type = 'webmail' AND u.is_admin = 0 AND u.deletion_pending = 0`).Scan(
		&summary.People, &summary.NotChecked, &summary.CollectFailing, &summary.Accounts, &summary.AccountsFailing,
		&summary.PeopleFailing, &summary.RefusedMailboxes, &summary.OutgoingPending, &summary.OutgoingFailed,
		&summary.PeopleOutgoingFailing, &summary.MailOpsPending, &summary.MailOpsFailed, &summary.PeopleMailOpsFailing,
		&summary.ContactSyncErrors, &summary.PeopleContactsFailing, &summary.DBBytes, &summary.FileBytes, &collected, &storage)
	if err != nil {
		return summary, fmt.Errorf("add up the health snapshots: %w", err)
	}
	if summary.OldestCollectedAt, err = parseSummaryTime(collected); err != nil {
		return summary, err
	}
	summary.OldestStorageAt, err = parseSummaryTime(storage)
	return summary, err
}

// parseSummaryTime reads a time MIN() returned, which SQLite hands back as
// the stored text rather than a time.
func parseSummaryTime(value sql.NullString) (*time.Time, error) {
	if !value.Valid || value.String == "" {
		return nil, nil
	}
	at, ok := parseSQLiteDateTime(value.String)
	if !ok {
		return nil, fmt.Errorf("read a health snapshot time %q", value.String)
	}
	return &at, nil
}

// UserHealthNeed is what makes a person's snapshot worth a look on a
// diagnostics page.
type UserHealthNeed string

// The needs a diagnostics page lists people by: failed mail operations
// or mail that couldn't be sent, and accounts whose contacts don't sync.
const (
	UserHealthNeedMailOps  UserHealthNeed = "mail_ops"
	UserHealthNeedContacts UserHealthNeed = "contacts"
)

// UserHealthPerson is one person whose snapshot needs a look, with the
// counts that say why.
type UserHealthPerson struct {
	UserID            string
	Username          string
	MailOpsFailed     int
	OutgoingFailed    int
	ContactSyncErrors int
}

// ListUserHealthPeople returns up to limit people whose snapshot shows
// need, most affected first, and how many there are in all. It reads the
// people the collector reads; an unknown need is an error.
func (db *DB) ListUserHealthPeople(ctx context.Context, need UserHealthNeed, limit int) ([]UserHealthPerson, int, error) {
	var weight string
	switch need {
	case UserHealthNeedMailOps:
		weight = "h.mail_ops_failed + h.outgoing_failed"
	case UserHealthNeedContacts:
		weight = "h.contact_sync_errors"
	default:
		return nil, 0, fmt.Errorf("list people by health: unknown need %q", need)
	}
	from := `FROM users u JOIN user_health h ON h.user_id = u.id
		WHERE u.user_type = 'webmail' AND u.is_admin = 0 AND u.deletion_pending = 0 AND ` + weight + ` > 0`
	var total int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) `+from).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count people by health: %w", err)
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT u.id, u.username, h.mail_ops_failed, h.outgoing_failed, h.contact_sync_errors `+from+`
		ORDER BY `+weight+` DESC, u.username_normalized LIMIT ?`, limit)
	if err != nil {
		return nil, 0, fmt.Errorf("list people by health: %w", err)
	}
	defer rows.Close()
	var people []UserHealthPerson
	for rows.Next() {
		var person UserHealthPerson
		if err := rows.Scan(&person.UserID, &person.Username, &person.MailOpsFailed, &person.OutgoingFailed, &person.ContactSyncErrors); err != nil {
			return nil, 0, fmt.Errorf("read people by health: %w", err)
		}
		people = append(people, person)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("read people by health: %w", err)
	}
	return people, total, nil
}
