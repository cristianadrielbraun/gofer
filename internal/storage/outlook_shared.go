package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
)

// migrateV179ToV180 lets each shared Outlook mailbox have its own messages.
// The same delivery can reach several Graph mailboxes of one account. Keep
// its real Internet Message-ID for replies, but give each copy its own row.
func migrateV179ToV180(db *sql.DB) error {
	if err := addMailLoginsToOutlookPreview(db); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		return err
	}
	if version >= 180 {
		return nil
	}
	if exists, err := tableExistsTx(tx, "messages"); err != nil {
		return err
	} else if exists {
		if has, err := columnExistsTx(tx, "messages", "graph_mailbox"); err != nil {
			return err
		} else if has {
			// Preview 171 lacked opened mail. Preview 172 already tracked it
			// but lacked daily rule checks, preview 173 lacked paused sync,
			// and preview 174 lacked a message's further copies. Don't date
			// mail a second time. What preview 176 lacked is there by now
			// (addMailLoginsToOutlookPreview).
			if opened, err := tableExistsTx(tx, "opened_messages"); err != nil {
				return err
			} else if !opened {
				if err := addOpenedMailTx(tx); err != nil {
					return fmt.Errorf("add opened mail to shared Outlook store: %w", err)
				}
			}
			if err := addMailRuleAgesTx(tx); err != nil {
				return fmt.Errorf("add daily rules to shared Outlook store: %w", err)
			}
			if err := addSyncPausedTx(tx); err != nil {
				return fmt.Errorf("add paused sync to shared Outlook store: %w", err)
			}
			if err := addFurtherCopiesTx(tx); err != nil {
				return fmt.Errorf("add further copies to shared Outlook store: %w", err)
			}
		} else if _, err := tx.Exec(`ALTER TABLE messages ADD COLUMN graph_mailbox TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("add Graph mailbox: %w", err)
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
	if err := markSchemaVersion(tx, 180); err != nil {
		return err
	}
	return tx.Commit()
}

// addMailLoginsToOutlookPreview adds the login accounts to a database of the
// shared Outlook preview that called itself version 176. Gofer's own 176 is
// the one that adds them, so they were skipped there.
func addMailLoginsToOutlookPreview(db *sql.DB) error {
	var version int
	var preview, hasLogins bool
	if err := db.QueryRow(`SELECT (SELECT COALESCE(MAX(version), 0) FROM schema_version),
		EXISTS (SELECT 1 FROM pragma_table_info('messages') WHERE name = 'graph_mailbox'),
		EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'mail_logins')`).Scan(&version, &preview, &hasLogins); err != nil {
		return fmt.Errorf("look for a shared Outlook preview database: %w", err)
	}
	if version >= 180 || !preview || hasLogins {
		return nil
	}
	if err := addMailLogins(db, version); err != nil {
		return fmt.Errorf("add login accounts to shared Outlook store: %w", err)
	}
	return nil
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

// MarkOutlookConsentMissing disables shared senders without removing cached mail.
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

// CheckOutlookMailbox verifies a single mailbox against the account that
// started the read and returns its Graph retry deadline. A changed account
// returns sql.ErrNoRows. An unavailable mailbox returns ErrSharedMailboxNotFound.
func (db *DB) CheckOutlookMailbox(ctx context.Context, account, owner, subject, personal, box string) (time.Time, error) {
	var enabled bool
	var retry string
	err := db.Read().QueryRowContext(ctx, `SELECT sm.email IS NOT NULL, COALESCE(mailbox_status.cursor,'')
		FROM accounts a LEFT JOIN shared_mailboxes sm ON sm.account_id=a.id AND sm.email=?
			AND sm.enabled=1 AND sm.state='active' AND sm.last_seen_at>?
		`+outlookMailboxStatusSQL("a.id", "sm.email")+`
		WHERE a.id=? AND a.user_id=? AND a.provider_account_id=? AND a.email_address=?
			AND a.provider='outlook' AND a.email_sync_enabled=1 AND a.is_deleting=0`,
		box, sharedMailboxNotYetSeen, account, owner, subject, personal).Scan(&enabled, &retry)
	if err != nil {
		return time.Time{}, err
	}
	if !enabled {
		return time.Time{}, ErrSharedMailboxNotFound
	}
	at, _ := time.Parse(time.RFC3339Nano, retry)
	return at, nil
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
	return db.hideOutlookMailbox(ctx, account, box, false)
}

// SuspendOutlookMailbox hides mail and its sender immediately. The first
// refusal leaves the box enabled for one verification on the next poll.
func (db *DB) SuspendOutlookMailbox(ctx context.Context, account, box string) error {
	return db.hideOutlookMailbox(ctx, account, box, true)
}

func (db *DB) hideOutlookMailbox(ctx context.Context, account, box string, recheck bool) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE shared_mailboxes SET state='removed',removed_at=CURRENT_TIMESTAMP,
 enabled=CASE WHEN ? AND state='active' THEN enabled ELSE 0 END WHERE account_id=? AND email=?
 AND EXISTS(SELECT 1 FROM accounts WHERE id=? AND provider='outlook')`, recheck, account, box, account)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrSharedMailboxNotFound
	}
	if _, err := tx.ExecContext(ctx, `UPDATE shared_mailbox_identities SET state='inactive' WHERE account_id=? AND mailbox_email=? AND state='active'`, account, box); err != nil {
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

// ErrOutlookUnavailable prevents a disabled or unverified sender using personal mail.
var ErrOutlookUnavailable = errors.New("shared mailbox unavailable")

// ErrOutlookConsent means the shared grant must be renewed.
var ErrOutlookConsent = errors.New("shared mail permission required")

// ErrOutlookLookup marks storage failures before submission, safe to retry.
var ErrOutlookLookup = errors.New("could not check Outlook sender")

// OutlookSenderMailbox checks the saved sender again at delivery time. An
// address that belongs to a disabled or revoked mailbox must never use /me.
func (db *DB) OutlookSenderMailbox(ctx context.Context, account, address string) (string, error) {
	address = strings.ToLower(strings.TrimSpace(address))
	var personal, box string
	var active, known, missing bool
	err := db.Read().QueryRowContext(ctx, `SELECT a.email_address,COALESCE(s.email,''),COALESCE(s.enabled=1 AND s.state='active' AND s.last_seen_at<>?,0),
		COALESCE(mailbox_status.last_error,'')='`+outlookConsentMissing+`',
		EXISTS(SELECT 1 FROM shared_mailbox_identities WHERE account_id=a.id AND mailbox_email=?) OR
		EXISTS(SELECT 1 FROM folders WHERE account_id=a.id AND shared_mailbox=?)
		FROM accounts a LEFT JOIN shared_mailboxes s ON s.account_id=a.id AND s.email=? `+outlookMailboxStatusSQL("a.id", "s.email")+`
		WHERE a.id=? AND a.provider='outlook'`, sharedMailboxNotYetSeen, address, address, address, account).Scan(&personal, &box, &active, &missing, &known)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrOutlookUnavailable
		}
		return "", fmt.Errorf("%w: %w", ErrOutlookLookup, err)
	}
	if missing {
		return "", ErrOutlookConsent
	}
	if box == "" && !known {
		return "", nil
	}
	if !active {
		return "", ErrOutlookUnavailable
	}
	return providers.OutlookSharedAddress(box, personal)
}

