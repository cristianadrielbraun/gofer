package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// The same delivery can reach several Graph mailboxes of one account. Keep
// its real Internet Message-ID for replies, but give each copy its own row.
func migrateV167ToV168(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 168 {
		return nil
	}
	if exists, err := tableExistsTx(tx, "messages"); err != nil {
		return err
	} else if exists {
		if has, err := columnExistsTx(tx, "messages", "graph_mailbox"); err != nil {
			return err
		} else if !has {
			if _, err := tx.Exec(`ALTER TABLE messages ADD COLUMN graph_mailbox TEXT NOT NULL DEFAULT ''`); err != nil {
				return fmt.Errorf("add Graph mailbox: %w", err)
			}
		}
		// Some early layouts only have a placeholder messages table.
		hasAccount, err := columnExistsTx(tx, "messages", "account_id")
		if err != nil {
			return err
		}
		hasInternetID, err := columnExistsTx(tx, "messages", "internet_message_id")
		if err != nil {
			return err
		}
		if hasAccount && hasInternetID {
			start := time.Now()
			log.Print("storage: rebuilding the message identity index")
			if _, err := tx.Exec(`DROP INDEX IF EXISTS idx_messages_account_internet_msg_id;
				CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_account_internet_msg_id ON messages(account_id,internet_message_id,graph_mailbox)`); err != nil {
				return fmt.Errorf("rebuild message identity index: %w", err)
			}
			log.Printf("storage: message identity index done in %s", time.Since(start))
		}
	}
	if err := markSchemaVersion(tx, 168); err != nil {
		return err
	}
	return tx.Commit()
}

// BatchGraphMailbox identifies a delegated mailbox used by the batch, if
// any, so the caller can verify delegated access for the account. Each
// individual request still uses its own scoped Graph ID.
func BatchGraphMailbox(infos []MessageMutationInfo) string {
	for _, info := range infos {
		if info.GraphMailbox != "" {
			return info.GraphMailbox
		}
	}
	return ""
}

// Background metadata jobs skip mailboxes the owner disabled or lost.
const activeGraphMailboxSQL = `EXISTS (SELECT 1 FROM shared_mailboxes sm WHERE sm.account_id=m.account_id AND sm.email=m.graph_mailbox AND sm.enabled=1 AND sm.state='active')`

// A batch usually covers just one folder. Look it up once, including for
// locally saved drafts and sent copies that don't have a Graph ID yet.
type graphMailboxCache map[[2]string]graphFolderIdentity

type graphFolderIdentity struct {
	provider string
	mailbox  string
}

func (c graphMailboxCache) forFolder(ctx context.Context, tx *sql.Tx, account, folder, remoteID string) (string, error) {
	key := [2]string{account, folder}
	identity, ok := c[key]
	if !ok {
		if err := tx.QueryRowContext(ctx, `SELECT a.provider, f.shared_mailbox
			FROM folders f JOIN accounts a ON a.id=f.account_id WHERE f.id=? AND f.account_id=?`, folder, account).Scan(&identity.provider, &identity.mailbox); err != nil {
			return "", fmt.Errorf("read message mailbox: %w", err)
		}
		c[key] = identity
	}
	if identity.provider != providers.ProviderOutlook {
		return "", nil
	}
	if remoteID != "" {
		box, raw := providers.GraphObject(remoteID)
		if box != identity.mailbox || raw == "" {
			return "", errors.New("Outlook message is outside its folder's mailbox")
		}
	}
	return identity.mailbox, nil
}

// Use the existing per-account sync scopes, one per delegated address. A
// failed first discovery has no local folder on which to record the failure.
const outlookSharedSyncProvider = "outlook-shared"

// Missing account consent is not evidence that Exchange revoked access to
// an individual mailbox. Keep the cached folders and any Retry-After cursor.
const outlookConsentMissing = "shared consent required"

