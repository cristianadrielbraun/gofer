package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// ErrNoWebPushSubscription reports that Web Push is not configured, or that a browser's
// subscription is not registered for the user.
var ErrNoWebPushSubscription = errors.New("web push is not set up for this browser")

// WebPushSubscription is one browser that gets a user's notifications while
// Gofer is closed.
type WebPushSubscription struct {
	Endpoint string
	UserID   string
	// SessionID is the session the browser was signed in with when it
	// registered. It is empty when Gofer runs without sign-in.
	SessionID string
	P256DH    string
	Auth      string
	UserAgent string
	LastError string
	Revision  string
}

// webPushEndedSQL is true for a subscription whose sign-in is over: its
// session was signed out, or the user's sign-in version was raised since, by
// a password change or by an administrator disabling the user. A session
// that only ran out of time doesn't end it, so notifications still arrive on
// a device that is asked to sign in again after some time without use.
const webPushEndedSQL = `(
	web_push_subscriptions.auth_version != (SELECT u.auth_version FROM users u WHERE u.id = web_push_subscriptions.user_id)
	OR EXISTS (SELECT 1 FROM sessions s WHERE s.id = web_push_subscriptions.session_id AND s.revoked_at IS NOT NULL)
)`

// SaveWebPushSubscription registers a browser for sub.UserID's notifications,
// or renews it. A browser someone else is still registered in, and a session
// that has been signed out, are sql.ErrNoRows.
func (db *DB) SaveWebPushSubscription(ctx context.Context, sub WebPushSubscription) error {
	if sub.Endpoint == "" || sub.UserID == "" || sub.P256DH == "" || sub.Auth == "" {
		return fmt.Errorf("invalid web push subscription")
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The next person to sign in to a shared browser takes over its endpoint.
	if _, err := tx.ExecContext(ctx, `DELETE FROM web_push_subscriptions WHERE endpoint = ? AND `+webPushEndedSQL, sub.Endpoint); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO web_push_subscriptions (endpoint, user_id, p256dh, auth, user_agent, last_error, revision, session_id, auth_version)
		SELECT ?, u.id, ?, ?, ?, '', ?, ?, u.auth_version
		FROM users u
		WHERE u.id = ?
		  AND (? = '' OR EXISTS (SELECT 1 FROM sessions s WHERE s.id = ? AND s.user_id = u.id AND s.revoked_at IS NULL))
		ON CONFLICT(endpoint) DO UPDATE SET
			user_id = excluded.user_id,
			p256dh = excluded.p256dh,
			auth = excluded.auth,
			user_agent = excluded.user_agent,
			last_error = '',
			revision = excluded.revision,
			session_id = excluded.session_id,
			auth_version = excluded.auth_version,
			updated_at = CURRENT_TIMESTAMP
		WHERE web_push_subscriptions.user_id = excluded.user_id`,
		sub.Endpoint, sub.P256DH, sub.Auth, sub.UserAgent, uuid.NewString(), sub.SessionID,
		sub.UserID, sub.SessionID, sub.SessionID)
	if err != nil {
		return err
	}
	if affected, err := result.RowsAffected(); err != nil {
		return err
	} else if affected != 1 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

// KeepWebPushForSession moves the notifications of the browser signed in
// with session from to the session that replaces it, under the user's
// current sign-in version. to may be the same session.
func KeepWebPushForSession(ctx context.Context, tx *sql.Tx, from, to string) error {
	if from == "" || to == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE web_push_subscriptions
		SET session_id = ?, auth_version = (SELECT u.auth_version FROM users u WHERE u.id = web_push_subscriptions.user_id)
		WHERE session_id = ?`, to, from); err != nil {
		return fmt.Errorf("keep notifications for the replaced session: %w", err)
	}
	return nil
}

// EndOtherWebPush stops userID's notifications on every device but the one
// signed in with keepSessionID, or on all of them when that is empty. That
// includes devices whose session ran out of time. It returns how many
// devices got notifications until now.
func EndOtherWebPush(ctx context.Context, tx *sql.Tx, userID, keepSessionID string) (int64, error) {
	if _, err := tx.ExecContext(ctx, `DELETE FROM web_push_subscriptions WHERE user_id = ? AND `+webPushEndedSQL, userID); err != nil {
		return 0, fmt.Errorf("remove ended notification devices: %w", err)
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM web_push_subscriptions WHERE user_id = ? AND (? = '' OR session_id != ?)`, userID, keepSessionID, keepSessionID)
	if err != nil {
		return 0, fmt.Errorf("stop notifications on other devices: %w", err)
	}
	return result.RowsAffected()
}

// DeleteEndedWebPush removes the devices whose sign-in is over. It has to run
// before signed-out sessions are deleted, since nothing tells afterwards that
// a device's session was one of them.
func DeleteEndedWebPush(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM web_push_subscriptions WHERE `+webPushEndedSQL); err != nil {
		return fmt.Errorf("remove ended notification devices: %w", err)
	}
	return nil
}

func (db *DB) DeleteWebPushSubscription(ctx context.Context, userID, endpoint string) error {
	if userID == "" || endpoint == "" {
		return nil
	}
	_, err := db.Write().ExecContext(ctx, `DELETE FROM web_push_subscriptions WHERE user_id = ? AND endpoint = ?`, userID, endpoint)
	return err
}