// A mailbox restored from a profile has not yet been verified. Compare the
// stored timestamp with the same Go value used when importing the profile.
func verifiedOutlookMailboxSQL(mailboxColumn string) string {
	return `EXISTS (
	SELECT 1 FROM shared_mailboxes sm
	LEFT JOIN label_sync_state ls ON ls.account_id=sm.account_id AND ls.scope=sm.email
		AND ls.provider_type='` + outlookSharedSyncProvider + `'
	WHERE sm.account_id=m.account_id AND sm.email=` + mailboxColumn + ` AND sm.enabled=1
		AND sm.state='active' AND sm.last_seen_at<>? AND COALESCE(ls.last_error,'')<>'` + outlookConsentMissing + `')`
}

// ComposeParent is a stored copy of the message a reply answers.
type ComposeParent struct {
	Subject string
	// MessageID is the ID its recipients know it by, without the brackets.
	MessageID string
}

// How ComposeParents finds the message a reply answers, in this order. A
// provider that renames what it sends, as Gmail does, leaves the ID Gofer
// submitted in internet_message_id, and its own, the one the recipients have,
// in message_id_normalized. They are two queries because SQLite reads all of
// an account's messages for one that asks for either ID.
var (
	composeParentsByProviderID  = composeParentsSQL("message_id_normalized")
	composeParentsBySubmittedID = composeParentsSQL("internet_message_id")
)

