package storage

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// migrateV167ToV168 adds background_sync_enabled to accounts so automatic
// background checks and real-time watches can be paused for one account while
// keeping manual sync and outbound changes working.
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

	exists, err := tableExistsTx(tx, "accounts")
	if err != nil {
		return err
	}
	if exists {
		present, err := columnExistsTx(tx, "accounts", "background_sync_enabled")
		if err != nil {
			return err
		}
		if !present {
			if _, err := tx.Exec(`ALTER TABLE accounts ADD COLUMN background_sync_enabled INTEGER NOT NULL DEFAULT 1 CHECK (background_sync_enabled IN (0, 1))`); err != nil {
				return err
			}
		}
	}

	if err := markSchemaVersion(tx, 168); err != nil {
		return err
	}
	return tx.Commit()
}

// BackgroundSyncEnabled reports whether automatic background work is enabled
// for accountID. Local folders stay enabled so independent calendar
// subscriptions attached to them continue refreshing automatically. An unknown,
// deleting, or inactive-user account returns (false, nil).
func (db *DB) BackgroundSyncEnabled(ctx context.Context, accountID string) (bool, error) {
	var enabled int
	err := db.read.QueryRowContext(ctx, `
		SELECT CASE WHEN a.provider = 'local' THEN 1 ELSE a.background_sync_enabled END
		FROM accounts a JOIN users u ON u.id = a.user_id
		WHERE a.id = ? AND COALESCE(a.is_deleting, 0) = 0 AND u.status = 'active'`, strings.TrimSpace(accountID)).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return enabled == 1, nil
}

// IsBackgroundSyncEnabled reports whether automatic background work is enabled
// for accountID, returning false on lookup failure.
func (db *DB) IsBackgroundSyncEnabled(ctx context.Context, accountID string) bool {
	enabled, err := db.BackgroundSyncEnabled(ctx, accountID)
	return err == nil && enabled
}

// SetAccountBackgroundSyncEnabled turns automatic background sync on or off
// for one of userID's connected accounts. An unknown, deleting, or Local
// folders account returns sql.ErrNoRows.
func (db *DB) SetAccountBackgroundSyncEnabled(ctx context.Context, userID, accountID string, enabled bool) error {
	value := 0
	if enabled {
		value = 1
	}
	res, err := db.write.ExecContext(ctx, `
		UPDATE accounts SET background_sync_enabled = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND user_id = ? AND provider != 'local' AND COALESCE(is_deleting, 0) = 0`,
		value, strings.TrimSpace(accountID), userID)
	if err != nil {
		return err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ListDueLabelMutationAccountIDs lists active accounts that have due entries in
// label_mutation_queue so outbound label retries can run even when an
// account's automatic background receive is paused.
func (db *DB) ListDueLabelMutationAccountIDs(ctx context.Context) ([]string, error) {
	rows, err := db.read.QueryContext(ctx, `
		SELECT DISTINCT q.account_id
		FROM label_mutation_queue q
		JOIN accounts a ON a.id = q.account_id
		JOIN users u ON u.id = a.user_id
		WHERE COALESCE(a.is_deleting, 0) = 0
		  AND a.provider != 'local'
		  AND u.status = 'active'
		  AND q.next_attempt_at <= CURRENT_TIMESTAMP
		ORDER BY q.account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ParkAccountPolling defers an account's background mail poll until the given
// deadline and advances its poll revision so a finishing receive cannot
// overwrite the pause with a shorter interval.
func (r *AccountRouting) ParkAccountPolling(ctx context.Context, owner, id string, until time.Time) error {
	if err := r.ValidateUser(ctx, owner); err != nil {
		return err
	}
	result, err := r.System().Write().ExecContext(ctx, `INSERT INTO gofer_account_poll_schedule(account_id, next_due_ms, revision)
		SELECT account_id, ?, 1 FROM gofer_account_directory WHERE account_id=? AND user_id=? AND state='active'
		ON CONFLICT(account_id) DO UPDATE SET next_due_ms=excluded.next_due_ms, revision=revision+1`,
		until.UnixMilli(), id, owner)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if count != 1 {
		return ErrAccountRoute
	}
	return nil
}

// ParkActivePolling defers an account's online active poll until the given
// deadline and records last_attempt_ns so existing or reconnected browser
// sessions do not re-trigger an immediate check while automatic sync is paused.
func (r *AccountRouting) ParkActivePolling(ctx context.Context, owner, id string, now, until time.Time) error {
	if err := r.ValidateUser(ctx, owner); err != nil {
		return err
	}
	result, err := r.System().Write().ExecContext(ctx, `INSERT INTO gofer_account_active_poll(account_id, next_due_ms, last_attempt_ns, failures, revision)
		SELECT account_id, ?, ?, 0, 1 FROM gofer_account_directory WHERE account_id=? AND user_id=? AND state='active'
		ON CONFLICT(account_id) DO UPDATE SET next_due_ms=excluded.next_due_ms, last_attempt_ns=excluded.last_attempt_ns, failures=0, revision=revision+1`,
		until.UnixMilli(), until.UnixNano(), id, owner)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if count != 1 {
		return ErrAccountRoute
	}
	_ = now
	return nil
}

// ParkServiceAccount defers an account's scheduled background service (contacts
// or calendar) until the given deadline and bumps its revision so an in-flight
// worker pass cannot restore a short poll interval after a pause.
func (r *AccountRouting) ParkServiceAccount(ctx context.Context, owner, id string, service ScheduledAccountService, until time.Time) error {
	if !validScheduledService(service) {
		return errors.New("unknown scheduled service")
	}
	if err := r.ValidateUser(ctx, owner); err != nil {
		return err
	}
	result, err := r.System().Write().ExecContext(ctx, `INSERT INTO gofer_account_service_schedule(account_id, service, next_due_ms, revision)
		SELECT d.account_id, ?, ?, 1 FROM gofer_account_directory d JOIN users u ON u.id=d.user_id
		WHERE d.user_id=? AND d.account_id=? AND d.state='active' AND u.status='active' AND u.deletion_pending=0 AND u.user_type='webmail' AND u.is_admin=0
		ON CONFLICT(account_id, service) DO UPDATE SET next_due_ms=excluded.next_due_ms, revision=revision+1`,
		service, until.UnixMilli(), owner, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if count == 0 {
		return ErrAccountRoute
	}
	return nil
}
