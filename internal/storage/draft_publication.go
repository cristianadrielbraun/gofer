package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// DraftPublication contains immutable candidate files and their delivery jobs.
// Stage runs after allocating the local ID, inside the write transaction. It
// must only perform local file work and must clean its candidate on any failure.
type DraftPublication struct {
	TextPath, HTMLPath, RawPath string
	Attachments                 []AttachmentRow
	Sync                        QueueIMAPDraftUpsertInput
	ProviderSync                *QueueUserProviderDraftInput
	Pending                     *QueueOutgoingSendInput
}

func (db *DB) PublishDraft(ctx context.Context, draft DraftMessageInput, stage func(int64) (DraftPublication, error)) (int64, error) {
	if draft.Date.IsZero() {
		draft.Date = time.Now().UTC()
	}
	if stage == nil {
		return 0, errors.New("draft staging is required")
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var collision bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages m WHERE account_id=? AND internet_message_id=? AND NOT EXISTS(SELECT 1 FROM message_folder_state s WHERE s.message_id=m.id AND s.is_draft=1))`, draft.AccountID, draft.InternetMessageID).Scan(&collision); err != nil {
		return 0, err
	}
	if collision {
		return 0, errors.New("message already exists outside Drafts")
	}
	var folder bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM folders WHERE id=? AND account_id=? AND role='drafts')`, draft.FolderID, draft.AccountID).Scan(&folder); err != nil {
		return 0, err
	}
	if !folder {
		return 0, errors.New("draft folder does not belong to account")
	}
	id, err := db.saveDraftMessageTx(ctx, tx, draft)
	if err != nil {
		return 0, err
	}
	c, err := stage(id)
	if err != nil {
		return 0, err
	}
	if c.ProviderSync != nil {
		p := c.ProviderSync
		if !db.userMailDelivery || p.State.AccountID != draft.AccountID || p.State.DraftKey != draft.InternetMessageID || p.State.FolderID != draft.FolderID {
			return 0, errors.New("provider draft sync identity mismatch")
		}
		p.State.LocalMessageID = id
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(s.remote_message_id,'') FROM messages m LEFT JOIN message_folder_state s ON s.message_id=m.id AND s.folder_id=? WHERE m.id=?`, draft.FolderID, id).Scan(&p.State.RemoteMessageID); err != nil {
			return 0, err
		}
		if p.State.Provider == "outlook" || p.State.Provider == "jmap" {
			// The draft's message is the draft itself.
			p.State.RemoteID = p.State.RemoteMessageID
		}
	} else {
		if c.Sync.State.AccountID != draft.AccountID || c.Sync.State.DraftKey != draft.InternetMessageID || c.Sync.State.FolderID != draft.FolderID {
			return 0, errors.New("draft sync identity mismatch")
		}
		c.Sync.State.LocalMessageID = id
		// Seed remote identity when editing a draft originally received by IMAP.
		// Existing tracked state wins, including a revision completed just before
		// this transaction; never overwrite it with a stale request snapshot.
		// It has no UID when the server renumbered the folder since.
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(s.remote_uid,0),COALESCE(f.uid_validity,0) FROM message_folder_state s JOIN folders f ON f.id=s.folder_id WHERE s.message_id=? AND s.folder_id=?`, id, draft.FolderID).Scan(&c.Sync.State.RemoteUID, &c.Sync.State.UIDValidity); err != nil {
			return 0, err
		}
		var trackedUID, trackedValidity uint32
		trackedErr := tx.QueryRowContext(ctx, `SELECT remote_uid,uid_validity FROM imap_draft_states WHERE account_id=? AND draft_key=?`, draft.AccountID, draft.InternetMessageID).Scan(&trackedUID, &trackedValidity)
		if trackedErr != nil && trackedErr != sql.ErrNoRows {
			return 0, trackedErr
		}
		if trackedUID > 0 {
			c.Sync.State.RemoteUID = trackedUID
			c.Sync.State.UIDValidity = trackedValidity
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE messages SET body_text_path=?,body_html_path=?,body_html_original_path='',raw_path=?,has_attachments=? WHERE id=?`, c.TextPath, c.HTMLPath, c.RawPath, showsAttachments(c.Attachments), id); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE message_id=?`, id); err != nil {
		return 0, err
	}
	for _, a := range c.Attachments {
		if _, err := tx.ExecContext(ctx, `INSERT INTO attachments(message_id,filename,content_type,size_bytes,content_id,inline,storage_path) VALUES(?,?,?,?,?,?,?)`, id, a.Filename, a.ContentType, a.SizeBytes, a.ContentID, a.Inline, a.StoragePath); err != nil {
			return 0, err
		}
	}
	if c.ProviderSync != nil {
		if err := queueUserProviderDraftTx(ctx, tx, *c.ProviderSync, "upsert"); err != nil {
			return 0, err
		}
	} else {
		if _, err := queueIMAPDraftUpsertTx(ctx, tx, c.Sync); err != nil {
			return 0, err
		}
	}
	if p := c.Pending; p != nil {
		if p.AccountID != draft.AccountID || p.ID == "" || p.Transport == "" || p.DraftID != draft.InternetMessageID || len(p.MIMEData) == 0 || len(p.MessageJSON) == 0 || len(p.EnvelopeRecipients) == 0 {
			return 0, errors.New("pending send payload mismatch")
		}
		recipients, err := json.Marshal(p.EnvelopeRecipients)
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE outgoing_sends SET transport=?,envelope_from=?,envelope_recipients=?,mime_data=?,message_json=?,updated_at=CURRENT_TIMESTAMP WHERE id=? AND account_id=? AND message_id=? AND status='pending'`, p.Transport, p.EnvelopeFrom, string(recipients), p.MIMEData, string(p.MessageJSON), p.ID, draft.AccountID, id); err != nil {
			return 0, err
		}
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{id}); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	db.UpsertObservedContactsForMessage(ctx, draft.AccountID, draft.FromName, draft.FromEmail, draft.ToRecipients, draft.CCRecipients, draft.BCCRecipients, draft.Date)
	db.RefreshFolderUnreadCount(ctx, draft.FolderID)
	return id, nil
}

// DraftVersion identifies one saved draft. A provider revision survives
// sync replacing the cached body and dates. Other drafts use the row and
// the full time of the save, which also changes on an identical resave. In
// the shared store, a draft in a Gmail, Outlook or JMAP account adds the ID
// of its copy there: every save makes a new copy. Provider is set for a
// draft with a revision or a copy, whose stored body sync can drop.
type DraftVersion struct {
	Token    string
	SavedAt  time.Time
	Provider bool
	First    bool
	copyID   string
}

// Is reports whether version, which an editor or a send got earlier, is still
// this version of the draft. Sync reading the copy of that save back gives
// the draft the provider's date, which doesn't make it another version.
func (v DraftVersion) Is(version string) bool {
	if version == "" || version == v.Token {
		return version != ""
	}
	saved, copyID, _ := strings.Cut(version, " ")
	if !providerDate(v.SavedAt) {
		// The time of a save in Gofer belongs to that save alone. Sends
		// queued by older versions of Gofer have nothing else.
		current, _, _ := strings.Cut(v.Token, " ")
		return saved == current
	}
	_, date, _ := strings.Cut(saved, ":")
	at, err := time.Parse(time.RFC3339Nano, date)
	return copyID != "" && copyID == v.copyID && err == nil && !providerDate(at)
}

// providerDate tells a date that came from a provider from the time of a save
// in Gofer. Providers give milliseconds at most, and Gofer's clock is finer.
func providerDate(at time.Time) bool {
	return at.Nanosecond()%int(time.Millisecond) == 0
}

// LocalDraftVersion returns the version of a locally saved message without
// a provider revision. A missing date cannot identify a save.
func LocalDraftVersion(id int64, date time.Time) string {
	if date.IsZero() {
		return ""
	}
	return fmt.Sprintf("%d:%s", id, date.UTC().Format(time.RFC3339Nano))
}

// ProviderDraftVersion is LocalDraftVersion for a draft that was also saved
// to its Gmail, Outlook or JMAP account, as the copy with copyID.
func ProviderDraftVersion(id int64, date time.Time, copyID string) string {
	version := LocalDraftVersion(id, date)
	if version == "" || copyID == "" {
		return version
	}
	return version + " " + copyID
}

// DraftVersion returns the version of this exact draft, or sql.ErrNoRows
// when the message no longer belongs to the draft.
func (db *DB) DraftVersion(ctx context.Context, accountID, key string, id int64) (DraftVersion, error) {
	return db.draftVersion(ctx, db.Read(), accountID, key, id)
}

func (db *DB) draftVersion(ctx context.Context, q queryRower, accountID, key string, id int64) (DraftVersion, error) {
	revision, copyID := "''", `CASE WHEN a.provider IN ('gmail','outlook','jmap') THEN `+anyProviderCopyIDSQL("m")+` ELSE '' END`
	if db.userMailDelivery {
		copyID = "''"
		revision = `COALESCE((SELECT local_revision FROM gofer_provider_draft_states
			WHERE account_id=m.account_id AND draft_key=m.internet_message_id AND local_message_id=m.id), '')`
	}
	var saved sqliteNullTime
	var v DraftVersion
	var otherCopy bool
	err := q.QueryRowContext(ctx, `SELECT m.date_received, COALESCE(m.created_at=m.date_received,0), `+revision+`, `+copyID+`,
		EXISTS (SELECT 1 FROM message_folder_copies c WHERE c.message_id=m.id AND c.remote_message_id != `+anyProviderCopyIDSQL("m")+`)
		FROM messages m JOIN accounts a ON a.id=m.account_id WHERE m.id=? AND m.account_id=? AND m.internet_message_id=?
		AND EXISTS (SELECT 1 FROM message_folder_state WHERE message_id=m.id AND is_draft=1 AND is_deleted=0)`,
		id, accountID, key).Scan(&saved, &v.First, &v.Token, &v.copyID, &otherCopy)
	if err != nil {
		return DraftVersion{}, err
	}
	// Older rows used a creation time rounded to seconds. Equality there
	// cannot distinguish two saves made in that second.
	v.SavedAt = saved.Time
	v.First = v.First && saved.Time.Nanosecond() != 0
	v.Provider = v.Token != "" || v.copyID != ""
	if v.Token == "" {
		v.Token = ProviderDraftVersion(id, saved.Time, v.copyID)
	}
	if otherCopy {
		// Sync found a second copy, such as an edit made in another app, and
		// the date can be that one's.
		v.copyID = ""
	}
	return v, nil
}

// DiscardIMAPDraft cancels waiting delivery and retains remote deletion even
// after the local row is gone. An in-flight send keeps its immutable snapshot.
func (db *DB) DiscardIMAPDraft(ctx context.Context, accountID, draftKey string) (string, error) {
	return db.discardDraft(ctx, accountID, draftKey, nil, "")
}

// DiscardDeliveredDraft removes the matched draft and queues remote cleanup
// together. A save since the caller checked the body leaves both untouched.
func (db *DB) DiscardDeliveredDraft(ctx context.Context, send OutgoingSend, version string) (string, error) {
	return db.discardDraft(ctx, send.AccountID, send.DraftID, &send, version)
}

func (db *DB) discardDraft(ctx context.Context, accountID, draftKey string, delivered *OutgoingSend, version string) (string, error) {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var id int64
	var folder, remote string
	var provider, subject, providerID string
	var uid, validity uint32
	err = tx.QueryRowContext(ctx, `SELECT m.id,f.id,f.remote_id,COALESCE(s.remote_uid,0),COALESCE(f.uid_validity,0),a.provider,COALESCE(a.provider_account_id,''),COALESCE(s.remote_message_id,'') FROM messages m JOIN accounts a ON a.id=m.account_id JOIN message_folder_state s ON s.message_id=m.id JOIN folders f ON f.id=s.folder_id WHERE m.account_id=? AND m.internet_message_id=? AND s.is_draft=1 LIMIT 1`, accountID, draftKey).Scan(&id, &folder, &remote, &uid, &validity, &provider, &subject, &providerID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if delivered != nil {
		if id != delivered.MessageID || version == "" {
			return "", nil
		}
		current, err := db.draftVersion(ctx, tx, accountID, draftKey, id)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !current.Is(version)) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("check delivered draft: %w", err)
		}
		// A later send or an unresolved attempt still owns this draft.
		var keep bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM outgoing_sends
			WHERE message_id=? AND (id<>? OR status IN ('failed','ambiguous','canceled')))`, id, delivered.ID).Scan(&keep); err != nil {
			return "", fmt.Errorf("check draft delivery: %w", err)
		}
		if keep {
			return "", nil
		}
	}
	if provider != "imap" && !db.userMailDelivery {
		// In the shared store the delivery worker removes the provider
		// copy by its recorded remote ID after the local transaction.
		if delivered == nil {
			return "", errors.New("provider draft discard requires a marked user store")
		}
	} else if provider != "imap" {
		state := UserProviderDraftState{AccountID: accountID, DraftKey: draftKey, LocalMessageID: id, FolderID: folder, Provider: provider, MailboxSubject: subject, RemoteMessageID: providerID}
		if provider == "outlook" || provider == "jmap" {
			state.RemoteID = providerID
		}
		if err := queueUserProviderDraftTx(ctx, tx, QueueUserProviderDraftInput{State: state}, "delete"); err != nil {
			return "", err
		}
	} else {
		var trackedUID, trackedValidity uint32
		trackedErr := tx.QueryRowContext(ctx, `SELECT remote_uid,uid_validity FROM imap_draft_states WHERE account_id=? AND draft_key=?`, accountID, draftKey).Scan(&trackedUID, &trackedValidity)
		if trackedErr != nil && trackedErr != sql.ErrNoRows {
			return "", trackedErr
		}
		if trackedUID > 0 {
			uid, validity = trackedUID, trackedValidity
		}
		if _, err := queueIMAPDraftDeleteTx(ctx, tx, IMAPDraftState{AccountID: accountID, DraftKey: draftKey, LocalMessageID: id, FolderID: folder, FolderRemoteName: remote, RemoteUID: uid, UIDValidity: validity}); err != nil {
			return "", err
		}
	}
	if delivered == nil {
		if _, err := tx.ExecContext(ctx, `UPDATE outgoing_sends SET status='canceled',locked_at=NULL,envelope_recipients='[]',mime_data=NULL,message_json='',updated_at=CURRENT_TIMESTAMP WHERE message_id=? AND status IN ('pending','failed','ambiguous')`, id); err != nil {
			return "", err
		}
	}
	for _, q := range []string{`DELETE FROM message_folder_state WHERE message_id=?`, `DELETE FROM message_recipients WHERE message_id=?`, `DELETE FROM message_references WHERE message_id=?`, `DELETE FROM unresolved_references WHERE child_message_id=?`, `DELETE FROM messages WHERE id=?`} {
		if _, err := tx.ExecContext(ctx, q, id); err != nil {
			return "", fmt.Errorf("discard draft: %w", err)
		}
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{id}); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	db.RefreshFolderUnreadCount(ctx, folder)
	return folder, nil
}