func composeParentsSQL(idColumn string) string {
	return `SELECT m.subject, m.message_id_normalized FROM messages m
		WHERE m.account_id=? AND m.` + idColumn + `=? AND (m.graph_mailbox='' OR ` + verifiedOutlookMailboxSQL("m.graph_mailbox") + `)
		ORDER BY m.graph_mailbox=? COLLATE NOCASE DESC`
}

// ComposeParents returns the accessible copies of the message with parentID,
// a normalized Message-ID, within this account, those in the mailbox of from
// first. The same delivery can reach several mailboxes.
func (db *DB) ComposeParents(ctx context.Context, account, parentID, from string) ([]ComposeParent, error) {
	parents, err := db.composeParents(ctx, composeParentsByProviderID, account, parentID, from)
	if err != nil || len(parents) > 0 {
		return parents, err
	}
	return db.composeParents(ctx, composeParentsBySubmittedID, account, "<"+parentID+">", from)
}

func (db *DB) composeParents(ctx context.Context, query, account, id, from string) ([]ComposeParent, error) {
	rows, err := db.Read().QueryContext(ctx, query, account, id, sharedMailboxNotYetSeen, from)
	if err != nil {
		return nil, fmt.Errorf("find the message a reply answers: %w", err)
	}
	defer rows.Close()
	var parents []ComposeParent
	for rows.Next() {
		var parent ComposeParent
		if err := rows.Scan(&parent.Subject, &parent.MessageID); err != nil {
			return nil, fmt.Errorf("scan the message a reply answers: %w", err)
		}
		parents = append(parents, parent)
	}
	return parents, rows.Err()
}

// AddOutlookMailbox records one verified address and its reply identity
// together. A reconnect to another subject during the probe invalidates it.
func (db *DB) AddOutlookMailbox(ctx context.Context, account, subject, box string) error {
	return db.verifyOutlookMailbox(ctx, account, subject, box, true)
}

// ConfirmOutlookMailbox activates a verified import or suspended mailbox
// only if the owner still wants it and the account has not changed.
func (db *DB) ConfirmOutlookMailbox(ctx context.Context, account, subject, box string) error {
	return db.verifyOutlookMailbox(ctx, account, subject, box, false)
}

func (db *DB) verifyOutlookMailbox(ctx context.Context, account, subject, box string, manual bool) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	personal, settings, err := outlookIdentitySettings(ctx, tx, account, subject)
	if err != nil {
		return err
	}
	if box, err = providers.OutlookSharedAddress(box, personal); err != nil {
		return err
	}
	if !manual {
		var enabled bool
		if err := tx.QueryRowContext(ctx, "SELECT enabled FROM shared_mailboxes WHERE account_id=? AND email=?", account, box).Scan(&enabled); err != nil {
			return err
		}
		if !enabled {
			return ErrSharedMailboxNotFound
		}
	} else if _, err := tx.ExecContext(ctx, "DELETE FROM label_sync_state WHERE account_id=? AND provider_type='outlook-poll' AND scope=?", account, box); err != nil {
		return err
	}
	if _, err := syncSharedMailboxes(ctx, tx, account, []string{box}, false, time.Now()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE shared_mailboxes SET enabled=1 WHERE account_id=? AND email=?`, account, box); err != nil {
		return err
	}
	// A manual check and an import both honor the owner’s identity setting.
	if _, err := syncSharedMailboxIdentities(ctx, tx, account, SharedIdentityOptions{
		onlyMailbox: box, Create: settings.AutoIdentities, Name: func(address string) string { return settings.IdentityNameFrom(address, "") },
	}); err != nil {
		return err
	}
	return tx.Commit()
}

// Read the owner's opt-in in the same transaction that creates the identity.
// A settings change during discovery must take effect before we write.
func outlookIdentitySettings(ctx context.Context, tx sharedMailboxStore, account, subject string) (string, sharedmailbox.Settings, error) {
	var personal, raw string
	err := tx.QueryRowContext(ctx, `SELECT a.email_address, COALESCE(s.value,'')
		FROM accounts a LEFT JOIN app_settings s ON s.user_id=a.user_id AND s.key='ui_settings'
		WHERE a.id=? AND a.provider_account_id=? AND a.provider='outlook' AND a.email_sync_enabled=1 AND a.is_deleting=0`,
		account, subject).Scan(&personal, &raw)
	if err != nil {
		return "", sharedmailbox.Settings{}, err
	}
	var saved map[string]string
	if raw != "" && json.Unmarshal([]byte(raw), &saved) != nil {
		return personal, sharedmailbox.DefaultSettings(), nil
	}
	return personal, sharedmailbox.SettingsFrom(saved), nil
}

// BackfillOutlookSenders creates missing From addresses after a later opt-in.
// Any prior link, even one whose identity was deleted, reserves its address.
// The caller checks the current shared grant before entering the store.
func (db *DB) BackfillOutlookSenders(ctx context.Context, account, subject string) (bool, error) {
	if subject == "" {
		return false, nil
	}
	return withSharedMailboxWrites(ctx, db, func(tx sharedMailboxStore) (bool, error) {
		personal, settings, err := outlookIdentitySettings(ctx, tx, account, subject)
		if err != nil || !settings.AutoIdentities {
			return false, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT sm.email FROM shared_mailboxes sm `+outlookMailboxStatusSQL("sm.account_id", "sm.email")+`
			WHERE sm.account_id=? AND sm.enabled=1 AND sm.state='active' AND sm.last_seen_at>?
			AND COALESCE(mailbox_status.last_error,'')=''
			AND NOT EXISTS (SELECT 1 FROM shared_mailbox_identities l WHERE l.account_id=sm.account_id AND l.mailbox_email=sm.email)
			AND NOT EXISTS (SELECT 1 FROM account_identities i WHERE i.account_id=sm.account_id AND i.email=sm.email COLLATE NOCASE)
			ORDER BY sm.email`, account, sharedMailboxNotYetSeen)
		if err != nil {
			return false, err
		}
		var missing []string
		for rows.Next() {
			var box string
			if err := rows.Scan(&box); err != nil {
				rows.Close()
				return false, err
			}
			if address, err := providers.OutlookSharedAddress(box, personal); err == nil && address == box {
				missing = append(missing, box)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return false, err
		}
		for _, box := range missing {
			if _, err := syncSharedMailboxIdentities(ctx, tx, account, SharedIdentityOptions{
				onlyMailbox: box, Create: true, Name: settings.IdentityName,
			}); err != nil {
				return false, err
			}
		}
		return len(missing) > 0, nil
	})
}