func (db *DB) MarkOutlookConsentMissing(ctx context.Context, account string) (bool, error) {
	result, err := db.Write().ExecContext(ctx, `INSERT INTO label_sync_state(account_id,provider_type,scope,last_error,cursor)
		SELECT account_id,?,email,?,'' FROM shared_mailboxes WHERE account_id=? AND enabled=1 AND state='active'
		ON CONFLICT(account_id,provider_type,scope) DO UPDATE SET last_error=excluded.last_error,updated_at=CURRENT_TIMESTAMP
		WHERE last_error IS NOT excluded.last_error`, outlookSharedSyncProvider, outlookConsentMissing, account)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

func outlookMailboxStatusSQL(account, address string) string {
	return `LEFT JOIN label_sync_state mailbox_status ON mailbox_status.account_id=` + account +
		` AND mailbox_status.provider_type='` + outlookSharedSyncProvider + `' AND mailbox_status.scope=` + address
}

// SetOutlookMailboxStale stores no Graph response text. The resume point
// for this scope is a Retry-After deadline, never a folder's delta link.
func (db *DB) SetOutlookMailboxStale(ctx context.Context, account, box string, stale bool, retryAt time.Time) error {
	if !stale {
		_, err := db.Write().ExecContext(ctx, `DELETE FROM label_sync_state
			WHERE account_id=? AND provider_type=? AND scope=?`, account, outlookSharedSyncProvider, box)
		return err
	}
	var resume string
	if !retryAt.IsZero() {
		resume = retryAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := db.Write().ExecContext(ctx, `INSERT INTO label_sync_state(account_id,provider_type,scope,last_error,cursor)
		VALUES(?,?,?,'incomplete sync',?)
		ON CONFLICT(account_id,provider_type,scope) DO UPDATE SET last_error=excluded.last_error,
		cursor=excluded.cursor, updated_at=CURRENT_TIMESTAMP`, account, outlookSharedSyncProvider, box, resume)
	return err
}

// RevokeOutlookMailbox hides one inaccessible mailbox and its sender. Only
// a new access check can bring them back.
func (db *DB) RevokeOutlookMailbox(ctx context.Context, account, box string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE shared_mailboxes SET state='removed',removed_at=CURRENT_TIMESTAMP,enabled=0 WHERE account_id=? AND email=?`, account, box); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE shared_mailbox_identities SET state='inactive' WHERE account_id=? AND mailbox_email=? AND state='active'`, account, box); err != nil {
		return err
	}
	return tx.Commit()
}

// BindOutlookSentCopy records only the Sent copy. A second delivery of the
// same message in this mailbox's Inbox has its own Graph ID.
func (db *DB) BindOutlookSentCopy(ctx context.Context, id int64, folder, remote string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := bindProviderCopyIDTx(ctx, tx, id, folder, remote); err != nil {
		return err
	}
	return tx.Commit()
}

// OutlookDeliveryMailbox binds the envelope to the MIME From before either
// delivery worker chooses a transport. Only the empty mailbox can use SMTP.
func (db *DB) OutlookDeliveryMailbox(ctx context.Context, account, envelope string, mime []byte) (string, error) {
	from, err := providers.GraphMIMEFrom(mime)
	if err != nil {
		return "", err
	}
	if !strings.EqualFold(envelope, from) {
		return "", errors.New("conflicting Outlook senders")
	}
	return db.OutlookSenderMailbox(ctx, account, from)
}

// OutlookSenderMailbox checks the saved sender again at delivery time. An
// address that belongs to a disabled or revoked mailbox must never use /me.
func (db *DB) OutlookSenderMailbox(ctx context.Context, account, address string) (string, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	var personal, box string
	var active, known bool
	err := db.Read().QueryRowContext(ctx, `SELECT a.email_address,COALESCE(s.email,''),COALESCE(s.enabled=1 AND s.state='active' AND s.last_seen_at<>?
		AND COALESCE(mailbox_status.last_error,'')<>'`+outlookConsentMissing+`',0),
		EXISTS(SELECT 1 FROM shared_mailbox_identities WHERE account_id=a.id AND mailbox_email=?) OR
		EXISTS(SELECT 1 FROM folders WHERE account_id=a.id AND shared_mailbox=?)
		FROM accounts a LEFT JOIN shared_mailboxes s ON s.account_id=a.id AND s.email=? `+outlookMailboxStatusSQL("a.id", "s.email")+`
		WHERE a.id=? AND a.provider='outlook'`, sharedMailboxNotYetSeen, address, address, address, account).Scan(&personal, &box, &active, &known)
	if err != nil {
		return "", err
	}
	if box == "" && !known {
		return "", nil
	}
	if !active {
		return "", errors.New("shared mailbox unavailable")
	}
	return providers.OutlookSharedAddress(box, personal)
}

// AddOutlookMailbox records one verified address and its reply identity
// together. A reconnect to another subject during the probe invalidates it.
func (db *DB) AddOutlookMailbox(ctx context.Context, account, subject, box string) error {
	settings, err := db.SharedMailboxSettings(ctx, account)
	if err != nil {
		return err
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var personal string
	if err := tx.QueryRowContext(ctx, `SELECT email_address FROM accounts WHERE id=? AND provider_account_id=? AND provider='outlook' AND email_sync_enabled=1 AND is_deleting=0`, account, subject).Scan(&personal); err != nil {
		return err
	}
	if box, err = providers.OutlookSharedAddress(box, personal); err != nil {
		return err
	}
	if _, err := syncSharedMailboxes(ctx, tx, account, []string{box}, false, time.Now()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE shared_mailboxes SET enabled=1 WHERE account_id=? AND email=?`, account, box); err != nil {
		return err
	}
	// Adding the address explicitly also opts in to its reply identity.
	if _, err := syncSharedMailboxIdentities(ctx, tx, account, SharedIdentityOptions{
		onlyMailbox: box, Create: true, Name: func(address string) string { return settings.IdentityNameFrom(address, "") },
	}); err != nil {
		return err
	}
	return tx.Commit()
}
