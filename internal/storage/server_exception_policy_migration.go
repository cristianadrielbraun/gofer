package storage

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
)

// Server exceptions moved into policies at schema 160: the rows of
// mail_security_exceptions became the Default policy's
// mail.discovery_over_http, mail.unencrypted_servers and
// mail.private_servers, so they keep applying to everyone. The old table
// keeps its rows for one release, untouched, and nothing reads it any more.
//
// The move happens once: an admin_revisions row records it. A database
// split from an older shared one copies the old table as it was, so
// opening it moves the rows then, as for the allowed mail lists.
const serverExceptionsMoved = "server_exceptions_moved"

// migrateV159ToV160 moves the server exceptions into policies.
func migrateV159ToV160(db *sql.DB) error {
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
	if version >= 160 {
		return nil
	}
	if err := moveServerExceptionsOnce(ctx, tx, time.Now().UTC()); err != nil {
		return err
	}
	if err := markSchemaVersion(tx, 160); err != nil {
		return err
	}
	return tx.Commit()
}

// moveCopiedServerExceptions moves exceptions a split copied from an older
// shared database, the first time the copy is opened.
func moveCopiedServerExceptions(db *sql.DB) error {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := moveServerExceptionsOnce(ctx, tx, time.Now().UTC()); err != nil {
		return err
	}
	return tx.Commit()
}

// moveServerExceptionsOnce moves the exceptions unless they were moved
// already. With nothing to move, nothing is recorded, so a copy made into
// this database later still moves. A database without the old table has
// nothing to move.
func moveServerExceptionsOnce(ctx context.Context, tx *sql.Tx, now time.Time) error {
	var moved int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM admin_revisions WHERE name = ?`, serverExceptionsMoved).Scan(&moved); err != nil {
		return err
	}
	if moved > 0 {
		return nil
	}
	exists, err := tableExistsTx(tx, "mail_security_exceptions")
	if err != nil || !exists {
		return err
	}
	lists := map[string][]string{}
	rows, err := tx.QueryContext(ctx, `SELECT kind, protocol, host, port FROM mail_security_exceptions ORDER BY kind, protocol, host, port`)
	if err != nil {
		return fmt.Errorf("read the server exceptions: %w", err)
	}
	for rows.Next() {
		var kind, protocol, host string
		var port int
		if err := rows.Scan(&kind, &protocol, &host, &port); err != nil {
			rows.Close()
			return err
		}
		key, ok := ServerExceptionKey(kind)
		if !ok {
			continue
		}
		entry := host
		if kind != models.MailSecurityExceptionHTTPDiscovery {
			entry = ServerExceptionEntry(protocol, host, port)
		}
		// An exception the setting can't hold would make the whole list
		// unreadable; it's left behind, and the log says which.
		normalized, err := NormalizeServerException(kind, entry)
		if err != nil {
			log.Printf("storage: server exception %s %q left out of the policies: not a valid entry", kind, entry)
			continue
		}
		lists[key] = append(lists[key], normalized)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(lists) == 0 {
		return nil
	}
	for _, key := range []string{ServerExceptionsDiscoveryKey, ServerExceptionsUnencryptedKey, ServerExceptionsPrivateKey} {
		if len(lists[key]) == 0 {
			continue
		}
		existing, err := defaultPolicyListTx(ctx, tx, key)
		if err != nil {
			return err
		}
		if err := saveDefaultPolicyList(ctx, tx, key, append(existing, lists[key]...), "", now); err != nil {
			return fmt.Errorf("move the server exceptions into the Default policy: %w", err)
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO admin_revisions (name, revision) VALUES (?, 1)`, serverExceptionsMoved)
	return err
}