// Map Microsoft presets to theme-aware badges. Never put untrusted
// provider strings directly into the class attribute.
var outlookCategoryColor = map[string]string{
	"preset0":  "bg-red-500/10 text-red-700 dark:text-red-300",
	"preset1":  "bg-orange-500/10 text-orange-700 dark:text-orange-300",
	"preset2":  "bg-amber-500/10 text-amber-700 dark:text-amber-300",
	"preset3":  "bg-yellow-500/10 text-yellow-700 dark:text-yellow-300",
	"preset4":  "bg-green-500/10 text-green-700 dark:text-green-300",
	"preset5":  "bg-teal-500/10 text-teal-700 dark:text-teal-300",
	"preset6":  "bg-emerald-500/10 text-emerald-700 dark:text-emerald-300",
	"preset7":  "bg-blue-500/10 text-blue-700 dark:text-blue-300",
	"preset8":  "bg-purple-500/10 text-purple-700 dark:text-purple-300",
	"preset9":  "bg-rose-500/10 text-rose-700 dark:text-rose-300",
	"preset10": "bg-zinc-500/10 text-zinc-700 dark:text-zinc-300",
	"preset11": "bg-stone-500/10 text-stone-700 dark:text-stone-300",
	"preset12": "bg-slate-500/10 text-slate-700 dark:text-slate-300",
	"preset13": "bg-gray-500/10 text-gray-700 dark:text-gray-300",
	"preset14": "bg-neutral-500/10 text-neutral-700 dark:text-neutral-300",
	"preset15": "bg-red-700/20 text-red-900 dark:text-red-300",
	"preset16": "bg-orange-700/20 text-orange-900 dark:text-orange-300",
	"preset17": "bg-amber-700/20 text-amber-900 dark:text-amber-300",
	"preset18": "bg-yellow-700/20 text-yellow-900 dark:text-yellow-300",
	"preset19": "bg-green-700/20 text-green-900 dark:text-green-300",
	"preset20": "bg-teal-700/20 text-teal-900 dark:text-teal-300",
	"preset21": "bg-emerald-700/20 text-emerald-900 dark:text-emerald-300",
	"preset22": "bg-blue-700/20 text-blue-900 dark:text-blue-300",
	"preset23": "bg-purple-700/20 text-purple-900 dark:text-purple-300",
	"preset24": "bg-rose-700/20 text-rose-900 dark:text-rose-300",
}