func (db *DB) DeleteWebPushSubscriptionEndpoint(ctx context.Context, endpoint string) error {
	if endpoint == "" {
		return nil
	}
	_, err := db.Write().ExecContext(ctx, `DELETE FROM web_push_subscriptions WHERE endpoint = ?`, endpoint)
	return err
}

// ListWebPushSubscriptions lists the devices that get userID's notifications,
// leaving out the ones whose sign-in is over.
func (db *DB) ListWebPushSubscriptions(ctx context.Context, userID string) ([]WebPushSubscription, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT endpoint, user_id, session_id, p256dh, auth, user_agent, last_error, revision
		FROM web_push_subscriptions
		WHERE user_id = ? AND NOT `+webPushEndedSQL+`
		ORDER BY updated_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var subs []WebPushSubscription
	for rows.Next() {
		var sub WebPushSubscription
		if err := rows.Scan(&sub.Endpoint, &sub.UserID, &sub.SessionID, &sub.P256DH, &sub.Auth, &sub.UserAgent, &sub.LastError, &sub.Revision); err != nil {
			return nil, err
		}
		subs = append(subs, sub)
	}
	return subs, rows.Err()
}

// Delivery acknowledgements may arrive after an endpoint has been renewed or
// reassigned. They must only affect the exact registration that was sent to.
func (db *DB) DeleteWebPushSubscriptionIfCurrent(ctx context.Context, sub WebPushSubscription) error {
	_, err := db.Write().ExecContext(ctx, `DELETE FROM web_push_subscriptions WHERE endpoint = ? AND user_id = ? AND revision = ?`, sub.Endpoint, sub.UserID, sub.Revision)
	return err
}

func (db *DB) SetWebPushSubscriptionErrorIfCurrent(ctx context.Context, sub WebPushSubscription, message string) error {
	_, err := db.Write().ExecContext(ctx, `UPDATE web_push_subscriptions SET last_error = ?, updated_at = CURRENT_TIMESTAMP WHERE endpoint = ? AND user_id = ? AND revision = ?`, message, sub.Endpoint, sub.UserID, sub.Revision)
	return err
}

func migrateV105ToV106(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Some historical/partial schemas do not have the v37 push table. Restore
	// the current table before upgrading existing registrations.
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS web_push_subscriptions (
		endpoint TEXT PRIMARY KEY,
		user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		p256dh TEXT NOT NULL,
		auth TEXT NOT NULL,
		user_agent TEXT NOT NULL DEFAULT '',
		last_error TEXT NOT NULL DEFAULT '',
		revision TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_web_push_subscriptions_user ON web_push_subscriptions(user_id)`); err != nil {
		return err
	}
	hasRevision, err := columnExistsTx(tx, "web_push_subscriptions", "revision")
	if err != nil {
		return err
	}
	if !hasRevision {
		if _, err := tx.Exec(`ALTER TABLE web_push_subscriptions ADD COLUMN revision TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE web_push_subscriptions SET revision = lower(hex(randomblob(16))) WHERE revision = ''`); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 106); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) SetWebPushSubscriptionError(ctx context.Context, endpoint, errText string) error {
	if endpoint == "" {
		return nil
	}
	_, err := db.Write().ExecContext(ctx, `
		UPDATE web_push_subscriptions
		SET last_error = ?, updated_at = CURRENT_TIMESTAMP
		WHERE endpoint = ?`, errText, endpoint)
	return err
}

// CountWebPushSubscriptions counts the devices that get userID's
// notifications.
func (db *DB) CountWebPushSubscriptions(ctx context.Context, userID string) (int, error) {
	var count int
	err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM web_push_subscriptions WHERE user_id = ? AND NOT `+webPushEndedSQL, userID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count someone's notification devices: %w", err)
	}
	return count, nil
}

// OtherWebPushDevices reports whether a device other than the one signed in
// with sessionID gets userID's notifications.
func (db *DB) OtherWebPushDevices(ctx context.Context, userID, sessionID string) (bool, error) {
	var others bool
	err := db.Read().QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM web_push_subscriptions WHERE user_id = ? AND session_id != ? AND NOT `+webPushEndedSQL+`)`,
		userID, sessionID).Scan(&others)
	if err != nil {
		return false, fmt.Errorf("look for other notification devices: %w", err)
	}
	return others, nil
}

// migrateV174ToV175 ties each device that gets notifications to the session
// it was signed in with. Nothing tells whether the devices registered before
// are still signed in, so they keep sign-in version 0, which no user has:
// they get no more notifications until they open Gofer again, signed in.
func migrateV174ToV175(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 175 {
		return nil
	}
	exists, err := tableExistsTx(tx, "web_push_subscriptions")
	if err != nil {
		return err
	}
	if exists {
		for _, column := range []struct{ name, definition string }{
			{"session_id", `TEXT NOT NULL DEFAULT ''`},
			{"auth_version", `INTEGER NOT NULL DEFAULT 0`},
		} {
			present, err := columnExistsTx(tx, "web_push_subscriptions", column.name)
			if err != nil {
				return err
			}
			if present {
				continue
			}
			if _, err := tx.Exec(`ALTER TABLE web_push_subscriptions ADD COLUMN ` + column.name + ` ` + column.definition); err != nil {
				return err
			}
		}
	}
	if err := markSchemaVersion(tx, 175); err != nil {
		return err
	}
	return tx.Commit()
}