// outlookDraftLeftoverProvider marks the label_sync_state rows of Outlook
// drafts that Gofer is done with but Outlook still has.
const outlookDraftLeftoverProvider = "outlook-draft-leftover"

// OutlookDraftAccount returns the Microsoft account that an Outlook account is
// signed in to. An account that is turned off, being deleted or of a blocked
// user is sql.ErrNoRows.
func (db *DB) OutlookDraftAccount(ctx context.Context, account string) (string, error) {
	var subject string
	err := db.Read().QueryRowContext(ctx, `SELECT a.provider_account_id FROM accounts a
		JOIN users u ON u.id=a.user_id AND u.status='active'
		WHERE a.id=? AND a.provider='outlook' AND a.is_deleting=0 AND a.email_sync_enabled=1`, account).Scan(&subject)
	return subject, err
}

// OutlookDraftLeftover is an Outlook draft that Gofer is done with, to be
// removed once Outlook takes the request. Subject is the Microsoft account it
// is in. ChangeKey is Outlook's version of the draft at the last failed try, or
// empty when no try has read it.
type OutlookDraftLeftover struct {
	AccountID         string
	ProviderMessageID string
	Subject           string
	ChangeKey         string
	RetryAt           time.Time
	Since             time.Time
}

type outlookDraftLeftoverState struct {
	Subject   string    `json:"subject"`
	ChangeKey string    `json:"change_key,omitempty"`
	RetryAt   time.Time `json:"retry_at"`
	Since     time.Time `json:"since"`
}

// SaveOutlookDraftLeftover remembers a draft to remove, or when to try again.
// A draft already remembered keeps the time it was first left behind.
func (db *DB) SaveOutlookDraftLeftover(ctx context.Context, leftover OutlookDraftLeftover) error {
	if leftover.Since.IsZero() {
		leftover.Since = time.Now()
	}
	state, err := json.Marshal(outlookDraftLeftoverState{Subject: leftover.Subject, ChangeKey: leftover.ChangeKey, RetryAt: leftover.RetryAt.UTC(), Since: leftover.Since.UTC()})
	if err != nil {
		return err
	}
	_, err = db.Write().ExecContext(ctx, `INSERT INTO label_sync_state(account_id,provider_type,scope,cursor) VALUES(?,?,?,?)
		ON CONFLICT(account_id,provider_type,scope) DO UPDATE SET cursor=excluded.cursor,updated_at=CURRENT_TIMESTAMP`,
		leftover.AccountID, outlookDraftLeftoverProvider, leftover.ProviderMessageID, string(state))
	if err != nil {
		return fmt.Errorf("save Outlook draft leftover: %w", err)
	}
	return nil
}

// DueOutlookDraftLeftovers lists the drafts whose next try is due at now.
func (db *DB) DueOutlookDraftLeftovers(ctx context.Context, now time.Time) ([]OutlookDraftLeftover, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT account_id, scope, cursor FROM label_sync_state WHERE provider_type=? ORDER BY account_id, scope`, outlookDraftLeftoverProvider)
	if err != nil {
		return nil, fmt.Errorf("list Outlook draft leftovers: %w", err)
	}
	defer rows.Close()
	var due []OutlookDraftLeftover
	for rows.Next() {
		var leftover OutlookDraftLeftover
		var raw string
		if err := rows.Scan(&leftover.AccountID, &leftover.ProviderMessageID, &raw); err != nil {
			return nil, fmt.Errorf("scan Outlook draft leftover: %w", err)
		}
		var state outlookDraftLeftoverState
		// A row that can't be read is due with no account and no time, so it
		// is dropped and nothing is removed for it.
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			state = outlookDraftLeftoverState{}
		}
		leftover.Subject, leftover.ChangeKey, leftover.RetryAt, leftover.Since = state.Subject, state.ChangeKey, state.RetryAt, state.Since
		if !leftover.RetryAt.After(now) {
			due = append(due, leftover)
		}
	}
	return due, rows.Err()
}

// ForgetOutlookDraftLeftover stops trying to remove a draft.
func (db *DB) ForgetOutlookDraftLeftover(ctx context.Context, accountID, providerMessageID string) error {
	if _, err := db.Write().ExecContext(ctx, `DELETE FROM label_sync_state WHERE account_id=? AND provider_type=? AND scope=?`,
		accountID, outlookDraftLeftoverProvider, providerMessageID); err != nil {
		return fmt.Errorf("forget Outlook draft leftover: %w", err)
	}
	return nil
}
