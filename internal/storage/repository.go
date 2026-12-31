package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"log"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	mailmessage "github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/sharedmailbox"
	"github.com/cristianadrielbraun/gofer/internal/store"
	"github.com/google/uuid"
)

var reHTMLTag = regexp.MustCompile(`<[^>]*>`)
var reMultiNewline = regexp.MustCompile(`\n{3,}`)

func stripHTMLTags(s string) string {
	s = strings.ReplaceAll(s, "<br>", "\n")
	s = strings.ReplaceAll(s, "<br/>", "\n")
	s = strings.ReplaceAll(s, "<br />", "\n")
	s = reHTMLTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = reMultiNewline.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func nullStringValue(v sql.NullString) string {
	if v.Valid {
		return v.String
	}
	return ""
}

func truncatePreview(s string) string {
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	runes := []rune(s)
	if len(runes) > 200 {
		return string(runes[:200])
	}
	return s
}

func previewFromBodyPaths(textPath, htmlPath string) string {
	if textPath != "" {
		if data, err := store.ReadMessageFile(textPath); err == nil && len(data) > 0 {
			if preview := mailmessage.PreviewFromText(string(data)); preview != "" {
				return preview
			}
		}
	}
	if htmlPath != "" {
		if data, err := store.ReadMessageFile(htmlPath); err == nil && len(data) > 0 {
			if preview := mailmessage.PreviewFromHTML(data); preview != "" {
				return preview
			}
		}
	}
	return ""
}

// Initials are the letters an avatar shows when there is no picture.
func Initials(name string) string { return initials(name) }

func initials(name string) string {
	parts := strings.Fields(name)
	if len(parts) >= 2 {
		return strings.ToUpper(firstRune(parts[0]) + firstRune(parts[1]))
	}
	runes := []rune(name)
	if len(runes) >= 2 {
		return strings.ToUpper(string(runes[:2]))
	}
	return strings.ToUpper(name)
}

func contactFromSender(name, email string) models.Contact {
	display := strings.TrimSpace(name)
	if display == "" {
		display = strings.TrimSpace(email)
	}
	return models.Contact{Name: display, Email: email, Initials: initials(display), AvatarHash: avatarresolver.GravatarHash(email)}
}

func firstRune(s string) string {
	for _, r := range s {
		return string(r)
	}
	return ""
}

// formatRelativeDate writes a list date in the request's language and date
// format: the time today, "Yesterday", or the date.
func formatRelativeDate(ctx context.Context, t, now time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	return i18n.Dates(ctx).Relative(t.In(loc), now.In(loc))
}

// formatRelativeDateWithTime is formatRelativeDate with the time added to
// dates before today, for lists set to always show the time.
func formatRelativeDateWithTime(ctx context.Context, t, now time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	return i18n.Dates(ctx).RelativeWithTime(t.In(loc), now.In(loc))
}

func formatFullDateTime(ctx context.Context, t time.Time, loc *time.Location) string {
	if loc == nil {
		loc = time.Local
	}
	return i18n.Dates(ctx).WeekdayDateTime(t.In(loc))
}

func isStarredFolder(folderID string) bool {
	return folderID == "starred" || strings.HasPrefix(folderID, "starred-")
}

func isUnifiedFolderID(folderID string) bool {
	switch folderID {
	case "inbox", "starred", "sent", "drafts", "scheduled", "archive", "all", "spam", "trash":
		return true
	default:
		return false
	}
}

// allMailLeftOut are the roles whose folders the unified All folder leaves
// out: it holds every other folder of the accounts it shows.
const allMailLeftOut = `('spam', 'junk', 'trash')`

// sharedFolderInUnifiedSQL keeps hidden, stale and disabled shared folders
// out of every unified view, including the independent badge queries.
func sharedFolderInUnifiedSQL(alias string) string {
	return alias + ".shared_mailbox != '' AND " + alias + ".selectable=1 AND " + alias + ".discovery_state='active' AND " + sharedMailboxOnSQL(alias) + " AND " + sharedMailboxesInUnifiedSQL(alias)
}

func unifiedFolderRolePredicate(alias, folderID string) (string, []any) {
	column := "role"
	if alias != "" {
		column = alias + ".role"
	}
	if folderID == "all" {
		if alias == "" {
			return "COALESCE(role, '') NOT IN " + allMailLeftOut, nil
		}
		// A shared mailbox's folders count by their role there, and only
		// while the mailbox is on and in unified folders, as for the others.
		return "((" + alias + ".shared_mailbox = '' AND COALESCE(" + alias + ".role, '') NOT IN " + allMailLeftOut + ") OR (" +
			sharedFolderInUnifiedSQL(alias) + " AND COALESCE(" + alias + ".shared_role, '') NOT IN " + allMailLeftOut + "))", nil
	}
	roles := []any{folderID}
	match := column + " = ?"
	if folderID == "spam" {
		roles = []any{"spam", "junk"}
		match = column + " IN (?, ?)"
	}
	if alias == "" {
		return match, roles
	}
	// A shared mailbox's folder of the role joins in too, unless the user
	// turned the mailbox off or keeps shared mailboxes out of unified
	// folders.
	shared := alias + ".shared_role = ?"
	if folderID == "spam" {
		shared = alias + ".shared_role IN (?, ?)"
	}
	predicate := "((" + alias + ".shared_mailbox='' AND " + match + ") OR (" + sharedFolderInUnifiedSQL(alias) + " AND " + shared + "))"
	return predicate, append(append([]any{}, roles...), roles...)
}

// sharedMailboxesInUnifiedSQL is true when the folder's owner chose to have
// shared mailboxes in unified folders (sharedmailbox.KeyInUnified); they are
// left out until then.
func sharedMailboxesInUnifiedSQL(alias string) string {
	return sharedMailboxSettingOnSQL(alias, sharedmailbox.KeyInUnified)
}

// sharedMailboxSettingOnSQL is true when the owner of the folder alias names
// turned on the shared mailbox setting key, one of sharedmailbox's flags
// that are off by default.
func sharedMailboxSettingOnSQL(alias, key string) string {
	return `COALESCE(CAST((SELECT json_extract(unified_setting.value, '$.` + key + `')
		FROM app_settings unified_setting JOIN accounts unified_account ON unified_account.user_id = unified_setting.user_id
		WHERE unified_account.id = ` + alias + `.account_id AND unified_setting.key = 'ui_settings') AS TEXT), '') IN ('true', '1', 'on')`
}

// unifiedOneCopySQL is allMailOneCopySQL for the All folder and nothing for
// the others, whose folders hold a message once.
func unifiedOneCopySQL(folderID, stateAlias string) (string, []any) {
	if folderID != "all" {
		return "", nil
	}
	return allMailOneCopySQL(stateAlias)
}

// allMailOneCopySQL keeps, in the All folder, one copy of a message that is
// in several of its folders, as with Gmail labels: the copy in stateAlias
// is left out when the message is also in an All folder with a lower ID.
// Without it the message would count, and weigh, once per folder.
func allMailOneCopySQL(stateAlias string) (string, []any) {
	predicate, args := unifiedFolderRolePredicate("other_folder", "all")
	return ` AND NOT EXISTS (SELECT 1 FROM message_folder_state other_copy
		JOIN folders other_folder ON other_folder.id = other_copy.folder_id
		WHERE other_copy.message_id = ` + stateAlias + `.message_id AND other_copy.is_deleted = 0
		AND other_copy.folder_id < ` + stateAlias + `.folder_id AND ` + predicate + `)`, args
}

// unifiedFolderHasRole reports whether a folder of the role belongs to the
// unified folder: any but Spam and Trash for All, the role's own otherwise.
func unifiedFolderHasRole(folderID, role string) bool {
	if folderID == "all" {
		switch strings.ToLower(role) {
		case "spam", "junk", "trash":
			return false
		}
		return true
	}
	return unifiedFolderIDFromRole(role) == folderID
}

// Starred has no folder role. Use the same mailbox visibility as Inbox
// when selecting a starred message and when counting its unread badge.
func unifiedStarredMailboxSQL() string {
	return `EXISTS (SELECT 1 FROM folders sf WHERE sf.id=mfs.folder_id AND (sf.shared_mailbox='' OR (` + sharedFolderInUnifiedSQL("sf") + `)))`
}

func unifiedFolderIDFromRole(role string) string {
	if role == "junk" {
		return "spam"
	}
	return role
}

func unifiedFolderAccountSettingKey(folderID, accountID string) string {
	return "unified_folder_" + folderID + "_account_" + accountID + "_enabled"
}

func (db *DB) unifiedFolderAccountFilter(ctx context.Context, userID, folderID, accountAlias string) (string, []any, error) {
	if folderID == "scheduled" {
		return "", nil, nil
	}
	// Settings use the same reader pool, so load them before opening the cursor.
	settings := db.GetUISettings(ctx, userID)

	rows, err := db.Read().QueryContext(ctx,
		`SELECT id FROM accounts
		 WHERE user_id = ? AND COALESCE(is_deleting, 0) = 0 AND COALESCE(email_sync_enabled, 1) = 1
		   AND COALESCE(hidden, 0) = 0
		 ORDER BY id`, userID)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()

	var ids []any
	for rows.Next() {
		var accountID string
		if err := rows.Scan(&accountID); err != nil {
			return "", nil, err
		}
		if settings[unifiedFolderAccountSettingKey(folderID, accountID)] == "false" {
			continue
		}
		ids = append(ids, accountID)
	}
	if err := rows.Err(); err != nil {
		return "", nil, err
	}
	if len(ids) == 0 {
		return " AND 1 = 0", nil, nil
	}

	column := "account_id"
	if accountAlias != "" {
		column = accountAlias + ".id"
	}
	return " AND " + column + " IN (" + strings.TrimRight(strings.Repeat("?,", len(ids)), ",") + ")", ids, nil
}

func normalizeSubject(subject string) string {
	return mailmessage.BaseSubject(subject)
}

type folderRow struct {
	folder   models.Folder
	parentID sql.NullString
	// place is where the user put the folder among the ones next to it
	// (folder_order.go).
	place sql.NullInt64
}

type UpsertFolderInput struct {
	ID                string
	AccountID         string
	ParentID          string
	RemoteID          string
	ProviderRemoteID  string
	Name              string
	Icon              string
	Role              string
	Selectable        bool
	SortOrder         int
	CountsKnown       bool
	TotalCount        int
	UnreadCount       int
	MailboxAttributes []keywords.MailboxAttribute
	// SharedMailbox and SharedRole place a folder in a shared mailbox
	// (mail/imap/shared.go); "" for the account's own folders.
	SharedMailbox string
	SharedRole    string
}

func (db *DB) UpsertFolders(ctx context.Context, folders []UpsertFolderInput) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO folders (id, account_id, parent_id, remote_id, provider_remote_id, name, icon, role, selectable, sort_order, total_count, unread_count, mailbox_attributes, shared_mailbox, shared_role)
		VALUES (?, ?, NULL, ?, ?, ?, ?, ?, ?, ?, CASE WHEN ? THEN ? ELSE 0 END, CASE WHEN ? THEN ? ELSE 0 END, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			shared_mailbox = excluded.shared_mailbox,
			shared_role = excluded.shared_role,
			parent_id = NULL,
			remote_id = excluded.remote_id,
			provider_remote_id = CASE WHEN excluded.provider_remote_id != '' THEN excluded.provider_remote_id ELSE folders.provider_remote_id END,
			name = excluded.name,
			icon = excluded.icon,
			role = excluded.role,
			selectable = excluded.selectable,
			sort_order = excluded.sort_order,
			mailbox_attributes = COALESCE(excluded.mailbox_attributes, folders.mailbox_attributes),
			total_count = CASE WHEN ? THEN ? ELSE folders.total_count END,
			unread_count = CASE WHEN ? THEN ? ELSE folders.unread_count END,
			updated_at = CURRENT_TIMESTAMP`)
	if err != nil {
		return fmt.Errorf("prepare upsert: %w", err)
	}
	defer stmt.Close()

	for _, f := range folders {
		if strings.TrimSpace(f.ID) == "" {
			return fmt.Errorf("upsert folder %q: folder ID is required", f.Name)
		}
		countsKnown := boolInt(f.CountsKnown)
		if _, err := stmt.ExecContext(ctx,
			f.ID, f.AccountID, f.RemoteID, f.ProviderRemoteID, f.Name, f.Icon, f.Role, boolInt(f.Selectable), f.SortOrder,
			countsKnown, clampNonNegative(f.TotalCount), countsKnown, clampNonNegative(f.UnreadCount),
			encodeMetadata(f.MailboxAttributes), f.SharedMailbox, f.SharedRole,
			countsKnown, clampNonNegative(f.TotalCount), countsKnown, clampNonNegative(f.UnreadCount),
		); err != nil {
			return fmt.Errorf("upsert folder %s: %w", f.ID, err)
		}
	}

	parentStmt, err := tx.PrepareContext(ctx, `UPDATE folders SET parent_id = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare folder parent update: %w", err)
	}
	defer parentStmt.Close()

	for _, f := range folders {
		if f.ParentID == "" {
			continue
		}
		if _, err := parentStmt.ExecContext(ctx, f.ParentID, f.ID); err != nil {
			return fmt.Errorf("update folder parent %s: %w", f.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	// Rules imported before these folders were here may be waiting for
	// them, as rules a profile import brings for an account it adds. A rule
	// that can't be given its folders doesn't stop the folders syncing.
	var accounts []string
	for _, f := range folders {
		if !slices.Contains(accounts, f.AccountID) {
			accounts = append(accounts, f.AccountID)
		}
	}
	if err := db.findMissingMailRuleFolders(ctx, accounts); err != nil {
		log.Printf("upsert folders: %v", err)
	}
	// So may folders' choices about keeping their mail.
	if err := db.applyFolderKeepPresets(ctx, accounts); err != nil {
		log.Printf("upsert folders: %v", err)
	}
	return nil
}

// ListedProviderFolder is a folder the provider lists, with the provider's
// id for it.
type ListedProviderFolder struct {
	ID               string
	ProviderRemoteID string
	Name             string
}

// ListListedProviderFolders returns the folders an account's provider listed
// last time its folders were read.
func (db *DB) ListListedProviderFolders(ctx context.Context, accountID string) ([]ListedProviderFolder, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT id, provider_remote_id, name FROM folders
		WHERE account_id = ? AND COALESCE(provider_remote_id, '') != ''
		  AND COALESCE(discovery_state, 'active') = 'active'
		ORDER BY id`, strings.TrimSpace(accountID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var folders []ListedProviderFolder
	for rows.Next() {
		var f ListedProviderFolder
		if err := rows.Scan(&f.ID, &f.ProviderRemoteID, &f.Name); err != nil {
			return nil, err
		}
		folders = append(folders, f)
	}
	return folders, rows.Err()
}

// SetFolderCounts saves the message counts a provider gives for a folder.
func (db *DB) SetFolderCounts(ctx context.Context, folderID string, totalCount, unreadCount int) error {
	_, err := db.Write().ExecContext(ctx, `
		UPDATE folders SET total_count = ?, unread_count = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND (total_count != ? OR unread_count != ?)`,
		clampNonNegative(totalCount), clampNonNegative(unreadCount), folderID, clampNonNegative(totalCount), clampNonNegative(unreadCount))
	return err
}

func (db *DB) MarkUnlistedProviderFoldersNonSelectable(ctx context.Context, accountID string, providerRemoteIDs []string) error {
	return db.markUnlistedProviderFolders(ctx, accountID, providerRemoteIDs, nil)
}

func (db *DB) markUnlistedProviderFolders(ctx context.Context, accountID string, providerRemoteIDs []string, mailbox *string) error {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil
	}

	seen := map[string]bool{}
	args := []any{accountID}
	for _, id := range providerRemoteIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		args = append(args, id)
	}

	query := `UPDATE folders
	          SET selectable = 0, updated_at = CURRENT_TIMESTAMP
	          WHERE account_id = ?
	            AND COALESCE(provider_remote_id, '') != ''`
	if len(args) > 1 {
		query += ` AND provider_remote_id NOT IN (` + sqlPlaceholders(len(args)-1) + `)`
	}
	if mailbox != nil {
		query += " AND shared_mailbox = ?"
		args = append(args, *mailbox)
	}
	_, err := db.Write().ExecContext(ctx, query, args...)
	return err
}

// pendingThreadTotals collects the conversations a batch changed, so each
// one's totals are recomputed once, after the batch's folder states are
// saved. A nil set recomputes them at once.
type pendingThreadTotals map[threadRef]struct{}

type threadRef struct{ accountID, threadID string }

func (db *DB) threadTotalsChangedTx(ctx context.Context, tx *sql.Tx, pending pendingThreadTotals, accountID, threadID string) error {
	if pending == nil {
		return db.updateThreadAggregatesTx(ctx, tx, accountID, threadID)
	}
	pending[threadRef{accountID, threadID}] = struct{}{}
	return nil
}

func (db *DB) flushThreadTotalsTx(ctx context.Context, tx *sql.Tx, pending pendingThreadTotals) error {
	for ref := range pending {
		if err := db.updateThreadAggregatesTx(ctx, tx, ref.accountID, ref.threadID); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) reconcileMessageThreadTx(ctx context.Context, tx *sql.Tx, msgID int64, accountID, messageID, inReplyTo, refsRaw, subject string, sentAt time.Time, pending pendingThreadTotals) error {
	return db.relinkMessageThreadTx(ctx, tx, msgID, accountID, messageID, inReplyTo, refsRaw, subject, sentAt, pending, false)
}

// relinkMessageThreadTx is reconcileMessageThreadTx. With olderOnly, a
// message without reply headers joins only a conversation of older mail with
// its subject, as when relinking every message oldest first.
func (db *DB) relinkMessageThreadTx(ctx context.Context, tx *sql.Tx, msgID int64, accountID, messageID, inReplyTo, refsRaw, subject string, sentAt time.Time, pending pendingThreadTotals, olderOnly bool) error {
	normalizedSubject := normalizeSubject(subject)
	refs := mailmessage.ThreadReferences(refsRaw, inReplyTo)

	if _, err := tx.ExecContext(ctx, `DELETE FROM message_references WHERE message_id = ?`, msgID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM unresolved_references WHERE child_message_id = ?`, msgID); err != nil {
		return err
	}
	var current sql.NullString
	var box string
	if err := tx.QueryRowContext(ctx, `SELECT thread_id, graph_mailbox FROM messages WHERE id = ?`, msgID).Scan(&current, &box); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	link := db.findMessageThreadTx(ctx, tx, msgID, accountID, box, inReplyTo, normalizedSubject, subject, refs, sentAt, olderOnly, func() messageParties {
		return db.messageParticipantsTx(ctx, tx, msgID, accountID)
	})
	// A message that starts a conversation keeps the thread it started, so
	// syncing it again does not move the conversation to a new thread.
	if link.newThread && current.String != "" {
		var own bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM threads WHERE id = ? AND root_message_id = ?)
			OR NOT EXISTS(SELECT 1 FROM messages WHERE account_id = ? AND thread_id = ? AND id != ?)`,
			current.String, msgID, accountID, current.String, msgID).Scan(&own); err != nil {
			return err
		}
		if own {
			link = messageThreadLink{threadID: current.String}
		}
	}
	var parentValue any
	if link.parentID.Valid {
		parentValue = link.parentID.Int64
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE messages SET thread_id = ?, thread_parent_id = ?, message_id_normalized = ?, normalized_subject = ?, in_reply_to = ?, "references" = ? WHERE id = ?`,
		link.threadID, parentValue, messageID, normalizedSubject, inReplyTo, refsRaw, msgID); err != nil {
		return err
	}
	if current.String != "" && current.String != link.threadID {
		if err := db.threadTotalsChangedTx(ctx, tx, pending, accountID, current.String); err != nil {
			return err
		}
	}
	return db.linkMessageThreadTx(ctx, tx, msgID, accountID, box, messageID, normalizedSubject, subject, refs, sentAt, link, pending)
}

// messageThreadLink is the conversation a message belongs to and the message
// it replies to. A new conversation is created by linkMessageThreadTx.
type messageThreadLink struct {
	threadID  string
	parentID  sql.NullInt64
	newThread bool
}

// findMessageThreadTx finds the conversation of message msgID, or of a
// message not saved yet when msgID is 0: the nearest referenced message's,
// then that of other mail referring to the same missing message, then, for
// mail whose references lead to no saved message, when the user groups by
// subject, one with the same subject as findSubjectThreadTx picks. Otherwise
// the message starts a new conversation.
func (db *DB) findMessageThreadTx(ctx context.Context, tx *sql.Tx, msgID int64, accountID, box, inReplyTo, normalizedSubject, subject string, refs []string, sentAt time.Time, olderOnly bool, participants func() messageParties) messageThreadLink {
	// referenced is whether any message this one refers to is saved.
	referenced := false
	for i := len(refs) - 1; i >= 0; i-- {
		var candidateID int64
		var candidateThread sql.NullString
		var candidateSubject string
		err := tx.QueryRowContext(ctx,
			`SELECT id, thread_id, normalized_subject FROM messages WHERE account_id = ? AND graph_mailbox = ? AND message_id_normalized = ? AND id != ? LIMIT 1`,
			accountID, box, refs[i], msgID).Scan(&candidateID, &candidateThread, &candidateSubject)
		if err == nil {
			referenced = true
		}
		if err == nil && candidateThread.Valid && candidateThread.String != "" {
			if refs[i] != inReplyTo && candidateSubject != normalizedSubject {
				continue
			}
			return messageThreadLink{threadID: candidateThread.String, parentID: sql.NullInt64{Int64: candidateID, Valid: true}}
		}
	}
	if threadID := db.findSiblingThreadTx(ctx, tx, msgID, accountID, box, inReplyTo, normalizedSubject, refs); threadID != "" {
		return messageThreadLink{threadID: threadID}
	}
	// Mail whose reply headers lead to no saved message is grouped by
	// subject like mail without them, as some senders' headers point only
	// to messages they never send.
	if !referenced {
		if threadID := db.findSubjectThreadTx(ctx, tx, msgID, accountID, box, normalizedSubject, subject, sentAt, olderOnly, participants); threadID != "" {
			return messageThreadLink{threadID: threadID}
		}
	}
	return messageThreadLink{threadID: uuid.NewString(), newThread: true}
}

// findSiblingThreadTx finds the conversation of other mail that refers to a
// message the mailbox does not have, for a message that refers to it too, or
// "" when there is none. Some senders, such as Jira, make every notification
// a reply to one message they never send, so without this each notification
// would start its own conversation. As with references to saved mail, a
// message other than the one this message replies to only counts when the
// subjects match.
func (db *DB) findSiblingThreadTx(ctx context.Context, tx *sql.Tx, msgID int64, accountID, box, inReplyTo, normalizedSubject string, refs []string) string {
	for i := len(refs) - 1; i >= 0; i-- {
		var threadID string
		err := tx.QueryRowContext(ctx,
			`SELECT m.thread_id FROM message_references mr JOIN messages m ON m.id = mr.message_id
			 WHERE mr.referenced_message_id = ? AND m.account_id = ? AND m.graph_mailbox = ? AND m.id != ? AND COALESCE(m.thread_id, '') != ''
			 AND (? OR m.normalized_subject = ?)
			 AND NOT EXISTS (SELECT 1 FROM messages p WHERE p.account_id = ? AND p.graph_mailbox = m.graph_mailbox AND p.message_id_normalized = ?)
			 ORDER BY m.date_received DESC, m.id DESC LIMIT 1`,
			refs[i], accountID, box, msgID, refs[i] == inReplyTo, normalizedSubject, accountID, refs[i]).Scan(&threadID)
		if err == nil {
			return threadID
		}
	}
	return ""
}

// linkMessageThreadTx records the rest of a message's threading once the
// message carries link's conversation: its references, the conversation when
// the message starts one, and the replies that were waiting for it.
func (db *DB) linkMessageThreadTx(ctx context.Context, tx *sql.Tx, msgID int64, accountID, box, messageID, normalizedSubject, subject string, refs []string, sentAt time.Time, link messageThreadLink, pending pendingThreadTotals) error {
	for i, ref := range refs {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO message_references (message_id, referenced_message_id, ordinal) VALUES (?, ?, ?)`,
			msgID, ref, i); err != nil {
			return err
		}
	}
	if link.newThread {
		if err := db.createThreadTx(ctx, tx, link.threadID, accountID, subject, normalizedSubject, msgID, sentAt); err != nil {
			return err
		}
	}
	for i, ref := range refs {
		var exists int
		_ = tx.QueryRowContext(ctx,
			`SELECT 1 FROM messages WHERE account_id = ? AND graph_mailbox = ? AND message_id_normalized = ? LIMIT 1`,
			accountID, box, ref).Scan(&exists)
		if exists == 0 {
			if _, err := tx.ExecContext(ctx,
				`INSERT OR IGNORE INTO unresolved_references (account_id, referenced_message_id, child_message_id, ordinal) VALUES (?, ?, ?, ?)`,
				accountID, ref, msgID, i); err != nil {
				return err
			}
		}
	}

	if messageID != "" {
		if err := db.resolveWaitingChildrenTx(ctx, tx, accountID, box, msgID, messageID, link.threadID, pending); err != nil {
			return err
		}
		if err := db.reattachResolvedChildrenTx(ctx, tx, msgID, accountID, box, messageID, normalizedSubject, link.threadID, pending); err != nil {
			return err
		}
	}
	return db.threadTotalsChangedTx(ctx, tx, pending, accountID, link.threadID)
}

func (db *DB) createThreadTx(ctx context.Context, tx *sql.Tx, threadID, accountID, subject, normalizedSubject string, rootMsgID int64, sentAt time.Time) error {
	if sentAt.IsZero() {
		sentAt = time.Now().UTC()
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO threads (id, account_id, subject, normalized_subject, root_message_id, last_message_at, message_count, unread_count)
		 VALUES (?, ?, ?, ?, ?, ?, 0, 0)`,
		threadID, accountID, subject, normalizedSubject, rootMsgID, sentAt)
	return err
}

func (db *DB) messageParticipantsTx(ctx context.Context, tx *sql.Tx, msgID int64, accountID string) messageParties {
	var from string
	_ = tx.QueryRowContext(ctx, `SELECT from_email FROM messages WHERE id = ?`, msgID).Scan(&from)
	parties := newMessageParties(db.accountEmailTx(ctx, tx, accountID), from)
	rows, err := tx.QueryContext(ctx, `SELECT email FROM message_recipients WHERE message_id = ?`, msgID)
	if err != nil {
		return parties
	}
	defer rows.Close()
	for rows.Next() {
		var email string
		if rows.Scan(&email) == nil {
			parties.add(email)
		}
	}
	return parties
}

// syncMessageParticipantsTx is messageParticipantsTx for a message not saved
// yet: its sender and the recipients it will be saved with.
func (db *DB) syncMessageParticipantsTx(ctx context.Context, tx *sql.Tx, m *SyncMessage) messageParties {
	parties := newMessageParties(db.accountEmailTx(ctx, tx, m.AccountID), m.FromEmail)
	for _, r := range m.ToRecipients {
		parties.add(r.Email)
	}
	for _, r := range m.CCRecipients {
		parties.add(r.Email)
	}
	return parties
}

func (db *DB) accountEmailTx(ctx context.Context, tx *sql.Tx, accountID string) string {
	var email string
	_ = tx.QueryRowContext(ctx, `SELECT lower(email_address) FROM accounts WHERE id = ?`, accountID).Scan(&email)
	return strings.TrimSpace(email)
}

func (db *DB) resolveWaitingChildrenTx(ctx context.Context, tx *sql.Tx, accountID, box string, parentMsgID int64, parentMessageID, threadID string, pending pendingThreadTotals) error {
	rows, err := tx.QueryContext(ctx,
		`DELETE FROM unresolved_references WHERE account_id = ? AND referenced_message_id = ?
		 AND EXISTS (SELECT 1 FROM messages WHERE id = child_message_id AND graph_mailbox = ?)
		 RETURNING child_message_id`, accountID, parentMessageID, box)
	if err != nil {
		return err
	}
	defer rows.Close()

	var children []int64
	for rows.Next() {
		var childID int64
		if err := rows.Scan(&childID); err != nil {
			return err
		}
		children = append(children, childID)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, childID := range children {
		var oldThread sql.NullString
		_ = tx.QueryRowContext(ctx, `SELECT thread_id FROM messages WHERE id = ?`, childID).Scan(&oldThread)
		if _, err := tx.ExecContext(ctx,
			`UPDATE messages SET thread_id = ?, thread_parent_id = ? WHERE id = ?`, threadID, parentMsgID, childID); err != nil {
			return err
		}
		if oldThread.Valid && oldThread.String != "" && oldThread.String != threadID {
			if err := db.threadTotalsChangedTx(ctx, tx, pending, accountID, oldThread.String); err != nil {
				return err
			}
		}
	}
	return nil
}

func (db *DB) reattachResolvedChildrenTx(ctx context.Context, tx *sql.Tx, parentMsgID int64, accountID, box, parentMessageID, normalizedSubject, threadID string, pending pendingThreadTotals) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT m.id, m.thread_id, COALESCE(m.in_reply_to, ''), COALESCE(m.normalized_subject, '')
		 FROM messages m
		 JOIN message_references mr ON mr.message_id = m.id
		 WHERE m.account_id = ? AND m.graph_mailbox = ? AND m.id != ? AND mr.referenced_message_id = ?`,
		accountID, box, parentMsgID, parentMessageID)
	if err != nil {
		return err
	}
	defer rows.Close()

	type child struct {
		id                int64
		threadID          sql.NullString
		inReplyTo         string
		normalizedSubject string
	}
	var children []child
	for rows.Next() {
		var c child
		if rows.Scan(&c.id, &c.threadID, &c.inReplyTo, &c.normalizedSubject) == nil {
			children = append(children, c)
		}
	}

	oldThreads := make(map[string]bool)
	for _, c := range children {
		if c.threadID.Valid && c.threadID.String == threadID {
			continue
		}
		if c.inReplyTo != parentMessageID && c.normalizedSubject != normalizedSubject {
			continue
		}
		if c.threadID.Valid && c.threadID.String != "" {
			oldThreads[c.threadID.String] = true
		}
		var parentValue any
		if c.inReplyTo == parentMessageID {
			parentValue = parentMsgID
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE messages SET thread_id = ?, thread_parent_id = ? WHERE id = ?`,
			threadID, parentValue, c.id); err != nil {
			return err
		}
	}

	for oldThread := range oldThreads {
		if oldThread != threadID {
			if err := db.threadTotalsChangedTx(ctx, tx, pending, accountID, oldThread); err != nil {
				return err
			}
		}
	}
	return nil
}

// updateThreadAggregatesTx recomputes a conversation's totals. Conversations
// never span accounts; the account keeps both lookups on the
// (account_id, thread_id, date_received) index instead of scanning every
// message.
func (db *DB) updateThreadAggregatesTx(ctx context.Context, tx *sql.Tx, accountID, threadID string) error {
	var subject, normalizedSubject string
	var rootID int64
	err := tx.QueryRowContext(ctx,
		`SELECT subject, normalized_subject, id, date_received
		 FROM messages WHERE account_id = ? AND thread_id = ? ORDER BY date_received ASC, id ASC LIMIT 1`, accountID, threadID,
	).Scan(&subject, &normalizedSubject, &rootID, new(sqliteNullTime))
	if errors.Is(err, sql.ErrNoRows) {
		// Its last message moved to another conversation or was removed.
		_, err = tx.ExecContext(ctx, `DELETE FROM threads WHERE id = ? AND account_id = ?`, threadID, accountID)
		return err
	}
	if err != nil {
		return nil
	}

	var count, unread int
	var latest sql.NullString
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(CASE WHEN COALESCE(mfs.is_read, 1) = 0 THEN 1 ELSE 0 END), 0), MAX(m.date_received)
		 FROM messages m LEFT JOIN message_folder_state mfs ON m.id = mfs.message_id
		 WHERE m.account_id = ? AND m.thread_id = ?`, accountID, threadID,
	).Scan(&count, &unread, &latest); err != nil {
		return err
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE threads SET account_id = ?, subject = ?, normalized_subject = ?, root_message_id = ?, last_message_at = ?, message_count = ?, unread_count = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		accountID, subject, normalizedSubject, rootID, latest, count, unread, threadID)
	if err != nil {
		return err
	}
	if rows, _ := res.RowsAffected(); rows == 0 {
		_, err = tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO threads (id, account_id, subject, normalized_subject, root_message_id, last_message_at, message_count, unread_count) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			threadID, accountID, subject, normalizedSubject, rootID, latest, count, unread)
	}
	return err
}

type threadingRepairMessage struct {
	id        int64
	accountID string
	msgID     string
	inReplyTo string
	refs      string
	subject   string
	sentAt    sql.NullString
}

func (db *DB) reconcileThreadingRepairMessageTx(ctx context.Context, tx *sql.Tx, m threadingRepairMessage) error {
	return db.relinkThreadingRepairMessageTx(ctx, tx, m, false)
}

func (db *DB) relinkThreadingRepairMessageTx(ctx context.Context, tx *sql.Tx, m threadingRepairMessage, olderOnly bool) error {
	messageID := mailmessage.NormalizeMessageID(m.msgID)
	if messageID == "" {
		messageID = fmt.Sprintf("local-%d@gofer.local", m.id)
	}
	inReplyTo := ""
	if ids := mailmessage.ParseMessageIDs(m.inReplyTo); len(ids) > 0 {
		inReplyTo = ids[0]
	}
	sentAt := time.Now().UTC()
	if m.sentAt.Valid {
		if parsed, ok := parseSQLiteDateTime(m.sentAt.String); ok {
			sentAt = parsed
		}
	}
	return db.relinkMessageThreadTx(ctx, tx, m.id, m.accountID, messageID, inReplyTo, m.refs, m.subject, sentAt, nil, olderOnly)
}

func (db *DB) EnsureThreading(ctx context.Context) error {
	const batchSize = 500

	log.Printf("storage: EnsureThreading started")
	var needs int
	if err := db.Read().QueryRowContext(ctx,
		`SELECT CASE WHEN EXISTS (SELECT 1 FROM messages WHERE COALESCE(thread_id, '') = '' OR COALESCE(message_id_normalized, '') = '')
		 OR (SELECT COUNT(*) FROM messages) > 0 AND (SELECT COUNT(*) FROM threads) = 0 THEN 1 ELSE 0 END`,
	).Scan(&needs); err != nil {
		return err
	}
	if needs == 0 {
		db.SetThreadingState(ThreadingState{InProgress: false, Processed: 0, Total: 0})
		log.Printf("storage: EnsureThreading not needed")
		return nil
	}
	log.Printf("storage: EnsureThreading backfill required")

	// Where conversations exist, only the messages missing one are linked,
	// as sync links new mail: replies waiting for a message join it then.
	// Without any, as before conversations existed, every message is.
	var hasThreads bool
	if err := db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM threads)`).Scan(&hasThreads); err != nil {
		return err
	}
	missing := ""
	if hasThreads {
		missing = ` WHERE COALESCE(thread_id, '') = '' OR COALESCE(message_id_normalized, '') = ''`
	}
	rows, err := db.Read().QueryContext(ctx,
		`SELECT id, account_id, COALESCE(internet_message_id, ''), in_reply_to, "references", subject, date_received
		 FROM messages`+missing+` ORDER BY date_received ASC, id ASC`)
	if err != nil {
		return err
	}

	type row = threadingRepairMessage
	var messages []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.accountID, &r.msgID, &r.inReplyTo, &r.refs, &r.subject, &r.sentAt); err != nil {
			rows.Close()
			return err
		}
		messages = append(messages, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	log.Printf("storage: EnsureThreading loaded %d message(s)", len(messages))
	db.SetThreadingState(ThreadingState{InProgress: true, Processed: 0, Total: len(messages)})

	for start := 0; start < len(messages); start += batchSize {
		end := start + batchSize
		if end > len(messages) {
			end = len(messages)
		}

		tx, err := db.Write().BeginTx(ctx, nil)
		if err != nil {
			return err
		}

		for i := start; i < end; i++ {
			var m row
			err := tx.QueryRowContext(ctx,
				`SELECT id, account_id, COALESCE(internet_message_id, ''), in_reply_to, "references", subject, date_received
				 FROM messages WHERE id = ?`, messages[i].id,
			).Scan(&m.id, &m.accountID, &m.msgID, &m.inReplyTo, &m.refs, &m.subject, &m.sentAt)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				tx.Rollback()
				return err
			}
			if err := db.reconcileThreadingRepairMessageTx(ctx, tx, m); err != nil {
				tx.Rollback()
				return err
			}
		}

		if err := tx.Commit(); err != nil {
			return err
		}

		db.SetThreadingState(ThreadingState{InProgress: true, Processed: end, Total: len(messages)})
		log.Printf("storage: EnsureThreading processed %d/%d", end, len(messages))
	}

	log.Printf("storage: EnsureThreading complete (%d messages)", len(messages))
	db.SetThreadingState(ThreadingState{InProgress: false, Processed: len(messages), Total: len(messages)})
	return nil
}

type sqliteNullTime struct {
	Time  time.Time
	Valid bool
}

func (nt *sqliteNullTime) Scan(value any) error {
	if value == nil {
		nt.Time = time.Time{}
		nt.Valid = false
		return nil
	}

	switch v := value.(type) {
	case time.Time:
		nt.Time = v.UTC()
		nt.Valid = true
		return nil
	case string:
		if parsed, ok := parseSQLiteDateTime(v); ok {
			nt.Time = parsed
			nt.Valid = true
			return nil
		}
	case []byte:
		if parsed, ok := parseSQLiteDateTime(string(v)); ok {
			nt.Time = parsed
			nt.Valid = true
			return nil
		}
	}

	nt.Time = time.Time{}
	nt.Valid = false
	return nil
}

func parseSQLiteDateTime(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999 -0700 -0700",
		"2006-01-02 15:04:05 -0700 -0700",
		// How the SQLite driver writes a time.Time whose zone has a name.
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func formatDBTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05.999999999")
}

type SyncMessage struct {
	AccountID        string
	FolderID         string
	RemoteUID        uint32
	MessageID        string
	InReplyTo        string
	References       string
	Subject          string
	FromName         string
	FromEmail        string
	DateSent         time.Time
	DateSentFallback bool
	Snippet          string
	IsRead           bool
	IsStarred        bool
	IsDraft          bool
	Labels           []LabelInput
	LabelsKnown      bool
	LabelProvider    string
	KeywordSnapshot  []string // Nil when FLAGS was not returned.
	ToRecipients     []Recipient
	CCRecipients     []Recipient
	BCCRecipients    []Recipient
	SizeBytes        int64
	ListID           string
	// Arrived marks mail that just came in, as opposed to mail a first or
	// catch-up sync finds. Mail rules act on it.
	Arrived bool
	// OriginalMessageID is the submitted ID when the server renamed the copy.
	OriginalMessageID string
}

type ProviderSyncMessage struct {
	AccountID         string
	FolderID          string
	ProviderMessageID string
	InternetMessageID string
	ProviderThreadID  string
	InReplyTo         string
	References        string
	Subject           string
	FromName          string
	FromEmail         string
	DateSent          time.Time
	DateReceived      time.Time
	Snippet           string
	IsRead            bool
	IsStarred         bool
	IsFlagged         bool
	IsDraft           bool
	HasAttachments    bool
	Labels            []LabelInput
	LabelsKnown       bool
	LabelProvider     string
	KeywordSnapshot   []string // Nil when provider keywords were not returned.
	ToRecipients      []Recipient
	CCRecipients      []Recipient
	BCCRecipients     []Recipient
	SizeBytes         int64
	ListID            string
	// AttachmentsUnknown says the provider gave no word on attachments, so
	// HasAttachments means nothing and a stored message keeps what it has.
	AttachmentsUnknown bool
	// Arrived marks mail that just came in, as opposed to mail a first or
	// catch-up sync finds. Mail rules act on it.
	Arrived bool
	// OriginalInternetMessageID is the Message-ID this copy was submitted
	// with, when the provider renamed it on the way in. Exchange does so for
	// SMTP submissions and keeps the submitted one in
	// X-Microsoft-Original-Message-ID.
	OriginalInternetMessageID string
}

const (
	LabelProviderGmail   = "gmail"
	LabelProviderOutlook = "outlook"
	// LabelProviderJMAP names the JMAP sync cursors in label_sync_state. JMAP
	// labels themselves are keywords, so they use LabelProviderKeyword.
	LabelProviderJMAP = "jmap"
	// LabelProviderKeyword is a label stored as a message keyword, on IMAP and
	// JMAP accounts alike: both protocols share the server's keywords. The
	// stored value predates JMAP support.
	LabelProviderKeyword = "imap_keyword"
	LabelProviderLocal   = "local"

	LabelMutationAdd    = "add"
	LabelMutationRemove = "remove"
)

type LabelInput struct {
	ID           string
	AccountID    string
	Name         string
	Color        string
	ProviderID   string
	ProviderType string
	IsSystem     bool
}

type LabelAliasInput struct {
	AccountID    string
	ProviderType string
	ProviderID   string
	DisplayName  string
	Color        string
	Source       string
}

var defaultKeywordAliases = []LabelAliasInput{
	{ProviderType: LabelProviderKeyword, ProviderID: "$label1", DisplayName: "Important", Source: "default"},
	{ProviderType: LabelProviderKeyword, ProviderID: "$label2", DisplayName: "Work", Source: "default"},
	{ProviderType: LabelProviderKeyword, ProviderID: "$label3", DisplayName: "Personal", Source: "default"},
	{ProviderType: LabelProviderKeyword, ProviderID: "$label4", DisplayName: "To Do", Source: "default"},
	{ProviderType: LabelProviderKeyword, ProviderID: "$label5", DisplayName: "Later", Source: "default"},
}

type ProviderLabelSyncMessage struct {
	ID                int64
	AccountID         string
	InternetMessageID string
	ProviderMessageID string
}

type LabelSyncState struct {
	AccountID                   string
	ProviderType                string
	Scope                       string
	Cursor                      string
	LastFullSyncAt              sql.NullTime
	LastSuccessAt               sql.NullTime
	LastError                   string
	LastRunStartedAt            sql.NullTime
	LastRunFinishedAt           sql.NullTime
	LastTotalMessages           int
	LastSyncedMessages          int
	LastWithLabels              int
	LastWithoutLabels           int
	LastMissingProviderMessages int
	LastSkippedMessages         int
	LastFailedMessages          int
	LastPendingMutations        int
}

type GmailPollState struct {
	AccountID         string
	ProfileHistoryID  string
	LastCheckedAt     sql.NullTime
	LastChangedAt     sql.NullTime
	LastError         string
	ConsecutiveErrors int
}

type LabelSyncRunStats struct {
	AccountID               string
	ProviderType            string
	Scope                   string
	Cursor                  string
	StartedAt               time.Time
	FinishedAt              time.Time
	Full                    bool
	TotalMessages           int
	SyncedMessages          int
	WithLabels              int
	WithoutLabels           int
	MissingProviderMessages int
	SkippedMessages         int
	FailedMessages          int
	PendingMutations        int
}

type LabelMutationQueueEntry struct {
	ID           int64
	AccountID    string
	MessageID    int64
	FolderID     string
	ProviderType string
	Operation    string
	LabelName    string
	Attempts     int
	LastError    string
}

type Recipient struct {
	Name  string
	Email string
}

type DraftMessageInput struct {
	AccountID         string
	FolderID          string
	InternetMessageID string
	InReplyTo         string
	References        string
	Subject           string
	FromName          string
	FromEmail         string
	Snippet           string
	ToRecipients      []Recipient
	CCRecipients      []Recipient
	BCCRecipients     []Recipient
	Date              time.Time
	// RefuseWaitingSend refuses the save, with DraftWaitingToSendError, when
	// the draft has a send waiting: a save that may not change whom that
	// send reaches.
	RefuseWaitingSend bool
	// MoveFrom identifies an Outlook draft being replaced. The transaction
	// checks the source again before replacing it or changing its mailbox.
	MoveFrom *DraftProviderInfo
	// EditedVersion is the version of the draft the editor had, if it says.
	// An Outlook draft saved again since is not moved to another mailbox.
	EditedVersion string
}

func (db *DB) ReindexMessageSearch(ctx context.Context, messageID int64) error {
	return db.ReindexMessagesSearch(ctx, []int64{messageID})
}

func (db *DB) ReindexMessagesSearch(ctx context.Context, messageIDs []int64) error {
	messageIDs = compactMessageIDs(messageIDs)
	if len(messageIDs) == 0 {
		return nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin message search batch: %w", err)
	}
	defer tx.Rollback()
	if err := db.reindexMessagesSearchTx(ctx, tx, messageIDs); err != nil {
		return err
	}
	return tx.Commit()
}

// Keep search documents in the same transaction as the mail they describe.
// Callers must not commit mail changes before this succeeds.
func (db *DB) reindexMessagesSearchTx(ctx context.Context, tx *sql.Tx, messageIDs []int64) (err error) {
	defer func() {
		// Cancellation can close prepared statements during automatic rollback
		// before their next Exec reports the context error. Retain both causes.
		if err != nil && ctx.Err() != nil {
			err = errors.Join(err, ctx.Err())
		}
	}()
	messageIDs = compactMessageIDs(messageIDs)
	if len(messageIDs) == 0 {
		return nil
	}
	type searchDoc struct {
		accountID       string
		threadKey       string
		subject         string
		sender          string
		recipients      string
		snippet         string
		body            string
		attachmentNames string
		bodyTextPath    sql.NullString
		bodyHTMLPath    sql.NullString
	}

	loadStmt, err := tx.PrepareContext(ctx, `
		SELECT m.account_id,
		       COALESCE(NULLIF(m.thread_id, ''), printf('msg:%d', m.id)),
		       COALESCE(m.subject, ''),
		       trim(COALESCE(m.from_name, '') || ' ' || COALESCE(m.from_email, '')),
		       COALESCE((SELECT group_concat(trim(COALESCE(mr.name, '') || ' ' || COALESCE(mr.email, '')), ' ') FROM message_recipients mr WHERE mr.message_id = m.id), ''),
		       COALESCE(m.snippet, ''),
		       COALESCE(m.preview_text, m.snippet, ''),
		       COALESCE((SELECT group_concat(att.filename, ' ') FROM attachments att WHERE att.message_id = m.id AND COALESCE(att.inline, 0) = 0), ''),
		       m.body_text_path,
		       m.body_html_path
		FROM messages m
		WHERE m.id = ?`)
	if err != nil {
		return fmt.Errorf("prepare message search load: %w", err)
	}
	defer loadStmt.Close()
	deleteStmt, err := tx.PrepareContext(ctx, `DELETE FROM message_search WHERE rowid = ?`)
	if err != nil {
		return fmt.Errorf("prepare message search delete: %w", err)
	}
	defer deleteStmt.Close()
	insertStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO message_search(rowid, account_id, thread_key, subject, sender, recipients, snippet, body, attachment_names)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare message search insert: %w", err)
	}
	defer insertStmt.Close()

	for _, messageID := range messageIDs {
		var doc searchDoc
		err := loadStmt.QueryRowContext(ctx, messageID).Scan(
			&doc.accountID, &doc.threadKey, &doc.subject, &doc.sender, &doc.recipients,
			&doc.snippet, &doc.body, &doc.attachmentNames, &doc.bodyTextPath, &doc.bodyHTMLPath,
		)
		if err != nil && err != sql.ErrNoRows {
			return fmt.Errorf("load message search doc: %w", err)
		}
		if _, err := deleteStmt.ExecContext(ctx, messageID); err != nil {
			return fmt.Errorf("delete message search doc: %w", err)
		}
		if err == sql.ErrNoRows {
			continue
		}
		if doc.bodyTextPath.Valid && doc.bodyTextPath.String != "" {
			if body, readErr := store.ReadMessageFile(doc.bodyTextPath.String); readErr == nil {
				doc.body = string(body)
			}
		} else if doc.bodyHTMLPath.Valid && doc.bodyHTMLPath.String != "" {
			if body, readErr := store.ReadMessageFile(doc.bodyHTMLPath.String); readErr == nil {
				doc.body = mailmessage.TextFromHTML(body)
			}
		}
		if _, err := insertStmt.ExecContext(ctx,
			messageID, doc.accountID, doc.threadKey, doc.subject, doc.sender, doc.recipients,
			doc.snippet, doc.body, doc.attachmentNames,
		); err != nil {
			return fmt.Errorf("insert message search doc: %w", err)
		}
	}
	return nil
}

func compactMessageIDs(messageIDs []int64) []int64 {
	seen := make(map[int64]bool, len(messageIDs))
	compacted := make([]int64, 0, len(messageIDs))
	for _, messageID := range messageIDs {
		if messageID <= 0 || seen[messageID] {
			continue
		}
		seen[messageID] = true
		compacted = append(compacted, messageID)
	}
	return compacted
}

func (db *DB) SaveDraftMessage(ctx context.Context, draft DraftMessageInput) (int64, error) {
	if draft.Date.IsZero() {
		draft.Date = time.Now().UTC()
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	msgID, err := db.saveDraftMessageTx(ctx, tx, draft)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	db.UpsertObservedContactsForMessage(ctx, draft.AccountID, draft.FromName, draft.FromEmail, draft.ToRecipients, draft.CCRecipients, draft.BCCRecipients, draft.Date)
	db.RefreshFolderUnreadCount(ctx, draft.FolderID)
	return msgID, nil
}

func (db *DB) saveDraftMessageTx(ctx context.Context, tx *sql.Tx, draft DraftMessageInput) (int64, error) {
	if draft.AccountID == "" || draft.FolderID == "" || draft.InternetMessageID == "" {
		return 0, fmt.Errorf("missing draft identity")
	}
	if err := refuseWaitingSendTx(ctx, tx, draft); err != nil {
		return 0, err
	}
	if draft.Date.IsZero() {
		draft.Date = time.Now().UTC()
	}
	draft.Date = draft.Date.UTC()
	box, err := graphMailboxCache{}.forFolder(ctx, tx, draft.AccountID, draft.FolderID, "")
	if err != nil {
		return 0, err
	}
	if box != "" && !strings.EqualFold(draft.FromEmail, box) {
		return 0, errors.New("shared draft sender does not match the mailbox")
	}
	var other bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE account_id=? AND internet_message_id=? AND graph_mailbox<>?)`, draft.AccountID, draft.InternetMessageID, box).Scan(&other); err != nil {
		return 0, err
	}
	if other {
		return 0, errors.New("draft belongs to another mailbox")
	}
	draftDBDate := formatDBTime(draft.Date)

	messageIDNorm := mailmessage.NormalizeMessageID(draft.InternetMessageID)
	if messageIDNorm == "" {
		return 0, fmt.Errorf("invalid draft message id")
	}
	inReplyTo := ""
	if ids := mailmessage.ParseMessageIDs(draft.InReplyTo); len(ids) > 0 {
		inReplyTo = ids[0]
	}
	normalizedSubject := normalizeSubject(draft.Subject)

	// Keep the full time of the first save. A subsequent save changes
	// date_received but leaves created_at alone, even within the same second.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO messages (graph_mailbox, account_id, internet_message_id, message_id_normalized, in_reply_to, "references", normalized_subject, subject, from_name, from_email,
			date_sent, date_received, snippet, preview_text, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, internet_message_id, graph_mailbox) DO UPDATE SET
			message_id_normalized = excluded.message_id_normalized,
			subject = excluded.subject,
			normalized_subject = excluded.normalized_subject,
			from_name = excluded.from_name,
			from_email = excluded.from_email,
			date_sent = excluded.date_sent,
			date_received = excluded.date_received,
			in_reply_to = excluded.in_reply_to,
			"references" = excluded."references",
			snippet = excluded.snippet,
			preview_text = excluded.preview_text,
			updated_at = CURRENT_TIMESTAMP`, box, draft.AccountID, draft.InternetMessageID, messageIDNorm, inReplyTo, draft.References, normalizedSubject, draft.Subject,
		draft.FromName, draft.FromEmail, draftDBDate, draftDBDate, draft.Snippet, draft.Snippet, draftDBDate); err != nil {
		return 0, fmt.Errorf("upsert draft message: %w", err)
	}

	var msgID int64
	if err := tx.QueryRowContext(ctx, `SELECT id FROM messages WHERE account_id = ? AND internet_message_id = ? AND graph_mailbox=?`, draft.AccountID, draft.InternetMessageID, box).Scan(&msgID); err != nil {
		return 0, fmt.Errorf("query draft message: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read, is_starred, is_flagged, is_draft, is_deleted, synced_at)
		VALUES (?, ?, NULL, 1, 0, 0, 1, 0, ?)
		ON CONFLICT(message_id, folder_id) DO UPDATE SET
			is_read = 1,
			is_draft = 1,
			is_deleted = 0,
			synced_at = excluded.synced_at`, msgID, draft.FolderID, time.Now().UTC()); err != nil {
		return 0, fmt.Errorf("upsert draft state: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM message_recipients WHERE message_id = ?`, msgID); err != nil {
		return 0, fmt.Errorf("delete draft recipients: %w", err)
	}
	insertRecipient := func(kind string, r Recipient) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO message_recipients (message_id, kind, name, email) VALUES (?, ?, ?, ?)`, msgID, kind, r.Name, r.Email)
		return err
	}
	for _, r := range draft.ToRecipients {
		if err := insertRecipient("to", r); err != nil {
			return 0, fmt.Errorf("insert draft to: %w", err)
		}
	}
	for _, r := range draft.CCRecipients {
		if err := insertRecipient("cc", r); err != nil {
			return 0, fmt.Errorf("insert draft cc: %w", err)
		}
	}
	for _, r := range draft.BCCRecipients {
		if err := insertRecipient("bcc", r); err != nil {
			return 0, fmt.Errorf("insert draft bcc: %w", err)
		}
	}

	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{msgID}); err != nil {
		return 0, err
	}
	return msgID, nil
}

type DraftProviderInfo struct {
	MessageID         int64
	FolderID          string
	FolderRemoteName  string
	AccountProvider   string
	ProviderMessageID string
	RemoteUID         uint32
	UIDValidity       uint32
	// InDraftsFolder is set when FolderID is a Drafts folder, the account's
	// or a shared mailbox's, rather than one that also holds drafts, such as
	// Gmail's All Mail.
	InDraftsFolder bool
}

type ProviderMessageIDBackfillCandidate struct {
	MessageID         int64
	InternetMessageID string
	FolderID          string
	FolderProviderID  string
}

type OutlookGraphIDBackfillCandidate = ProviderMessageIDBackfillCandidate

func (db *DB) ListProviderMessageIDBackfillCandidates(ctx context.Context, accountID string, limit int) ([]ProviderMessageIDBackfillCandidate, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 1000 {
		limit = 250
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT DISTINCT m.id, COALESCE(m.internet_message_id, ''), mfs.folder_id, COALESCE(f.provider_remote_id, '')
		FROM messages m
		JOIN message_folder_state mfs ON mfs.message_id = m.id
		JOIN folders f ON f.id = mfs.folder_id
		WHERE m.account_id = ?
		  AND m.graph_mailbox='' AND `+anyProviderCopyIDSQL("m")+` = ''
		  AND mfs.is_deleted = 0
		  AND COALESCE(m.internet_message_id, '') != ''
		  AND lower(trim(COALESCE(m.internet_message_id, ''), '<>')) NOT LIKE '%@sync.gofer'
		ORDER BY m.date_received DESC, m.id DESC
		LIMIT ?`, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProviderMessageIDBackfillCandidate
	for rows.Next() {
		var c ProviderMessageIDBackfillCandidate
		if err := rows.Scan(&c.MessageID, &c.InternetMessageID, &c.FolderID, &c.FolderProviderID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (db *DB) ListOutlookGraphIDBackfillCandidates(ctx context.Context, accountID string, limit int) ([]OutlookGraphIDBackfillCandidate, error) {
	return db.ListProviderMessageIDBackfillCandidates(ctx, accountID, limit)
}

// Draft operations still use the account and Internet Message-ID as their
// key. Never choose between copies in different Graph mailboxes.
func checkDraftKey(ctx context.Context, q queryRower, account, key string) error {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE account_id=? AND internet_message_id=?`, account, key).Scan(&count); err != nil {
		return err
	}
	if count > 1 {
		return errors.New("ambiguous draft identity")
	}
	return nil
}

func (db *DB) GetDraftProviderInfoInternal(ctx context.Context, accountID, internetMessageID string) (*DraftProviderInfo, error) {
	if accountID == "" || internetMessageID == "" {
		return nil, nil
	}
	if err := checkDraftKey(ctx, db.Read(), accountID, internetMessageID); err != nil {
		return nil, err
	}
	var info DraftProviderInfo
	var providerMessageID sql.NullString
	var remoteUID sql.NullInt64
	var uidValidity int64
	err := db.Read().QueryRowContext(ctx, `
		SELECT m.id, mfs.folder_id, f.remote_id, a.provider, `+stateOrAnyProviderCopyIDSQL("mfs", "m")+`, mfs.remote_uid, COALESCE(f.uid_validity, 0),
			`+effectiveFolderRoleSQL("f")+` = 'drafts'
		FROM messages m
		JOIN accounts a ON m.account_id = a.id
		JOIN message_folder_state mfs ON m.id = mfs.message_id
		JOIN folders f ON f.id = mfs.folder_id
		WHERE m.account_id = ? AND m.internet_message_id = ? AND mfs.is_draft = 1
		ORDER BY `+effectiveFolderRoleSQL("f")+` = 'drafts' DESC, mfs.folder_id
		LIMIT 1`, accountID, internetMessageID,
	).Scan(&info.MessageID, &info.FolderID, &info.FolderRemoteName, &info.AccountProvider, &providerMessageID, &remoteUID, &uidValidity, &info.InDraftsFolder)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query draft provider info: %w", err)
	}
	if providerMessageID.Valid {
		info.ProviderMessageID = providerMessageID.String
	}
	if remoteUID.Valid && remoteUID.Int64 > 0 {
		info.RemoteUID = uint32(remoteUID.Int64)
	}
	if uidValidity > 0 {
		info.UIDValidity = uint32(uidValidity)
	}
	return &info, nil
}

func (db *DB) DeleteDraftMessage(ctx context.Context, accountID, internetMessageID string) (string, error) {
	if accountID == "" || internetMessageID == "" {
		return "", nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	if err := checkDraftKey(ctx, tx, accountID, internetMessageID); err != nil {
		return "", err
	}
	var msgID int64
	var folderID string
	err = tx.QueryRowContext(ctx, `
		SELECT m.id, mfs.folder_id
		FROM messages m
		JOIN message_folder_state mfs ON m.id = mfs.message_id
		WHERE m.account_id = ? AND m.internet_message_id = ? AND mfs.is_draft = 1
		LIMIT 1`, accountID, internetMessageID).Scan(&msgID, &folderID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM message_folder_state WHERE message_id = ?`, msgID); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM message_recipients WHERE message_id = ?`, msgID); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM message_references WHERE message_id = ?`, msgID); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM unresolved_references WHERE child_message_id = ?`, msgID); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM messages WHERE id = ?`, msgID); err != nil {
		return "", err
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{msgID}); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	db.RefreshFolderUnreadCount(ctx, folderID)
	return folderID, nil
}

// clearSyncedRecipientsSQL removes the recipients a synced copy of a message
// replaces. A copy without Bcc leaves the Bcc saved before: Gofer knows who a
// message it sent was blind-copied to, while the copy a server files itself,
// or the one that arrives in the Inbox of someone who wrote to themselves,
// doesn't say. A draft's copy is the whole draft, so a Bcc taken out of it
// goes, also when the draft has since been sent. Its second value is whether
// the copy says who the Bcc is: 1 for a draft or a copy with Bcc.
const clearSyncedRecipientsSQL = `
	DELETE FROM message_recipients
	WHERE message_id = ? AND (kind != 'bcc' OR ? = 1 OR EXISTS (
		SELECT 1 FROM message_folder_state s WHERE s.message_id = message_recipients.message_id AND s.is_draft = 1))`

func (db *DB) UpsertSyncMessages(ctx context.Context, msgs []SyncMessage) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	msgStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO messages (graph_mailbox, account_id, internet_message_id, message_id_normalized, in_reply_to, "references", normalized_subject, subject, from_name, from_email,
			date_sent, date_received, snippet, preview_text, size_bytes, list_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(account_id, internet_message_id, graph_mailbox) DO UPDATE SET
			message_id_normalized = excluded.message_id_normalized,
			list_id = CASE WHEN excluded.list_id != '' THEN excluded.list_id ELSE list_id END,
			subject = excluded.subject,
			normalized_subject = excluded.normalized_subject,
			from_name = excluded.from_name,
			from_email = excluded.from_email,
			size_bytes = CASE WHEN excluded.size_bytes > 0 THEN excluded.size_bytes ELSE size_bytes END,
			date_sent = CASE WHEN ? = 1 AND COALESCE(date_sent, '') != '' THEN date_sent ELSE excluded.date_sent END,
			date_received = CASE WHEN ? = 1 AND COALESCE(date_received, '') != '' THEN date_received ELSE excluded.date_received END,
			in_reply_to = excluded.in_reply_to,
			"references" = excluded."references",
			snippet = excluded.snippet,
			preview_text = excluded.preview_text,
			updated_at = CURRENT_TIMESTAMP`)
	if err != nil {
		return fmt.Errorf("prepare msg upsert: %w", err)
	}
	defer msgStmt.Close()

	dupUIDStmt, err := tx.PrepareContext(ctx, `
		DELETE FROM message_folder_state
		WHERE folder_id = ? AND remote_uid = ? AND message_id != ?`)
	if err != nil {
		return fmt.Errorf("prepare dup uid delete: %w", err)
	}
	defer dupUIDStmt.Close()

	stateStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read, is_starred, is_flagged, is_draft, is_deleted, synced_at, remote_keywords, is_further_copy)
		VALUES (?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)
		ON CONFLICT(message_id, folder_id) DO UPDATE SET
			remote_uid = excluded.remote_uid,
			remote_keywords = CASE WHEN message_folder_state.remote_uid IS excluded.remote_uid
				THEN COALESCE(excluded.remote_keywords, message_folder_state.remote_keywords) ELSE excluded.remote_keywords END,
			is_read = excluded.is_read,
			is_starred = excluded.is_starred,
			is_draft = excluded.is_draft,
			is_further_copy = excluded.is_further_copy,
			synced_at = excluded.synced_at`)
	if err != nil {
		return fmt.Errorf("prepare state upsert: %w", err)
	}
	defer stateStmt.Close()

	recipStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO message_recipients (message_id, kind, name, email)
		VALUES (?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare recip insert: %w", err)
	}
	defer recipStmt.Close()

	delRecipStmt, err := tx.PrepareContext(ctx, clearSyncedRecipientsSQL)
	if err != nil {
		return fmt.Errorf("prepare recip delete: %w", err)
	}
	defer delRecipStmt.Close()

	newMsgStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO messages (graph_mailbox, account_id, internet_message_id, message_id_normalized, in_reply_to, "references", normalized_subject, subject, from_name, from_email,
			date_sent, date_received, snippet, preview_text, size_bytes, thread_id, thread_parent_id, list_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING id`)
	if err != nil {
		return fmt.Errorf("prepare new msg insert: %w", err)
	}
	defer newMsgStmt.Close()

	msgIDs := make([]int64, 0, len(msgs))
	threadTotals := pendingThreadTotals{}
	boxes := graphMailboxCache{}
	for i := range msgs {
		m := &msgs[i]
		box, err := boxes.forFolder(ctx, tx, m.AccountID, m.FolderID, "")
		if err != nil {
			return err
		}
		messageIDNorm := mailmessage.NormalizeMessageID(m.MessageID)
		if messageIDNorm == "" {
			messageIDNorm = mailmessage.NormalizeMessageID(fmt.Sprintf("<%s-%d@sync.gofer>", m.FolderID, m.RemoteUID))
			m.MessageID = "<" + messageIDNorm + ">"
		}
		// IMAP reads Message-IDs without angle brackets, while messages Gofer
		// saves itself, such as the copy of a sent message, keep them. Use
		// the saved form so the server's copy is found instead of added.
		if !strings.HasPrefix(m.MessageID, "<") {
			var saved string
			err := tx.QueryRowContext(ctx, `SELECT internet_message_id FROM messages WHERE account_id = ? AND internet_message_id = ? AND graph_mailbox=?`,
				m.AccountID, "<"+m.MessageID+">", box).Scan(&saved)
			if errors.Is(err, sql.ErrNoRows) && m.IsDraft {
				// ResetFolderUIDState drops the message but not the record of
				// the draft's upload. An editor still open on the draft saves
				// and discards it under that name.
				err = tx.QueryRowContext(ctx, `SELECT draft_key FROM imap_draft_states WHERE account_id = ? AND draft_key = ?`,
					m.AccountID, "<"+m.MessageID+">").Scan(&saved)
			}
			if err == nil {
				m.MessageID = saved
			} else if !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("query saved message identity: %w", err)
			}
		}
		// A server copy whose Message-ID a different message already has is
		// kept as a message of its own, like mail without a Message-ID.
		// Drafts are left out, and so is the copy Gofer saves of mail it
		// sends, which has no UID and a Message-ID Gofer made.
		if !m.IsDraft && m.RemoteUID != 0 {
			// Keep the submitted ID for the send worker and the server's
			// normalized ID for replies that refer to the renamed copy.
			if m.OriginalMessageID != "" {
				saved, err := renamedIMAPSentCopyTx(ctx, tx, m)
				if err != nil {
					return err
				}
				if saved != "" {
					m.MessageID = saved
				}
			}
			stored, err := imapCopyStoredTx(ctx, tx, m.AccountID, m.MessageID, m.FolderID, m.RemoteUID)
			if err != nil {
				return err
			}
			if !stored {
				taken, err := messageIDTakenTx(ctx, tx, messageCopy{accountID: m.AccountID, messageID: m.MessageID,
					fromEmail: m.FromEmail, subject: m.Subject, date: m.DateSent, hasDate: !m.DateSentFallback})
				if err != nil {
					return err
				}
				if taken {
					messageIDNorm = mailmessage.NormalizeMessageID(fmt.Sprintf("<%s-%d@sync.gofer>", m.FolderID, m.RemoteUID))
					m.MessageID = "<" + messageIDNorm + ">"
				}
			}
		}
		inReplyTo := ""
		if ids := mailmessage.ParseMessageIDs(m.InReplyTo); len(ids) > 0 {
			inReplyTo = ids[0]
		}
		normalizedSubject := normalizeSubject(m.Subject)
		m.DateSent = m.DateSent.UTC()
		messageDBDate := formatDBTime(m.DateSent)

		var msgID int64
		preserveLocalDraft := false
		if m.IsDraft {
			active, err := hasActiveIMAPDraftOperationTx(ctx, tx, m.AccountID, m.MessageID)
			if err != nil {
				return fmt.Errorf("check local draft operation: %w", err)
			}
			if active {
				err = tx.QueryRowContext(ctx, `SELECT id FROM messages WHERE account_id = ? AND internet_message_id = ? AND graph_mailbox=?`, m.AccountID, m.MessageID, box).Scan(&msgID)
				if err == nil {
					preserveLocalDraft = true
				} else if err != sql.ErrNoRows {
					return fmt.Errorf("query local draft: %w", err)
				}
			}
		}
		// A message seen for the first time is saved with its conversation and
		// has nothing stored to replace: no recipients, labels or references,
		// and no pending change, which names messages that already exist.
		isNew := false
		var refs []string
		var thread messageThreadLink
		if !preserveLocalDraft {
			err := tx.QueryRowContext(ctx, `SELECT id FROM messages WHERE account_id = ? AND internet_message_id = ? AND graph_mailbox=?`,
				m.AccountID, m.MessageID, box).Scan(&msgID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("query message: %w", err)
			}
			isNew = errors.Is(err, sql.ErrNoRows)
		}
		copied := syncedCopy{content: true}
		if !isNew && !preserveLocalDraft {
			if copied, err = syncedIMAPCopyTx(ctx, tx, msgID, m.FolderID, m.RemoteUID, m.IsDraft); err != nil {
				return err
			}
			if copied.keepsUID {
				if err := recordIMAPFolderCopyTx(ctx, tx, msgID, m.FolderID, m.RemoteUID); err != nil {
					return err
				}
				if err := addSentCopyBccTx(ctx, tx, msgID, m.FolderID, m.BCCRecipients); err != nil {
					return err
				}
				msgIDs = append(msgIDs, msgID)
				continue
			}
		}
		if isNew {
			refs = mailmessage.ThreadReferences(m.References, inReplyTo)
			thread = db.findMessageThreadTx(ctx, tx, 0, m.AccountID, box, inReplyTo, normalizedSubject, m.Subject, refs, m.DateSent, false, func() messageParties {
				return db.syncMessageParticipantsTx(ctx, tx, m)
			})
			var parent any
			if thread.parentID.Valid {
				parent = thread.parentID.Int64
			}
			if err := newMsgStmt.QueryRowContext(ctx, box, m.AccountID, m.MessageID, messageIDNorm, inReplyTo, m.References, normalizedSubject, m.Subject,
				m.FromName, m.FromEmail, messageDBDate, messageDBDate, m.Snippet, m.Snippet, m.SizeBytes, thread.threadID, parent, m.ListID).Scan(&msgID); err != nil {
				return fmt.Errorf("insert message: %w", err)
			}
			if m.Arrived {
				if err := markMailRuleArrivalTx(ctx, tx, msgID, m.AccountID, m.FolderID); err != nil {
					return fmt.Errorf("set arrival aside for mail rules: %w", err)
				}
			}
		} else if !preserveLocalDraft && copied.content {
			// IMAP returns the Date header rounded to seconds. Reading back
			// our own APPEND must not change the editor's saved version.
			// A replacement UID or a reset mailbox is a different copy.
			keepReceived := m.DateSentFallback
			if m.IsDraft && m.RemoteUID != 0 {
				// Even without a Date, a different UID must invalidate the
				// local save. Later reads of that undated copy keep its date.
				err := tx.QueryRowContext(ctx, `SELECT d.folder_id=? AND d.uid_validity>0
					AND d.uid_validity=COALESCE(f.uid_validity,0)
					AND (d.remote_uid=? OR (? AND COALESCE(s.remote_uid,0)=?))
					FROM imap_draft_states d JOIN folders f ON f.id=d.folder_id
					LEFT JOIN message_folder_state s ON s.message_id=d.local_message_id AND s.folder_id=d.folder_id
					WHERE d.account_id=? AND d.draft_key=? AND d.local_message_id=?`,
					m.FolderID, m.RemoteUID, m.DateSentFallback, m.RemoteUID, m.AccountID, m.MessageID, msgID).Scan(&keepReceived)
				if err != nil && err != sql.ErrNoRows {
					return fmt.Errorf("check saved IMAP draft copy: %w", err)
				}
			}
			if _, err := msgStmt.ExecContext(ctx, box, m.AccountID, m.MessageID, messageIDNorm, inReplyTo, m.References, normalizedSubject, m.Subject,
				m.FromName, m.FromEmail, messageDBDate, messageDBDate, m.Snippet, m.Snippet, m.SizeBytes, m.ListID,
				boolInt(m.DateSentFallback), boolInt(keepReceived)); err != nil {
				return fmt.Errorf("upsert message: %w", err)
			}
		}
		if m.DateSentFallback {
			var storedDate sqliteNullTime
			if err := tx.QueryRowContext(ctx, `SELECT date_sent FROM messages WHERE id = ?`, msgID).Scan(&storedDate); err != nil {
				return fmt.Errorf("query stored message date: %w", err)
			}
			if storedDate.Valid {
				m.DateSent = storedDate.Time
			}
		}

		var remoteUID any
		if m.RemoteUID > 0 {
			remoteUID = m.RemoteUID
			if _, err := dupUIDStmt.ExecContext(ctx, m.FolderID, m.RemoteUID, msgID); err != nil {
				return fmt.Errorf("delete dup uid: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM imap_folder_copies WHERE folder_id = ? AND remote_uid = ?`, m.FolderID, m.RemoteUID); err != nil {
				return fmt.Errorf("delete recorded uid: %w", err)
			}
		}

		// The conversation is settled before the folder state is saved, so
		// the state is recorded once under its final conversation instead of
		// being moved there from a conversation of its own.
		if !preserveLocalDraft && !copied.content {
			if err := addSentCopyBccTx(ctx, tx, msgID, m.FolderID, m.BCCRecipients); err != nil {
				return err
			}
		} else if !preserveLocalDraft {
			if !isNew {
				if _, err := delRecipStmt.ExecContext(ctx, msgID, boolInt(m.IsDraft || len(m.BCCRecipients) > 0)); err != nil {
					return fmt.Errorf("delete recipients: %w", err)
				}
			}

			for _, r := range m.ToRecipients {
				if _, err := recipStmt.ExecContext(ctx, msgID, "to", r.Name, r.Email); err != nil {
					return fmt.Errorf("insert to: %w", err)
				}
			}
			for _, r := range m.CCRecipients {
				if _, err := recipStmt.ExecContext(ctx, msgID, "cc", r.Name, r.Email); err != nil {
					return fmt.Errorf("insert cc: %w", err)
				}
			}
			for _, r := range m.BCCRecipients {
				if _, err := recipStmt.ExecContext(ctx, msgID, "bcc", r.Name, r.Email); err != nil {
					return fmt.Errorf("insert bcc: %w", err)
				}
			}
			if isNew {
				if err := db.linkMessageThreadTx(ctx, tx, msgID, m.AccountID, box, messageIDNorm, normalizedSubject, m.Subject, refs, m.DateSent, thread, threadTotals); err != nil {
					return fmt.Errorf("link thread: %w", err)
				}
			} else if err := db.reconcileMessageThreadTx(ctx, tx, msgID, m.AccountID, messageIDNorm, inReplyTo, m.References, m.Subject, m.DateSent, threadTotals); err != nil {
				return fmt.Errorf("reconcile thread: %w", err)
			}
		}

		isRead, isStarred, visible := m.IsRead, m.IsStarred, true
		if !isNew {
			if err := refreshIMAPMutationUIDValidityTx(ctx, tx, msgID, m.FolderID); err != nil {
				return fmt.Errorf("refresh pending IMAP mutation identity: %w", err)
			}
			if err := resolveMessageMutationTargetsTx(ctx, tx, msgID, m.FolderID, "", &isRead, &isStarred, m.KeywordSnapshot); err != nil {
				return fmt.Errorf("protect pending message mutation: %w", err)
			}
			if visible, err = protectProviderMoveFolderTx(ctx, tx, msgID, m.FolderID, ""); err != nil {
				return fmt.Errorf("protect pending message location mutation: %w", err)
			}
		}
		if _, err := stateStmt.ExecContext(ctx, msgID, m.FolderID, remoteUID,
			isRead, isStarred, m.IsDraft, boolInt(!visible), time.Now().UTC(), encodeMetadata(m.KeywordSnapshot), boolInt(copied.further)); err != nil {
			return fmt.Errorf("upsert state: %w", err)
		}
		if copied.replacedUID != 0 {
			if err := recordIMAPFolderCopyTx(ctx, tx, msgID, m.FolderID, copied.replacedUID); err != nil {
				return err
			}
			if copied.content {
				// The body may have come from the copy this one replaces.
				if err := clearMessageBodyTx(ctx, tx, msgID); err != nil {
					return err
				}
			}
		}

		providerLabels := m.LabelsKnown && strings.TrimSpace(m.LabelProvider) != ""
		switch {
		case providerLabels && isNew:
			if err := db.addMessageLabelsTx(ctx, tx, msgID, m.AccountID, withLabelProvider(m.Labels, m.AccountID, m.LabelProvider)); err != nil {
				return fmt.Errorf("add message labels: %w", err)
			}
		case providerLabels:
			if err := db.replaceMessageLabelsForProviderTx(ctx, tx, msgID, m.AccountID, m.LabelProvider, m.Labels); err != nil {
				return fmt.Errorf("replace message labels: %w", err)
			}
		case len(m.Labels) > 0:
			if err := db.addMessageLabelsTx(ctx, tx, msgID, m.AccountID, m.Labels); err != nil {
				return fmt.Errorf("add message labels: %w", err)
			}
		}

		msgIDs = append(msgIDs, msgID)
	}

	if err := db.flushThreadTotalsTx(ctx, tx, threadTotals); err != nil {
		return fmt.Errorf("update conversation totals: %w", err)
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, msgIDs); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	db.recordSyncedContacts(ctx, msgs)
	return nil
}

// recordSyncedContacts records the people in a sync batch once per account.
func (db *DB) recordSyncedContacts(ctx context.Context, msgs []SyncMessage) {
	byAccount := make(map[string][]SyncMessage)
	for _, m := range msgs {
		byAccount[m.AccountID] = append(byAccount[m.AccountID], m)
	}
	for accountID, messages := range byAccount {
		userID, err := db.GetAccountUserID(ctx, accountID)
		if err != nil || userID == "" {
			continue
		}
		settings := db.GetContactSettings(ctx, userID)
		contacts := observedContacts{}
		for _, m := range messages {
			contacts.addMessage(settings, m.FromName, m.FromEmail, m.ToRecipients, m.CCRecipients, nil, m.DateSent)
		}
		_ = db.recordObservedContacts(ctx, userID, contacts, settings)
	}
}

func (db *DB) UpsertProviderSyncMessages(ctx context.Context, msgs []ProviderSyncMessage) (map[string]int64, error) {
	idsByProvider := make(map[string]int64, len(msgs))
	if len(msgs) == 0 {
		return idsByProvider, nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	insertStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO messages (graph_mailbox, account_id, internet_message_id, message_id_normalized, in_reply_to, "references", normalized_subject, subject, from_name, from_email,
			date_sent, date_received, snippet, preview_text, provider_thread_id, has_attachments, size_bytes, list_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return nil, fmt.Errorf("prepare provider msg insert: %w", err)
	}
	defer insertStmt.Close()

	updateStmt, err := tx.PrepareContext(ctx, `
		UPDATE messages SET
			internet_message_id = CASE
				WHEN ? = '' THEN internet_message_id
				WHEN COALESCE(internet_message_id, '') = '' THEN ?
				WHEN internet_message_id = ? THEN ?
				ELSE internet_message_id
			END,
			message_id_normalized = CASE WHEN ? != '' THEN ? ELSE message_id_normalized END,
			subject = CASE
				WHEN ? != '' AND ? != '(no subject)' THEN ?
				WHEN COALESCE(subject, '') = '' THEN ?
				ELSE subject
			END,
			normalized_subject = CASE
				WHEN ? != '' AND ? != ? THEN ?
				WHEN COALESCE(normalized_subject, '') = '' THEN ?
				ELSE normalized_subject
			END,
			from_name = CASE WHEN ? != '' THEN ? ELSE from_name END,
			from_email = CASE WHEN ? != '' THEN ? ELSE from_email END,
			date_sent = CASE
				WHEN ? = 1 THEN ?
				WHEN COALESCE(date_sent, '') = '' THEN ?
				ELSE date_sent
			END,
			date_received = CASE
				WHEN ? = 1 THEN ?
				WHEN COALESCE(date_received, '') = '' THEN ?
				ELSE date_received
			END,
			in_reply_to = ?,
			"references" = ?,
			snippet = ?,
			preview_text = ?,
			provider_thread_id = CASE WHEN ? != '' THEN ? ELSE provider_thread_id END,
			has_attachments = CASE WHEN ? THEN has_attachments ELSE ? END,
			size_bytes = CASE WHEN ? > 0 THEN ? ELSE size_bytes END,
			list_id = CASE WHEN ? != '' THEN ? ELSE list_id END,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`)
	if err != nil {
		return nil, fmt.Errorf("prepare provider msg update: %w", err)
	}
	defer updateStmt.Close()

	stateStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read, is_starred, is_flagged, is_draft, is_deleted, synced_at, remote_message_id, is_further_copy)
		VALUES (?, ?, NULL, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(message_id, folder_id) DO UPDATE SET
			is_further_copy = excluded.is_further_copy,
			is_read = excluded.is_read,
			is_starred = excluded.is_starred,
			is_flagged = excluded.is_flagged,
			is_draft = excluded.is_draft,
			is_deleted = excluded.is_deleted,
			synced_at = excluded.synced_at,
			remote_message_id = excluded.remote_message_id`)
	if err != nil {
		return nil, fmt.Errorf("prepare provider state upsert: %w", err)
	}
	defer stateStmt.Close()

	recipStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO message_recipients (message_id, kind, name, email)
		VALUES (?, ?, ?, ?)`)
	if err != nil {
		return nil, fmt.Errorf("prepare provider recip insert: %w", err)
	}
	defer recipStmt.Close()

	delRecipStmt, err := tx.PrepareContext(ctx, clearSyncedRecipientsSQL)
	if err != nil {
		return nil, fmt.Errorf("prepare provider recip delete: %w", err)
	}
	defer delRecipStmt.Close()

	type observedMessage struct {
		accountID     string
		fromName      string
		fromEmail     string
		toRecipients  []Recipient
		ccRecipients  []Recipient
		bccRecipients []Recipient
		dateSent      time.Time
	}
	observed := make([]observedMessage, 0, len(msgs))
	msgIDs := make([]int64, 0, len(msgs))
	// Folders are tracked per copy: a row can hold copies with different
	// provider ids, and one copy's folders say nothing about the others.
	type providerCopy struct {
		messageID  int64
		providerID string
	}
	desiredProviderFolders := map[providerCopy]map[string]bool{}
	observedProviderFolders := map[providerCopy]map[string]bool{}
	var copyOrder []providerCopy
	messageAccounts := map[int64]string{}
	affectedFolderMessages := map[string][]int64{}
	threadTotals := pendingThreadTotals{}

	boxes := graphMailboxCache{}
	for _, m := range msgs {
		m.AccountID = strings.TrimSpace(m.AccountID)
		m.FolderID = strings.TrimSpace(m.FolderID)
		m.ProviderMessageID = strings.TrimSpace(m.ProviderMessageID)
		m.InternetMessageID = strings.TrimSpace(m.InternetMessageID)
		if m.AccountID == "" || m.FolderID == "" || m.ProviderMessageID == "" {
			continue
		}
		if m.InternetMessageID == "" {
			m.InternetMessageID = syntheticProviderMessageID(m.ProviderMessageID)
		}
		if m.IsDraft {
			protected, _, err := db.protectUserProviderDraftTx(ctx, tx, m.AccountID, m.InternetMessageID)
			if err != nil {
				return nil, err
			}
			if protected {
				continue
			}
		}
		messageIDNorm := mailmessage.NormalizeMessageID(m.InternetMessageID)
		if messageIDNorm == "" {
			m.InternetMessageID = syntheticProviderMessageID(m.ProviderMessageID)
			messageIDNorm = mailmessage.NormalizeMessageID(m.InternetMessageID)
		}
		inReplyTo := ""
		if ids := mailmessage.ParseMessageIDs(m.InReplyTo); len(ids) > 0 {
			inReplyTo = ids[0]
		}
		if m.Subject == "" {
			m.Subject = i18n.NoSubject
		}
		normalizedSubject := normalizeSubject(m.Subject)
		hasDateSent := !m.DateSent.IsZero()
		hasDateReceived := !m.DateReceived.IsZero()
		dateSent := m.DateSent.UTC()
		if dateSent.IsZero() {
			dateSent = m.DateReceived.UTC()
		}
		if dateSent.IsZero() {
			dateSent = time.Now().UTC()
		}
		dateReceived := m.DateReceived.UTC()
		if dateReceived.IsZero() {
			dateReceived = dateSent
		}
		dateSentDB := formatDBTime(dateSent)
		dateReceivedDB := formatDBTime(dateReceived)
		snippet := truncatePreview(m.Snippet)
		if snippet == "" {
			snippet = truncatePreview(m.Subject)
		}

		box, err := boxes.forFolder(ctx, tx, m.AccountID, m.FolderID, m.ProviderMessageID)
		if err != nil {
			return nil, err
		}
		if m.IsDraft && !db.userMailDelivery && boxes[[2]string{m.AccountID, m.FolderID}].provider == providers.ProviderOutlook {
			// Only remap the exact mailbox-qualified Graph copy left behind by
			// a move. Its Message-ID alone cannot identify the editor's draft.
			var local string
			err := tx.QueryRowContext(ctx, `SELECT json_extract(cursor,'$.local') FROM label_sync_state
				WHERE account_id=? AND provider_type='outlook-moved-draft' AND scope=?
				AND json_extract(cursor,'$.original')=?`, m.AccountID, m.ProviderMessageID, m.InternetMessageID).Scan(&local)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, fmt.Errorf("look up moved Outlook draft: %w", err)
			}
			if local != "" {
				m.InternetMessageID, m.OriginalInternetMessageID = local, ""
				messageIDNorm = mailmessage.NormalizeMessageID(local)
			}
		}
		msgID, err := db.findProviderSyncMessageTx(ctx, tx, m.AccountID, m.ProviderMessageID, m.InternetMessageID, m.OriginalInternetMessageID, box)
		if err != nil {
			return nil, err
		}
		if msgID == 0 && boxes[[2]string{m.AccountID, m.FolderID}].provider == providers.ProviderOutlook {
			if msgID, err = findUnnamedOutlookSentCopyTx(ctx, tx, m, box); err != nil {
				return nil, err
			}
		}
		// A provider message not stored before, whose Message-ID a different
		// message already has, is kept as a message of its own: see
		// messageIDTakenTx.
		if msgID != 0 && !m.IsDraft && m.ProviderMessageID != "" {
			known, err := findProviderCopyMessage(ctx, tx, m.AccountID, m.ProviderMessageID)
			if err != nil {
				return nil, err
			}
			if known == 0 {
				taken, err := messageIDTakenTx(ctx, tx, messageCopy{accountID: m.AccountID, messageID: m.InternetMessageID,
					fromEmail: m.FromEmail, subject: m.Subject, date: dateSent, hasDate: hasDateSent, box: box})
				if err != nil {
					return nil, err
				}
				if taken {
					m.InternetMessageID = syntheticProviderMessageID(m.ProviderMessageID)
					messageIDNorm = mailmessage.NormalizeMessageID(m.InternetMessageID)
					if msgID, err = db.findProviderSyncMessageTx(ctx, tx, m.AccountID, "", m.InternetMessageID, "", box); err != nil {
						return nil, err
					}
				}
			}
		}
		wasNew := msgID == 0
		copied := syncedCopy{content: true}
		if !wasNew {
			if copied, err = syncedProviderCopyTx(ctx, tx, msgID, m.FolderID, m.ProviderMessageID, m.IsDraft); err != nil {
				return nil, err
			}
		}
		if wasNew {
			result, err := insertStmt.ExecContext(ctx,
				box, m.AccountID, m.InternetMessageID, messageIDNorm, inReplyTo, m.References, normalizedSubject, m.Subject,
				m.FromName, m.FromEmail, dateSentDB, dateReceivedDB, snippet, snippet, m.ProviderThreadID, boolInt(m.HasAttachments), m.SizeBytes, m.ListID)
			if err != nil {
				return nil, fmt.Errorf("insert provider message: %w", err)
			}
			msgID, err = result.LastInsertId()
			if err != nil {
				return nil, fmt.Errorf("provider message id: %w", err)
			}
			if m.Arrived {
				if err := markMailRuleArrivalTx(ctx, tx, msgID, m.AccountID, m.FolderID); err != nil {
					return nil, fmt.Errorf("set arrival aside for mail rules: %w", err)
				}
			}
		} else if copied.content {
			if _, err := updateStmt.ExecContext(ctx,
				m.InternetMessageID, m.InternetMessageID, m.InternetMessageID, m.InternetMessageID,
				messageIDNorm, messageIDNorm,
				m.Subject, m.Subject, m.Subject, m.Subject,
				normalizedSubject, normalizedSubject, normalizeSubject(i18n.NoSubject), normalizedSubject, normalizedSubject,
				m.FromName, m.FromName, m.FromEmail, m.FromEmail,
				boolInt(hasDateSent), dateSentDB, dateSentDB,
				boolInt(hasDateReceived), dateReceivedDB, dateReceivedDB,
				inReplyTo, m.References, snippet, snippet,
				m.ProviderThreadID, m.ProviderThreadID, m.AttachmentsUnknown, boolInt(m.HasAttachments), m.SizeBytes, m.SizeBytes, m.ListID, m.ListID, msgID); err != nil {
				return nil, fmt.Errorf("update provider message: %w", err)
			}
			// A draft edited elsewhere keeps its id, so the body and
			// attachments stored for it are stale; opening it fetches them
			// again.
			if m.IsDraft {
				if err := clearMessageBodyTx(ctx, tx, msgID); err != nil {
					return nil, err
				}
			}
		}

		isRead, isStarred := m.IsRead, m.IsStarred
		if err := resolveMessageMutationTargetsTx(ctx, tx, msgID, m.FolderID, m.ProviderMessageID, &isRead, &isStarred, m.KeywordSnapshot); err != nil {
			return nil, fmt.Errorf("protect pending provider mutation: %w", err)
		}
		visible, err := protectProviderMoveFolderTx(ctx, tx, msgID, m.FolderID, m.ProviderMessageID)
		if err != nil {
			return nil, fmt.Errorf("protect pending provider move: %w", err)
		}
		recorded, err := recordFolderCopyTx(ctx, tx, msgID, m.FolderID, m.ProviderMessageID)
		if err != nil {
			return nil, fmt.Errorf("record provider folder copy: %w", err)
		}
		if !recorded {
			if _, err := stateStmt.ExecContext(ctx, msgID, m.FolderID, isRead, isStarred, m.IsFlagged, m.IsDraft, boolInt(!visible), time.Now().UTC(), m.ProviderMessageID, boolInt(copied.further)); err != nil {
				return nil, fmt.Errorf("upsert provider folder state: %w", err)
			}
		}
		copyKey := providerCopy{messageID: msgID, providerID: m.ProviderMessageID}
		if observedProviderFolders[copyKey] == nil {
			if err := saveProviderKeywords(ctx, tx, msgID, m.ProviderMessageID, m.KeywordSnapshot); err != nil {
				return nil, fmt.Errorf("save provider keywords: %w", err)
			}
			observedProviderFolders[copyKey] = map[string]bool{}
			desiredProviderFolders[copyKey] = map[string]bool{}
			copyOrder = append(copyOrder, copyKey)
		}
		observedProviderFolders[copyKey][m.FolderID] = true
		if visible {
			desiredProviderFolders[copyKey][m.FolderID] = true
		}
		messageAccounts[msgID] = m.AccountID
		affectedFolderMessages[m.FolderID] = append(affectedFolderMessages[m.FolderID], msgID)

		if m.LabelsKnown && strings.TrimSpace(m.LabelProvider) != "" {
			if err := db.replaceCopyLabelsTx(ctx, tx, msgID, m.AccountID, m.LabelProvider, m.ProviderMessageID, m.Labels); err != nil {
				return nil, fmt.Errorf("replace provider message labels: %w", err)
			}
		} else if len(m.Labels) > 0 {
			if err := db.addMessageLabelsTx(ctx, tx, msgID, m.AccountID, m.Labels); err != nil {
				return nil, fmt.Errorf("add provider message labels: %w", err)
			}
		}

		hasRecipients := len(m.ToRecipients) > 0 || len(m.CCRecipients) > 0 || len(m.BCCRecipients) > 0
		if !copied.content {
			if err := addSentCopyBccTx(ctx, tx, msgID, m.FolderID, m.BCCRecipients); err != nil {
				return nil, err
			}
		} else if wasNew || hasRecipients {
			if _, err := delRecipStmt.ExecContext(ctx, msgID, boolInt(m.IsDraft || len(m.BCCRecipients) > 0)); err != nil {
				return nil, fmt.Errorf("delete provider recipients: %w", err)
			}
			for _, r := range m.ToRecipients {
				if _, err := recipStmt.ExecContext(ctx, msgID, "to", r.Name, r.Email); err != nil {
					return nil, fmt.Errorf("insert provider to: %w", err)
				}
			}
			for _, r := range m.CCRecipients {
				if _, err := recipStmt.ExecContext(ctx, msgID, "cc", r.Name, r.Email); err != nil {
					return nil, fmt.Errorf("insert provider cc: %w", err)
				}
			}
			for _, r := range m.BCCRecipients {
				if _, err := recipStmt.ExecContext(ctx, msgID, "bcc", r.Name, r.Email); err != nil {
					return nil, fmt.Errorf("insert provider bcc: %w", err)
				}
			}
		}

		if copied.content {
			if err := db.reconcileMessageThreadTx(ctx, tx, msgID, m.AccountID, messageIDNorm, inReplyTo, m.References, m.Subject, dateSent, threadTotals); err != nil {
				return nil, fmt.Errorf("reconcile provider thread: %w", err)
			}
		}
		idsByProvider[m.ProviderMessageID] = msgID
		msgIDs = append(msgIDs, msgID)
		observed = append(observed, observedMessage{
			accountID:     m.AccountID,
			fromName:      m.FromName,
			fromEmail:     m.FromEmail,
			toRecipients:  append([]Recipient(nil), m.ToRecipients...),
			ccRecipients:  append([]Recipient(nil), m.CCRecipients...),
			bccRecipients: append([]Recipient(nil), m.BCCRecipients...),
			dateSent:      dateSent,
		})
	}

	for _, copyKey := range copyOrder {
		msgID, folderSet := copyKey.messageID, desiredProviderFolders[copyKey]
		rows, err := tx.QueryContext(ctx, `
			SELECT mfs.folder_id
			FROM message_folder_state mfs
			JOIN folders f ON f.id = mfs.folder_id
			WHERE mfs.message_id = ?
			  AND mfs.is_deleted = 0
			  AND f.account_id = ?
			  AND COALESCE(f.provider_remote_id, '') != ''`, msgID, messageAccounts[msgID])
		if err != nil {
			return nil, fmt.Errorf("list affected provider folders: %w", err)
		}
		for rows.Next() {
			var folderID string
			if err := rows.Scan(&folderID); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan affected provider folder: %w", err)
			}
			affectedFolderMessages[folderID] = append(affectedFolderMessages[folderID], msgID)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := resolveProviderMoveFoldersTx(ctx, tx, msgID, copyKey.providerID, observedProviderFolders[copyKey], folderSet); err != nil {
			return nil, fmt.Errorf("reconcile pending provider move: %w", err)
		}
		if err := reconcileProviderFolderStatesTx(ctx, tx, msgID, messageAccounts[msgID], copyKey.providerID, folderSet); err != nil {
			return nil, err
		}
	}

	if err := db.flushThreadTotalsTx(ctx, tx, threadTotals); err != nil {
		return nil, fmt.Errorf("update conversation totals: %w", err)
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, msgIDs); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	observedByAccount := make(map[string][]observedMessage)
	for _, message := range observed {
		observedByAccount[message.accountID] = append(observedByAccount[message.accountID], message)
	}
	for accountID, messages := range observedByAccount {
		userID, err := db.GetAccountUserID(ctx, accountID)
		if err != nil || userID == "" {
			continue
		}
		settings := db.GetContactSettings(ctx, userID)
		contacts := observedContacts{}
		for _, message := range messages {
			contacts.addMessage(settings, message.fromName, message.fromEmail, message.toRecipients, message.ccRecipients, message.bccRecipients, message.dateSent)
		}
		_ = db.recordObservedContacts(ctx, userID, contacts, settings)
	}
	for folderID, affectedMessageIDs := range affectedFolderMessages {
		if err := db.RefreshFolderThreadsForMessages(ctx, folderID, affectedMessageIDs); err != nil {
			return nil, fmt.Errorf("refresh provider folder thread state %s: %w", folderID, err)
		}
	}
	return idsByProvider, nil
}

// reconcileProviderFolderStatesTx hides the states of one copy of a message
// in the provider folders that copy is no longer in. Other copies' states are
// left alone, or handed to another copy recorded in the same folder.
func reconcileProviderFolderStatesTx(ctx context.Context, tx *sql.Tx, messageID int64, accountID, providerMessageID string, desired map[string]bool) error {
	accountID = strings.TrimSpace(accountID)
	if messageID == 0 || accountID == "" || len(desired) == 0 {
		return nil
	}
	var keptArgs []any
	placeholders := make([]string, 0, len(desired))
	for folderID := range desired {
		folderID = strings.TrimSpace(folderID)
		if folderID == "" {
			continue
		}
		placeholders = append(placeholders, "?")
		keptArgs = append(keptArgs, folderID)
	}
	if len(placeholders) == 0 {
		return nil
	}
	kept := strings.Join(placeholders, ",")
	args := append([]any{messageID, providerMessageID, accountID}, keptArgs...)
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM message_folder_copies
		WHERE message_id = ? AND remote_message_id = ? AND folder_id NOT IN (`+kept+`)`,
		append([]any{messageID, providerMessageID}, keptArgs...)...); err != nil {
		return fmt.Errorf("reconcile provider folder copies: %w", err)
	}
	leaving := `message_id = ?
		  AND ` + providerCopyIDSQL("message_folder_state") + ` = ?
		  AND folder_id IN (
		    SELECT id FROM folders
		    WHERE account_id = ?
		      AND COALESCE(provider_remote_id, '') != ''
		  )
		  AND folder_id NOT IN (` + kept + `)`
	if err := promoteFolderCopiesTx(ctx, tx, leaving, args...); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE message_folder_state SET is_deleted = 1 WHERE is_deleted = 0 AND `+leaving, args...)
	if err != nil {
		return fmt.Errorf("reconcile provider folder states: %w", err)
	}
	return dropDeadMessageCopyLabelsTx(ctx, tx, messageID)
}

func (db *DB) UpsertExistingProviderFolderStates(ctx context.Context, accountID, folderID string, providerMessageIDs []string) (map[string]int64, error) {
	accountID = strings.TrimSpace(accountID)
	folderID = strings.TrimSpace(folderID)
	found := make(map[string]int64)
	providerMessageIDs = compactProviderMessageIDs(providerMessageIDs)
	if accountID == "" || folderID == "" || len(providerMessageIDs) == 0 {
		return found, nil
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin provider folder state tx: %w", err)
	}
	defer tx.Rollback()

	stateStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read, is_starred, is_flagged, is_draft, is_deleted, synced_at, remote_message_id, is_further_copy)
		VALUES (?, ?, NULL, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(message_id, folder_id) DO UPDATE SET
			is_further_copy = excluded.is_further_copy,
			is_deleted = excluded.is_deleted,
			synced_at = excluded.synced_at,
			remote_message_id = excluded.remote_message_id`)
	if err != nil {
		return nil, fmt.Errorf("prepare existing provider state upsert: %w", err)
	}
	defer stateStmt.Close()

	syncedAt := time.Now().UTC()
	for _, chunk := range chunkStrings(providerMessageIDs, 500) {
		placeholders := make([]string, len(chunk))
		ids := make([]any, len(chunk))
		for i, id := range chunk {
			placeholders[i] = "?"
			ids[i] = id
		}
		args := append([]any{accountID}, ids...)
		args = append(args, accountID)
		args = append(args, ids...)
		// Flags come from the same copy's other folders when it has any.
		const copyState = `SELECT %s FROM message_folder_state mfs WHERE mfs.message_id = c.message_id
			ORDER BY COALESCE(mfs.remote_message_id, '') = c.copy_id DESC, mfs.is_deleted ASC, mfs.synced_at DESC LIMIT 1`
		rows, err := tx.QueryContext(ctx, `
			SELECT c.message_id, c.copy_id,
			       COALESCE((`+fmt.Sprintf(copyState, "mfs.is_read")+`), 1),
			       COALESCE((`+fmt.Sprintf(copyState, "mfs.is_starred")+`), 0),
			       COALESCE((`+fmt.Sprintf(copyState, "mfs.is_flagged")+`), 0),
			       COALESCE((`+fmt.Sprintf(copyState, "mfs.is_draft")+`), 0)
			FROM (
				SELECT DISTINCT mfs.message_id, mfs.remote_message_id AS copy_id
				FROM message_folder_state mfs JOIN folders f ON f.id = mfs.folder_id
				WHERE f.account_id = ? AND mfs.remote_message_id IN (`+strings.Join(placeholders, ",")+`)
				UNION
				SELECT c.message_id, c.remote_message_id
				FROM message_folder_copies c JOIN folders f ON f.id = c.folder_id
				WHERE f.account_id = ? AND c.remote_message_id IN (`+strings.Join(placeholders, ",")+`)
			) c`, args...)
		if err != nil {
			return nil, fmt.Errorf("query existing provider messages: %w", err)
		}
		for rows.Next() {
			var msgID int64
			var providerID string
			var isRead, isStarred, isFlagged, isDraft bool
			if err := rows.Scan(&msgID, &providerID, &isRead, &isStarred, &isFlagged, &isDraft); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan existing provider message: %w", err)
			}
			providerID = strings.TrimSpace(providerID)
			if providerID == "" {
				continue
			}
			visible, err := protectProviderMoveFolderTx(ctx, tx, msgID, folderID, providerID)
			if err != nil {
				rows.Close()
				return nil, fmt.Errorf("protect existing provider move: %w", err)
			}
			recorded, err := recordFolderCopyTx(ctx, tx, msgID, folderID, providerID)
			if err != nil {
				rows.Close()
				return nil, fmt.Errorf("record existing provider folder copy: %w", err)
			}
			if !recorded {
				copied, err := syncedProviderCopyTx(ctx, tx, msgID, folderID, providerID, isDraft)
				if err != nil {
					rows.Close()
					return nil, err
				}
				if _, err := stateStmt.ExecContext(ctx, msgID, folderID, isRead, isStarred, isFlagged, isDraft, boolInt(!visible), syncedAt, providerID, boolInt(copied.further)); err != nil {
					rows.Close()
					return nil, fmt.Errorf("upsert existing provider state: %w", err)
				}
			}
			found[providerID] = msgID
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return found, nil
}

func (db *DB) ReconcileProviderFolderSeen(ctx context.Context, accountID, folderID string, providerMessageIDs []string) error {
	accountID = strings.TrimSpace(accountID)
	folderID = strings.TrimSpace(folderID)
	if accountID == "" || folderID == "" {
		return nil
	}
	providerMessageIDs = compactProviderMessageIDs(providerMessageIDs)

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin provider folder reconcile tx: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS temp_provider_folder_seen (provider_id TEXT PRIMARY KEY)`); err != nil {
		return fmt.Errorf("create provider seen temp table: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM temp_provider_folder_seen`); err != nil {
		return fmt.Errorf("clear provider seen temp table: %w", err)
	}
	if len(providerMessageIDs) > 0 {
		stmt, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO temp_provider_folder_seen (provider_id) VALUES (?)`)
		if err != nil {
			return fmt.Errorf("prepare provider seen insert: %w", err)
		}
		for _, providerID := range providerMessageIDs {
			if _, err := stmt.ExecContext(ctx, providerID); err != nil {
				stmt.Close()
				return fmt.Errorf("insert provider seen: %w", err)
			}
		}
		if err := stmt.Close(); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM message_folder_copies
		WHERE folder_id = ?
		  AND NOT EXISTS (SELECT 1 FROM temp_provider_folder_seen seen WHERE seen.provider_id = message_folder_copies.remote_message_id)
		  AND message_id IN (SELECT m.id FROM messages m WHERE m.account_id = ?)`, folderID, accountID); err != nil {
		return fmt.Errorf("drop unseen provider folder copies: %w", err)
	}
	unseen := `folder_id = ?
		  AND ` + providerCopyIDSQL("message_folder_state") + ` != ''
		  AND NOT EXISTS (
		    SELECT 1 FROM temp_provider_folder_seen seen
		    WHERE seen.provider_id = ` + providerCopyIDSQL("message_folder_state") + `
		  )
		  AND message_id IN (
		    SELECT m.id
		    FROM messages m
		    WHERE m.account_id = ?
		      AND NOT EXISTS (
		        SELECT 1 FROM message_mutations mm
		        WHERE mm.message_id = m.id AND mm.kind = 'move' AND mm.destination_folder_id = ?
		      )
		  ` + db.userProviderDraftProtectionSQL("m") + `)`
	if err := promoteFolderCopiesTx(ctx, tx, unseen, folderID, accountID, folderID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE message_folder_state
		SET is_deleted = 1,
		    synced_at = ?
		WHERE is_deleted = 0 AND `+unseen, time.Now().UTC(), folderID, accountID, folderID)
	if err != nil {
		return fmt.Errorf("mark unseen provider folder messages deleted: %w", err)
	}
	if err := dropDeadCopyLabelsTx(ctx, tx, accountID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM message_mutations
		WHERE kind = 'delete' AND status = 'applied' AND account_id = ? AND EXISTS (
			SELECT 1 FROM message_folder_state mfs
			WHERE mfs.message_id = message_mutations.message_id
			  AND (mfs.folder_id = message_mutations.folder_id OR message_mutations.folder_id = '')
			  AND `+providerCopyIDSQL("mfs")+` != ''
			  AND NOT EXISTS (
				SELECT 1 FROM temp_provider_folder_seen seen
				WHERE seen.provider_id = `+providerCopyIDSQL("mfs")+`
			  )
		)`, accountID); err != nil {
		return fmt.Errorf("confirm unseen provider deletes: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM temp_provider_folder_seen`); err != nil {
		return fmt.Errorf("clear provider seen temp table after reconcile: %w", err)
	}
	return tx.Commit()
}

func compactProviderMessageIDs(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

func chunkStrings(values []string, size int) [][]string {
	if size <= 0 {
		size = len(values)
	}
	if len(values) == 0 {
		return nil
	}
	chunks := make([][]string, 0, (len(values)+size-1)/size)
	for start := 0; start < len(values); start += size {
		end := start + size
		if end > len(values) {
			end = len(values)
		}
		chunks = append(chunks, values[start:end])
	}
	return chunks
}

func (db *DB) findProviderSyncMessageTx(ctx context.Context, tx *sql.Tx, accountID, providerMessageID, internetMessageID, originalMessageID, box string) (int64, error) {
	if providerMessageID != "" {
		msgID, err := findProviderCopyMessage(ctx, tx, accountID, providerMessageID)
		if err != nil || msgID != 0 {
			return msgID, err
		}
	}
	var msgID int64
	if internetMessageID != "" {
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM messages WHERE account_id = ? AND internet_message_id = ? AND graph_mailbox=? LIMIT 1`,
			accountID, internetMessageID, box).Scan(&msgID)
		if err != nil && err != sql.ErrNoRows {
			return 0, fmt.Errorf("query internet message id: %w", err)
		}
	}
	if msgID == 0 && originalMessageID != "" {
		return findRenamedProviderCopyTx(ctx, tx, accountID, originalMessageID, box)
	}
	return msgID, nil
}

func syntheticProviderMessageID(providerMessageID string) string {
	normalized := mailmessage.NormalizeMessageID(providerMessageID)
	if normalized == "" {
		normalized = strings.ToLower(strings.NewReplacer("<", "", ">", "", " ", "", "/", "_", "\\", "_").Replace(providerMessageID))
	}
	if normalized == "" {
		normalized = uuid.NewString()
	}
	return "<graph-" + normalized + "@sync.gofer>"
}

func (db *DB) GetMessageLocalIDByInternetIDInternal(ctx context.Context, accountID, internetMessageID string) (int64, error) {
	var id, count int64
	err := db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(MIN(id),0),COUNT(*) FROM messages WHERE account_id = ? AND internet_message_id = ?`, accountID, internetMessageID,
	).Scan(&id, &count)
	if count > 1 {
		return 0, errors.New("message identity is ambiguous across mailboxes")
	}
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return id, err
}

// ProviderThreadIDForMessage returns the provider's conversation ID for the
// account's message with a normalized Message-ID (see
// message.NormalizeMessageID), such as Gmail's thread ID. A message Gofer
// doesn't have, or one without such an ID, gives "".
func (db *DB) ProviderThreadIDForMessage(ctx context.Context, accountID, normalizedMessageID string) (string, error) {
	if strings.TrimSpace(normalizedMessageID) == "" {
		return "", nil
	}
	var threadID string
	err := db.Read().QueryRowContext(ctx,
		`SELECT provider_thread_id FROM messages WHERE account_id = ? AND message_id_normalized = ? AND COALESCE(provider_thread_id, '') != '' LIMIT 1`,
		accountID, normalizedMessageID,
	).Scan(&threadID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("load provider thread id: %w", err)
	}
	return strings.TrimSpace(threadID), nil
}

func normalizeLabelInput(accountID string, label LabelInput) (LabelInput, bool) {
	label.AccountID = strings.TrimSpace(firstNonEmpty(label.AccountID, accountID))
	label.Name = strings.TrimSpace(label.Name)
	label.ProviderID = strings.TrimSpace(label.ProviderID)
	label.ProviderType = strings.TrimSpace(label.ProviderType)
	label.Color = strings.TrimSpace(label.Color)
	if label.ProviderType == "" {
		label.ProviderType = LabelProviderLocal
	}
	if label.ProviderID == "" && label.ProviderType != LabelProviderLocal {
		label.ProviderID = label.Name
	}
	if label.Color == "" {
		label.Color = defaultLabelColor(label.Name)
	}
	return label, label.AccountID != "" && label.Name != ""
}

func normalizeLabelAliasInput(input LabelAliasInput) (LabelAliasInput, bool) {
	input.AccountID = strings.TrimSpace(input.AccountID)
	input.ProviderType = strings.TrimSpace(input.ProviderType)
	input.ProviderID = strings.TrimSpace(input.ProviderID)
	input.DisplayName = strings.TrimSpace(input.DisplayName)
	input.Color = strings.TrimSpace(input.Color)
	input.Source = strings.TrimSpace(input.Source)
	if input.Source == "" {
		input.Source = "user"
	}
	return input, input.AccountID != "" && input.ProviderType != "" && input.ProviderID != "" && input.DisplayName != ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func defaultLabelColor(name string) string {
	palette := []string{
		"bg-sky-500/10 text-sky-700 dark:text-sky-300",
		"bg-emerald-500/10 text-emerald-700 dark:text-emerald-300",
		"bg-amber-500/10 text-amber-700 dark:text-amber-300",
		"bg-rose-500/10 text-rose-700 dark:text-rose-300",
		"bg-violet-500/10 text-violet-700 dark:text-violet-300",
		"bg-cyan-500/10 text-cyan-700 dark:text-cyan-300",
	}
	if strings.TrimSpace(name) == "" {
		return palette[0]
	}
	sum := 0
	for _, r := range strings.ToLower(name) {
		sum += int(r)
	}
	return palette[sum%len(palette)]
}

func newLabelID() string {
	return "label_" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

func (db *DB) ensureLabelTx(ctx context.Context, tx *sql.Tx, label LabelInput) (models.Label, error) {
	label, ok := normalizeLabelInput(label.AccountID, label)
	if !ok {
		return models.Label{}, fmt.Errorf("label name is required")
	}
	resolvedLabel, err := db.resolveProviderLabelAliasTx(ctx, tx, label)
	if err != nil {
		return models.Label{}, err
	}
	label = resolvedLabel

	var existingID string
	if label.ProviderID != "" {
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM labels
			 WHERE account_id = ? AND provider_type = ? AND provider_id = ?
			 LIMIT 1`, label.AccountID, label.ProviderType, label.ProviderID).Scan(&existingID)
		if err != nil && err != sql.ErrNoRows {
			return models.Label{}, err
		}
	}
	if existingID == "" {
		err := tx.QueryRowContext(ctx,
			`SELECT id FROM labels
			 WHERE account_id = ? AND lower(name) = lower(?)
			 ORDER BY CASE WHEN provider_id != '' THEN 0 ELSE 1 END
			 LIMIT 1`, label.AccountID, label.Name).Scan(&existingID)
		if err != nil && err != sql.ErrNoRows {
			return models.Label{}, err
		}
	}
	if existingID == "" {
		existingID = strings.TrimSpace(label.ID)
	}
	if existingID == "" {
		existingID = newLabelID()
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO labels (id, account_id, name, color, provider_id, provider_type, is_system, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			color = excluded.color,
			provider_id = CASE WHEN excluded.provider_id != '' THEN excluded.provider_id ELSE labels.provider_id END,
			provider_type = CASE WHEN excluded.provider_id != '' THEN excluded.provider_type WHEN labels.provider_type = '' THEN excluded.provider_type ELSE labels.provider_type END,
			is_system = CASE WHEN excluded.is_system != 0 THEN excluded.is_system ELSE labels.is_system END,
			updated_at = CURRENT_TIMESTAMP`,
		existingID, label.AccountID, label.Name, label.Color, label.ProviderID, label.ProviderType, boolInt(label.IsSystem))
	if err != nil {
		return models.Label{}, err
	}

	return models.Label{
		ID:           existingID,
		AccountID:    label.AccountID,
		Name:         label.Name,
		Color:        label.Color,
		ProviderID:   label.ProviderID,
		ProviderType: label.ProviderType,
	}, nil
}

func (db *DB) resolveProviderLabelAliasTx(ctx context.Context, tx *sql.Tx, label LabelInput) (LabelInput, error) {
	if label.ProviderType != LabelProviderKeyword || strings.TrimSpace(label.ProviderID) == "" {
		return label, nil
	}
	if err := db.ensureDefaultLabelAliasesTx(ctx, tx, label.AccountID, label.ProviderType); err != nil {
		return label, err
	}

	originalName := label.Name
	var displayName, color string
	var providerID string
	err := tx.QueryRowContext(ctx, `
		SELECT provider_id, display_name, color
		FROM label_aliases
		WHERE account_id = ? AND provider_type = ? AND provider_id = ? COLLATE NOCASE
		ORDER BY CASE source WHEN 'user' THEN 0 WHEN 'default' THEN 1 ELSE 2 END,provider_id
		LIMIT 1`, label.AccountID, label.ProviderType, label.ProviderID).Scan(&providerID, &displayName, &color)
	if err == sql.ErrNoRows {
		displayName = firstNonEmpty(label.Name, label.ProviderID)
		color = label.Color
		if err := db.insertLabelAliasTx(ctx, tx, LabelAliasInput{
			AccountID:    label.AccountID,
			ProviderType: label.ProviderType,
			ProviderID:   label.ProviderID,
			DisplayName:  displayName,
			Color:        color,
			Source:       "discovered",
		}, false); err != nil {
			return label, err
		}
	} else if err != nil {
		return label, err
	} else {
		// Keywords are case-insensitive; use the selected alias's identity
		// so server casing cannot create a second label or lose its display name.
		label.ProviderID = providerID
	}

	if strings.TrimSpace(displayName) != "" {
		label.Name = strings.TrimSpace(displayName)
	}
	if strings.TrimSpace(color) != "" {
		label.Color = strings.TrimSpace(color)
	} else if label.Color == "" || label.Color == defaultLabelColor(originalName) {
		label.Color = defaultLabelColor(label.Name)
	}
	return label, nil
}

func (db *DB) ensureDefaultLabelAliasesTx(ctx context.Context, tx *sql.Tx, accountID, providerType string) error {
	if strings.TrimSpace(providerType) != LabelProviderKeyword {
		return nil
	}
	for _, input := range defaultKeywordAliases {
		input.AccountID = accountID
		if input.Color == "" {
			input.Color = defaultLabelColor(input.DisplayName)
		}
		if err := db.insertLabelAliasTx(ctx, tx, input, true); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) insertLabelAliasTx(ctx context.Context, tx *sql.Tx, input LabelAliasInput, ignoreConflict bool) error {
	input, ok := normalizeLabelAliasInput(input)
	if !ok {
		return fmt.Errorf("label alias requires account, provider, provider id, and display name")
	}
	if input.Color == "" {
		input.Color = defaultLabelColor(input.DisplayName)
	}
	if ignoreConflict {
		_, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO label_aliases (
				account_id, provider_type, provider_id, display_name, color, source, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)`,
			input.AccountID, input.ProviderType, input.ProviderID, input.DisplayName, input.Color, input.Source)
		return err
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO label_aliases (
			account_id, provider_type, provider_id, display_name, color, source, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(account_id, provider_type, provider_id) DO UPDATE SET
			display_name = excluded.display_name,
			color = CASE WHEN excluded.color != '' THEN excluded.color ELSE label_aliases.color END,
			source = excluded.source,
			updated_at = CURRENT_TIMESTAMP`,
		input.AccountID, input.ProviderType, input.ProviderID, input.DisplayName, input.Color, input.Source)
	return err
}

func (db *DB) UpsertLabelAlias(ctx context.Context, input LabelAliasInput) error {
	input, ok := normalizeLabelAliasInput(input)
	if !ok {
		return fmt.Errorf("label alias requires account, provider, provider id, and display name")
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := db.insertLabelAliasTx(ctx, tx, input, false); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE labels
		SET name = ?,
		    color = CASE WHEN ? != '' THEN ? ELSE color END,
		    updated_at = CURRENT_TIMESTAMP
		WHERE account_id = ? AND provider_type = ? AND provider_id = ?`,
		input.DisplayName, input.Color, input.Color, input.AccountID, input.ProviderType, input.ProviderID); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) ResolveLabelAliasProviderID(ctx context.Context, accountID, providerType, displayName string) (string, bool, error) {
	accountID = strings.TrimSpace(accountID)
	providerType = strings.TrimSpace(providerType)
	displayName = strings.TrimSpace(displayName)
	if accountID == "" || providerType == "" || displayName == "" {
		return "", false, nil
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()

	providerID, found, err := db.resolveLabelAliasProviderIDTx(ctx, tx, accountID, providerType, displayName)
	if err != nil {
		return "", false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, err
	}
	return providerID, found, nil
}

// GetKeywordLabelAliases returns the keywords an IMAP or JMAP account stores
// its named labels under, by lowercase name. It only reads: the default names
// are included even when the account doesn't have them saved yet.
func (db *DB) GetKeywordLabelAliases(ctx context.Context, accountID string) (map[string]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT display_name, provider_id
		FROM label_aliases
		WHERE account_id = ? AND provider_type = ?
		ORDER BY CASE source WHEN 'user' THEN 0 WHEN 'default' THEN 1 ELSE 2 END, provider_id`, accountID, LabelProviderKeyword)
	if err != nil {
		return nil, fmt.Errorf("query label aliases: %w", err)
	}
	defer rows.Close()
	aliases := make(map[string]string)
	add := func(name, keyword string) {
		if key := strings.ToLower(strings.TrimSpace(name)); aliases[key] == "" {
			aliases[key] = keyword
		}
	}
	for rows.Next() {
		var name, keyword string
		if err := rows.Scan(&name, &keyword); err != nil {
			return nil, fmt.Errorf("scan label alias: %w", err)
		}
		add(name, keyword)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate label aliases: %w", err)
	}
	for _, alias := range defaultKeywordAliases {
		add(alias.DisplayName, alias.ProviderID)
	}
	return aliases, nil
}

func (db *DB) resolveLabelAliasProviderIDTx(ctx context.Context, tx *sql.Tx, accountID, providerType, displayName string) (string, bool, error) {
	if err := db.ensureDefaultLabelAliasesTx(ctx, tx, accountID, providerType); err != nil {
		return "", false, err
	}

	var providerID string
	err := tx.QueryRowContext(ctx, `
		SELECT provider_id
		FROM label_aliases
		WHERE account_id = ? AND provider_type = ? AND lower(display_name) = lower(?)
		ORDER BY CASE source WHEN 'user' THEN 0 WHEN 'default' THEN 1 ELSE 2 END, provider_id
		LIMIT 1`, accountID, providerType, displayName).Scan(&providerID)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return providerID, true, nil
}

func (db *DB) EnsureLabel(ctx context.Context, label LabelInput) (models.Label, error) {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return models.Label{}, err
	}
	defer tx.Rollback()
	out, err := db.ensureLabelTx(ctx, tx, label)
	if err != nil {
		return models.Label{}, err
	}
	if err := tx.Commit(); err != nil {
		return models.Label{}, err
	}
	return out, nil
}

func (db *DB) UpsertLabels(ctx context.Context, labels []LabelInput) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, label := range labels {
		if _, err := db.ensureLabelTx(ctx, tx, label); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) addMessageLabelsTx(ctx context.Context, tx *sql.Tx, messageID int64, accountID string, labels []LabelInput) error {
	kept, dropped, err := db.resolveMessageLabelsTx(ctx, tx, accountID, labels)
	if err != nil {
		return err
	}
	for _, labelID := range dropped {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM message_labels WHERE message_id = ? AND label_id = ?`,
			messageID, labelID); err != nil {
			return err
		}
	}
	for _, label := range kept {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO message_labels (message_id, label_id) VALUES (?, ?)`,
			messageID, label.ID); err != nil {
			return err
		}
	}
	return nil
}

// resolveMessageLabelsTx returns the labels to put on a message, keeping the
// best-ranked of those sharing a name, and the ones given up for them.
func (db *DB) resolveMessageLabelsTx(ctx context.Context, tx *sql.Tx, accountID string, labels []LabelInput) ([]models.Label, []string, error) {
	type insertedLabel struct {
		label models.Label
		rank  int
	}
	seen := map[string]insertedLabel{}
	var order []string
	var dropped []string
	for _, input := range labels {
		input.AccountID = firstNonEmpty(input.AccountID, accountID)
		label, err := db.ensureLabelTx(ctx, tx, input)
		if err != nil {
			return nil, nil, err
		}
		key := strings.ToLower(label.ProviderType + ":" + label.Name)
		rank, err := db.labelAliasRankTx(ctx, tx, label.AccountID, label.ProviderType, label.ProviderID)
		if err != nil {
			return nil, nil, err
		}
		if previous, ok := seen[key]; ok {
			if rank <= previous.rank {
				continue
			}
			dropped = append(dropped, previous.label.ID)
		} else {
			order = append(order, key)
		}
		seen[key] = insertedLabel{label: label, rank: rank}
	}
	kept := make([]models.Label, 0, len(order))
	for _, key := range order {
		kept = append(kept, seen[key].label)
	}
	return kept, dropped, nil
}

func (db *DB) labelAliasRankTx(ctx context.Context, tx *sql.Tx, accountID, providerType, providerID string) (int, error) {
	if strings.TrimSpace(providerType) == "" || strings.TrimSpace(providerID) == "" {
		return 0, nil
	}
	var source string
	err := tx.QueryRowContext(ctx, `
		SELECT source
		FROM label_aliases
		WHERE account_id = ? AND provider_type = ? AND provider_id = ?
		LIMIT 1`, accountID, providerType, providerID).Scan(&source)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "user":
		return 4, nil
	case "default":
		return 3, nil
	case "discovered":
		return 2, nil
	default:
		return 1, nil
	}
}

func (db *DB) replaceMessageLabelsForProviderTx(ctx context.Context, tx *sql.Tx, messageID int64, accountID, providerType string, labels []LabelInput) error {
	providerType = strings.TrimSpace(providerType)
	if providerType == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM message_labels
		WHERE message_id = ?
		  AND label_id IN (
			SELECT id FROM labels WHERE account_id = ? AND provider_type = ?
		  )`, messageID, accountID, providerType); err != nil {
		return err
	}
	if err := db.addMessageLabelsTx(ctx, tx, messageID, accountID, withLabelProvider(labels, accountID, providerType)); err != nil {
		return err
	}
	return protectPendingLabelRemovalsTx(ctx, tx, messageID, accountID, providerType)
}

func protectPendingLabelRemovalsTx(ctx context.Context, tx *sql.Tx, messageID int64, accountID, providerType string) error {
	// Routed removals remain optimistic during retries. Receiving older metadata
	// must not resurrect a label while its removal is still durable in the queue.
	_, err := tx.ExecContext(ctx, `DELETE FROM message_labels WHERE message_id=? AND label_id IN (
		SELECT l.id FROM labels l JOIN label_mutation_queue q ON q.account_id=l.account_id AND q.provider_type=l.provider_type
		WHERE q.message_id=? AND l.account_id=? AND l.provider_type=? AND q.operation='remove' AND lower(q.label_name)=lower(l.name))
		AND EXISTS(SELECT 1 FROM sqlite_schema WHERE name='gofer_user_store')`, messageID, messageID, accountID, providerType)
	return err
}

// withLabelProvider fills in the account and provider of labels that leave
// them out.
func withLabelProvider(labels []LabelInput, accountID, providerType string) []LabelInput {
	providerType = strings.TrimSpace(providerType)
	for i := range labels {
		labels[i].AccountID = firstNonEmpty(labels[i].AccountID, accountID)
		if strings.TrimSpace(labels[i].ProviderType) == "" {
			labels[i].ProviderType = providerType
		}
	}
	return labels
}

// ReplaceMessageLabelsForProvider replaces the labels of one provider type
// found on the copy of a message with the provider id providerMessageID.
func (db *DB) ReplaceMessageLabelsForProvider(ctx context.Context, messageID int64, accountID, providerType, providerMessageID string, labels []LabelInput) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := db.replaceCopyLabelsTx(ctx, tx, messageID, accountID, providerType, providerMessageID, labels); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) AddMessageLabel(ctx context.Context, messageID int64, accountID string, label LabelInput) (models.Label, error) {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return models.Label{}, err
	}
	defer tx.Rollback()
	label.AccountID = firstNonEmpty(label.AccountID, accountID)
	out, err := db.ensureLabelTx(ctx, tx, label)
	if err != nil {
		return models.Label{}, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO message_labels (message_id, label_id) VALUES (?, ?)`,
		messageID, out.ID); err != nil {
		return models.Label{}, err
	}
	// Gofer puts a provider label on every copy of the message.
	if err := recordLabelOnEveryCopyTx(ctx, tx, messageID, out); err != nil {
		return models.Label{}, err
	}
	if err := tx.Commit(); err != nil {
		return models.Label{}, err
	}
	return out, nil
}

func (db *DB) RemoveMessageLabel(ctx context.Context, messageID int64, accountID, labelName string) error {
	return db.removeMessageLabels(ctx, messageID, `
		DELETE FROM message_labels
		WHERE message_id = ?
		  AND label_id IN (
			SELECT id FROM labels WHERE account_id = ? AND lower(name) = lower(?)
		  )`, messageID, accountID, strings.TrimSpace(labelName))
}

// removeMessageLabels runs a delete of a message's labels, which Gofer takes
// off every copy of the message.
func (db *DB) removeMessageLabels(ctx context.Context, messageID int64, query string, args ...any) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return err
	}
	if err := dropRemovedLabelCopiesTx(ctx, tx, messageID); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) RemoveMessageLabelForProvider(ctx context.Context, messageID int64, accountID, providerType, providerID, labelName string) error {
	providerType = strings.TrimSpace(providerType)
	providerID = strings.TrimSpace(providerID)
	labelName = strings.TrimSpace(labelName)
	if providerType == "" {
		return db.RemoveMessageLabel(ctx, messageID, accountID, labelName)
	}
	args := []any{messageID, accountID, providerType}
	predicate := `provider_type = ?`
	if providerID != "" {
		predicate += ` AND provider_id = ?`
		args = append(args, providerID)
	} else {
		predicate += ` AND lower(name) = lower(?)`
		args = append(args, labelName)
	}
	query := `
		DELETE FROM message_labels
		WHERE message_id = ?
		  AND label_id IN (
			SELECT id FROM labels WHERE account_id = ? AND ` + predicate + `
		  )`
	return db.removeMessageLabels(ctx, messageID, query, args...)
}

func (db *DB) GetProviderMessageLabels(ctx context.Context, messageID int64, accountID, providerType string) ([]models.Label, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT l.id, l.account_id, l.name, l.color, l.provider_id, l.provider_type
		FROM labels l
		JOIN message_labels ml ON l.id = ml.label_id
		WHERE ml.message_id = ? AND l.account_id = ? AND l.provider_type = ?
		ORDER BY l.name COLLATE NOCASE`, messageID, accountID, providerType)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var labels []models.Label
	for rows.Next() {
		var l models.Label
		if err := rows.Scan(&l.ID, &l.AccountID, &l.Name, &l.Color, &l.ProviderID, &l.ProviderType); err != nil {
			return nil, err
		}
		labels = append(labels, l)
	}
	return labels, rows.Err()
}

func (db *DB) ListProviderLabelSyncMessages(ctx context.Context, accountID string, afterID int64, limit int) ([]ProviderLabelSyncMessage, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return nil, fmt.Errorf("account id is required")
	}
	if limit <= 0 || limit > 1000 {
		limit = 250
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT m.id, m.account_id, COALESCE(m.internet_message_id, ''), `+anyProviderCopyIDSQL("m")+`
		FROM messages m
		WHERE m.account_id = ? AND m.id > ? AND (m.graph_mailbox='' OR (`+activeGraphMailboxSQL+` AND `+anyProviderCopyIDSQL("m")+`!=''))
		ORDER BY m.id
		LIMIT ?`, accountID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var messages []ProviderLabelSyncMessage
	for rows.Next() {
		var msg ProviderLabelSyncMessage
		if err := rows.Scan(&msg.ID, &msg.AccountID, &msg.InternetMessageID, &msg.ProviderMessageID); err != nil {
			return nil, err
		}
		messages = append(messages, msg)
	}
	return messages, rows.Err()
}

func (db *DB) GetProviderLabelSyncMessage(ctx context.Context, accountID, providerMessageID, internetMessageID string) (*ProviderLabelSyncMessage, error) {
	accountID = strings.TrimSpace(accountID)
	providerMessageID = strings.TrimSpace(providerMessageID)
	internetMessageID = strings.TrimSpace(internetMessageID)
	if accountID == "" || (providerMessageID == "" && internetMessageID == "") {
		return nil, nil
	}

	query := `SELECT m.id, m.account_id, COALESCE(m.internet_message_id, ''), ` + anyProviderCopyIDSQL("m") + ` FROM messages m WHERE m.account_id = ? AND `
	var args []any
	args = append(args, accountID)
	if providerMessageID != "" {
		msgID, err := findProviderCopyMessage(ctx, db.Read(), accountID, providerMessageID)
		if err != nil {
			return nil, err
		}
		query += `m.id = ?`
		args = append(args, msgID)
	} else {
		query += `m.internet_message_id = ?`
		args = append(args, internetMessageID)
	}
	query += ` LIMIT 1`

	var msg ProviderLabelSyncMessage
	err := db.Read().QueryRowContext(ctx, query, args...).Scan(&msg.ID, &msg.AccountID, &msg.InternetMessageID, &msg.ProviderMessageID)
	if err == sql.ErrNoRows && providerMessageID != "" && internetMessageID != "" {
		return db.GetProviderLabelSyncMessage(ctx, accountID, "", internetMessageID)
	}
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if providerMessageID != "" {
		msg.ProviderMessageID = providerMessageID
	}
	return &msg, nil
}

func (db *DB) GetLabelSyncState(ctx context.Context, accountID, providerType, scope string) (LabelSyncState, error) {
	state := LabelSyncState{
		AccountID:    strings.TrimSpace(accountID),
		ProviderType: strings.TrimSpace(providerType),
		Scope:        strings.TrimSpace(scope),
	}
	err := db.Read().QueryRowContext(ctx, `
		SELECT cursor, last_full_sync_at, last_success_at, last_error,
		       last_run_started_at, last_run_finished_at,
		       last_total_messages, last_synced_messages, last_with_labels, last_without_labels,
		       last_missing_provider_messages, last_skipped_messages, last_failed_messages, last_pending_mutations
		FROM label_sync_state
		WHERE account_id = ? AND provider_type = ? AND scope = ?`,
		state.AccountID, state.ProviderType, state.Scope).
		Scan(
			&state.Cursor, &state.LastFullSyncAt, &state.LastSuccessAt, &state.LastError,
			&state.LastRunStartedAt, &state.LastRunFinishedAt,
			&state.LastTotalMessages, &state.LastSyncedMessages, &state.LastWithLabels, &state.LastWithoutLabels,
			&state.LastMissingProviderMessages, &state.LastSkippedMessages, &state.LastFailedMessages, &state.LastPendingMutations,
		)
	if err == sql.ErrNoRows {
		return state, nil
	}
	return state, err
}

func (db *DB) MarkLabelSyncRun(ctx context.Context, stats LabelSyncRunStats, syncErr error) error {
	stats.AccountID = strings.TrimSpace(stats.AccountID)
	stats.ProviderType = strings.TrimSpace(stats.ProviderType)
	stats.Scope = strings.TrimSpace(stats.Scope)
	stats.Cursor = strings.TrimSpace(stats.Cursor)
	if stats.AccountID == "" || stats.ProviderType == "" || stats.Scope == "" {
		return nil
	}
	if stats.StartedAt.IsZero() {
		stats.StartedAt = time.Now().UTC()
	}
	if stats.FinishedAt.IsZero() {
		stats.FinishedAt = time.Now().UTC()
	}
	lastError := ""
	if syncErr != nil {
		lastError = syncErr.Error()
	}
	storedCursor := stats.Cursor
	if syncErr != nil {
		storedCursor = ""
	}

	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO label_sync_state (
			account_id, provider_type, scope, cursor,
			last_full_sync_at, last_success_at, last_error,
			last_run_started_at, last_run_finished_at,
			last_total_messages, last_synced_messages, last_with_labels, last_without_labels,
			last_missing_provider_messages, last_skipped_messages, last_failed_messages, last_pending_mutations,
			updated_at
		) VALUES (
			?, ?, ?, ?,
			CASE WHEN ? THEN ? ELSE NULL END,
			CASE WHEN ? THEN ? ELSE NULL END,
			?,
			?, ?,
			?, ?, ?, ?,
			?, ?, ?, ?,
			CURRENT_TIMESTAMP
		)
		ON CONFLICT(account_id, provider_type, scope) DO UPDATE SET
			cursor = CASE WHEN excluded.cursor != '' THEN excluded.cursor ELSE label_sync_state.cursor END,
			last_full_sync_at = CASE WHEN ? AND ? THEN excluded.last_full_sync_at ELSE label_sync_state.last_full_sync_at END,
			last_success_at = CASE WHEN ? THEN excluded.last_success_at ELSE label_sync_state.last_success_at END,
			last_error = excluded.last_error,
			last_run_started_at = excluded.last_run_started_at,
			last_run_finished_at = excluded.last_run_finished_at,
			last_total_messages = excluded.last_total_messages,
			last_synced_messages = excluded.last_synced_messages,
			last_with_labels = excluded.last_with_labels,
			last_without_labels = excluded.last_without_labels,
			last_missing_provider_messages = excluded.last_missing_provider_messages,
			last_skipped_messages = excluded.last_skipped_messages,
			last_failed_messages = excluded.last_failed_messages,
			last_pending_mutations = excluded.last_pending_mutations,
			updated_at = CURRENT_TIMESTAMP`,
		stats.AccountID, stats.ProviderType, stats.Scope, storedCursor,
		stats.Full && syncErr == nil, stats.FinishedAt,
		syncErr == nil, stats.FinishedAt,
		strings.TrimSpace(lastError),
		stats.StartedAt, stats.FinishedAt,
		clampNonNegative(stats.TotalMessages), clampNonNegative(stats.SyncedMessages), clampNonNegative(stats.WithLabels), clampNonNegative(stats.WithoutLabels),
		clampNonNegative(stats.MissingProviderMessages), clampNonNegative(stats.SkippedMessages), clampNonNegative(stats.FailedMessages), clampNonNegative(stats.PendingMutations),
		stats.Full, syncErr == nil,
		syncErr == nil,
	)
	return err
}

func (db *DB) MarkLabelSyncSuccess(ctx context.Context, accountID, providerType, scope, cursor string, full bool) error {
	accountID = strings.TrimSpace(accountID)
	providerType = strings.TrimSpace(providerType)
	scope = strings.TrimSpace(scope)
	cursor = strings.TrimSpace(cursor)
	if full {
		_, err := db.Write().ExecContext(ctx, `
			INSERT INTO label_sync_state (
				account_id, provider_type, scope, cursor, last_full_sync_at, last_success_at, last_error, updated_at
			) VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, '', CURRENT_TIMESTAMP)
			ON CONFLICT(account_id, provider_type, scope) DO UPDATE SET
				cursor = CASE WHEN excluded.cursor != '' THEN excluded.cursor ELSE label_sync_state.cursor END,
				last_full_sync_at = CURRENT_TIMESTAMP,
				last_success_at = CURRENT_TIMESTAMP,
				last_error = '',
				updated_at = CURRENT_TIMESTAMP`,
			accountID, providerType, scope, cursor)
		return err
	}
	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO label_sync_state (
			account_id, provider_type, scope, cursor, last_full_sync_at, last_success_at, last_error, updated_at
		) VALUES (?, ?, ?, ?, NULL, CURRENT_TIMESTAMP, '', CURRENT_TIMESTAMP)
		ON CONFLICT(account_id, provider_type, scope) DO UPDATE SET
			cursor = CASE WHEN excluded.cursor != '' THEN excluded.cursor ELSE label_sync_state.cursor END,
			last_success_at = CURRENT_TIMESTAMP,
			last_error = '',
			updated_at = CURRENT_TIMESTAMP`,
		accountID, providerType, scope, cursor)
	return err
}

// SaveLabelSyncCursor sets a scope's cursor as given, an empty one included,
// without recording a successful sync. It keeps the progress of work that is
// still under way.
func (db *DB) SaveLabelSyncCursor(ctx context.Context, accountID, providerType, scope, cursor string) error {
	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO label_sync_state (account_id, provider_type, scope, cursor, updated_at)
		VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(account_id, provider_type, scope) DO UPDATE SET
			cursor = excluded.cursor,
			updated_at = CURRENT_TIMESTAMP`,
		strings.TrimSpace(accountID), strings.TrimSpace(providerType), strings.TrimSpace(scope), strings.TrimSpace(cursor))
	return err
}

func (db *DB) MarkLabelSyncError(ctx context.Context, accountID, providerType, scope string, syncErr error) error {
	message := ""
	if syncErr != nil {
		message = syncErr.Error()
	}
	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO label_sync_state (account_id, provider_type, scope, last_error, updated_at)
		VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(account_id, provider_type, scope) DO UPDATE SET
			last_error = excluded.last_error,
			updated_at = CURRENT_TIMESTAMP`,
		strings.TrimSpace(accountID), strings.TrimSpace(providerType), strings.TrimSpace(scope), strings.TrimSpace(message))
	return err
}

func normalizeLabelMutationOperation(operation string) (string, bool) {
	switch strings.TrimSpace(strings.ToLower(operation)) {
	case LabelMutationAdd:
		return LabelMutationAdd, true
	case LabelMutationRemove:
		return LabelMutationRemove, true
	default:
		return "", false
	}
}

func (db *DB) EnqueueLabelMutation(ctx context.Context, accountID string, messageID int64, folderID, providerType, operation, labelName string, mutationErr error) error {
	accountID = strings.TrimSpace(accountID)
	folderID = strings.TrimSpace(folderID)
	providerType = strings.TrimSpace(providerType)
	labelName = strings.TrimSpace(labelName)
	operation, ok := normalizeLabelMutationOperation(operation)
	if accountID == "" || messageID == 0 || providerType == "" || labelName == "" || !ok {
		return nil
	}
	lastError := ""
	if mutationErr != nil {
		lastError = mutationErr.Error()
	}

	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO label_mutation_queue (
			account_id, message_id, folder_id, provider_type, operation, label_name, last_error, next_attempt_at, updated_at,
			action_id, action_kind, action_source, action_rule_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, ?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET
			account_id = excluded.account_id,
			folder_id = excluded.folder_id,
			label_name = excluded.label_name,
			last_error = excluded.last_error,
			next_attempt_at = CURRENT_TIMESTAMP,
			updated_at = CURRENT_TIMESTAMP,
			action_id = excluded.action_id,
			action_kind = excluded.action_kind,
			action_source = excluded.action_source,
			action_rule_id = excluded.action_rule_id`,
		append([]any{accountID, messageID, folderID, providerType, operation, labelName, strings.TrimSpace(lastError)}, mailActionArgs(ctx)...)...)
	return err
}

// ReplaceLabelMutation queues a label change in place of any change of the
// same label on the message still queued, so that the latest request is the
// one sent, last.
func (db *DB) ReplaceLabelMutation(ctx context.Context, accountID string, messageID int64, folderID, providerType, operation, labelName string) error {
	accountID = strings.TrimSpace(accountID)
	providerType = strings.TrimSpace(providerType)
	labelName = strings.TrimSpace(labelName)
	operation, ok := normalizeLabelMutationOperation(operation)
	if accountID == "" || messageID == 0 || providerType == "" || labelName == "" || !ok {
		return fmt.Errorf("invalid label change")
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM label_mutation_queue WHERE message_id = ? AND provider_type = ? AND label_name = ? COLLATE NOCASE`,
		messageID, providerType, labelName); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO label_mutation_queue (
			account_id, message_id, folder_id, provider_type, operation, label_name, next_attempt_at, updated_at,
			action_id, action_kind, action_source, action_rule_id
		) VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, ?, ?, ?, ?)`,
		append([]any{accountID, messageID, strings.TrimSpace(folderID), providerType, operation, labelName}, mailActionArgs(ctx)...)...); err != nil {
		return err
	}
	return tx.Commit()
}

// ListDueLabelMutations is an internal sync-worker boundary. Its callers receive
// accountID from the active account sync path, which excludes deleting accounts
// and accounts whose user is not active. This method repeats that check.
func (db *DB) ListDueLabelMutations(ctx context.Context, accountID, providerType string, limit int) ([]LabelMutationQueueEntry, error) {
	accountID = strings.TrimSpace(accountID)
	providerType = strings.TrimSpace(providerType)
	if accountID == "" || providerType == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT id, account_id, message_id, folder_id, provider_type, operation, label_name, attempts, last_error
		FROM label_mutation_queue
		WHERE account_id = ? AND provider_type = ? AND next_attempt_at <= ?
		  AND EXISTS (
			SELECT 1 FROM accounts a JOIN users u ON u.id = a.user_id
			WHERE a.id = label_mutation_queue.account_id AND COALESCE(a.is_deleting, 0) = 0 AND u.status = 'active'
		  )
		ORDER BY next_attempt_at ASC, id ASC
		LIMIT ?`, accountID, providerType, formatDBTime(time.Now().UTC()), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []LabelMutationQueueEntry
	for rows.Next() {
		var entry LabelMutationQueueEntry
		if err := rows.Scan(&entry.ID, &entry.AccountID, &entry.MessageID, &entry.FolderID, &entry.ProviderType, &entry.Operation, &entry.LabelName, &entry.Attempts, &entry.LastError); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (db *DB) CountLabelMutations(ctx context.Context, accountID, providerType string) (int, error) {
	accountID = strings.TrimSpace(accountID)
	providerType = strings.TrimSpace(providerType)
	if accountID == "" || providerType == "" {
		return 0, nil
	}
	var count int
	err := db.Read().QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM label_mutation_queue
		WHERE account_id = ? AND provider_type = ?`, accountID, providerType).Scan(&count)
	return count, err
}

func (db *DB) GetGmailPollState(ctx context.Context, accountID string) (GmailPollState, error) {
	state := GmailPollState{AccountID: strings.TrimSpace(accountID)}
	if state.AccountID == "" {
		return state, nil
	}
	err := db.Read().QueryRowContext(ctx, `
		SELECT profile_history_id, last_checked_at, last_changed_at, last_error, consecutive_errors
		FROM gmail_poll_state
		WHERE account_id = ?`, state.AccountID).
		Scan(&state.ProfileHistoryID, &state.LastCheckedAt, &state.LastChangedAt, &state.LastError, &state.ConsecutiveErrors)
	if err == sql.ErrNoRows {
		return state, nil
	}
	return state, err
}

func (db *DB) MarkGmailPollCheck(ctx context.Context, state GmailPollState, changed bool, pollErr error) error {
	return markGmailPollCheck(ctx, db.Write(), state, changed, pollErr)
}

type gmailPollWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func markGmailPollCheck(ctx context.Context, writer gmailPollWriter, state GmailPollState, changed bool, pollErr error) error {
	state.AccountID = strings.TrimSpace(state.AccountID)
	state.ProfileHistoryID = strings.TrimSpace(state.ProfileHistoryID)
	if state.AccountID == "" {
		return nil
	}
	checkedAt := time.Now().UTC()
	if state.LastCheckedAt.Valid && !state.LastCheckedAt.Time.IsZero() {
		checkedAt = state.LastCheckedAt.Time.UTC()
	}
	lastError := ""
	consecutiveErrors := 0
	if pollErr != nil {
		lastError = strings.TrimSpace(pollErr.Error())
		consecutiveErrors = state.ConsecutiveErrors
		if consecutiveErrors < 0 {
			consecutiveErrors = 0
		}
		consecutiveErrors++
	}
	var changedAt any
	if changed {
		if state.LastChangedAt.Valid && !state.LastChangedAt.Time.IsZero() {
			changedAt = formatDBTime(state.LastChangedAt.Time.UTC())
		} else {
			changedAt = formatDBTime(checkedAt)
		}
	}
	_, err := writer.ExecContext(ctx, `
		INSERT INTO gmail_poll_state (
			account_id, profile_history_id, last_checked_at, last_changed_at, last_error, consecutive_errors, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(account_id) DO UPDATE SET
			profile_history_id = CASE WHEN excluded.profile_history_id != '' THEN excluded.profile_history_id ELSE gmail_poll_state.profile_history_id END,
			last_checked_at = excluded.last_checked_at,
			last_changed_at = CASE WHEN excluded.last_changed_at IS NOT NULL THEN excluded.last_changed_at ELSE gmail_poll_state.last_changed_at END,
			last_error = excluded.last_error,
			consecutive_errors = excluded.consecutive_errors,
			updated_at = CURRENT_TIMESTAMP`,
		state.AccountID,
		state.ProfileHistoryID,
		formatDBTime(checkedAt),
		changedAt,
		lastError,
		consecutiveErrors,
	)
	return err
}

func (db *DB) GetGmailEmailSyncAccountIDs(ctx context.Context, userID string) ([]string, error) {
	return db.GetProviderEmailSyncAccountIDs(ctx, userID, "gmail")
}

// GetProviderEmailSyncAccountIDs lists the user's accounts of one provider
// that receive mail.
func (db *DB) GetProviderEmailSyncAccountIDs(ctx context.Context, userID, provider string) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT id
		FROM accounts
		WHERE user_id = ?
		  AND provider = ?
		  AND COALESCE(is_deleting, 0) = 0
		  AND COALESCE(email_sync_enabled, 1) = 1
		ORDER BY id`, strings.TrimSpace(userID), provider)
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

func (db *DB) GetLabelAdminStatus(ctx context.Context, userID string) (models.LabelAdminStatus, error) {
	return db.getLabelAdminStatus(ctx, "accounts.user_id = ?", []any{strings.TrimSpace(userID)})
}

// GetInstanceLabelAdminStatus returns label diagnostics for every non-deleting
// mailbox account. User-scoped label operations continue to use
// GetLabelAdminStatus instead.
func (db *DB) GetInstanceLabelAdminStatus(ctx context.Context) (models.LabelAdminStatus, error) {
	return db.getLabelAdminStatus(ctx, "owner.user_type = 'webmail'", nil)
}

func (db *DB) getLabelAdminStatus(
	ctx context.Context, scope string, scopeArgs []any,
) (models.LabelAdminStatus, error) {
	var status models.LabelAdminStatus
	rows, err := db.Read().QueryContext(ctx, `
		SELECT accounts.id, accounts.provider, COALESCE(accounts.email_address, ''),
		       COALESCE(accounts.display_name, ''), COALESCE(owner.username, '')
		FROM accounts
		LEFT JOIN users owner ON owner.id = accounts.user_id
		WHERE `+scope+` AND COALESCE(accounts.is_deleting, 0) = 0
		ORDER BY owner.username COLLATE NOCASE, accounts.id`, scopeArgs...)
	if err != nil {
		return status, err
	}
	defer rows.Close()

	for rows.Next() {
		var account models.LabelAccountSyncStatus
		if err := rows.Scan(&account.AccountID, &account.AccountProvider, &account.AccountEmail, &account.AccountName, &account.OwnerUsername); err != nil {
			return status, err
		}
		account.AccountName = labelAdminAccountName(account)
		account.LabelProvider = labelProviderForAccountProvider(account.AccountProvider)
		if err := db.populateLabelAccountMessageStats(ctx, &account); err != nil {
			return status, err
		}
		if strings.TrimSpace(account.AccountProvider) == "outlook" {
			if err := db.populateOutlookGraphDiagnostics(ctx, &account); err != nil {
				return status, err
			}
		}
		if strings.TrimSpace(account.AccountProvider) == "gmail" {
			if err := db.populateGmailAPIDiagnostics(ctx, &account); err != nil {
				return status, err
			}
		}
		if err := db.populateLabelAccountCatalogStats(ctx, &account); err != nil {
			return status, err
		}
		if err := db.populateLabelAccountMutationStats(ctx, &account); err != nil {
			return status, err
		}
		syncState, err := db.GetLabelSyncState(ctx, account.AccountID, account.LabelProvider, "messages")
		if err != nil {
			return status, err
		}
		account.Sync = labelSyncRunStatus(syncState)
		topLabels, err := db.topLabelUsage(ctx, account.AccountID, 8)
		if err != nil {
			return status, err
		}
		account.TopLabels = topLabels

		status.Totals.Accounts++
		status.Totals.TotalMessages += account.TotalMessages
		status.Totals.MessagesWithLabels += account.MessagesWithLabels
		status.Totals.MessagesWithoutLabels += account.MessagesWithoutLabels
		status.Totals.ProviderBackedMessages += account.ProviderBackedMessages
		status.Totals.LocalOnlyMessages += account.LocalOnlyMessages
		status.Totals.MissingProviderMessages += account.MissingProviderMessages
		status.Totals.MissingIdentityMessages += account.MissingIdentityMessages
		status.Totals.KnownLabels += account.KnownLabels
		status.Totals.PendingMutations += account.PendingMutations
		status.Totals.MutationErrors += account.MutationErrors
		status.Totals.LastRunMissingProvider += account.Sync.LastMissingProviderMessages
		status.Totals.LastRunSkipped += account.Sync.LastSkippedMessages
		status.Totals.LastRunFailed += account.Sync.LastFailedMessages
		status.Accounts = append(status.Accounts, account)
	}
	return status, rows.Err()
}

func (db *DB) populateLabelAccountMessageStats(ctx context.Context, account *models.LabelAccountSyncStatus) error {
	supportsProviderID := account.LabelProvider == LabelProviderGmail || account.LabelProvider == LabelProviderOutlook
	return db.Read().QueryRowContext(ctx, `
		WITH visible AS (
			SELECT DISTINCT m.id,
			       `+anyProviderCopyIDSQL("m")+` AS remote_message_id,
			       COALESCE(m.internet_message_id, '') AS internet_message_id
			FROM messages m
			JOIN message_folder_state mfs ON mfs.message_id = m.id
			WHERE m.account_id = ? AND mfs.is_deleted = 0
			)
			SELECT COUNT(*),
			       COALESCE(SUM(CASE WHEN EXISTS (
			         SELECT 1 FROM message_labels ml JOIN labels l ON l.id = ml.label_id
			         WHERE ml.message_id = visible.id AND l.account_id = ?
			           AND NOT (l.provider_type = 'imap_keyword' AND (lower(trim(l.name)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk') OR lower(trim(l.provider_id)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk')))
			       ) THEN 1 ELSE 0 END), 0),
			       COALESCE(SUM(CASE WHEN NOT EXISTS (
			         SELECT 1 FROM message_labels ml JOIN labels l ON l.id = ml.label_id
			         WHERE ml.message_id = visible.id AND l.account_id = ?
			           AND NOT (l.provider_type = 'imap_keyword' AND (lower(trim(l.name)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk') OR lower(trim(l.provider_id)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk')))
			       ) THEN 1 ELSE 0 END), 0),
			       COALESCE(SUM(CASE WHEN EXISTS (
			         SELECT 1 FROM message_labels ml JOIN labels l ON l.id = ml.label_id
			         WHERE ml.message_id = visible.id AND l.account_id = ? AND l.provider_type = ?
			           AND NOT (l.provider_type = 'imap_keyword' AND (lower(trim(l.name)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk') OR lower(trim(l.provider_id)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk')))
			       ) THEN 1 ELSE 0 END), 0),
			       COALESCE(SUM(CASE WHEN EXISTS (
			         SELECT 1 FROM message_labels ml JOIN labels l ON l.id = ml.label_id
			         WHERE ml.message_id = visible.id AND l.account_id = ? AND l.provider_type = ?
			           AND NOT (l.provider_type = 'imap_keyword' AND (lower(trim(l.name)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk') OR lower(trim(l.provider_id)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk')))
			       ) THEN 1 ELSE 0 END), 0),
			       COALESCE(SUM(CASE WHEN EXISTS (
			         SELECT 1 FROM message_labels ml JOIN labels l ON l.id = ml.label_id
			         WHERE ml.message_id = visible.id AND l.account_id = ? AND l.provider_type = ?
			           AND NOT (l.provider_type = 'imap_keyword' AND (lower(trim(l.name)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk') OR lower(trim(l.provider_id)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk')))
			       ) AND NOT EXISTS (
			         SELECT 1 FROM message_labels ml JOIN labels l ON l.id = ml.label_id
			         WHERE ml.message_id = visible.id AND l.account_id = ? AND l.provider_type = ?
			           AND NOT (l.provider_type = 'imap_keyword' AND (lower(trim(l.name)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk') OR lower(trim(l.provider_id)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk')))
			       ) THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN ? = 1 AND remote_message_id = '' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN internet_message_id = '' OR lower(trim(internet_message_id, '<>')) LIKE '%@sync.gofer' THEN 1 ELSE 0 END), 0)
		FROM visible`,
		account.AccountID,
		account.AccountID,
		account.AccountID,
		account.AccountID, account.LabelProvider,
		account.AccountID, LabelProviderLocal,
		account.AccountID, LabelProviderLocal,
		account.AccountID, account.LabelProvider,
		boolInt(supportsProviderID),
	).Scan(
		&account.TotalMessages,
		&account.MessagesWithLabels,
		&account.MessagesWithoutLabels,
		&account.ProviderBackedMessages,
		&account.LocalLabelMessages,
		&account.LocalOnlyMessages,
		&account.MissingProviderMessages,
		&account.MissingIdentityMessages,
	)
}

func (db *DB) populateOutlookGraphDiagnostics(ctx context.Context, account *models.LabelAccountSyncStatus) error {
	var diagnostics models.OutlookGraphDiagnostics
	err := db.Read().QueryRowContext(ctx, `
		WITH visible AS (
			SELECT DISTINCT m.id,
			       COALESCE(mfs.remote_message_id, '') AS remote_message_id,
			       COALESCE(m.internet_message_id, '') AS internet_message_id,
			       COALESCE(mfs.remote_uid, 0) AS remote_uid,
			       COALESCE(f.provider_remote_id, '') AS folder_provider_remote_id
			FROM messages m
			JOIN message_folder_state mfs ON mfs.message_id = m.id
			JOIN folders f ON f.id = mfs.folder_id
			WHERE m.account_id = ? AND mfs.is_deleted = 0
		)
		SELECT COALESCE(SUM(CASE WHEN remote_message_id != '' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_uid > 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_message_id = '' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_message_id = ''
		                          AND internet_message_id != ''
		                          AND lower(trim(internet_message_id, '<>')) NOT LIKE '%@sync.gofer'
		                         THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_message_id = ''
		                          AND (internet_message_id = '' OR lower(trim(internet_message_id, '<>')) LIKE '%@sync.gofer')
		                         THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_message_id = '' AND folder_provider_remote_id = '' THEN 1 ELSE 0 END), 0)
		FROM visible`, account.AccountID,
	).Scan(
		&diagnostics.GraphBackedMessages,
		&diagnostics.IMAPBackedMessages,
		&diagnostics.MessagesMissingGraphID,
		&diagnostics.MissingGraphIDWithInternetID,
		&diagnostics.MissingGraphIDWithoutInternetID,
		&diagnostics.MissingGraphIDWithoutGraphFolder,
	)
	if err != nil {
		return err
	}
	if err := db.Read().QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN provider_remote_id != '' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN provider_remote_id = '' THEN 1 ELSE 0 END), 0)
		FROM folders
		WHERE account_id = ?`, account.AccountID,
	).Scan(&diagnostics.LocalFolders, &diagnostics.GraphBackedFolders, &diagnostics.FoldersMissingGraphID); err != nil {
		return err
	}
	diagnostics.MessageParityDelta = diagnostics.GraphBackedMessages - diagnostics.IMAPBackedMessages
	diagnostics.GraphParityReady = diagnostics.MessagesMissingGraphID == 0 &&
		diagnostics.FoldersMissingGraphID == 0 &&
		diagnostics.MessageParityDelta >= 0
	account.OutlookGraph = &diagnostics
	return nil
}

func (db *DB) populateGmailAPIDiagnostics(ctx context.Context, account *models.LabelAccountSyncStatus) error {
	var diagnostics models.GmailAPIDiagnostics
	err := db.Read().QueryRowContext(ctx, `
		WITH visible AS (
			SELECT DISTINCT m.id,
			       COALESCE(mfs.remote_message_id, '') AS remote_message_id,
			       COALESCE(m.internet_message_id, '') AS internet_message_id,
			       COALESCE(mfs.remote_uid, 0) AS remote_uid,
			       COALESCE(f.provider_remote_id, '') AS folder_provider_remote_id
			FROM messages m
			JOIN message_folder_state mfs ON mfs.message_id = m.id
			JOIN folders f ON f.id = mfs.folder_id
			WHERE m.account_id = ? AND mfs.is_deleted = 0
		)
		SELECT COALESCE(SUM(CASE WHEN remote_message_id != '' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_uid > 0 THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_message_id = '' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_message_id = ''
		                          AND internet_message_id != ''
		                          AND lower(trim(internet_message_id, '<>')) NOT LIKE '%@sync.gofer'
		                         THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_message_id = ''
		                          AND (internet_message_id = '' OR lower(trim(internet_message_id, '<>')) LIKE '%@sync.gofer')
		                         THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN remote_message_id = '' AND folder_provider_remote_id = '' THEN 1 ELSE 0 END), 0)
		FROM visible`, account.AccountID,
	).Scan(
		&diagnostics.APIBackedMessages,
		&diagnostics.IMAPBackedMessages,
		&diagnostics.MessagesMissingGmailID,
		&diagnostics.MissingGmailIDWithInternetID,
		&diagnostics.MissingGmailIDWithoutInternetID,
		&diagnostics.MissingGmailIDWithoutGmailLabel,
	)
	if err != nil {
		return err
	}
	if err := db.Read().QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN provider_remote_id != '' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN provider_remote_id = '' THEN 1 ELSE 0 END), 0)
		FROM folders
		WHERE account_id = ?`, account.AccountID,
	).Scan(&diagnostics.LocalFolders, &diagnostics.GmailBackedFolders, &diagnostics.FoldersMissingGmailID); err != nil {
		return err
	}
	if state, err := db.GetLabelSyncState(ctx, account.AccountID, LabelProviderGmail, "messages"); err == nil {
		diagnostics.HistoryCursor = strings.TrimSpace(state.Cursor)
		diagnostics.HasHistoryCursor = diagnostics.HistoryCursor != ""
	}
	if pollState, err := db.GetGmailPollState(ctx, account.AccountID); err == nil {
		diagnostics.PollProfileHistoryID = strings.TrimSpace(pollState.ProfileHistoryID)
		diagnostics.LastPollAt = nullTimeValue(pollState.LastCheckedAt)
		diagnostics.LastPollChangeAt = nullTimeValue(pollState.LastChangedAt)
		diagnostics.LastPollError = strings.TrimSpace(pollState.LastError)
		diagnostics.PollConsecutiveErrors = pollState.ConsecutiveErrors
	}
	diagnostics.MessageParityDelta = diagnostics.APIBackedMessages - diagnostics.IMAPBackedMessages
	diagnostics.APIParityReady = diagnostics.MessagesMissingGmailID == 0 &&
		diagnostics.FoldersMissingGmailID == 0 &&
		diagnostics.MessageParityDelta >= 0 &&
		diagnostics.HasHistoryCursor
	account.GmailAPI = &diagnostics
	return nil
}

func (db *DB) populateLabelAccountCatalogStats(ctx context.Context, account *models.LabelAccountSyncStatus) error {
	return db.Read().QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN provider_type = ? THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(CASE WHEN provider_type = ? THEN 1 ELSE 0 END), 0)
		FROM labels
		WHERE account_id = ?
		  AND NOT (provider_type = 'imap_keyword' AND (lower(trim(name)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk') OR lower(trim(provider_id)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk')))`,
		account.LabelProvider, LabelProviderLocal, account.AccountID).
		Scan(&account.KnownLabels, &account.ProviderLabels, &account.LocalLabels)
}

func (db *DB) populateLabelAccountMutationStats(ctx context.Context, account *models.LabelAccountSyncStatus) error {
	if err := db.Read().QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN last_error != '' THEN 1 ELSE 0 END), 0)
		FROM label_mutation_queue
		WHERE account_id = ? AND provider_type = ?`,
		account.AccountID, account.LabelProvider).Scan(&account.PendingMutations, &account.MutationErrors); err != nil {
		return err
	}
	err := db.Read().QueryRowContext(ctx, `
		SELECT last_error
		FROM label_mutation_queue
		WHERE account_id = ? AND provider_type = ? AND last_error != ''
		ORDER BY updated_at DESC, id DESC
		LIMIT 1`, account.AccountID, account.LabelProvider).Scan(&account.LatestMutationError)
	if err == sql.ErrNoRows {
		return nil
	}
	return err
}

func (db *DB) topLabelUsage(ctx context.Context, accountID string, limit int) ([]models.LabelUsageSummary, error) {
	if limit <= 0 || limit > 50 {
		limit = 8
	}
	rows, err := db.Read().QueryContext(ctx, `
		WITH visible AS (
			SELECT DISTINCT m.id
			FROM messages m
			JOIN message_folder_state mfs ON mfs.message_id = m.id
			WHERE m.account_id = ? AND mfs.is_deleted = 0
		)
		SELECT l.name, l.provider_type, COUNT(DISTINCT ml.message_id) AS usage_count
		FROM labels l
		JOIN message_labels ml ON ml.label_id = l.id
		JOIN visible v ON v.id = ml.message_id
		WHERE l.account_id = ?
		  AND NOT (l.provider_type = 'imap_keyword' AND (lower(trim(l.name)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk') OR lower(trim(l.provider_id)) IN ('junk', 'notjunk', 'nonjunk', 'non-junk', '$junk', '$notjunk', '$nonjunk')))
		GROUP BY l.id, l.name, l.provider_type
		ORDER BY usage_count DESC, l.name COLLATE NOCASE
		LIMIT ?`, accountID, accountID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var labels []models.LabelUsageSummary
	for rows.Next() {
		var label models.LabelUsageSummary
		if err := rows.Scan(&label.Name, &label.ProviderType, &label.Count); err != nil {
			return nil, err
		}
		labels = append(labels, label)
	}
	return labels, rows.Err()
}

func labelProviderForAccountProvider(provider string) string {
	switch strings.TrimSpace(strings.ToLower(provider)) {
	case "gmail":
		return LabelProviderGmail
	case "outlook":
		return LabelProviderOutlook
	default:
		return LabelProviderKeyword
	}
}

func labelAdminAccountName(account models.LabelAccountSyncStatus) string {
	if strings.TrimSpace(account.AccountName) != "" {
		return strings.TrimSpace(account.AccountName)
	}
	if strings.TrimSpace(account.AccountEmail) != "" {
		return strings.TrimSpace(account.AccountEmail)
	}
	return strings.TrimSpace(account.AccountID)
}

func labelSyncRunStatus(state LabelSyncState) models.LabelSyncRunStatus {
	return models.LabelSyncRunStatus{
		LastFullSyncAt:              nullTimeValue(state.LastFullSyncAt),
		LastSuccessAt:               nullTimeValue(state.LastSuccessAt),
		LastRunStartedAt:            nullTimeValue(state.LastRunStartedAt),
		LastRunFinishedAt:           nullTimeValue(state.LastRunFinishedAt),
		LastError:                   state.LastError,
		Cursor:                      strings.TrimSpace(state.Cursor),
		LastTotalMessages:           state.LastTotalMessages,
		LastSyncedMessages:          state.LastSyncedMessages,
		LastWithLabels:              state.LastWithLabels,
		LastWithoutLabels:           state.LastWithoutLabels,
		LastMissingProviderMessages: state.LastMissingProviderMessages,
		LastSkippedMessages:         state.LastSkippedMessages,
		LastFailedMessages:          state.LastFailedMessages,
		LastPendingMutations:        state.LastPendingMutations,
	}
}

func nullTimeValue(t sql.NullTime) time.Time {
	if t.Valid {
		return t.Time
	}
	return time.Time{}
}

func (db *DB) MarkLabelMutationSuccess(ctx context.Context, id int64) error {
	if id == 0 {
		return nil
	}
	_, err := db.Write().ExecContext(ctx, `DELETE FROM label_mutation_queue WHERE id = ?`, id)
	return err
}

func (db *DB) MarkLabelMutationError(ctx context.Context, id int64, attempts int, mutationErr error) error {
	if id == 0 {
		return nil
	}
	message := ""
	if mutationErr != nil {
		message = mutationErr.Error()
	}
	nextAttempts := attempts + 1
	nextAttemptAt := time.Now().UTC().Add(labelMutationRetryDelay(nextAttempts))
	_, err := db.Write().ExecContext(ctx, `
		UPDATE label_mutation_queue
		SET attempts = ?,
		    next_attempt_at = ?,
		    last_error = ?,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, nextAttempts, formatDBTime(nextAttemptAt), strings.TrimSpace(message), id)
	return err
}

func labelMutationRetryDelay(attempts int) time.Duration {
	if attempts <= 0 {
		attempts = 1
	}
	if attempts > 9 {
		attempts = 9
	}
	minutes := 1 << (attempts - 1)
	if minutes > 360 {
		minutes = 360
	}
	return time.Duration(minutes) * time.Minute
}

func (db *DB) GetFolderByAccountAndRemote(ctx context.Context, accountID, remoteID string) (string, error) {
	var id string
	err := db.Read().QueryRowContext(ctx,
		`SELECT id FROM folders WHERE account_id = ? AND remote_id = ?`, accountID, remoteID,
	).Scan(&id)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return id, err
}

func (db *DB) UpdateFolderSyncState(ctx context.Context, folderID string, highestUID uint32, uidValidity uint32, totalCount int) error {
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET highest_seen_uid = ?, uid_validity = ?, total_count = ?,
		 last_full_sync_at = CURRENT_TIMESTAMP, sync_error = NULL, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ?`, highestUID, uidValidity, totalCount, folderID)
	return err
}

// IMAPFolderLocalCounts returns how many of the folder's messages have a
// server UID, further copies recorded there included, and how many messages
// are unread, through indexes. In a folder that is in sync they equal the
// server's MESSAGES and UNSEEN, unless a further copy is unread too.
func (db *DB) IMAPFolderLocalCounts(ctx context.Context, folderID string) (messages, unseen int, err error) {
	err = db.Read().QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM message_folder_state WHERE folder_id = ? AND remote_uid IS NOT NULL)
		+ (SELECT COUNT(*) FROM imap_folder_copies WHERE folder_id = ?),
		(SELECT COUNT(*) FROM message_folder_state WHERE folder_id = ? AND is_deleted IN (0, 1) AND is_read = 0 AND remote_uid IS NOT NULL)`,
		folderID, folderID, folderID).Scan(&messages, &unseen)
	return messages, unseen, err
}

// SetFolderUIDNext records the server's UIDNEXT after a folder synced
// without errors, unless the folder's UIDVALIDITY has changed meanwhile.
func (db *DB) SetFolderUIDNext(ctx context.Context, folderID string, uidValidity, uidNext uint32) error {
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET uid_next = ? WHERE id = ? AND COALESCE(uid_validity, 0) = ?`,
		uidNext, folderID, uidValidity)
	return err
}

func (db *DB) UpdateFolderIncrementalSync(ctx context.Context, folderID string, highestUID uint32, uidValidity uint32, totalCount int) error {
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET highest_seen_uid = MAX(COALESCE(highest_seen_uid, 0), ?), uid_validity = ?, total_count = ?,
		 last_incremental_sync_at = CURRENT_TIMESTAMP, sync_error = NULL, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ?`, highestUID, uidValidity, totalCount, folderID)
	return err
}

func (db *DB) UpdateProviderFolderSyncState(ctx context.Context, folderID, cursor string, totalCount, unreadCount int, full bool) error {
	if full {
		_, err := db.Write().ExecContext(ctx,
			`UPDATE folders SET sync_cursor = ?, total_count = ?, unread_count = ?,
			 sync_progress_current = 0, sync_progress_started_at = NULL,
			 last_full_sync_at = CURRENT_TIMESTAMP, sync_error = NULL,
			 provider_count_drift_first_seen_at = NULL,
			 provider_count_drift_last_seen_at = NULL,
			 provider_count_drift_local_count = 0,
			 provider_count_drift_remote_count = 0,
			 provider_count_drift_cursor = '',
			 provider_count_drift_confirmations = 0,
			 updated_at = CURRENT_TIMESTAMP
			 WHERE id = ?`, strings.TrimSpace(cursor), clampNonNegative(totalCount), clampNonNegative(unreadCount), folderID)
		return err
	}
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET sync_cursor = ?, total_count = ?, unread_count = ?,
		 sync_progress_current = 0, sync_progress_started_at = NULL,
		 last_incremental_sync_at = CURRENT_TIMESTAMP, sync_error = NULL,
		 provider_count_drift_first_seen_at = NULL,
		 provider_count_drift_last_seen_at = NULL,
		 provider_count_drift_local_count = 0,
		 provider_count_drift_remote_count = 0,
		 provider_count_drift_cursor = '',
		 provider_count_drift_confirmations = 0,
		 updated_at = CURRENT_TIMESTAMP
		 WHERE id = ?`, strings.TrimSpace(cursor), clampNonNegative(totalCount), clampNonNegative(unreadCount), folderID)
	return err
}

func (db *DB) StartProviderFolderBaseline(ctx context.Context, folderID string) error {
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET sync_progress_current = 0, sync_progress_started_at = CURRENT_TIMESTAMP,
		 sync_error = NULL, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ?`, folderID)
	return err
}

func (db *DB) UpdateProviderFolderPageCursor(ctx context.Context, folderID, cursor string, current, totalCount, unreadCount int) error {
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET sync_cursor = ?, total_count = ?, unread_count = ?,
		 sync_progress_current = ?,
		 sync_progress_started_at = COALESCE(sync_progress_started_at, CURRENT_TIMESTAMP),
		 sync_error = NULL, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ?`, strings.TrimSpace(cursor), clampNonNegative(totalCount), clampNonNegative(unreadCount), clampNonNegative(current), folderID)
	return err
}

func (db *DB) GetProviderFolderMessageCount(ctx context.Context, accountID, folderID string) (int, error) {
	accountID = strings.TrimSpace(accountID)
	folderID = strings.TrimSpace(folderID)
	if accountID == "" || folderID == "" {
		return 0, nil
	}
	var count int
	err := db.Read().QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM message_folder_state mfs
		JOIN messages m ON m.id = mfs.message_id
		WHERE mfs.folder_id = ?
		  AND mfs.is_deleted = 0
		  AND m.account_id = ?
		  AND COALESCE(mfs.remote_message_id, '') != ''`, folderID, accountID).Scan(&count)
	return count, err
}

func (db *DB) ClearProviderFolderCountDrift(ctx context.Context, folderID string) error {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return nil
	}
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET
		 provider_count_drift_first_seen_at = NULL,
		 provider_count_drift_last_seen_at = NULL,
		 provider_count_drift_local_count = 0,
		 provider_count_drift_remote_count = 0,
		 provider_count_drift_cursor = '',
		 provider_count_drift_confirmations = 0,
		 updated_at = CURRENT_TIMESTAMP
		 WHERE id = ?`, folderID)
	return err
}

func (db *DB) RecordProviderFolderCountDrift(ctx context.Context, folderID string, localCount, remoteCount int, cursor string) (int, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return 0, nil
	}
	_, err := db.Write().ExecContext(ctx,
		`UPDATE folders SET
		 provider_count_drift_first_seen_at = CASE
		   WHEN COALESCE(provider_count_drift_confirmations, 0) > 0
		   THEN provider_count_drift_first_seen_at
		   ELSE CURRENT_TIMESTAMP
		 END,
		 provider_count_drift_last_seen_at = CURRENT_TIMESTAMP,
		 provider_count_drift_local_count = ?,
		 provider_count_drift_remote_count = ?,
		 provider_count_drift_cursor = ?,
		 provider_count_drift_confirmations = CASE
		   WHEN COALESCE(provider_count_drift_confirmations, 0) > 0
		   THEN provider_count_drift_confirmations + 1
		   ELSE 1
		 END,
		 updated_at = CURRENT_TIMESTAMP
		 WHERE id = ?`,
		clampNonNegative(localCount), clampNonNegative(remoteCount), strings.TrimSpace(cursor), folderID)
	if err != nil {
		return 0, err
	}
	var confirmations int
	err = db.Write().QueryRowContext(ctx, `SELECT COALESCE(provider_count_drift_confirmations, 0) FROM folders WHERE id = ?`, folderID).Scan(&confirmations)
	return confirmations, err
}

func (db *DB) MarkProviderMessageRemovedFromFolder(ctx context.Context, accountID, folderID, providerMessageID string) error {
	accountID = strings.TrimSpace(accountID)
	folderID = strings.TrimSpace(folderID)
	providerMessageID = strings.TrimSpace(providerMessageID)
	if accountID == "" || folderID == "" || providerMessageID == "" {
		return nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM message_folder_copies
		WHERE folder_id = ? AND remote_message_id = ?
		  AND message_id IN (SELECT m.id FROM messages m WHERE m.account_id = ?)`, folderID, providerMessageID, accountID); err != nil {
		return err
	}
	removed := `folder_id = ?
		  AND ` + providerCopyIDSQL("message_folder_state") + ` = ?
		  AND message_id IN (
			SELECT m.id FROM messages m
			WHERE m.account_id = ?
			` + db.userProviderDraftProtectionSQL("m") + `
		  )
		  AND NOT EXISTS (
			SELECT 1 FROM message_mutations mm
			WHERE mm.message_id = message_folder_state.message_id
			  AND mm.kind = 'move' AND mm.destination_folder_id = ?
		  )`
	if err := promoteFolderCopiesTx(ctx, tx, removed, folderID, providerMessageID, accountID, folderID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE message_folder_state
		SET is_deleted = 1, synced_at = CURRENT_TIMESTAMP
		WHERE `+removed, folderID, providerMessageID, accountID, folderID); err != nil {
		return err
	}
	if err := dropDeadCopyLabelsTx(ctx, tx, accountID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return db.ConfirmProviderMessageDeleted(ctx, accountID, providerMessageID)
}

func (db *DB) MarkProviderMessagesMissingFromFolder(ctx context.Context, accountID, folderID string, seenProviderIDs map[string]bool) (int64, error) {
	accountID = strings.TrimSpace(accountID)
	folderID = strings.TrimSpace(folderID)
	if accountID == "" || folderID == "" {
		return 0, nil
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin provider folder reconciliation tx: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS tmp_provider_folder_seen (provider_message_id TEXT PRIMARY KEY)`); err != nil {
		return 0, fmt.Errorf("create provider seen temp table: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM tmp_provider_folder_seen`); err != nil {
		return 0, fmt.Errorf("clear provider seen temp table: %w", err)
	}

	if len(seenProviderIDs) > 0 {
		insertSeen, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO tmp_provider_folder_seen (provider_message_id) VALUES (?)`)
		if err != nil {
			return 0, fmt.Errorf("prepare provider seen insert: %w", err)
		}
		defer insertSeen.Close()
		for providerMessageID, seen := range seenProviderIDs {
			providerMessageID = strings.TrimSpace(providerMessageID)
			if !seen || providerMessageID == "" {
				continue
			}
			if _, err := insertSeen.ExecContext(ctx, providerMessageID); err != nil {
				return 0, fmt.Errorf("insert provider seen id: %w", err)
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM message_folder_copies
		WHERE folder_id = ?
		  AND NOT EXISTS (SELECT 1 FROM tmp_provider_folder_seen seen WHERE seen.provider_message_id = message_folder_copies.remote_message_id)
		  AND message_id IN (SELECT m.id FROM messages m WHERE m.account_id = ?)`, folderID, accountID); err != nil {
		return 0, fmt.Errorf("drop missing provider folder copies: %w", err)
	}
	missing := `folder_id = ?
		  AND ` + providerCopyIDSQL("message_folder_state") + ` != ''
		  AND NOT EXISTS (
			SELECT 1
			FROM tmp_provider_folder_seen seen
			WHERE seen.provider_message_id = ` + providerCopyIDSQL("message_folder_state") + `
		  )
		  AND message_id IN (
			SELECT m.id
			FROM messages m
			WHERE m.account_id = ?
			  AND NOT EXISTS (
				SELECT 1 FROM message_mutations mm
				WHERE mm.message_id = m.id AND mm.kind = 'move' AND mm.destination_folder_id = ?
			  )
		  ` + db.userProviderDraftProtectionSQL("m") + `)`
	if err := promoteFolderCopiesTx(ctx, tx, missing, folderID, accountID, folderID); err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE message_folder_state
		SET is_deleted = 1, synced_at = CURRENT_TIMESTAMP
		WHERE is_deleted = 0 AND `+missing, folderID, accountID, folderID)
	if err != nil {
		return 0, fmt.Errorf("mark missing provider messages: %w", err)
	}
	removed, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("missing provider messages affected rows: %w", err)
	}
	if err := dropDeadCopyLabelsTx(ctx, tx, accountID); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM message_mutations
		WHERE kind = 'delete' AND status = 'applied' AND account_id = ? AND EXISTS (
			SELECT 1 FROM message_folder_state mfs
			WHERE mfs.message_id = message_mutations.message_id
			  AND (mfs.folder_id = message_mutations.folder_id OR message_mutations.folder_id = '')
			  AND `+providerCopyIDSQL("mfs")+` != ''
			  AND NOT EXISTS (
				SELECT 1 FROM tmp_provider_folder_seen seen
				WHERE seen.provider_message_id = `+providerCopyIDSQL("mfs")+`
			  )
		)`, accountID); err != nil {
		return 0, fmt.Errorf("confirm missing provider deletes: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return removed, nil
}

func (db *DB) GetHighestSeenUID(ctx context.Context, folderID string) (uint32, error) {
	var uid uint32
	err := db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(
			NULLIF(highest_seen_uid, 0),
			(SELECT MAX(remote_uid) FROM message_folder_state WHERE folder_id = ?),
			0
		) FROM folders WHERE id = ?`, folderID, folderID,
	).Scan(&uid)
	return uid, err
}

func (db *DB) GetAccountIDs(ctx context.Context, userID string) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT id FROM accounts WHERE user_id = ? AND COALESCE(is_deleting, 0) = 0 ORDER BY id`, userID)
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
	return ids, nil
}

func (db *DB) GetAccountIDsIncludingDeleting(ctx context.Context, userID string) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT id FROM accounts WHERE user_id = ? ORDER BY id`, userID)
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

func (db *DB) IsAccountOwnedByPendingUserDeletion(ctx context.Context, accountID string) (bool, error) {
	var pending int
	err := db.Read().QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM accounts a
			JOIN users u ON u.id = a.user_id
			WHERE a.id = ? AND u.deletion_pending = 1
		)`, accountID,
	).Scan(&pending)
	return pending == 1, err
}

func (db *DB) GetEmailSyncAccountIDs(ctx context.Context, userID string) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT id FROM accounts WHERE user_id = ? AND COALESCE(is_deleting, 0) = 0 AND COALESCE(email_sync_enabled, 1) = 1 AND provider != 'local' ORDER BY id`, userID)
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

func (db *DB) GetAllAccountIDs(ctx context.Context) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT a.id FROM accounts a JOIN users u ON u.id = a.user_id
		WHERE COALESCE(a.is_deleting, 0) = 0 AND u.status = 'active' ORDER BY a.id`)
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
	return ids, nil
}

func (db *DB) GetAllEmailSyncAccountIDs(ctx context.Context) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT a.id FROM accounts a JOIN users u ON u.id = a.user_id
		WHERE COALESCE(a.is_deleting, 0) = 0 AND COALESCE(a.email_sync_enabled, 1) = 1
		  AND a.provider != 'local' AND u.status = 'active' ORDER BY a.id`)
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

func (db *DB) IsEmailSyncEnabled(ctx context.Context, accountID string) bool {
	var enabled int
	err := db.Read().QueryRowContext(ctx, `
		SELECT COALESCE(a.email_sync_enabled, 1)
		FROM accounts a JOIN users u ON u.id = a.user_id
		WHERE a.id = ? AND COALESCE(a.is_deleting, 0) = 0 AND a.provider != 'local' AND u.status = 'active'`, accountID).Scan(&enabled)
	return err == nil && enabled == 1
}

func (db *DB) GetAccountProvider(ctx context.Context, accountID string) (string, error) {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return "", nil
	}
	var provider sql.NullString
	err := db.Read().QueryRowContext(ctx,
		`SELECT provider FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 0`, accountID).Scan(&provider)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(provider.String), nil
}

// GetAccountEmail returns the account's address. An unknown or deleting
// account is sql.ErrNoRows.
func (db *DB) GetAccountEmail(ctx context.Context, accountID string) (string, error) {
	var email string
	err := db.Read().QueryRowContext(ctx,
		`SELECT email_address FROM accounts WHERE id = ? AND COALESCE(is_deleting, 0) = 0`, accountID).Scan(&email)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(email), nil
}

func (db *DB) MarkEmailSyncError(ctx context.Context, accountID, message string, failedAt time.Time) error {
	if failedAt.IsZero() {
		failedAt = time.Now().UTC()
	}
	_, err := db.Write().ExecContext(ctx,
		`UPDATE accounts SET email_sync_error = ?, email_sync_error_at = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		strings.TrimSpace(message), failedAt.UTC().Format(time.RFC3339), accountID)
	return err
}

func (db *DB) ClearEmailSyncError(ctx context.Context, accountID string) error {
	_, err := db.Write().ExecContext(ctx,
		`UPDATE accounts SET email_sync_error = '', email_sync_error_at = NULL, updated_at = CURRENT_TIMESTAMP WHERE id = ? AND email_sync_error != ''`,
		accountID)
	return err
}

func (db *DB) GetAccountUserID(ctx context.Context, accountID string) (string, error) {
	var userID sql.NullString
	err := db.Read().QueryRowContext(ctx,
		`SELECT user_id FROM accounts WHERE id = ?`, accountID).Scan(&userID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return userID.String, nil
}

func (db *DB) GetFolderIDByRole(ctx context.Context, accountID, role string) (string, string, error) {
	var id, remoteID string
	err := db.Read().QueryRowContext(ctx,
		`SELECT id, remote_id FROM folders
		 WHERE account_id = ? AND role = ? AND COALESCE(discovery_state, 'active') = 'active' LIMIT 1`, accountID, role,
	).Scan(&id, &remoteID)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	return id, remoteID, err
}

// GetFolderAccountID is the account a folder belongs to, or "" if there is no
// such folder.
func (db *DB) GetFolderAccountID(ctx context.Context, folderID string) (string, error) {
	var accountID string
	err := db.Read().QueryRowContext(ctx,
		`SELECT account_id FROM folders WHERE id = ?`, strings.TrimSpace(folderID),
	).Scan(&accountID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return accountID, err
}

func (db *DB) GetFolderProviderRemoteID(ctx context.Context, folderID string) (string, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return "", nil
	}
	var providerRemoteID sql.NullString
	err := db.Read().QueryRowContext(ctx,
		`SELECT provider_remote_id FROM folders WHERE id = ?`, folderID,
	).Scan(&providerRemoteID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(providerRemoteID.String), nil
}

func (db *DB) GetFolderRemoteID(ctx context.Context, folderID string) (string, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return "", nil
	}
	var remoteID string
	err := db.Read().QueryRowContext(ctx, `SELECT remote_id FROM folders WHERE id = ?`, folderID).Scan(&remoteID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return strings.TrimSpace(remoteID), err
}

// ResolveFolderIDForUser accepts a canonical folder ID or a pre-migration
// alias, while keeping the lookup scoped to the account owner. Virtual folder
// IDs are returned unchanged because they are not rows in folders.
func (db *DB) ResolveFolderIDForUser(ctx context.Context, userID, folderID string) (string, error) {
	userID = strings.TrimSpace(userID)
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return "", nil
	}
	if isUnifiedFolderID(folderID) {
		return folderID, nil
	}

	var canonicalID string
	err := db.Read().QueryRowContext(ctx, `
		SELECT f.id
		FROM folders f
		JOIN accounts a ON a.id = f.account_id
		WHERE f.id = ? AND a.user_id = ?
		  AND COALESCE(f.discovery_state, 'active') = 'active'`, folderID, userID).Scan(&canonicalID)
	if err == nil {
		return canonicalID, nil
	}
	if err != sql.ErrNoRows {
		return "", err
	}

	err = db.Read().QueryRowContext(ctx, `
		SELECT f.id
		FROM folder_id_aliases aliases
		JOIN folders f ON f.id = aliases.new_id
		JOIN accounts a ON a.id = f.account_id
		WHERE aliases.old_id = ? AND a.user_id = ?
		  AND COALESCE(f.discovery_state, 'active') = 'active'`, folderID, userID).Scan(&canonicalID)
	if err == sql.ErrNoRows {
		return "", sql.ErrNoRows
	}
	if err != nil {
		return "", err
	}
	return canonicalID, nil
}

func (db *DB) GetFolderUIDValidity(ctx context.Context, folderID string) (uint32, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return 0, nil
	}
	var uidValidity uint32
	err := db.Read().QueryRowContext(ctx, `SELECT COALESCE(uid_validity, 0) FROM folders WHERE id = ?`, folderID).Scan(&uidValidity)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return uidValidity, err
}

func (db *DB) GetFolderProviderRemoteInfo(ctx context.Context, folderID string) (string, string, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return "", "", nil
	}
	var providerRemoteID sql.NullString
	var role string
	err := db.Read().QueryRowContext(ctx,
		`SELECT provider_remote_id, role FROM folders WHERE id = ?`, folderID,
	).Scan(&providerRemoteID, &role)
	if err == sql.ErrNoRows {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return strings.TrimSpace(providerRemoteID.String), strings.TrimSpace(role), nil
}

func (db *DB) GetFolderRole(ctx context.Context, folderID string) (string, error) {
	var role string
	err := db.Read().QueryRowContext(ctx,
		`SELECT role FROM folders WHERE id = ? LIMIT 1`, folderID,
	).Scan(&role)
	if err != nil {
		return "", err
	}
	return role, nil
}

// NewMailFolderRole returns the folder's own role and whether it is a
// shared Inbox shown in the unified Inbox. It asks the same question as the
// unified Inbox list (unifiedFolderRolePredicate and
// unifiedFolderAccountFilter), so new mail refreshes that list exactly when
// the list would show it. An unknown folder or a folder of another account
// returns sql.ErrNoRows.
func (db *DB) NewMailFolderRole(ctx context.Context, accountID, folderID string) (string, bool, error) {
	var role, sharedMailbox, owner string
	err := db.Read().QueryRowContext(ctx, `SELECT f.role, f.shared_mailbox, COALESCE(a.user_id, '')
		FROM folders f LEFT JOIN accounts a ON a.id = f.account_id
		WHERE f.id = ? AND f.account_id = ?`, folderID, accountID).Scan(&role, &sharedMailbox, &owner)
	if err != nil || sharedMailbox == "" {
		return role, false, err
	}
	accounts, accountArgs, err := db.unifiedFolderAccountFilter(ctx, owner, "inbox", "")
	if err != nil {
		return role, false, err
	}
	inbox, roleArgs := unifiedFolderRolePredicate("f", "inbox")
	args := append(append([]any{folderID}, roleArgs...), accountArgs...)
	var included bool
	err = db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM folders f
		WHERE f.id = ? AND f.shared_mailbox != '' AND `+inbox+accounts+`)`, args...).Scan(&included)
	if err != nil {
		return role, false, err
	}
	return role, included, nil
}

func (db *DB) RefreshFolderUnreadCount(ctx context.Context, folderID string) (int, error) {
	if err := db.flushFolderThreadState(ctx, folderID); err != nil {
		return 0, err
	}
	var count, storedUnread, providerTotal int
	var accountProvider, providerRemoteID string
	err := db.Read().QueryRowContext(ctx,
		`SELECT
			(SELECT COUNT(*) FROM message_folder_state mfs WHERE mfs.folder_id = f.id AND mfs.is_deleted = 0 AND mfs.is_read = 0),
			f.unread_count, f.total_count, a.provider, COALESCE(f.provider_remote_id, '')
		 FROM folders f
		 JOIN accounts a ON a.id = f.account_id
		 WHERE f.id = ?`, folderID,
	).Scan(&count, &storedUnread, &providerTotal, &accountProvider, &providerRemoteID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if outlookCountsFromProvider(accountProvider, providerRemoteID, providerTotal) {
		localTotal, err := db.visibleFolderMessageCount(ctx, folderID)
		if err != nil {
			return storedUnread, err
		}
		if localTotal < providerTotal {
			// Outlook folders that are not fully downloaded keep the
			// provider's unread count.
			return storedUnread, nil
		}
	}
	if count != storedUnread {
		if _, err := db.Write().ExecContext(ctx,
			`UPDATE folders SET unread_count = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
			count, folderID); err != nil {
			return 0, err
		}
	}
	return count, nil
}

func outlookCountsFromProvider(provider, providerRemoteID string, providerTotal int) bool {
	return strings.TrimSpace(provider) == "outlook" && strings.TrimSpace(providerRemoteID) != "" && providerTotal > 0
}

func (db *DB) visibleFolderMessageCount(ctx context.Context, folderID string) (int, error) {
	var count int
	err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM message_folder_state WHERE folder_id = ? AND is_deleted = 0`, folderID).Scan(&count)
	return count, err
}

// RefreshFolderThreadState brings the folder's conversation summaries up to
// date with recorded changes, building them in full if the folder has never
// been built.
func (db *DB) RefreshFolderThreadState(ctx context.Context, folderID string) error {
	return db.flushFolderThreadState(ctx, folderID)
}

// RefreshFolderThreadsForMessages is kept for callers that know which
// messages changed; changes are recorded by the database itself.
func (db *DB) RefreshFolderThreadsForMessages(ctx context.Context, folderID string, messageIDs []int64) error {
	return db.flushFolderThreadState(ctx, folderID)
}

func (db *DB) RefreshAccountFolderThreadState(ctx context.Context, accountID string) error {
	if strings.TrimSpace(accountID) == "" {
		return nil
	}
	return db.flushFolderThreadState(ctx)
}

// rebuildFolderThreadStateTx recomputes every conversation summary of the
// folder and clears its recorded changes.
func rebuildFolderThreadStateTx(ctx context.Context, tx *sql.Tx, folderID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM folder_thread_state WHERE folder_id = ?`, folderID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM folder_thread_dirty WHERE folder_id = ?`, folderID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `WITH base AS (
			SELECT m.id, m.account_id, m.thread_id, m.date_received, m.has_attachments,
			       mfs.is_read, mfs.is_starred,
			       COALESCE(NULLIF(m.thread_id, ''), printf('msg:%d', m.id)) AS thread_key,
			       COALESCE(m.date_received, '') || ':' || printf('%020d', m.id) AS row_key
			FROM message_folder_state mfs
			JOIN messages m ON mfs.message_id = m.id
			WHERE mfs.folder_id = ? AND mfs.is_deleted = 0
		), grouped AS (
			SELECT thread_key, MAX(row_key) AS row_key,
			       MIN(is_read) AS thread_is_read, MAX(is_starred) AS thread_is_starred,
			       MAX(has_attachments) AS thread_has_attachments
			FROM base
			GROUP BY thread_key
		)
		INSERT OR REPLACE INTO folder_thread_state (
			folder_id, thread_key, head_message_id, account_id, last_message_at,
			thread_count, thread_is_read, thread_is_starred, thread_has_attachments, updated_at
		)
		SELECT ?, b.thread_key, b.id, b.account_id, b.date_received,
		       `+conversationCountSQL("b.account_id", "b.thread_id")+`, g.thread_is_read, g.thread_is_starred, g.thread_has_attachments, CURRENT_TIMESTAMP
		FROM grouped g
		JOIN base b ON b.thread_key = g.thread_key AND b.row_key = g.row_key`, folderID, folderID)
	return err
}

func (db *DB) ensureFolderThreadState(ctx context.Context, folderID string) error {
	if strings.TrimSpace(folderID) == "" {
		return nil
	}
	return db.flushFolderThreadState(ctx, folderID)
}

func (db *DB) ensureFolderThreadStateForUserRole(ctx context.Context, userID, role string) error {
	rolePredicate, roleArgs := unifiedFolderRolePredicate("f", role)
	args := append([]any{userID}, roleArgs...)
	accountFilter, accountArgs, err := db.unifiedFolderAccountFilter(ctx, userID, role, "a")
	if err != nil {
		return err
	}
	args = append(args, accountArgs...)
	rows, err := db.Read().QueryContext(ctx, `SELECT f.id
		FROM folders f
		JOIN accounts a ON f.account_id = a.id
		WHERE a.user_id = ? AND `+rolePredicate+accountFilter, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var folderIDs []string
	for rows.Next() {
		var folderID string
		if err := rows.Scan(&folderID); err != nil {
			return err
		}
		folderIDs = append(folderIDs, folderID)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, folderID := range folderIDs {
		if err := db.ensureFolderThreadState(ctx, folderID); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) GetAllFolderUnreadCounts(ctx context.Context, userID string) (map[string]int, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT f.id, f.unread_count FROM folders f JOIN accounts a ON f.account_id = a.id WHERE a.user_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[string]int)
	for rows.Next() {
		var id string
		var count int
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		result[id] = count
	}

	unifiedSettings := db.GetUISettings(ctx, userID)
	// Unread messages are counted through the unread index, so the cost
	// follows the unread count, not the folder size.
	unifiedRows, err := db.Read().QueryContext(ctx,
		// A shared mailbox's folders count under their role there, as the
		// unified folders show them (unifiedFolderRolePredicate).
		`SELECT f.id, `+effectiveFolderRoleSQL("f")+`, a.id, f.unread_count, f.total_count, a.provider, COALESCE(f.provider_remote_id, ''),
		        (SELECT COUNT(*) FROM message_folder_state mfs
		         WHERE mfs.folder_id = f.id AND mfs.is_deleted = 0 AND mfs.is_read = 0)
		 FROM folders f
		 JOIN accounts a ON f.account_id = a.id
		 WHERE a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0 AND COALESCE(a.email_sync_enabled, 1) = 1
		   AND COALESCE(a.hidden, 0) = 0
		   AND ((f.shared_mailbox='' AND f.role IN ('inbox', 'sent', 'drafts', 'archive', 'spam', 'junk', 'trash'))
		     OR (f.shared_role IN ('inbox', 'sent', 'drafts', 'archive', 'spam', 'junk', 'trash') AND `+sharedFolderInUnifiedSQL("f")+`))`, userID)
	if err != nil {
		return nil, err
	}
	type roleCount struct {
		folderID, role, accountID, provider, providerRemoteID string
		providerUnread, providerTotal, localUnread            int
	}
	var roleCounts []roleCount
	for unifiedRows.Next() {
		var c roleCount
		if err := unifiedRows.Scan(&c.folderID, &c.role, &c.accountID, &c.providerUnread, &c.providerTotal, &c.provider, &c.providerRemoteID, &c.localUnread); err != nil {
			unifiedRows.Close()
			return nil, err
		}
		roleCounts = append(roleCounts, c)
	}
	if err := unifiedRows.Err(); err != nil {
		unifiedRows.Close()
		return nil, err
	}
	unifiedRows.Close()
	for _, c := range roleCounts {
		folderID := unifiedFolderIDFromRole(c.role)
		if unifiedSettings[unifiedFolderAccountSettingKey(folderID, c.accountID)] == "false" {
			continue
		}
		count := c.localUnread
		if outlookCountsFromProvider(c.provider, c.providerRemoteID, c.providerTotal) {
			// Outlook folders that are not fully downloaded use the
			// provider's unread count.
			localTotal, err := db.visibleFolderMessageCount(ctx, c.folderID)
			if err != nil {
				return nil, err
			}
			if localTotal < c.providerTotal {
				count = c.providerUnread
			}
		}
		result[folderID] += count
	}

	starredRows, err := db.Read().QueryContext(ctx,
		`SELECT a.id, COUNT(DISTINCT m.id)
		 FROM message_folder_state mfs
		 JOIN messages m ON mfs.message_id = m.id
		 JOIN accounts a ON m.account_id = a.id
		 WHERE a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0 AND COALESCE(a.email_sync_enabled, 1) = 1
		 AND COALESCE(a.hidden, 0) = 0
		 AND mfs.is_starred = 1 AND mfs.is_read = 0 AND mfs.is_deleted = 0
		 AND `+unifiedStarredMailboxSQL()+`
		 GROUP BY a.id`, userID)
	if err != nil {
		return nil, err
	}
	defer starredRows.Close()
	for starredRows.Next() {
		var accountID string
		var count int
		if err := starredRows.Scan(&accountID, &count); err != nil {
			return nil, err
		}
		if unifiedSettings[unifiedFolderAccountSettingKey("starred", accountID)] == "false" {
			continue
		}
		result["starred"] += count
	}
	if err := starredRows.Err(); err != nil {
		return nil, err
	}
	starredRows.Close()

	// All counts each unread message once, however many of its folders the
	// message is in, and only while the sidebar shows it.
	if unifiedSettings["unified_folders_enabled"] != "false" && unifiedSettings["unified_folder_all_enabled"] != "false" {
		accountFilter, accountArgs, err := db.unifiedFolderAccountFilter(ctx, userID, "all", "a")
		if err != nil {
			return nil, err
		}
		rolePredicate, roleArgs := unifiedFolderRolePredicate("f", "all")
		var count int
		if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(DISTINCT mfs.message_id)
			FROM message_folder_state mfs
			JOIN folders f ON f.id = mfs.folder_id
			JOIN accounts a ON a.id = f.account_id
			WHERE a.user_id = ? AND `+rolePredicate+` AND mfs.is_deleted = 0 AND mfs.is_read = 0`+accountFilter,
			append(append([]any{userID}, roleArgs...), accountArgs...)...).Scan(&count); err != nil {
			return nil, fmt.Errorf("count unread in All: %w", err)
		}
		result["all"] = count
	}

	return result, nil
}

// CountUnreadOutsideSkippedFolders counts the user's unread messages in every
// folder but Sent, Drafts, Spam and Trash, for the tab title. A message in
// several folders, such as a Gmail label and All Mail, counts once. Local
// folders count only while they're enabled.
func (db *DB) CountUnreadOutsideSkippedFolders(ctx context.Context, userID string) (int, error) {
	var count int
	err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT mfs.message_id)
		 FROM message_folder_state mfs
		 JOIN folders f ON mfs.folder_id = f.id
		 JOIN accounts a ON f.account_id = a.id
		 WHERE a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0 AND COALESCE(a.email_sync_enabled, 1) = 1
		   AND COALESCE(a.hidden, 0) = 0
		   AND COALESCE(f.role, '') NOT IN ('sent', 'drafts', 'spam', 'junk', 'trash')
		   AND mfs.is_deleted = 0 AND mfs.is_read = 0`, userID).Scan(&count)
	return count, err
}

func (db *DB) GetFolderHighestUID(ctx context.Context, folderID string) (uint32, error) {
	var uid uint32
	err := db.Read().QueryRowContext(ctx,
		`SELECT COALESCE(MAX(remote_uid), 0) FROM message_folder_state WHERE folder_id = ?`, folderID,
	).Scan(&uid)
	return uid, err
}

// GetAccountNames returns active accounts and just the shared folders
// needed to label mail rows. The folders are flat, without the sidebar's
// hierarchy, unread counts or appearance settings.
func (db *DB) GetAccountNames(ctx context.Context, userID string) ([]models.Account, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT a.id, a.provider, a.email_address, a.display_name,
		        COALESCE(f.id, ''), COALESCE(f.shared_mailbox, ''), `+sharedMailboxNameSQL("f")+`
		 FROM accounts a
		 LEFT JOIN folders f ON f.account_id = a.id AND f.shared_mailbox != ''
		   AND f.discovery_state = 'active' AND f.selectable = 1
		   AND f.shared_role NOT IN ('root', 'namespace') AND `+sharedMailboxOnSQL("f")+`
		 WHERE a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
		 ORDER BY a.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("query account names: %w", err)
	}
	defer rows.Close()
	var accounts []models.Account
	for rows.Next() {
		var a models.Account
		var folder models.Folder
		if err := rows.Scan(&a.ID, &a.Provider, &a.Email, &a.Name, &folder.ID, &folder.SharedMailbox, &folder.SharedMailboxName); err != nil {
			return nil, fmt.Errorf("scan account name: %w", err)
		}
		if len(accounts) == 0 || accounts[len(accounts)-1].ID != a.ID {
			a.Name = i18n.AccountName(ctx, a.Provider, a.Name)
			accounts = append(accounts, a)
		}
		if folder.ID != "" {
			account := &accounts[len(accounts)-1]
			account.Folders = append(account.Folders, folder)
		}
	}
	return accounts, rows.Err()
}

// DAVAccountColumns select, for an account with no mail, the service it is
// for, its username and the CalDAV or CardDAV server it uses, which name it in
// place of an address.
const DAVAccountColumns = `CASE WHEN a.provider != 'dav' THEN ''
		            WHEN EXISTS (SELECT 1 FROM account_caldav_configs c WHERE c.account_id = a.id AND c.user_id = a.user_id) THEN 'calendar'
		            WHEN acc.account_id IS NOT NULL THEN 'contacts' ELSE '' END,
		        CASE WHEN a.provider = 'dav' THEN COALESCE(a.username, '') ELSE '' END,
		        CASE WHEN a.provider = 'dav' THEN COALESCE(
		            (SELECT NULLIF(c.base_url, '') FROM account_caldav_configs c WHERE c.account_id = a.id AND c.user_id = a.user_id),
		            NULLIF(acc.base_url, ''), '') ELSE '' END`

func (db *DB) GetAccounts(ctx context.Context, userID string) ([]models.Account, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT a.id, a.provider, a.email_address, a.display_name, a.sender_name, a.default_identity_id, a.color, a.initials, COALESCE(a.is_deleting, 0), COALESCE(a.email_sync_enabled, 1),
		        COALESCE(a.email_sync_error, ''), COALESCE(a.email_sync_error_at, ''), COALESCE(a.hidden, 0), COALESCE(a.sync_paused, 0),
		        CASE WHEN a.provider IN ('gmail', 'outlook') THEN COALESCE(acc.enabled, 1) ELSE COALESCE(acc.enabled, 0) END AS contact_sync_enabled,
		        CASE WHEN a.provider IN ('gmail', 'outlook') THEN a.provider ELSE COALESCE(acc.provider, '') END AS contact_sync_provider,
		        CASE WHEN EXISTS (
		            SELECT 1 FROM calendar_sources cs
		            WHERE cs.account_id = a.id AND cs.user_id = a.user_id
		              AND cs.is_deleted = 0 AND cs.is_selected = 1
		        ) THEN 1 ELSE 0 END AS calendar_sync_enabled,
		        COALESCE(a.imap_host, ''), COALESCE(a.auth_method, ''), COALESCE(a.smtp_host, ''),
		        `+DAVAccountColumns+`
		 FROM accounts a
		 LEFT JOIN account_contact_sync_configs acc ON acc.account_id = a.id AND acc.user_id = a.user_id
		 WHERE a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
		 ORDER BY a.sort_order, a.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("query accounts: %w", err)
	}
	defer rows.Close()

	var accounts []models.Account
	for rows.Next() {
		var a models.Account
		var isDeleting, emailSyncEnabled, contactSyncEnabled, calendarSyncEnabled int
		var imapHost, authMethod, smtpHost string
		if err := rows.Scan(&a.ID, &a.Provider, &a.Email, &a.Name, &a.SenderName, &a.DefaultIdentityID, &a.Color, &a.Initials, &isDeleting, &emailSyncEnabled, &a.EmailSyncError, &a.EmailSyncErrorAt, &a.Hidden, &a.SyncPaused, &contactSyncEnabled, &a.ContactSyncProvider, &calendarSyncEnabled, &imapHost, &authMethod, &smtpHost, &a.DAVService, &a.DAVLogin, &a.DAVServer); err != nil {
			return nil, fmt.Errorf("scan account: %w", err)
		}
		a.Name = i18n.AccountName(ctx, a.Provider, a.Name)
		if providers.IsICloudAccount(a.Provider, authMethod, imapHost) {
			a.MailService = providers.MailServiceICloud
		}
		a.IsDeleting = isDeleting == 1
		a.EmailSyncEnabled = emailSyncEnabled == 1
		a.ContactSyncEnabled = contactSyncEnabled == 1
		a.CalendarSyncEnabled = calendarSyncEnabled == 1
		// Catch-all domains are added once the rows are read.
		a.FromRule = providers.AccountFromRule(a.Provider, smtpHost, nil)
		accounts = append(accounts, a)
	}

	for i := range accounts {
		folders, err := db.getFolders(ctx, accounts[i].ID)
		if err != nil {
			return nil, fmt.Errorf("get folders for %s: %w", accounts[i].ID, err)
		}
		accounts[i].Folders = folders
		if accounts[i].MissingFolderRoles, err = db.MissingFolderRoles(ctx, accounts[i].ID, accounts[i].Provider); err != nil {
			return nil, fmt.Errorf("get folder roles for %s: %w", accounts[i].ID, err)
		}
		if accounts[i].Provider == providers.ProviderJMAP {
			domains, err := catchAllIdentityDomains(ctx, db.Read(), accounts[i].ID)
			if err != nil {
				return nil, fmt.Errorf("get catch-all domains for %s: %w", accounts[i].ID, err)
			}
			accounts[i].FromRule = providers.AccountFromRule(accounts[i].Provider, "", domains)
		}
	}
	if err := db.attachAccountLabels(ctx, userID, accounts); err != nil {
		return nil, err
	}
	db.attachContactAddressBooks(ctx, userID, accounts)
	if err := db.attachCalendarSources(ctx, userID, accounts); err != nil {
		return nil, err
	}
	db.attachImportedAccountsPending(ctx, userID, accounts)
	if err := db.attachAccountIdentities(ctx, userID, accounts); err != nil {
		return nil, err
	}

	return accounts, nil
}

func (db *DB) GetAccountsIncludingDeleting(ctx context.Context, userID string) ([]models.Account, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT a.id, a.provider, a.email_address, a.display_name, a.sender_name, a.default_identity_id, a.color, a.initials, COALESCE(a.is_deleting, 0), COALESCE(a.email_sync_enabled, 1),
		        COALESCE(a.email_sync_error, ''), COALESCE(a.email_sync_error_at, ''), COALESCE(a.hidden, 0), COALESCE(a.sync_paused, 0),
		        CASE WHEN a.provider IN ('gmail', 'outlook') THEN COALESCE(acc.enabled, 1) ELSE COALESCE(acc.enabled, 0) END AS contact_sync_enabled,
		        CASE WHEN a.provider IN ('gmail', 'outlook') THEN a.provider ELSE COALESCE(acc.provider, '') END AS contact_sync_provider,
		        CASE WHEN EXISTS (
		            SELECT 1 FROM calendar_sources cs
		            WHERE cs.account_id = a.id AND cs.user_id = a.user_id
		              AND cs.is_deleted = 0 AND cs.is_selected = 1
		        ) THEN 1 ELSE 0 END AS calendar_sync_enabled,
		        COALESCE(a.imap_host, ''), COALESCE(a.auth_method, ''),
		        `+DAVAccountColumns+`
		 FROM accounts a
		 LEFT JOIN account_contact_sync_configs acc ON acc.account_id = a.id AND acc.user_id = a.user_id
		 WHERE a.user_id = ?
		 ORDER BY a.sort_order, a.id`, userID)
	if err != nil {
		return nil, fmt.Errorf("query accounts: %w", err)
	}
	defer rows.Close()

	var accounts []models.Account
	for rows.Next() {
		var a models.Account
		var isDeleting, emailSyncEnabled, contactSyncEnabled, calendarSyncEnabled int
		var imapHost, authMethod string
		if err := rows.Scan(&a.ID, &a.Provider, &a.Email, &a.Name, &a.SenderName, &a.DefaultIdentityID, &a.Color, &a.Initials, &isDeleting, &emailSyncEnabled, &a.EmailSyncError, &a.EmailSyncErrorAt, &a.Hidden, &a.SyncPaused, &contactSyncEnabled, &a.ContactSyncProvider, &calendarSyncEnabled, &imapHost, &authMethod, &a.DAVService, &a.DAVLogin, &a.DAVServer); err != nil {
			return nil, fmt.Errorf("scan account: %w", err)
		}
		a.Name = i18n.AccountName(ctx, a.Provider, a.Name)
		if providers.IsICloudAccount(a.Provider, authMethod, imapHost) {
			a.MailService = providers.MailServiceICloud
		}
		a.IsDeleting = isDeleting == 1
		a.EmailSyncEnabled = emailSyncEnabled == 1
		a.ContactSyncEnabled = contactSyncEnabled == 1
		a.CalendarSyncEnabled = calendarSyncEnabled == 1
		accounts = append(accounts, a)
	}

	for i := range accounts {
		if accounts[i].IsDeleting {
			continue
		}
		folders, err := db.getFolders(ctx, accounts[i].ID)
		if err != nil {
			return nil, fmt.Errorf("get folders for %s: %w", accounts[i].ID, err)
		}
		accounts[i].Folders = folders
		if accounts[i].MissingFolderRoles, err = db.MissingFolderRoles(ctx, accounts[i].ID, accounts[i].Provider); err != nil {
			return nil, fmt.Errorf("get folder roles for %s: %w", accounts[i].ID, err)
		}
	}
	if err := db.attachAccountLabels(ctx, userID, accounts); err != nil {
		return nil, err
	}
	db.attachContactAddressBooks(ctx, userID, accounts)
	if err := db.attachCalendarSources(ctx, userID, accounts); err != nil {
		return nil, err
	}
	db.attachImportedAccountsPending(ctx, userID, accounts)

	return accounts, nil
}

func (db *DB) attachAccountLabels(ctx context.Context, userID string, accounts []models.Account) error {
	if len(accounts) == 0 {
		return nil
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT l.id, l.account_id, l.name, l.color, l.provider_id, l.provider_type, COALESCE(tag_color.value, ''), COALESCE(tag_style.value, ''), CAST(tag_order.value AS INTEGER),
		 COALESCE(tag_visible.value, '') = 'false'
		FROM labels l
		JOIN accounts a ON a.id = l.account_id
		LEFT JOIN app_settings tag_color ON tag_color.user_id=a.user_id AND tag_color.key='tag_color:' || l.id
		LEFT JOIN app_settings tag_style ON tag_style.user_id=a.user_id AND tag_style.key='tag_style:' || l.id
		LEFT JOIN app_settings tag_order ON tag_order.user_id=a.user_id AND tag_order.key='tag_order:' || l.id
		LEFT JOIN app_settings tag_visible ON tag_visible.user_id=a.user_id AND tag_visible.key='tag_visible:' || l.id
		WHERE a.user_id = ?
		  AND `+tagVisibilitySQL+`
		ORDER BY l.account_id, l.name COLLATE NOCASE`, userID)
	if err != nil {
		return fmt.Errorf("query account labels: %w", err)
	}
	defer rows.Close()

	labelsByAccount := make(map[string][]models.Label)
	seen := make(map[string]bool)
	places := map[string]sql.NullInt64{}
	for rows.Next() {
		var label models.Label
		var place sql.NullInt64
		if err := rows.Scan(&label.ID, &label.AccountID, &label.Name, &label.Color, &label.ProviderID, &label.ProviderType, &label.AppearanceColor, &label.IconStyle, &place, &label.Hidden); err != nil {
			return fmt.Errorf("scan account label: %w", err)
		}
		places[label.ID] = place
		key := label.AccountID + "\x00" + strings.ToLower(strings.TrimSpace(label.Name))
		if seen[key] {
			continue
		}
		seen[key] = true
		labelsByAccount[label.AccountID] = append(labelsByAccount[label.AccountID], label)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate account labels: %w", err)
	}
	for i := range accounts {
		labels := labelsByAccount[accounts[i].ID]
		sortByUserOrder(labels, func(l models.Label) sql.NullInt64 { return places[l.ID] })
		accounts[i].Labels = labels
	}
	return nil
}

func (db *DB) attachContactAddressBooks(ctx context.Context, userID string, accounts []models.Account) {
	books, err := db.ListContactAddressBooks(ctx, userID)
	if err != nil || len(books) == 0 {
		return
	}
	byAccount := make(map[string][]models.ContactAddressBook)
	for _, book := range books {
		byAccount[book.AccountID] = append(byAccount[book.AccountID], book)
	}
	for i := range accounts {
		accounts[i].ContactAddressBooks = byAccount[accounts[i].ID]
	}
}

func (db *DB) attachCalendarSources(ctx context.Context, userID string, accounts []models.Account) error {
	if len(accounts) == 0 {
		return nil
	}
	sources, err := db.ListSelectedCalendarSources(ctx, userID)
	if err != nil {
		return fmt.Errorf("query account calendars: %w", err)
	}
	byAccount := make(map[string][]models.AccountCalendarSource)
	for _, source := range sources {
		view := models.AccountCalendarSource{
			ID: source.ID, Name: source.Name, Color: source.ShownColor(), ColorInGoferOnly: source.ChosenColor != "", IsHidden: source.IsHidden,
			Provider: source.Provider, Undeletable: source.UndeletableReason(),
			AccessRole: source.AccessRole, CreatedInGofer: source.CreatedInGofer,
			SyncState: source.SyncState, SyncAttempt: source.SyncAttempt, SyncError: source.SyncError,
			LastSyncedAt: calendarTimestamp(source.LastSuccessAt), NextAttemptAt: calendarTimestamp(source.NextAttemptAt),
		}
		if source.Provider == CalendarSourceProviderICS {
			view.SubscriptionURL, view.RefreshMinutes = source.RemoteID, source.RefreshMinutes
		}
		byAccount[source.AccountID] = append(byAccount[source.AccountID], view)
	}
	others, err := db.ListUnselectedCalendarSources(ctx, userID)
	if err != nil {
		return fmt.Errorf("query account calendars: %w", err)
	}
	otherByAccount := make(map[string][]models.AccountCalendarSource)
	for _, source := range others {
		otherByAccount[source.AccountID] = append(otherByAccount[source.AccountID], models.AccountCalendarSource{ID: source.ID, Name: source.Name, Color: source.ShownColor()})
	}
	for i := range accounts {
		accounts[i].CalendarSources = byAccount[accounts[i].ID]
		accounts[i].OtherCalendarSources = otherByAccount[accounts[i].ID]
	}
	return nil
}

func calendarTimestamp(at *time.Time) string {
	if at == nil {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func (db *DB) getFolders(ctx context.Context, accountID string) ([]models.Folder, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT f.id, f.name, f.icon, f.role, f.unread_count, f.parent_id, COALESCE(appearance.value, ''), COALESCE(icon_appearance.value, ''), COALESCE(style_appearance.value, ''), CAST(folder_order.value AS INTEGER),
		 f.role = 'custom' AND COALESCE(visibility.value, '') = 'false', f.shared_mailbox, f.shared_role, `+sharedMailboxNameSQL("f")+`,
		 COALESCE(mailbox_status.last_error, '') != ''
		 FROM folders f
		 JOIN accounts a ON a.id = f.account_id
		 `+outlookMailboxStatusSQL("f.account_id", "f.shared_mailbox")+`
		 LEFT JOIN app_settings appearance ON appearance.user_id = a.user_id AND appearance.key = 'folder_color:' || f.id
		 LEFT JOIN app_settings icon_appearance ON icon_appearance.user_id = a.user_id AND icon_appearance.key = 'folder_icon:' || f.id
		 LEFT JOIN app_settings style_appearance ON style_appearance.user_id = a.user_id AND style_appearance.key = 'folder_icon_style:' || f.id
		 LEFT JOIN app_settings folder_order ON folder_order.user_id = a.user_id AND folder_order.key = 'folder_order:' || f.id
		 LEFT JOIN app_settings visibility ON visibility.user_id = a.user_id AND visibility.key = 'folder_visible:' || f.id
		 WHERE f.account_id = ?
		   AND COALESCE(f.discovery_state, 'active') = 'active'
		   AND COALESCE(f.selectable, 1) = 1
		   AND f.shared_role NOT IN ('root', 'namespace')
		   AND `+sharedMailboxOnSQL("f")+`
		   AND (
		     a.provider != 'gmail'
		     OR COALESCE(f.provider_remote_id, '') = ''
		     OR f.provider_remote_id IN ('INBOX', 'SENT', 'DRAFT', 'TRASH', 'SPAM', 'ARCHIVE')
		   )
		 ORDER BY f.sort_order`, accountID)
	if err != nil {
		return nil, fmt.Errorf("query folders: %w", err)
	}
	defer rows.Close()

	var flat []folderRow
	for rows.Next() {
		var fr folderRow
		var role string
		if err := rows.Scan(&fr.folder.ID, &fr.folder.Name, &fr.folder.Icon, &role, &fr.folder.Unread, &fr.parentID, &fr.folder.Color, &fr.folder.IconOverride, &fr.folder.IconStyle, &fr.place, &fr.folder.Hidden, &fr.folder.SharedMailbox, &fr.folder.SharedRole, &fr.folder.SharedMailboxName, &fr.folder.SharedMailboxStale); err != nil {
			return nil, fmt.Errorf("scan folder: %w", err)
		}
		fr.folder.Role = role
		fr.folder.IsSystem = role != "custom"
		fr.folder.Name = i18n.FolderName(ctx, role, fr.folder.Name)
		if fr.folder.SharedMailbox != "" {
			// A shared mailbox's special folders show by their role there,
			// "Sent" for its "Sent Items"; the server's name is kept as is.
			fr.folder.Name = i18n.SharedFolderName(ctx, fr.folder.SharedRole, fr.folder.Name)
		}
		flat = append(flat, fr)
	}

	return buildFolderTree(flat), nil
}

func buildFolderTree(flat []folderRow) []models.Folder {
	childrenMap := make(map[string][]models.Folder)
	folderIDs := make(map[string]bool, len(flat))
	var roots []models.Folder

	// Folders the user put in order come first among the ones next to them,
	// in that order; the rest keep the server's order after them.
	flat = slices.Clone(flat)
	sortByUserOrder(flat, func(fr folderRow) sql.NullInt64 { return fr.place })
	for _, fr := range flat {
		folderIDs[fr.folder.ID] = true
	}

	for _, fr := range flat {
		if fr.parentID.Valid && fr.parentID.String != "" && folderIDs[fr.parentID.String] {
			childrenMap[fr.parentID.String] = append(childrenMap[fr.parentID.String], fr.folder)
		} else {
			roots = append(roots, fr.folder)
		}
	}

	// Children are attached at every depth, each folder once, so a parent
	// loop in the stored folders can't recurse forever.
	attached := make(map[string]bool, len(flat))
	var attach func(folders []models.Folder) []models.Folder
	attach = func(folders []models.Folder) []models.Folder {
		for i := range folders {
			if attached[folders[i].ID] {
				continue
			}
			attached[folders[i].ID] = true
			folders[i].Children = attach(childrenMap[folders[i].ID])
		}
		return folders
	}
	return attach(roots)
}

func (db *DB) GetFolderEmailCount(ctx context.Context, folderID string) (int, error) {
	return db.GetFolderEmailCountFiltered(ctx, folderID, models.EmailFilters{})
}

func (db *DB) GetFolderEmailCountForUser(ctx context.Context, userID, folderID string) (int, error) {
	return db.GetFolderEmailCountFilteredForUser(ctx, userID, folderID, models.EmailFilters{})
}

func (db *DB) GetFolderEmailCountFilteredForUser(ctx context.Context, userID, folderID string, filters models.EmailFilters) (int, error) {
	if !isUnifiedFolderID(folderID) && filters.Participant == "" {
		return db.GetFolderEmailCountFiltered(ctx, folderID, filters)
	}
	if scope, ok, err := db.summaryListScope(ctx, userID, folderID, filters); err != nil || ok {
		if err != nil {
			return 0, err
		}
		return db.countSummaryList(ctx, scope)
	}
	if emailFiltersEmpty(filters) {
		return db.GetFolderEmailCountUnfilteredForUser(ctx, userID, folderID, filters)
	}
	return db.countFilteredRows(ctx, userID, folderID, filters)
}

func (db *DB) GetFolderEmailCountFiltered(ctx context.Context, folderID string, filters models.EmailFilters) (int, error) {
	if scope, ok, err := db.summaryListScope(ctx, "", folderID, filters); err != nil || ok {
		if err != nil {
			return 0, err
		}
		return db.countSummaryList(ctx, scope)
	}
	if emailFiltersEmpty(filters) {
		return db.GetFolderEmailCountUnfiltered(ctx, folderID, filters)
	}
	return db.countFilteredRows(ctx, "", folderID, filters)
}

// countFilteredRows counts the rows of a filtered or sorted list with the
// query that lists them.
func (db *DB) countFilteredRows(ctx context.Context, userID, folderID string, filters models.EmailFilters) (int, error) {
	visible, args, filterSQL, err := db.filteredListSQL(ctx, userID, folderID, filters)
	if err != nil {
		return 0, err
	}
	var count int
	err = db.Read().QueryRowContext(ctx, visible+`SELECT COUNT(*) FROM visible WHERE rn = 1`+filterSQL.outerClause, args...).Scan(&count)
	return count, err
}

// GetFolderEmailCountUnfilteredForUser counts the conversations in a
// unified list that has no summary, such as Starred or Scheduled.
func (db *DB) GetFolderEmailCountUnfilteredForUser(ctx context.Context, userID, folderID string, filters models.EmailFilters) (int, error) {
	fromWhere, args, err := db.unifiedMailListFromWhere(ctx, userID, folderID)
	if err != nil {
		return 0, err
	}
	return db.countVisibleThreads(ctx, fromWhere, args, filters)
}

// GetFolderEmailCountUnfiltered counts the conversations in an account
// list that has no summary, such as its Starred list.
func (db *DB) GetFolderEmailCountUnfiltered(ctx context.Context, folderID string, filters models.EmailFilters) (int, error) {
	fromWhere, args := accountMailListFromWhere(folderID)
	return db.countVisibleThreads(ctx, fromWhere, args, filters)
}

func (db *DB) countVisibleThreads(ctx context.Context, fromWhere string, args []any, filters models.EmailFilters) (int, error) {
	query := `SELECT COUNT(*) FROM (
		SELECT ` + listRowKeySQL(filters) + ` AS thread_key
		` + fromWhere + `
		GROUP BY thread_key
	)`
	var count int
	err := db.Read().QueryRowContext(ctx, query, args...).Scan(&count)
	return count, err
}

func (db *DB) GetEmailsRange(ctx context.Context, folderID string, start, limit int) (*models.EmailPage, error) {
	return db.GetEmailsRangeFiltered(ctx, folderID, start, limit, models.EmailFilters{})
}

func (db *DB) GetEmailsRangeForUser(ctx context.Context, userID, folderID string, start, limit int) (*models.EmailPage, error) {
	return db.GetEmailsRangeFilteredForUser(ctx, userID, folderID, start, limit, models.EmailFilters{})
}

func (db *DB) GetEmailsRangeFilteredForUser(ctx context.Context, userID, folderID string, start, limit int, filters models.EmailFilters) (*models.EmailPage, error) {
	return db.GetEmailsRangeFilteredForUserWithTotal(ctx, userID, folderID, start, limit, filters, -1)
}

func (db *DB) GetEmailsRangeFilteredForUserWithTotal(ctx context.Context, userID, folderID string, start, limit int, filters models.EmailFilters, knownTotal int) (*models.EmailPage, error) {
	if !isUnifiedFolderID(folderID) && filters.Participant == "" {
		return db.GetEmailsRangeFilteredWithTotal(ctx, folderID, start, limit, filters, knownTotal)
	}
	if scope, ok, err := db.summaryListScope(ctx, userID, folderID, filters); err != nil || ok {
		if err != nil {
			return nil, err
		}
		return db.summaryEmailPage(ctx, scope, filters, start, limit, knownTotal)
	}

	totalCount := knownTotal
	var err error
	if totalCount < 0 {
		if emailFiltersEmpty(filters) {
			totalCount, err = db.GetFolderEmailCountUnfilteredForUser(ctx, userID, folderID, filters)
		} else {
			totalCount, err = db.GetFolderEmailCountFilteredForUser(ctx, userID, folderID, filters)
		}
		if err != nil {
			return nil, err
		}
	}
	displayTotalCount := totalCount
	if start >= totalCount {
		return &models.EmailPage{TotalCount: totalCount, DisplayTotalCount: displayTotalCount, WindowStart: start, WindowEnd: start}, nil
	}

	var emails []models.Email
	if emailFiltersEmpty(filters) && emailUsesDefaultSort(filters) {
		emails, err = db.listEmailsUnfilteredForUser(ctx, userID, folderID, start, limit, filters)
	} else {
		emails, err = db.listEmailsFilteredForUser(ctx, userID, folderID, start, limit, filters)
	}
	if err != nil {
		return nil, err
	}
	end := start + len(emails)
	hasMore := len(emails) > 0 && end < totalCount
	nextCursor := ""
	if len(emails) > 0 && hasMore {
		nextCursor = emails[len(emails)-1].ID
	}

	return &models.EmailPage{
		Emails:            emails,
		TotalCount:        totalCount,
		DisplayTotalCount: displayTotalCount,
		WindowStart:       start,
		WindowEnd:         end - 1,
		NextCursor:        nextCursor,
		HasMore:           hasMore,
	}, nil
}

func (db *DB) GetEmailsRangeFiltered(ctx context.Context, folderID string, start, limit int, filters models.EmailFilters) (*models.EmailPage, error) {
	return db.GetEmailsRangeFilteredWithTotal(ctx, folderID, start, limit, filters, -1)
}

func (db *DB) GetEmailsRangeFilteredWithTotal(ctx context.Context, folderID string, start, limit int, filters models.EmailFilters, knownTotal int) (*models.EmailPage, error) {
	if scope, ok, err := db.summaryListScope(ctx, "", folderID, filters); err != nil || ok {
		if err != nil {
			return nil, err
		}
		return db.summaryEmailPage(ctx, scope, filters, start, limit, knownTotal)
	}
	totalCount := knownTotal
	var err error
	if totalCount < 0 {
		if emailFiltersEmpty(filters) {
			totalCount, err = db.GetFolderEmailCountUnfiltered(ctx, folderID, filters)
		} else {
			totalCount, err = db.GetFolderEmailCountFiltered(ctx, folderID, filters)
		}
		if err != nil {
			return nil, err
		}
	}
	displayTotalCount := totalCount

	if start >= totalCount {
		return &models.EmailPage{TotalCount: totalCount, DisplayTotalCount: displayTotalCount, WindowStart: start, WindowEnd: start}, nil
	}

	var emails []models.Email
	if emailFiltersEmpty(filters) && emailUsesDefaultSort(filters) {
		emails, err = db.listEmailsUnfiltered(ctx, folderID, start, limit, filters)
	} else {
		emails, err = db.listEmailsFiltered(ctx, folderID, start, limit, filters)
	}
	if err != nil {
		return nil, err
	}

	end := start + len(emails)
	hasMore := len(emails) > 0 && end < totalCount
	nextCursor := ""
	if len(emails) > 0 && hasMore {
		nextCursor = emails[len(emails)-1].ID
	}

	return &models.EmailPage{
		Emails:            emails,
		TotalCount:        totalCount,
		DisplayTotalCount: displayTotalCount,
		WindowStart:       start,
		WindowEnd:         end - 1,
		NextCursor:        nextCursor,
		HasMore:           hasMore,
	}, nil
}

type emailFilterParts struct {
	withClause  string
	joinClause  string
	cteClause   string
	outerClause string
	withArgs    []any
	args        []any
}

func emailFiltersEmpty(filters models.EmailFilters) bool {
	return !filters.Unread && !filters.Starred && !filters.FlagColor.Valid() && !filters.Attachments && !filters.Read && !filters.NoAttach && !filters.HasTags && !filters.NoTags && !filters.ThreadsOnly && !filters.NoThreads && filters.Participant == "" && filters.From == "" && filters.To == "" && filters.RecipientType == "" && filters.RecipientDomain == "" && filters.Subject == "" && filters.Body == "" && filters.FromDomain == "" && filters.Attachment == "" && filters.AttachmentType == "" && filters.AttachmentExt == "" && filters.MinSizeBytes == 0 && filters.MaxSizeBytes == 0 && filters.Tag == "" && filters.AccountID == "" && filters.Query == "" && filters.After == "" && filters.Before == ""
}

func participantMailScopeWhere() string {
	return `JOIN folders f ON mfs.folder_id = f.id
		 JOIN accounts a ON m.account_id = a.id
		 WHERE a.user_id = ?
		   AND mfs.is_deleted = 0
		   AND mfs.folder_id = (
		     SELECT ranked_mfs.folder_id
		     FROM message_folder_state ranked_mfs
		     JOIN folders ranked_folder ON ranked_folder.id = ranked_mfs.folder_id
		     WHERE ranked_mfs.message_id = m.id AND ranked_mfs.is_deleted = 0
		     ORDER BY CASE ranked_folder.role
		       WHEN 'inbox' THEN 0
		       WHEN 'sent' THEN 1
		       WHEN 'archive' THEN 2
		       WHEN 'custom' THEN 3
		       WHEN 'drafts' THEN 4
		       WHEN 'spam' THEN 5
		       WHEN 'junk' THEN 5
		       WHEN 'trash' THEN 6
		       ELSE 7
		     END, ranked_folder.sort_order, ranked_folder.name, ranked_folder.id
		     LIMIT 1
		   )`
}

func emailUsesDefaultSort(filters models.EmailFilters) bool {
	return (filters.SortBy == "" || filters.SortBy == "date") && (filters.SortOrder == "" || filters.SortOrder == "desc")
}

func emailOrderSQL(filters models.EmailFilters) string {
	direction := "DESC"
	if filters.SortOrder == "asc" {
		direction = "ASC"
	}
	switch filters.SortBy {
	case "sender":
		return "LOWER(COALESCE(NULLIF(from_name, ''), from_email, '')) " + direction + ", date_received DESC, id DESC"
	case "subject":
		return "LOWER(COALESCE(subject, '')) " + direction + ", date_received DESC, id DESC"
	case "size":
		// A conversation's size is all of its messages together.
		return "thread_size_bytes " + direction + ", date_received DESC, id DESC"
	case "unread", "starred", "attachments":
		return emailFlagOrderSQL(filters, "thread_is_read", "thread_is_starred", "thread_has_attachments") + ", date_received DESC, id DESC"
	default:
		return "date_received " + direction + ", id " + direction
	}
}

// emailFlagOrderSQL orders by a yes/no state. Descending (the default) puts
// the messages that have it first: unread, starred or with attachments.
func emailFlagOrderSQL(filters models.EmailFilters, readColumn, starredColumn, attachmentsColumn string) string {
	column, wantedFirst := attachmentsColumn, "DESC"
	switch filters.SortBy {
	case "unread":
		// Unread is is_read = 0, so it comes first in ascending order.
		column, wantedFirst = readColumn, "ASC"
	case "starred":
		column = starredColumn
	}
	if filters.SortOrder == "asc" {
		if wantedFirst == "ASC" {
			wantedFirst = "DESC"
		} else {
			wantedFirst = "ASC"
		}
	}
	return "COALESCE(" + column + ", 0) " + wantedFirst
}

// searchMatchQuery is the full-text query for the search and body filters,
// or "" when they have no words to look for.
func searchMatchQuery(filters models.EmailFilters) string {
	var parts []string
	if query := ftsQuery(filters.Query); query != "" {
		parts = append(parts, query)
	}
	if query := ftsQuery(filters.Body); query != "" {
		parts = append(parts, "body:("+query+")")
	}
	// FTS5 needs an explicit AND before a column filter.
	return strings.Join(parts, " AND ")
}

func ftsQuery(input string) string {
	fields := strings.FieldsFunc(strings.ToLower(input), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	terms := make([]string, 0, len(fields))
	for _, field := range fields {
		if field == "" {
			continue
		}
		terms = append(terms, field+"*")
	}
	return strings.Join(terms, " ")
}

// attachmentTypeMatchSQL matches messages with an attachment of the type,
// leaving out inline images, which show in the body rather than as files.
func attachmentTypeMatchSQL(filterType, customExtension string) (string, []any) {
	clause, args := attachmentTypeFilterSQL(filterType, customExtension)
	if clause == "" {
		return "", nil
	}
	return "EXISTS (SELECT 1 FROM attachments att WHERE att.message_id = m.id AND COALESCE(att.inline, 0) = 0 AND (" + clause + "))", args
}

// attachmentExtensionSQL matches attachments by file name extension.
func attachmentExtensionSQL(extensions ...string) string {
	parts := make([]string, len(extensions))
	for i, extension := range extensions {
		parts[i] = "lower(att.filename) LIKE '%." + extension + "'"
	}
	return strings.Join(parts, " OR ")
}

func attachmentTypeFilterSQL(filterType, customExtension string) (string, []any) {
	switch filterType {
	case "pdf":
		return "lower(att.content_type) = 'application/pdf' OR " + attachmentExtensionSQL("pdf"), nil
	// Some mail programs send these as application/octet-stream, so their
	// file names count too.
	case "image":
		return "lower(att.content_type) LIKE ? OR " + attachmentExtensionSQL("jpg", "jpeg", "png", "gif", "webp", "heic", "heif", "avif", "bmp", "tif", "tiff", "svg"), []any{"image/%"}
	case "audio":
		return "lower(att.content_type) LIKE ? OR " + attachmentExtensionSQL("mp3", "m4a", "wav", "ogg", "oga", "opus", "flac", "aac", "wma"), []any{"audio/%"}
	case "video":
		return "lower(att.content_type) LIKE ? OR " + attachmentExtensionSQL("mp4", "m4v", "mov", "avi", "mkv", "webm", "wmv", "mpg", "mpeg", "3gp"), []any{"video/%"}
	case "document":
		return attachmentExtensionSQL("doc", "docx", "odt", "rtf", "txt"), nil
	case "spreadsheet":
		return attachmentExtensionSQL("xls", "xlsx", "ods", "csv"), nil
	case "presentation":
		return attachmentExtensionSQL("ppt", "pptx", "odp"), nil
	case "archive":
		return attachmentExtensionSQL("zip", "rar", "7z", "tar", "gz"), nil
	case "custom":
		customExtension = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(customExtension)), ".")
		if customExtension != "" {
			return "lower(att.filename) LIKE ?", []any{"%." + customExtension}
		}
	}
	return "", nil
}

func emailFilterSQL(filters models.EmailFilters) emailFilterParts {
	var cteParts []string
	var outerParts []string
	var withArgs []any
	var args []any
	if filters.Unread {
		outerParts = append(outerParts, "(thread_is_read = 0"+keptReadSQL(filters, "account_id", "COALESCE(NULLIF(thread_id, ''), printf('msg:%d', id))", "id")+")")
	} else if filters.Read {
		outerParts = append(outerParts, "thread_is_read = 1")
	}
	if filters.Starred {
		outerParts = append(outerParts, "thread_is_starred = 1")
	}
	if filters.FlagColor.Valid() {
		cteParts = append(cteParts, flagColorSQL("mfs", "a.provider")+" = ?")
		args = append(args, filters.FlagColor)
	}
	if filters.Attachments {
		outerParts = append(outerParts, "thread_has_attachments = 1")
	} else if filters.NoAttach {
		outerParts = append(outerParts, "thread_has_attachments = 0")
	}
	if filters.ThreadsOnly {
		outerParts = append(outerParts, "thread_count > 1")
	} else if filters.NoThreads {
		outerParts = append(outerParts, "thread_count = 1")
	}
	if filters.HasTags {
		cteParts = append(cteParts, "(EXISTS (SELECT 1 FROM message_labels ml WHERE ml.message_id = m.id) OR "+flagColorSQL("mfs", "a.provider")+" != 0)")
	} else if filters.NoTags {
		cteParts = append(cteParts, "NOT EXISTS (SELECT 1 FROM message_labels ml WHERE ml.message_id = m.id) AND "+flagColorSQL("mfs", "a.provider")+" = 0")
	}
	if filters.AccountID != "" {
		cteParts = append(cteParts, "m.account_id = ?")
		args = append(args, filters.AccountID)
	}
	if filters.Tag != "" && filters.TagAccountID != "" {
		cteParts = append(cteParts, "m.account_id = ?")
		args = append(args, filters.TagAccountID)
	}
	if filters.Participant != "" {
		participant := strings.ToLower(strings.TrimSpace(filters.Participant))
		cteParts = append(cteParts, `(lower(trim(m.from_email)) = ? OR EXISTS (
			SELECT 1 FROM message_recipients participant_recipient
			WHERE participant_recipient.message_id = m.id AND lower(trim(participant_recipient.email)) = ?
		))`)
		args = append(args, participant, participant)
	}
	if filters.From != "" {
		cteParts = append(cteParts, "(m.from_name LIKE ? OR m.from_email LIKE ?)")
		like := "%" + filters.From + "%"
		args = append(args, like, like)
	}
	if filters.FromDomain != "" {
		domain := strings.TrimPrefix(strings.ToLower(filters.FromDomain), "@")
		cteParts = append(cteParts, "lower(m.from_email) LIKE ?")
		args = append(args, "%@"+domain)
	}
	if filters.To != "" {
		recipientKind := "mr.kind IN ('to', 'cc', 'bcc')"
		if filters.RecipientType != "" {
			recipientKind = "mr.kind = ?"
			args = append(args, filters.RecipientType)
		}
		cteParts = append(cteParts, "EXISTS (SELECT 1 FROM message_recipients mr WHERE mr.message_id = m.id AND "+recipientKind+" AND (mr.name LIKE ? OR mr.email LIKE ?))")
		like := "%" + filters.To + "%"
		args = append(args, like, like)
	}
	if filters.RecipientDomain != "" {
		domain := strings.TrimPrefix(strings.ToLower(filters.RecipientDomain), "@")
		recipientKind := "mr.kind IN ('to', 'cc', 'bcc')"
		if filters.RecipientType != "" {
			recipientKind = "mr.kind = ?"
			args = append(args, filters.RecipientType)
		}
		cteParts = append(cteParts, "EXISTS (SELECT 1 FROM message_recipients mr WHERE mr.message_id = m.id AND "+recipientKind+" AND lower(mr.email) LIKE ?)")
		args = append(args, "%@"+domain)
	} else if filters.RecipientType != "" && filters.To == "" {
		cteParts = append(cteParts, "EXISTS (SELECT 1 FROM message_recipients mr WHERE mr.message_id = m.id AND mr.kind = ?)")
		args = append(args, filters.RecipientType)
	}
	if filters.Subject != "" {
		cteParts = append(cteParts, "m.subject LIKE ?")
		args = append(args, "%"+filters.Subject+"%")
	}
	if filters.Attachment != "" {
		// An inline image is part of the body, not an attachment.
		cteParts = append(cteParts, "EXISTS (SELECT 1 FROM attachments att WHERE att.message_id = m.id AND COALESCE(att.inline, 0) = 0 AND att.filename LIKE ?)")
		args = append(args, "%"+filters.Attachment+"%")
	}
	if match, matchArgs := attachmentTypeMatchSQL(filters.AttachmentType, filters.AttachmentExt); match != "" {
		cteParts = append(cteParts, match)
		args = append(args, matchArgs...)
	}
	if filters.MinSizeBytes > 0 {
		cteParts = append(cteParts, "m.size_bytes >= ?")
		args = append(args, filters.MinSizeBytes)
	}
	if filters.MaxSizeBytes > 0 {
		cteParts = append(cteParts, "m.size_bytes > 0 AND m.size_bytes <= ?")
		args = append(args, filters.MaxSizeBytes)
	}
	if filters.RetiredFlagLabel != "" {
		// A retired provider identity must not fall back to an unrelated
		// ordinary label that happens to have used the same display name.
		cteParts = append(cteParts, "0")
	} else if filters.Tag != "" {
		predicate := `
			l.name = ? COLLATE NOCASE
			OR EXISTS (
				SELECT 1 FROM label_aliases la
				WHERE la.account_id = l.account_id
				  AND la.provider_type = l.provider_type
				  AND la.provider_id = l.provider_id
				  AND la.display_name = ? COLLATE NOCASE
			)
		`
		args = append(args, filters.Tag, filters.Tag)
		if strings.TrimSpace(filters.TagProviderID) != "" && strings.TrimSpace(filters.TagProviderType) != "" {
			predicate += `
			OR (l.provider_type = ? AND l.provider_id = ?)`
			args = append(args, strings.TrimSpace(filters.TagProviderType), strings.TrimSpace(filters.TagProviderID))
		}
		cteParts = append(cteParts, "EXISTS (SELECT 1 FROM message_labels ml JOIN labels l ON ml.label_id = l.id WHERE ml.message_id = m.id AND ("+predicate+"))")
	}
	if filters.After != "" {
		cteParts = append(cteParts, "date(m.date_received) >= date(?)")
		args = append(args, filters.After)
	}
	if filters.Before != "" {
		cteParts = append(cteParts, "date(m.date_received) <= date(?)")
		args = append(args, filters.Before)
	}

	parts := emailFilterParts{withArgs: withArgs, args: args}
	if match := searchMatchQuery(filters); match != "" {
		parts.withClause = `matched_threads AS (
			SELECT account_id, thread_key
			FROM message_search
			WHERE message_search MATCH ?
			GROUP BY account_id, thread_key
		), `
		parts.joinClause = ` JOIN matched_threads mt ON mt.account_id = m.account_id AND mt.thread_key = ` + listRowKeySQL(filters) + ` `
		if filters.ByMessage {
			// A message list keeps the messages that match.
			parts.withClause = `matched_messages AS (
				SELECT rowid AS message_id FROM message_search WHERE message_search MATCH ?
			), `
			parts.joinClause = ` JOIN matched_messages mt ON mt.message_id = m.id `
		}
		parts.withArgs = append(parts.withArgs, match)
	}
	if len(cteParts) > 0 {
		parts.cteClause = " AND " + strings.Join(cteParts, " AND ")
	}
	if len(outerParts) > 0 {
		parts.outerClause = " AND " + strings.Join(outerParts, " AND ")
	}
	return parts
}

func (db *DB) GetThreadAccountIDForUser(ctx context.Context, threadID, userID string) (string, error) {
	threadID = strings.TrimSpace(threadID)
	userID = strings.TrimSpace(userID)
	if threadID == "" || userID == "" {
		return "", nil
	}

	var accountID string
	// Start from the owner's few accounts so the lookup uses the
	// (account_id, thread_id) index rather than scanning every message.
	err := db.Read().QueryRowContext(ctx,
		`SELECT a.id
		 FROM accounts a
		 WHERE a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
		   AND EXISTS (SELECT 1 FROM messages m WHERE m.account_id = a.id AND m.thread_id = ?)
		 ORDER BY a.id
		 LIMIT 1`, userID, threadID,
	).Scan(&accountID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("query thread account: %w", err)
	}
	return accountID, nil
}

func (db *DB) GetThreadMessages(ctx context.Context, accountID, threadID string) ([]models.ThreadItem, error) {
	return db.getThreadMessages(ctx, accountID, threadID, "")
}

// GetThreadMessagesForUser lists a conversation of the user's as the reading
// pane shows it, oldest first. Messages that are only in a shared mailbox the
// user turned off are left out.
func (db *DB) GetThreadMessagesForUser(ctx context.Context, accountID, threadID, userID string) ([]models.ThreadItem, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	return db.getThreadMessages(ctx, accountID, threadID, userID)
}

func (db *DB) getThreadMessages(ctx context.Context, accountID, threadID, userID string) ([]models.ThreadItem, error) {
	if threadID == "" {
		return nil, nil
	}

	now := time.Now()
	loc := timezoneLocationFromContext(ctx)
	query := `SELECT m.id, m.account_id, a.color, m.subject, m.from_name, m.from_email, m.snippet,
		        m.date_received, m.has_attachments,
		        COALESCE((SELECT is_read FROM message_folder_state WHERE message_id = m.id LIMIT 1), 1),
		        COALESCE((SELECT is_starred FROM message_folder_state WHERE message_id = m.id LIMIT 1), 0),
		        COALESCE((SELECT MAX(is_draft) FROM message_folder_state WHERE message_id = m.id AND is_deleted = 0), 0),
		        place.name, place.id, ` + effectiveFolderRoleSQL("place") + `, place.shared_mailbox != '',
		        m.internet_message_id, m.message_id_normalized, m."references", m.body_text_path,
		        COALESCE((SELECT ` + flagColorSQL("mfs", "a.provider") + ` FROM message_folder_state mfs WHERE mfs.message_id = m.id AND mfs.is_deleted = 0 LIMIT 1), 0)
		 FROM messages m
		 JOIN accounts a ON m.account_id = a.id
		 JOIN folders place ON place.id = ` + threadItemFolderSQL("m") + `
		 WHERE m.account_id = ? AND m.thread_id = ? AND ` + sharedMailboxOnSQL("place")
	args := []any{accountID, threadID}
	if userID != "" {
		query += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
		args = append(args, userID)
	}
	query += ` ORDER BY m.date_received ASC`

	rows, err := db.Read().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []models.ThreadItem
	for rows.Next() {
		var (
			item          models.ThreadItem
			fromName      string
			fromEmail     string
			dateReceived  sqliteNullTime
			hasAttach     int
			isRead        int
			isStarred     int
			isDraft       int
			internetMsgID sql.NullString
			refs          sql.NullString
			bodyTextPath  sql.NullString
		)
		if err := rows.Scan(&item.ID, &item.AccountID, &item.AccountColor, &item.Subject, &fromName, &fromEmail, &item.Preview,
			&dateReceived, &hasAttach, &isRead, &isStarred, &isDraft, &item.FolderName, &item.FolderID, &item.FolderRole, &item.InSharedMailbox,
			&internetMsgID, &item.NormalizedMessageID, &refs, &bodyTextPath, &item.FlagColor); err != nil {
			return nil, err
		}
		item.Preview = mailmessage.PreviewFromText(item.Preview)
		item.From = contactFromSender(fromName, fromEmail)
		item.IsRead = isRead == 1
		item.IsStarred = isStarred == 1
		item.IsDraft = isDraft == 1
		item.HasAttachment = hasAttach == 1
		item.BodyCached = bodyTextPath.String != ""
		if internetMsgID.Valid {
			item.InternetMessageID = internetMsgID.String
		}
		if refs.Valid {
			item.References = refs.String
		}
		if bodyTextPath.Valid && bodyTextPath.String != "" {
			if data, err := store.ReadMessageFile(bodyTextPath.String); err == nil {
				item.TextBody = strings.TrimSpace(string(data))
			} else {
				item.TextBody = item.Preview
			}
		} else {
			item.TextBody = item.Preview
		}
		if dateReceived.Valid {
			item.ReceivedAt = dateReceived.Time
			item.Date = formatRelativeDate(ctx, dateReceived.Time, now, loc)
			item.DateWithTime = formatRelativeDateWithTime(ctx, dateReceived.Time, now, loc)
			item.DateFull = formatFullDateTime(ctx, dateReceived.Time, loc)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	senders := make([]*models.Contact, len(items))
	for i := range items {
		senders[i] = &items[i].From
	}
	db.hydrateContactAvatarsFor(ctx, senders)
	if len(items) > 0 {
		msgIDs := make([]int64, 0, len(items))
		index := make(map[string]int, len(items))
		for i, item := range items {
			id, err := strconv.ParseInt(item.ID, 10, 64)
			if err == nil {
				msgIDs = append(msgIDs, id)
				index[item.ID] = i
			}
		}
		labelsMap, _ := db.batchGetLabels(ctx, msgIDs)
		for msgID, labels := range labelsMap {
			if i, ok := index[strconv.FormatInt(msgID, 10)]; ok {
				items[i].Labels = labels
			}
		}
		toMap, _ := db.batchGetRecipients(ctx, msgIDs, "to")
		ccMap, _ := db.batchGetRecipients(ctx, msgIDs, "cc")
		bccMap, _ := db.batchGetRecipients(ctx, msgIDs, "bcc")
		attachmentMap, _ := db.batchGetAttachments(ctx, msgIDs)
		for i, item := range items {
			id, err := strconv.ParseInt(item.ID, 10, 64)
			if err != nil {
				continue
			}
			items[i].To, items[i].CC, items[i].BCC = toMap[id], ccMap[id], bccMap[id]
			items[i].Attachments = attachmentMap[id]
		}
	}

	return items, nil
}

func (db *DB) GetEmailByIDInternal(ctx context.Context, id string) (*models.Email, error) {
	return db.getEmailByID(ctx, id, "")
}

func (db *DB) GetEmailByIDForUser(ctx context.Context, id, userID string) (*models.Email, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	return db.getEmailByID(ctx, id, userID)
}

func (db *DB) getEmailByID(ctx context.Context, id, userID string) (*models.Email, error) {
	msgID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, nil
	}

	var (
		email                models.Email
		dateReceived         sqliteNullTime
		fromName             string
		fromEmail            string
		subject              string
		snippet              string
		accountID            string
		accountColor         string
		hasAttach            int
		bodyTextPath         sql.NullString
		bodyHTMLPath         sql.NullString
		bodyHTMLOriginalPath sql.NullString
		internetMessageID    sql.NullString
		threadID             sql.NullString
		inReplyTo            string
		references           string
	)

	query := `SELECT m.id, m.account_id, a.color, m.subject, m.from_name, m.from_email,
		        m.date_received, m.snippet, m.has_attachments,
		        m.body_text_path, m.body_html_path, m.body_html_original_path, m.internet_message_id, m.thread_id, m.in_reply_to, m."references", m.list_id
		 FROM messages m
		 JOIN accounts a ON m.account_id = a.id
		 WHERE m.id = ?`
	args := []any{msgID}
	if userID != "" {
		query += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
		args = append(args, userID)
	}
	err = db.Read().QueryRowContext(ctx, query, args...).
		Scan(&msgID, &accountID, &accountColor, &subject, &fromName, &fromEmail, &dateReceived, &snippet, &hasAttach, &bodyTextPath, &bodyHTMLPath, &bodyHTMLOriginalPath, &internetMessageID, &threadID, &inReplyTo, &references, &email.ListID)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query message: %w", err)
	}

	now := time.Now()
	loc := timezoneLocationFromContext(ctx)
	email.ID = strconv.FormatInt(msgID, 10)
	email.AccountID = accountID
	email.AccountColor = accountColor
	email.Subject = subject
	email.From = contactFromSender(fromName, fromEmail)
	db.hydrateContactAvatar(ctx, &email.From)
	email.Preview = mailmessage.PreviewFromText(snippet)
	email.HasAttachment = hasAttach == 1
	email.BodyCached = bodyTextPath.String != "" || bodyHTMLPath.String != ""

	if internetMessageID.Valid {
		email.InternetMessageID = internetMessageID.String
	}
	email.InReplyTo = inReplyTo
	email.References = references

	if bodyHTMLPath.Valid && bodyHTMLPath.String != "" {
		if data, err := store.ReadMessageFile(bodyHTMLPath.String); err == nil {
			email.HTMLBody = string(data)
		}
	}
	if bodyHTMLOriginalPath.Valid && bodyHTMLOriginalPath.String != "" {
		if data, err := store.ReadMessageFile(bodyHTMLOriginalPath.String); err == nil {
			email.OriginalHTMLBody = string(data)
		}
	}

	if bodyTextPath.Valid && bodyTextPath.String != "" {
		data, err := store.ReadMessageFile(bodyTextPath.String)
		if err == nil {
			email.TextBody = strings.TrimSpace(string(data))
			email.Body = template.HTML("<pre style=\"white-space:pre-wrap;word-wrap:break-word;font-family:inherit\">" + template.HTML(template.HTMLEscapeString(string(data))) + "</pre>")
		} else {
			email.TextBody = snippet
			email.Body = template.HTML(fmt.Sprintf("<p>%s</p>", snippet))
		}
	} else if bodyHTMLPath.Valid && bodyHTMLPath.String != "" {
		data, err := store.ReadMessageFile(bodyHTMLPath.String)
		if err == nil {
			email.TextBody = stripHTMLTags(string(data))
			email.Body = template.HTML(data)
		} else {
			email.TextBody = snippet
			email.Body = template.HTML(fmt.Sprintf("<p>%s</p>", snippet))
		}
	} else {
		email.TextBody = snippet
		email.Body = template.HTML(fmt.Sprintf("<p>%s</p>", snippet))
	}
	if dateReceived.Valid {
		email.Date = formatRelativeDate(ctx, dateReceived.Time, now, loc)
		email.DateWithTime = formatRelativeDateWithTime(ctx, dateReceived.Time, now, loc)
		email.ReceivedAt = dateReceived.Time.In(loc)
		email.DateFull = formatFullDateTime(ctx, dateReceived.Time, loc)
	}

	if threadID.Valid {
		email.ThreadID = threadID.String
	}

	var folderID, folderRole string
	var isRead, isStarred, isDraft int
	err = db.Read().QueryRowContext(ctx,
		`SELECT mfs.folder_id, `+effectiveFolderRoleSQL("f")+`, mfs.is_read, mfs.is_starred, mfs.is_draft, `+flagColorSQL("mfs", "a.provider")+`
			 FROM message_folder_state mfs
			 JOIN folders f ON mfs.folder_id = f.id
			 JOIN accounts a ON a.id = f.account_id
			 WHERE mfs.message_id = ? AND mfs.is_deleted = 0 LIMIT 1`, msgID,
	).Scan(&folderID, &folderRole, &isRead, &isStarred, &isDraft, &email.FlagColor)
	if err == nil {
		email.FolderID = folderID
		email.FolderRole = folderRole
		email.IsRead = isRead == 1
		email.IsStarred = isStarred == 1
		email.IsDraft = isDraft == 1
	}
	if email.ThreadID != "" {
		var threadCount, threadIsRead int
		if err := db.Read().QueryRowContext(ctx,
			`SELECT COUNT(DISTINCT m.id), COALESCE(MIN(mfs.is_read), 1)
			 FROM messages m
			 JOIN message_folder_state mfs ON m.id = mfs.message_id
			 JOIN folders f ON f.id = mfs.folder_id
			 WHERE m.account_id = ? AND m.thread_id = ? AND mfs.is_deleted = 0 AND `+sharedMailboxOnSQL("f")+`
			   AND EXISTS (SELECT 1 FROM message_folder_state own JOIN folders own_folder ON own_folder.id = own.folder_id
			               WHERE own.message_id = ? AND own.is_deleted = 0 AND `+sharedMailboxOnSQL("own_folder")+`)`, accountID, email.ThreadID, msgID,
		).Scan(&threadCount, &threadIsRead); err == nil {
			// A message that is only in a turned-off shared mailbox stands
			// alone, as in lists (visibleConversationCountSQL).
			threadCount = max(threadCount, 1)
			email.ThreadCount = threadCount
			if threadCount > 1 {
				email.IsRead = threadIsRead == 1
			}
		}
	}

	email.To, _ = db.getRecipients(ctx, msgID, "to")
	email.CC, _ = db.getRecipients(ctx, msgID, "cc")
	email.BCC, _ = db.getRecipients(ctx, msgID, "bcc")
	email.Labels, _ = db.getMessageLabels(ctx, msgID)
	email.Attachments, _ = db.GetAttachmentsInternal(ctx, msgID)

	return &email, nil
}

func (db *DB) GetEmailByIDForFolder(ctx context.Context, id, folderID string) (*models.Email, error) {
	return db.getEmailByIDForFolder(ctx, id, folderID, "")
}

func (db *DB) GetEmailByIDForFolderForUser(ctx context.Context, id, folderID, userID string) (*models.Email, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	return db.getEmailByIDForFolder(ctx, id, folderID, userID)
}

func (db *DB) getEmailByIDForFolder(ctx context.Context, id, folderID, userID string) (*models.Email, error) {
	email, err := db.getEmailByID(ctx, id, userID)
	if err != nil || email == nil {
		return email, err
	}
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return email, nil
	}
	messageID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return email, nil
	}

	info, err := db.getMessageMutationInfo(ctx, messageID, "mfs.folder_id = ?", []any{folderID}, userID, false)
	if err != nil {
		return nil, err
	}
	if info == nil && isUnifiedFolderID(folderID) && folderID != "starred" && folderID != "scheduled" {
		rolePredicate, roleArgs := unifiedFolderRolePredicate("f", folderID)
		info, err = db.getMessageMutationInfo(ctx, messageID, rolePredicate, roleArgs, userID, false)
		if err != nil {
			return nil, err
		}
	}
	if info == nil {
		return email, nil
	}

	var isRead, isStarred, isDraft int
	if err := db.Read().QueryRowContext(ctx, `
		SELECT is_read, is_starred, is_draft
		FROM message_folder_state
		WHERE message_id = ? AND folder_id = ? AND is_deleted = 0`, messageID, info.FolderID).
		Scan(&isRead, &isStarred, &isDraft); err != nil {
		return nil, err
	}
	email.FolderID = info.FolderID
	email.FolderRole = info.FolderRole
	if email.ThreadCount <= 1 {
		email.IsRead = isRead == 1
	}
	email.IsStarred = isStarred == 1
	email.IsDraft = isDraft == 1
	email.FlagColor = info.FlagColor
	return email, nil
}

func (db *DB) GetEmailsAfterCursor(ctx context.Context, folderID, cursor string, limit int, filters models.EmailFilters) (*models.EmailPage, error) {
	pos, err := db.findEmailPosition(ctx, folderID, cursor, filters)
	if err != nil {
		return nil, err
	}
	return db.GetEmailsRangeFiltered(ctx, folderID, pos+1, limit, filters)
}

func (db *DB) GetEmailsAfterCursorForUser(ctx context.Context, userID, folderID, cursor string, limit int, filters models.EmailFilters) (*models.EmailPage, error) {
	if !isUnifiedFolderID(folderID) {
		return db.GetEmailsAfterCursor(ctx, folderID, cursor, limit, filters)
	}
	pos, err := db.findEmailPositionForUser(ctx, userID, folderID, cursor, filters)
	if err != nil {
		return nil, err
	}
	return db.GetEmailsRangeFilteredForUser(ctx, userID, folderID, pos+1, limit, filters)
}

// aroundStart is where the page around a list position starts: centred on
// it for a scrolling list, or at the start of its page for a paginated one,
// whose pages are limit rows each.
func aroundStart(position, limit int, paged bool) int {
	if paged {
		return position / limit * limit
	}
	if position > limit/2 {
		return position - limit/2
	}
	return 0
}

func (db *DB) GetEmailsAroundEmail(ctx context.Context, folderID, emailID string, limit int, filters models.EmailFilters, paged bool) (*models.EmailPage, error) {
	pos, err := db.findEmailPosition(ctx, folderID, emailID, filters)
	if err != nil {
		return nil, err
	}
	if pos < 0 {
		return db.GetEmailsRangeFiltered(ctx, folderID, 0, limit, filters)
	}

	return db.GetEmailsRangeFiltered(ctx, folderID, aroundStart(pos, limit, paged), limit, filters)
}

func (db *DB) GetEmailsAroundEmailForUser(ctx context.Context, userID, folderID, emailID string, limit int, filters models.EmailFilters, paged bool) (*models.EmailPage, error) {
	// The same split as GetEmailsRangeFilteredForUserWithTotal, so the page
	// comes from the list the position was found in.
	if !isUnifiedFolderID(folderID) && filters.Participant == "" {
		return db.GetEmailsAroundEmail(ctx, folderID, emailID, limit, filters, paged)
	}
	pos, err := db.findEmailPositionForUser(ctx, userID, folderID, emailID, filters)
	if err != nil {
		return nil, err
	}
	if pos < 0 {
		return db.GetEmailsRangeFilteredForUser(ctx, userID, folderID, 0, limit, filters)
	}

	return db.GetEmailsRangeFilteredForUser(ctx, userID, folderID, aroundStart(pos, limit, paged), limit, filters)
}

func (db *DB) listEmails(ctx context.Context, folderID string, offset, limit int) ([]models.Email, error) {
	return db.listEmailsFiltered(ctx, folderID, offset, limit, models.EmailFilters{})
}

func (db *DB) unifiedMailListFromWhere(ctx context.Context, userID, folderID string) (string, []any, error) {
	if folderID == "starred" {
		accountFilter, accountArgs, err := db.unifiedFolderAccountFilter(ctx, userID, folderID, "a")
		if err != nil {
			return "", nil, err
		}
		args := append([]any{userID}, accountArgs...)
		return `FROM messages m
			JOIN message_folder_state mfs ON m.id = mfs.message_id
			JOIN accounts a ON m.account_id = a.id
			WHERE a.user_id = ? AND mfs.is_starred = 1 AND mfs.is_deleted = 0 AND ` + unifiedStarredMailboxSQL() + accountFilter, args, nil
	}
	if folderID == "scheduled" {
		return `FROM messages m
			JOIN message_folder_state mfs ON m.id = mfs.message_id
			JOIN outgoing_sends os ON os.message_id = m.id
			JOIN accounts a ON m.account_id = a.id
			WHERE a.user_id = ? AND os.is_scheduled = 1 AND os.status = ? AND mfs.is_deleted = 0`, []any{userID, OutgoingSendPending}, nil
	}
	accountFilter, accountArgs, err := db.unifiedFolderAccountFilter(ctx, userID, folderID, "a")
	if err != nil {
		return "", nil, err
	}
	rolePredicate, roleArgs := unifiedFolderRolePredicate("f", folderID)
	args := append([]any{userID}, roleArgs...)
	args = append(args, accountArgs...)
	oneCopy, oneCopyArgs := unifiedOneCopySQL(folderID, "mfs")
	args = append(args, oneCopyArgs...)
	return `FROM messages m
		JOIN message_folder_state mfs ON m.id = mfs.message_id
		JOIN folders f ON mfs.folder_id = f.id
		JOIN accounts a ON f.account_id = a.id
		WHERE a.user_id = ? AND ` + rolePredicate + ` AND mfs.is_deleted = 0` + accountFilter + oneCopy, args, nil
}

func accountMailListFromWhere(folderID string) (string, []any) {
	if isStarredFolder(folderID) {
		return `FROM messages m
			JOIN message_folder_state mfs ON m.id = mfs.message_id
			JOIN folders f ON mfs.folder_id = f.id
			JOIN accounts a ON m.account_id = a.id
			WHERE f.account_id = (SELECT account_id FROM folders WHERE id = ?)
			AND mfs.is_starred = 1 AND mfs.is_deleted = 0`, []any{folderID}
	}
	return `FROM messages m
		JOIN message_folder_state mfs ON m.id = mfs.message_id
		JOIN accounts a ON m.account_id = a.id
		WHERE mfs.folder_id = ? AND mfs.is_deleted = 0`, []any{folderID}
}

// listEmailsUnfilteredForUser lists a unified list that has no summary,
// such as Starred or Scheduled.
func (db *DB) listEmailsUnfilteredForUser(ctx context.Context, userID, folderID string, offset, limit int, filters models.EmailFilters) ([]models.Email, error) {
	fromWhere, args, err := db.unifiedMailListFromWhere(ctx, userID, folderID)
	if err != nil {
		return nil, err
	}
	return db.listEmailsUnfilteredFrom(ctx, fromWhere, args, offset, limit, filters)
}

// listEmailsUnfiltered lists an account list that has no summary, such as
// its Starred list.
func (db *DB) listEmailsUnfiltered(ctx context.Context, folderID string, offset, limit int, filters models.EmailFilters) ([]models.Email, error) {
	fromWhere, args := accountMailListFromWhere(folderID)
	return db.listEmailsUnfilteredFrom(ctx, fromWhere, args, offset, limit, filters)
}

var referencesMessageOrAccount = regexp.MustCompile(`\b[ma]\.`)

func (db *DB) listEmailsUnfilteredFrom(ctx context.Context, fromWhere string, args []any, offset, limit int, filters models.EmailFilters) ([]models.Email, error) {
	query := `WITH base AS (
			SELECT m.id, m.account_id, a.color AS account_color, m.subject, m.from_name, m.from_email,
			       m.date_received, m.snippet, m.has_attachments, m.body_text_path, m.body_html_path,
			       mfs.folder_id, mfs.is_read, mfs.is_starred, m.thread_id,
			       ` + listRowKeySQL(filters) + ` AS thread_key,
			       COALESCE(m.date_received, '') || ':' || printf('%020d', m.id) || ':' || mfs.folder_id AS row_key
			` + fromWhere + `
		), grouped AS (
			SELECT thread_key, MAX(row_key) AS row_key, COUNT(*) AS thread_count,
			       MIN(is_read) AS thread_is_read, MAX(is_starred) AS thread_is_starred,
			       MAX(has_attachments) AS thread_has_attachments
			FROM base
			GROUP BY thread_key
		)
		SELECT b.id, b.account_id, b.account_color, b.subject, b.from_name, b.from_email,
		       b.date_received, b.snippet, b.has_attachments, b.body_text_path, b.body_html_path,
		       g.thread_has_attachments, b.folder_id, g.thread_is_read, g.thread_is_starred,
		       b.thread_id, ` + listThreadCountSQL(filters, "b", "g.thread_count") + `,
		       ` + mailboxColumnsSQL(filters.ByMessage, "b.account_id", "b.thread_id", "b.folder_id") + `
		FROM grouped g
		JOIN base b ON b.thread_key = g.thread_key AND b.row_key = g.row_key
		ORDER BY b.date_received DESC, b.id DESC
		LIMIT ? OFFSET ?`
	args = append(append([]any{}, args...), limit, offset)
	rows, err := db.Read().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list emails: %w", err)
	}
	defer rows.Close()
	return db.scanEmailRows(ctx, rows)
}

// listThreadCountSQL is a list row's thread_count: its whole conversation,
// as the reading pane counts it, for the newest message of the row in
// alias. A list of single messages keeps rowCount, the messages in its row.
func listThreadCountSQL(filters models.EmailFilters, alias, rowCount string) string {
	if filters.ByMessage {
		return rowCount
	}
	account, thread := alias+".account_id", alias+".thread_id"
	return visibleConversationCountSQL(account, thread, alias+".folder_id", conversationCountSQL(account, thread))
}

// filteredListSQL is the general query behind filtered and sorted lists, up
// to its visible CTE: each message in the list with its row's totals, rn = 1
// on the row's newest message. Its args come before the outer clause's,
// which ends the args. An empty userID reads folderID on its own.
func (db *DB) filteredListSQL(ctx context.Context, userID, folderID string, filters models.EmailFilters) (string, []any, emailFilterParts, error) {
	filterSQL := emailFilterSQL(filters)
	key := listRowKeySQL(filters)
	var from string
	var args []any
	switch {
	case userID == "" && isStarredFolder(folderID):
		from = `JOIN folders f ON mfs.folder_id = f.id
			 JOIN accounts a ON m.account_id = a.id
			 ` + filterSQL.joinClause + `
			 WHERE f.account_id = (SELECT account_id FROM folders WHERE id = ?)
			 AND mfs.is_starred = 1 AND mfs.is_deleted = 0`
		args = []any{folderID}
	case userID == "":
		from = `JOIN accounts a ON m.account_id = a.id
			 ` + filterSQL.joinClause + `
			 WHERE mfs.folder_id = ? AND mfs.is_deleted = 0`
		args = []any{folderID}
	case filters.Participant != "":
		from = filterSQL.joinClause + `
			 ` + participantMailScopeWhere()
		args = []any{userID}
	case folderID == "starred":
		accountFilter, accountArgs, err := db.unifiedFolderAccountFilter(ctx, userID, folderID, "a")
		if err != nil {
			return "", nil, filterSQL, err
		}
		from = filterSQL.joinClause + `
			 JOIN accounts a ON m.account_id = a.id
			 WHERE a.user_id = ? AND mfs.is_starred = 1 AND mfs.is_deleted = 0 AND ` + unifiedStarredMailboxSQL() + accountFilter
		args = append([]any{userID}, accountArgs...)
	case folderID == "scheduled":
		from = filterSQL.joinClause + `
			 JOIN outgoing_sends os ON os.message_id = m.id
			 JOIN accounts a ON m.account_id = a.id
			 WHERE a.user_id = ? AND os.is_scheduled = 1 AND os.status = ? AND mfs.is_deleted = 0`
		args = []any{userID, OutgoingSendPending}
	default:
		accountFilter, accountArgs, err := db.unifiedFolderAccountFilter(ctx, userID, folderID, "a")
		if err != nil {
			return "", nil, filterSQL, err
		}
		rolePredicate, roleArgs := unifiedFolderRolePredicate("f", folderID)
		oneCopy, oneCopyArgs := unifiedOneCopySQL(folderID, "mfs")
		from = filterSQL.joinClause + `
			 JOIN folders f ON mfs.folder_id = f.id
			 JOIN accounts a ON f.account_id = a.id
			 WHERE a.user_id = ? AND ` + rolePredicate + ` AND mfs.is_deleted = 0` + accountFilter + oneCopy
		args = append([]any{userID}, roleArgs...)
		args = append(args, accountArgs...)
		args = append(args, oneCopyArgs...)
	}
	// The conversation count is worked out only for each row's newest
	// message, the one lists read.
	query := `WITH ` + filterSQL.withClause + `visible_messages AS (
			  SELECT m.id, m.account_id, a.color AS account_color, m.subject, m.from_name, m.from_email,
			         m.date_received, m.snippet, m.has_attachments, m.body_text_path, m.body_html_path,
			         mfs.folder_id, mfs.is_read, mfs.is_starred, m.thread_id,
			         ROW_NUMBER() OVER (PARTITION BY ` + key + ` ORDER BY m.date_received DESC, m.id DESC) AS rn,
			         COUNT(*) OVER (PARTITION BY ` + key + `) AS row_message_count,
			         MIN(mfs.is_read) OVER (PARTITION BY ` + key + `) AS thread_is_read,
			         MAX(mfs.is_starred) OVER (PARTITION BY ` + key + `) AS thread_is_starred,
			         MAX(m.has_attachments) OVER (PARTITION BY ` + key + `) AS thread_has_attachments,
			         SUM(COALESCE(m.size_bytes, 0)) OVER (PARTITION BY ` + key + `) AS thread_size_bytes
			  FROM messages m
			  JOIN message_folder_state mfs ON m.id = mfs.message_id
			  ` + from + filterSQL.cteClause + `
			), visible AS (
			  SELECT v.*, CASE WHEN v.rn = 1 THEN ` + listThreadCountSQL(filters, "v", "v.row_message_count") + ` END AS thread_count
			  FROM visible_messages v
			)
			`
	args = append(append([]any{}, filterSQL.withArgs...), args...)
	args = append(args, filterSQL.args...)
	return query, args, filterSQL, nil
}

func (db *DB) listEmailsFilteredForUser(ctx context.Context, userID, folderID string, offset, limit int, filters models.EmailFilters) ([]models.Email, error) {
	return db.listFilteredRows(ctx, userID, folderID, offset, limit, filters)
}

func (db *DB) listEmailsFiltered(ctx context.Context, folderID string, offset, limit int, filters models.EmailFilters) ([]models.Email, error) {
	return db.listFilteredRows(ctx, "", folderID, offset, limit, filters)
}

func (db *DB) listFilteredRows(ctx context.Context, userID, folderID string, offset, limit int, filters models.EmailFilters) ([]models.Email, error) {
	visible, args, filterSQL, err := db.filteredListSQL(ctx, userID, folderID, filters)
	if err != nil {
		return nil, err
	}
	query := visible + `SELECT id, account_id, account_color, subject, from_name, from_email, date_received, snippet, has_attachments, body_text_path, body_html_path,
			       thread_has_attachments, folder_id, thread_is_read, thread_is_starred, thread_id, thread_count,
			       ` + mailboxColumnsSQL(filters.ByMessage, "visible.account_id", "visible.thread_id", "visible.folder_id") + `
			FROM visible WHERE rn = 1` + filterSQL.outerClause + `
			ORDER BY ` + emailOrderSQL(filters) + `
			LIMIT ? OFFSET ?`
	rows, err := db.Read().QueryContext(ctx, query, append(args, limit, offset)...)
	if err != nil {
		return nil, fmt.Errorf("list emails: %w", err)
	}
	defer rows.Close()
	return db.scanEmailRows(ctx, rows)
}

// filteredListPosition is the position of messageID's row in a filtered or
// sorted list, numbered by the query that lists it. In a conversation list
// an older message finds its conversation's row. Like the other lookups, a
// message the list doesn't show is at position 0.
func (db *DB) filteredListPosition(ctx context.Context, userID, folderID string, messageID int64, filters models.EmailFilters) (int, error) {
	visible, args, filterSQL, err := db.filteredListSQL(ctx, userID, folderID, filters)
	if err != nil {
		return -1, err
	}
	match := `r.id = sel.id`
	if !filters.ByMessage {
		match += ` OR (r.account_id = sel.account_id AND r.thread_id = sel.thread_id AND sel.thread_id != '')`
	}
	query := visible + `, ordered AS (
			  SELECT id, account_id, thread_id, ROW_NUMBER() OVER (ORDER BY ` + emailOrderSQL(filters) + `) - 1 AS position
			  FROM visible WHERE rn = 1` + filterSQL.outerClause + `
			)
			SELECT r.position FROM ordered r JOIN messages sel ON sel.id = ? WHERE ` + match + ` LIMIT 1`
	var position int
	err = db.Read().QueryRowContext(ctx, query, append(args, messageID)...).Scan(&position)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return position, err
}

func (db *DB) scanEmailRows(ctx context.Context, rows *sql.Rows) ([]models.Email, error) {
	type emailRow struct {
		email models.Email
		msgID int64
	}

	var items []emailRow
	now := time.Now()
	loc := timezoneLocationFromContext(ctx)

	for rows.Next() {
		var r emailRow
		var dateReceived sqliteNullTime
		var isRead, isStarred, hasAttach, threadHasAttach int
		var subject, fromName, fromEmail, snippet, accountID, accountColor string
		var textPath, htmlPath sql.NullString
		var threadID sql.NullString
		var threadCount int

		if err := rows.Scan(&r.msgID, &accountID, &accountColor, &subject, &fromName, &fromEmail,
			&dateReceived, &snippet, &hasAttach, &textPath, &htmlPath,
			&threadHasAttach, &r.email.FolderID, &isRead, &isStarred,
			&threadID, &threadCount, &r.email.MultipleMailboxes, &r.email.InSharedMailbox); err != nil {
			return nil, fmt.Errorf("scan email: %w", err)
		}

		r.email.ID = strconv.FormatInt(r.msgID, 10)
		r.email.AccountID = accountID
		r.email.AccountColor = accountColor
		r.email.Subject = subject
		r.email.From = contactFromSender(fromName, fromEmail)
		r.email.Preview = mailmessage.PreviewFromText(snippet)
		if r.email.Preview == "" || r.email.Preview == subject {
			if preview := previewFromBodyPaths(nullStringValue(textPath), nullStringValue(htmlPath)); preview != "" {
				r.email.Preview = preview
			}
		}
		r.email.IsRead = isRead == 1
		r.email.IsStarred = isStarred == 1
		r.email.HasAttachment = hasAttach == 1 || threadHasAttach == 1
		if threadCount > 1 {
			r.email.ThreadCount = threadCount
		}
		if threadID.Valid {
			r.email.ThreadID = threadID.String
		}
		if dateReceived.Valid {
			r.email.Date = formatRelativeDate(ctx, dateReceived.Time, now, loc)
			r.email.DateWithTime = formatRelativeDateWithTime(ctx, dateReceived.Time, now, loc)
			r.email.ReceivedAt = dateReceived.Time.In(loc)
		}
		items = append(items, r)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// Release the result cursor before avatar lookups acquire another reader.
	senders := make([]*models.Contact, len(items))
	for i := range items {
		senders[i] = &items[i].email.From
	}
	db.hydrateContactAvatarsFor(ctx, senders)
	if len(items) > 0 {
		msgIDs := make([]int64, len(items))
		for i, r := range items {
			msgIDs[i] = r.msgID
		}
		labelsMap, _ := db.batchGetLabels(ctx, msgIDs)
		toMap, _ := db.batchGetRecipients(ctx, msgIDs, "to")
		ccMap, _ := db.batchGetRecipients(ctx, msgIDs, "cc")
		attachmentCounts, _ := db.batchCountAttachments(ctx, msgIDs)
		listIDs, err := db.batchGetListIDs(ctx, msgIDs)
		if err != nil {
			return nil, fmt.Errorf("load list ids: %w", err)
		}
		for i := range items {
			items[i].email.Labels = labelsMap[items[i].msgID]
			items[i].email.To = toMap[items[i].msgID]
			items[i].email.CC = ccMap[items[i].msgID]
			items[i].email.AttachmentCount = attachmentCounts[items[i].msgID]
			items[i].email.ListID = listIDs[items[i].msgID]
		}
	}

	emails := make([]models.Email, len(items))
	for i, r := range items {
		emails[i] = r.email
	}
	if err := db.hydrateFlagColors(ctx, emails); err != nil {
		return nil, err
	}
	return emails, nil
}

func (db *DB) findEmailPosition(ctx context.Context, folderID, emailID string, filters models.EmailFilters) (int, error) {
	key := listRowKeySQL(filters)
	msgID, err := strconv.ParseInt(emailID, 10, 64)
	if err != nil {
		return -1, nil
	}
	if scope, ok, err := db.summaryListScope(ctx, "", folderID, filters); err != nil || ok {
		if err != nil {
			return -1, err
		}
		return db.summaryPosition(ctx, scope, filters, msgID)
	}
	if !emailFiltersEmpty(filters) || !emailUsesDefaultSort(filters) {
		return db.filteredListPosition(ctx, "", folderID, msgID, filters)
	}

	var query string
	var args []any

	if isStarredFolder(folderID) {
		query = `WITH selected AS (
				 SELECT ` + key + ` AS thread_key FROM messages m WHERE m.id = ?
			), visible AS (
				 SELECT ` + key + ` AS thread_key, MAX(m.date_received) AS latest
				 FROM message_folder_state mfs
				 JOIN messages m ON mfs.message_id = m.id
				 JOIN folders f ON mfs.folder_id = f.id
				 WHERE f.account_id = (SELECT account_id FROM folders WHERE id = ?)
				 AND mfs.is_starred = 1 AND mfs.is_deleted = 0
				 GROUP BY thread_key
			)
			SELECT COUNT(*) FROM visible WHERE latest > (SELECT latest FROM visible WHERE thread_key = (SELECT thread_key FROM selected))`
		args = []any{msgID, folderID}
	} else {
		query = `WITH selected AS (
				 SELECT ` + key + ` AS thread_key FROM messages m WHERE m.id = ?
			), visible AS (
				 SELECT ` + key + ` AS thread_key, MAX(m.date_received) AS latest
				 FROM message_folder_state mfs
				 JOIN messages m ON mfs.message_id = m.id
				 WHERE mfs.folder_id = ? AND mfs.is_deleted = 0
				 GROUP BY thread_key
			)
			SELECT COUNT(*) FROM visible WHERE latest > (SELECT latest FROM visible WHERE thread_key = (SELECT thread_key FROM selected))`
		args = []any{msgID, folderID}
	}

	var pos int
	if err := db.Read().QueryRowContext(ctx, query, args...).Scan(&pos); err != nil {
		return -1, err
	}
	return pos, nil
}

func (db *DB) findEmailPositionForUser(ctx context.Context, userID, folderID, emailID string, filters models.EmailFilters) (int, error) {
	key := listRowKeySQL(filters)
	msgID, err := strconv.ParseInt(emailID, 10, 64)
	if err != nil {
		return -1, nil
	}
	if scope, ok, err := db.summaryListScope(ctx, userID, folderID, filters); err != nil || ok {
		if err != nil {
			return -1, err
		}
		return db.summaryPosition(ctx, scope, filters, msgID)
	}
	if !emailFiltersEmpty(filters) || !emailUsesDefaultSort(filters) {
		return db.filteredListPosition(ctx, userID, folderID, msgID, filters)
	}

	var where string
	var args []any
	if folderID == "starred" {
		accountFilter, accountArgs, err := db.unifiedFolderAccountFilter(ctx, userID, folderID, "a")
		if err != nil {
			return -1, err
		}
		where = `JOIN accounts a ON m.account_id = a.id
			 WHERE a.user_id = ? AND mfs.is_starred = 1 AND mfs.is_deleted = 0 AND ` + unifiedStarredMailboxSQL() + accountFilter
		args = append([]any{msgID, userID}, accountArgs...)
	} else if folderID == "scheduled" {
		where = `JOIN outgoing_sends os ON os.message_id = m.id
			 JOIN accounts a ON m.account_id = a.id
			 WHERE a.user_id = ? AND os.is_scheduled = 1 AND os.status = ? AND mfs.is_deleted = 0`
		args = []any{msgID, userID, OutgoingSendPending}
	} else {
		accountFilter, accountArgs, err := db.unifiedFolderAccountFilter(ctx, userID, folderID, "a")
		if err != nil {
			return -1, err
		}
		rolePredicate, roleArgs := unifiedFolderRolePredicate("f", folderID)
		oneCopy, oneCopyArgs := unifiedOneCopySQL(folderID, "mfs")
		where = `JOIN folders f ON mfs.folder_id = f.id
			 JOIN accounts a ON f.account_id = a.id
			 WHERE a.user_id = ? AND ` + rolePredicate + ` AND mfs.is_deleted = 0` + accountFilter + oneCopy
		args = append([]any{msgID, userID}, roleArgs...)
		args = append(args, accountArgs...)
		args = append(args, oneCopyArgs...)
	}

	query := `WITH selected AS (
			 SELECT ` + key + ` AS thread_key FROM messages m WHERE m.id = ?
		), visible AS (
			 SELECT ` + key + ` AS thread_key, MAX(m.date_received) AS latest
			 FROM message_folder_state mfs
			 JOIN messages m ON mfs.message_id = m.id
			 ` + where + `
			 GROUP BY thread_key
		)
		SELECT COUNT(*) FROM visible WHERE latest > (SELECT latest FROM visible WHERE thread_key = (SELECT thread_key FROM selected))`

	var pos int
	if err := db.Read().QueryRowContext(ctx, query, args...).Scan(&pos); err != nil {
		return -1, err
	}
	return pos, nil
}

func (db *DB) getRecipients(ctx context.Context, messageID int64, kind string) ([]models.Contact, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT name, email FROM message_recipients WHERE message_id = ? AND kind = ? ORDER BY id`, messageID, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var contacts []models.Contact
	for rows.Next() {
		var c models.Contact
		if err := rows.Scan(&c.Name, &c.Email); err != nil {
			return nil, err
		}
		c.Initials = initials(c.Name)
		c.AvatarHash = avatarresolver.GravatarHash(c.Email)
		contacts = appendUniqueRecipient(contacts, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	db.hydrateContactAvatars(ctx, contacts)
	return contacts, nil
}

// appendUniqueRecipient skips an address the list already has. Older versions
// could save a message's recipients twice.
func appendUniqueRecipient(contacts []models.Contact, c models.Contact) []models.Contact {
	email := strings.ToLower(strings.TrimSpace(c.Email))
	for i, existing := range contacts {
		if email != "" && strings.ToLower(strings.TrimSpace(existing.Email)) == email {
			if strings.TrimSpace(existing.Name) == "" && strings.TrimSpace(c.Name) != "" {
				contacts[i] = c
			}
			return contacts
		}
	}
	return append(contacts, c)
}

func (db *DB) getMessageLabels(ctx context.Context, messageID int64) ([]models.Label, error) {
	labels, err := db.batchGetLabels(ctx, []int64{messageID})
	return labels[messageID], err
}

// batchCountAttachments counts each message's attachments, leaving out inline
// images, which the message shows in its body rather than as files.
func (db *DB) batchCountAttachments(ctx context.Context, msgIDs []int64) (map[int64]int, error) {
	placeholders := make([]string, len(msgIDs))
	args := make([]any, len(msgIDs))
	for i, id := range msgIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	query := fmt.Sprintf(
		`SELECT message_id, COUNT(*)
		 FROM attachments
		 WHERE message_id IN (%s) AND COALESCE(inline, 0) = 0
		 GROUP BY message_id`, strings.Join(placeholders, ","))

	rows, err := db.Read().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[int64]int)
	for rows.Next() {
		var msgID int64
		var count int
		if err := rows.Scan(&msgID, &count); err != nil {
			return nil, err
		}
		result[msgID] = count
	}
	return result, rows.Err()
}

// batchGetListIDs returns the List-Id of each of msgIDs that came from a
// mailing list. Personal mail has none and is left out.
func (db *DB) batchGetListIDs(ctx context.Context, msgIDs []int64) (map[int64]string, error) {
	placeholders := make([]string, len(msgIDs))
	args := make([]any, len(msgIDs))
	for i, id := range msgIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := db.Read().QueryContext(ctx, fmt.Sprintf(
		`SELECT id, list_id FROM messages WHERE id IN (%s) AND list_id != ''`, strings.Join(placeholders, ",")), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[int64]string)
	for rows.Next() {
		var msgID int64
		var listID string
		if err := rows.Scan(&msgID, &listID); err != nil {
			return nil, err
		}
		result[msgID] = listID
	}
	return result, rows.Err()
}

func (db *DB) batchGetRecipients(ctx context.Context, msgIDs []int64, kind string) (map[int64][]models.Contact, error) {
	placeholders := make([]string, len(msgIDs))
	args := make([]any, 0, len(msgIDs)+1)
	for _, id := range msgIDs {
		placeholders[len(args)] = "?"
		args = append(args, id)
	}
	args = append(args, kind)

	query := fmt.Sprintf(
		`SELECT message_id, name, email
		 FROM message_recipients
		 WHERE message_id IN (%s) AND kind = ?
		 ORDER BY message_id, id`, strings.Join(placeholders, ","))

	rows, err := db.Read().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[int64][]models.Contact)
	for rows.Next() {
		var msgID int64
		var c models.Contact
		if err := rows.Scan(&msgID, &c.Name, &c.Email); err != nil {
			return nil, err
		}
		c.Initials = initials(c.Name)
		c.AvatarHash = avatarresolver.GravatarHash(c.Email)
		result[msgID] = appendUniqueRecipient(result[msgID], c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var all []*models.Contact
	for _, contacts := range result {
		for i := range contacts {
			all = append(all, &contacts[i])
		}
	}
	db.hydrateContactAvatarsFor(ctx, all)
	return result, nil
}

// GetMessageLabels is the labels of each of the messages.
func (db *DB) GetMessageLabels(ctx context.Context, msgIDs []int64) (map[int64][]models.Label, error) {
	if len(msgIDs) == 0 {
		return map[int64][]models.Label{}, nil
	}
	return db.batchGetLabels(ctx, msgIDs)
}

// batchGetAttachments returns the stored files of each message in msgIDs, in
// one query, so a long conversation doesn't ask once per message. A message
// with no stored files has no entry.
func (db *DB) batchGetAttachments(ctx context.Context, msgIDs []int64) (map[int64][]models.Attachment, error) {
	placeholders := make([]string, len(msgIDs))
	args := make([]any, len(msgIDs))
	for i, id := range msgIDs {
		placeholders[i] = "?"
		args[i] = id
	}
	rows, err := db.Read().QueryContext(ctx, fmt.Sprintf(
		`SELECT message_id, id, filename, content_type, size_bytes, content_id, inline, storage_path
		 FROM attachments WHERE message_id IN (%s)
		 ORDER BY message_id, id`, strings.Join(placeholders, ",")), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[int64][]models.Attachment)
	for rows.Next() {
		var msgID int64
		var a models.Attachment
		var inline int
		if err := rows.Scan(&msgID, &a.ID, &a.Filename, &a.ContentType, &a.SizeBytes, &a.ContentID, &inline, &a.StoragePath); err != nil {
			return nil, err
		}
		a.Inline = inline == 1
		result[msgID] = append(result[msgID], a)
	}
	return result, rows.Err()
}

func (db *DB) batchGetLabels(ctx context.Context, msgIDs []int64) (map[int64][]models.Label, error) {
	placeholders := make([]string, len(msgIDs))
	args := make([]any, len(msgIDs))
	for i, id := range msgIDs {
		placeholders[i] = "?"
		args[i] = id
	}

	query := fmt.Sprintf(
		`SELECT ml.message_id, l.id, l.account_id, l.name, l.color, l.provider_id, l.provider_type,
             COALESCE(c.cursor,'')
         FROM message_labels ml
         JOIN labels l ON ml.label_id = l.id
         JOIN messages m ON m.id=ml.message_id
         LEFT JOIN label_sync_state c ON m.graph_mailbox!='' AND l.provider_type='outlook'
           AND c.account_id=m.account_id AND c.provider_type='outlook-colors' AND c.scope=m.graph_mailbox
         WHERE ml.message_id IN (%s)
		 ORDER BY l.name COLLATE NOCASE`, strings.Join(placeholders, ","))

	rows, err := db.Read().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[int64][]models.Label)
	palettes := make(map[string]map[string]string)
	for rows.Next() {
		var msgID int64
		var l models.Label
		var palette string
		if err := rows.Scan(&msgID, &l.ID, &l.AccountID, &l.Name, &l.Color, &l.ProviderID, &l.ProviderType, &palette); err != nil {
			return nil, err
		}
		if palette != "" {
			colors, ok := palettes[palette]
			if !ok {
				if err := json.Unmarshal([]byte(palette), &colors); err != nil {
					colors = nil
				}
				palettes[palette] = colors
			}
			if color := outlookCategoryColor[colors[strings.ToLower(l.ProviderID)]]; color != "" {
				l.Color = color
			}
		}
		result[msgID] = append(result[msgID], l)
	}
	return result, nil
}

func (db *DB) SearchMessages(ctx context.Context, userID string, query string, limit int) ([]models.Email, error) {
	query = ftsQuery(query)
	if query == "" {
		return nil, nil
	}

	rows, err := db.Read().QueryContext(ctx,
		`SELECT DISTINCT m.id, m.account_id, a.color, m.subject, m.from_name, m.from_email,
		        m.date_received, m.snippet, m.has_attachments, m.body_text_path, m.body_html_path,
		        mfs.folder_id, mfs.is_read, mfs.is_starred
		 FROM message_search
		 JOIN messages m ON message_search.rowid = m.id
		 JOIN message_folder_state mfs ON m.id = mfs.message_id
		 JOIN accounts a ON m.account_id = a.id
		 WHERE a.user_id = ? AND mfs.is_deleted = 0 AND message_search MATCH ?
		 ORDER BY bm25(message_search), m.date_received DESC, m.id DESC
		 LIMIT ?`, userID, query, limit)
	if err != nil {
		return nil, fmt.Errorf("search messages: %w", err)
	}
	defer rows.Close()

	type emailRow struct {
		email models.Email
		msgID int64
	}

	var items []emailRow
	now := time.Now()
	loc := timezoneLocationFromContext(ctx)

	for rows.Next() {
		var r emailRow
		var dateReceived sqliteNullTime
		var isRead, isStarred, hasAttach int
		var subject, fromName, fromEmail, snippet, accountID, accountColor string
		var textPath, htmlPath sql.NullString

		if err := rows.Scan(&r.msgID, &accountID, &accountColor, &subject, &fromName, &fromEmail,
			&dateReceived, &snippet, &hasAttach, &textPath, &htmlPath,
			&r.email.FolderID, &isRead, &isStarred); err != nil {
			return nil, fmt.Errorf("scan search result: %w", err)
		}

		r.email.ID = strconv.FormatInt(r.msgID, 10)
		r.email.AccountID = accountID
		r.email.AccountColor = accountColor
		r.email.Subject = subject
		r.email.From = contactFromSender(fromName, fromEmail)
		r.email.Preview = mailmessage.PreviewFromText(snippet)
		if r.email.Preview == "" || r.email.Preview == subject {
			if preview := previewFromBodyPaths(nullStringValue(textPath), nullStringValue(htmlPath)); preview != "" {
				r.email.Preview = preview
			}
		}
		r.email.IsRead = isRead == 1
		r.email.IsStarred = isStarred == 1
		r.email.HasAttachment = hasAttach == 1
		if dateReceived.Valid {
			r.email.Date = formatRelativeDate(ctx, dateReceived.Time, now, loc)
			r.email.DateWithTime = formatRelativeDateWithTime(ctx, dateReceived.Time, now, loc)
			r.email.ReceivedAt = dateReceived.Time.In(loc)
		}
		items = append(items, r)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	// Release the result cursor before avatar lookups acquire another reader.
	senders := make([]*models.Contact, len(items))
	for i := range items {
		senders[i] = &items[i].email.From
	}
	db.hydrateContactAvatarsFor(ctx, senders)
	if len(items) > 0 {
		msgIDs := make([]int64, len(items))
		for i, r := range items {
			msgIDs[i] = r.msgID
		}
		labelsMap, _ := db.batchGetLabels(ctx, msgIDs)
		toMap, _ := db.batchGetRecipients(ctx, msgIDs, "to")
		ccMap, _ := db.batchGetRecipients(ctx, msgIDs, "cc")
		attachmentCounts, _ := db.batchCountAttachments(ctx, msgIDs)
		for i := range items {
			items[i].email.Labels = labelsMap[items[i].msgID]
			items[i].email.To = toMap[items[i].msgID]
			items[i].email.CC = ccMap[items[i].msgID]
			items[i].email.AttachmentCount = attachmentCounts[items[i].msgID]
		}
	}

	emails := make([]models.Email, len(items))
	for i, r := range items {
		emails[i] = r.email
	}
	return emails, nil
}

type MessageFetchInfo struct {
	AccountID      string
	FolderRemoteID string
	RemoteUID      uint32
}

type MessageStorageInfo struct {
	AccountID string
	RawPath   string
}

func (db *DB) GetMessageStorageInfoForUser(ctx context.Context, messageID int64, userID string) (*MessageStorageInfo, error) {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return nil, nil
	}

	var info MessageStorageInfo
	var rawPath sql.NullString
	err := db.Read().QueryRowContext(ctx,
		`SELECT m.account_id, m.raw_path
		 FROM messages m
		 JOIN accounts a ON a.id = m.account_id
		 WHERE m.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`,
		messageID, userID,
	).Scan(&info.AccountID, &rawPath)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query message storage info: %w", err)
	}
	if rawPath.Valid {
		info.RawPath = rawPath.String
	}
	return &info, nil
}

func (db *DB) GetMessageFetchInfoInternal(ctx context.Context, messageID int64) (*MessageFetchInfo, error) {
	return db.getMessageFetchInfo(ctx, messageID, "")
}

func (db *DB) GetMessageFetchInfoForUser(ctx context.Context, messageID int64, userID string) (*MessageFetchInfo, error) {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return nil, nil
	}
	return db.getMessageFetchInfo(ctx, messageID, userID)
}

func (db *DB) getMessageFetchInfo(ctx context.Context, messageID int64, userID string) (*MessageFetchInfo, error) {
	var info MessageFetchInfo
	var remoteUID sql.NullInt64

	query := `SELECT m.account_id, f.remote_id, mfs.remote_uid
		 FROM messages m
		 JOIN message_folder_state mfs ON m.id = mfs.message_id
		 JOIN folders f ON mfs.folder_id = f.id
		 JOIN accounts a ON a.id = m.account_id
		 WHERE m.id = ?`
	args := []any{messageID}
	if userID != "" {
		query += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
		args = append(args, userID)
	}
	// The body comes from the copy the message's details came from.
	query += ` ORDER BY mfs.is_further_copy, mfs.remote_uid IS NULL, mfs.is_deleted, mfs.folder_id LIMIT 1`

	err := db.Read().QueryRowContext(ctx, query, args...).
		Scan(&info.AccountID, &info.FolderRemoteID, &remoteUID)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query fetch info: %w", err)
	}

	if remoteUID.Valid {
		info.RemoteUID = uint32(remoteUID.Int64)
	}
	return &info, nil
}

func (db *DB) IsBodyFetchedInternal(ctx context.Context, messageID int64) bool {
	var textPath, htmlPath *string
	err := db.Read().QueryRowContext(ctx,
		`SELECT body_text_path, body_html_path FROM messages WHERE id = ?`, messageID,
	).Scan(&textPath, &htmlPath)
	if err != nil {
		return false
	}
	return (textPath != nil && *textPath != "") || (htmlPath != nil && *htmlPath != "")
}

func (db *DB) GetEmailBody(ctx context.Context, id string) ([]byte, error) {
	return db.getEmailBody(ctx, id, "", false)
}

func (db *DB) GetEmailBodyForUser(ctx context.Context, id, userID string) ([]byte, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	return db.getEmailBody(ctx, id, userID, false)
}

// GetEmailTextViewForUser returns a saved message as plain text, escaped for the
// body frame (mailmessage.TextForReading). A saved message without any text is
// empty; one whose body isn't saved, or that isn't the user's, is nil.
func (db *DB) GetEmailTextViewForUser(ctx context.Context, id, userID string) ([]byte, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, nil
	}
	return db.getEmailBody(ctx, id, userID, true)
}

func (db *DB) getEmailBody(ctx context.Context, id, userID string, textOnly bool) ([]byte, error) {
	msgID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, nil
	}

	var bodyTextPath, bodyHTMLPath sql.NullString
	query := `
		SELECT m.body_text_path, m.body_html_path
		FROM messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE m.id = ?`
	args := []any{msgID}
	if userID != "" {
		query += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
		args = append(args, userID)
	}
	err = db.Read().QueryRowContext(ctx, query, args...).Scan(&bodyTextPath, &bodyHTMLPath)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query body paths: %w", err)
	}

	hasText := bodyTextPath.Valid && bodyTextPath.String != ""
	hasHTML := bodyHTMLPath.Valid && bodyHTMLPath.String != ""
	var plain, rich []byte
	if textOnly && hasText {
		plain, err = store.ReadMessageFile(bodyTextPath.String)
		if err != nil {
			return nil, fmt.Errorf("read text body: %w", err)
		}
	}
	if hasHTML {
		rich, err = store.ReadMessageFile(bodyHTMLPath.String)
		if err != nil {
			if textOnly && strings.TrimSpace(string(plain)) != "" {
				return mailmessage.TextForReading(string(plain), nil), nil
			}
			return nil, fmt.Errorf("read html body: %w", err)
		}
		if !textOnly {
			return rich, nil
		}
	}
	if textOnly && (hasText || hasHTML) {
		body := mailmessage.TextForReading(string(plain), rich)
		if body == nil {
			return []byte{}, nil
		}
		return body, nil
	}

	if bodyTextPath.Valid && bodyTextPath.String != "" {
		data, err := store.ReadMessageFile(bodyTextPath.String)
		if err != nil {
			return nil, fmt.Errorf("read text body: %w", err)
		}
		wrapped := "<pre style=\"white-space:pre-wrap;word-wrap:break-word;font-family:inherit;margin:0;padding:8px\">" +
			template.HTMLEscapeString(string(data)) + "</pre>"
		return []byte(wrapped), nil
	}

	return nil, nil
}

func (db *DB) GetEmailOriginalHTMLBody(ctx context.Context, id string) ([]byte, error) {
	return db.getEmailOriginalHTMLBody(ctx, id, "")
}

func (db *DB) GetEmailOriginalHTMLBodyForUser(ctx context.Context, id, userID string) ([]byte, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	return db.getEmailOriginalHTMLBody(ctx, id, userID)
}

func (db *DB) getEmailOriginalHTMLBody(ctx context.Context, id, userID string) ([]byte, error) {
	msgID, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, nil
	}

	var bodyHTMLOriginalPath sql.NullString
	query := `
		SELECT m.body_html_original_path
		FROM messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE m.id = ?`
	args := []any{msgID}
	if userID != "" {
		query += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
		args = append(args, userID)
	}
	err = db.Read().QueryRowContext(ctx, query, args...).Scan(&bodyHTMLOriginalPath)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query original body path: %w", err)
	}
	if !bodyHTMLOriginalPath.Valid || bodyHTMLOriginalPath.String == "" {
		return nil, nil
	}
	data, err := store.ReadMessageFile(bodyHTMLOriginalPath.String)
	if err != nil {
		return nil, fmt.Errorf("read original html body: %w", err)
	}
	return data, nil
}

func (db *DB) UpdateMessageBodyInternal(ctx context.Context, messageID int64, textPath, htmlPath, rawPath string, snippet string, sizeBytes int64) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx,
		`UPDATE messages SET body_text_path = ?, body_html_path = ?, raw_path = ?, snippet = ?, preview_text = ?,
		 size_bytes = CASE WHEN ? > 0 THEN ? ELSE size_bytes END, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ?`, textPath, htmlPath, rawPath, snippet, snippet, sizeBytes, sizeBytes, messageID)
	if err != nil {
		return err
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) UpdateMessageOriginalHTMLPathInternal(ctx context.Context, messageID int64, htmlPath string) error {
	_, err := db.Write().ExecContext(ctx,
		`UPDATE messages SET body_html_original_path = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, htmlPath, messageID)
	return err
}

func (db *DB) ClearEmailBody(ctx context.Context, messageID int64) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx,
		`UPDATE messages SET body_text_path = NULL, body_html_path = NULL, body_html_original_path = NULL, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, messageID)
	if err != nil {
		return err
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) ClearEmailData(ctx context.Context, messageID int64) error {
	return db.clearEmailData(ctx, messageID, "")
}

func (db *DB) ClearEmailDataForUser(ctx context.Context, messageID int64, userID string) error {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return sql.ErrNoRows
	}
	return db.clearEmailData(ctx, messageID, userID)
}

func (db *DB) clearEmailData(ctx context.Context, messageID int64, userID string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	if userID != "" {
		var owned int
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1
				FROM messages m
				JOIN accounts a ON a.id = m.account_id
				WHERE m.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
			)`, messageID, userID).Scan(&owned); err != nil {
			return fmt.Errorf("check message ownership: %w", err)
		}
		if owned != 1 {
			return sql.ErrNoRows
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE message_id = ?`, messageID); err != nil {
		return fmt.Errorf("delete attachments: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM message_recipients WHERE message_id = ?`, messageID); err != nil {
		return fmt.Errorf("delete recipients: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE messages SET body_text_path = NULL, body_html_path = NULL, body_html_original_path = NULL, raw_path = NULL, has_attachments = 0, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, messageID); err != nil {
		return fmt.Errorf("clear body: %w", err)
	}

	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) UpdateMessageHeaders(ctx context.Context, messageID int64, subject, fromName, fromEmail, snippet string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx,
		`UPDATE messages SET subject = ?, from_name = ?, from_email = ?, snippet = ?, preview_text = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`,
		subject, fromName, fromEmail, snippet, snippet, messageID)
	if err != nil {
		return err
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) UpdateMessageThreadHeadersInternal(ctx context.Context, messageID int64, accountID, inReplyTo, refs, subject string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var messageIDRaw string
	var sentAt sqliteNullTime
	if err := tx.QueryRowContext(ctx,
		`SELECT internet_message_id, date_received FROM messages WHERE id = ?`, messageID,
	).Scan(&messageIDRaw, &sentAt); err != nil {
		return err
	}
	messageIDNorm := mailmessage.NormalizeMessageID(messageIDRaw)
	if messageIDNorm == "" {
		messageIDNorm = fmt.Sprintf("local-%d@gofer.local", messageID)
	}
	if ids := mailmessage.ParseMessageIDs(inReplyTo); len(ids) > 0 {
		inReplyTo = ids[0]
	}
	date := time.Now().UTC()
	if sentAt.Valid {
		date = sentAt.Time
	}
	if err := db.reconcileMessageThreadTx(ctx, tx, messageID, accountID, messageIDNorm, inReplyTo, refs, subject, date, nil); err != nil {
		return err
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

// UpsertRecipientsInternal replaces the To and Cc recipients of a message.
func (db *DB) UpsertRecipientsInternal(ctx context.Context, messageID int64, to, cc []Recipient) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM message_recipients WHERE message_id = ? AND kind IN ('to', 'cc')`, messageID); err != nil {
		return fmt.Errorf("delete recipients: %w", err)
	}

	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO message_recipients (message_id, kind, name, email) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare recip: %w", err)
	}
	defer stmt.Close()

	for _, r := range to {
		if _, err := stmt.ExecContext(ctx, messageID, "to", r.Name, r.Email); err != nil {
			return err
		}
	}
	for _, r := range cc {
		if _, err := stmt.ExecContext(ctx, messageID, "cc", r.Name, r.Email); err != nil {
			return err
		}
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

// BodyAttachmentSource identifies the mailbox and message whose attachment
// list is being fetched while opening its MIME body.
type BodyAttachmentSource struct {
	Provider, RemoteID        string
	HasAttachments, Listed    bool
	messageID                 int64
	accountID, owner, subject string
}

func bodyAttachmentSource(ctx context.Context, q rowQueryer, messageID int64, accountID string) (BodyAttachmentSource, error) {
	s := BodyAttachmentSource{messageID: messageID, accountID: accountID}
	err := q.QueryRowContext(ctx, `
		SELECT a.provider, COALESCE(a.user_id, ''), COALESCE(a.provider_account_id, ''), `+anyProviderCopyIDSQL("m")+`,
		       m.has_attachments, EXISTS(SELECT 1 FROM attachments WHERE message_id = m.id)
		FROM messages m JOIN accounts a ON m.account_id = a.id
		WHERE m.id = ? AND m.account_id = ? AND COALESCE(a.is_deleting, 0) = 0`, messageID, accountID).
		Scan(&s.Provider, &s.owner, &s.subject, &s.RemoteID, &s.HasAttachments, &s.Listed)
	return s, err
}

// GetBodyAttachmentSource returns sql.ErrNoRows for a missing message or an
// account being deleted.
func (db *DB) GetBodyAttachmentSource(ctx context.Context, messageID int64, accountID string) (BodyAttachmentSource, error) {
	return bodyAttachmentSource(ctx, db.Read(), messageID, accountID)
}

// InsertBodyAttachments publishes the first list only if the same mailbox
// still owns the message and a sync hasn't listed or removed its files.
func (db *DB) InsertBodyAttachments(ctx context.Context, source BodyAttachmentSource, atts []AttachmentRow) error {
	return db.insertAttachments(ctx, source.messageID, atts, &source)
}

func (db *DB) InsertAttachmentsInternal(ctx context.Context, messageID int64, atts []AttachmentRow) error {
	return db.insertAttachments(ctx, messageID, atts, nil)
}

func (db *DB) insertAttachments(ctx context.Context, messageID int64, atts []AttachmentRow, source *BodyAttachmentSource) error {
	// An authoritative empty list must still clear a provisional attachment flag.
	if len(atts) == 0 && (source == nil || !source.HasAttachments) {
		return nil
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	if source != nil {
		current, err := bodyAttachmentSource(ctx, tx, messageID, source.accountID)
		if err != nil {
			return fmt.Errorf("check attachment source: %w", err)
		}
		if current.Listed || current != *source {
			return ErrMessageMutationSuperseded
		}
	}

	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO attachments (message_id, filename, content_type, size_bytes, content_id, inline, storage_path, provider_remote_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	defer stmt.Close()

	for _, a := range atts {
		if a.StoragePath != "" {
			// A message whose text isn't saved is stored each time it is
			// opened. Its files keep one row, with the same download link, and
			// lose the ones earlier openings added.
			var kept sql.NullInt64
			if err := tx.QueryRowContext(ctx, `SELECT MIN(id) FROM attachments WHERE message_id = ? AND storage_path = ?`, messageID, a.StoragePath).Scan(&kept); err != nil {
				return fmt.Errorf("find stored attachment: %w", err)
			}
			if kept.Valid {
				if _, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE message_id = ? AND storage_path = ? AND id != ?`, messageID, a.StoragePath, kept.Int64); err != nil {
					return fmt.Errorf("remove repeated attachment: %w", err)
				}
				continue
			}
		}
		var inline int
		if a.Inline {
			inline = 1
		}
		if _, err := stmt.ExecContext(ctx, messageID, a.Filename, a.ContentType, a.SizeBytes, a.ContentID, inline, a.StoragePath, a.ProviderRemoteID); err != nil {
			return fmt.Errorf("insert attachment: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE messages SET has_attachments = ? WHERE id = ?`, showsAttachments(atts), messageID); err != nil {
		return fmt.Errorf("update has_attachments: %w", err)
	}

	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

// ReplaceAttachmentsInternal replaces a message's attachments. A nonempty
// provider ID unique in both lists keeps its download URL and, unless a new
// path is supplied, its cached file.
func (db *DB) ReplaceAttachmentsInternal(ctx context.Context, messageID int64, atts []AttachmentRow) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	type attachmentMatch struct {
		id               int64
		path             string
		checksum         sql.NullString
		incoming, stored int
	}
	matches := make(map[string]*attachmentMatch)
	for _, a := range atts {
		providerID := strings.TrimSpace(a.ProviderRemoteID)
		if providerID == "" {
			continue
		}
		if matches[providerID] == nil {
			matches[providerID] = &attachmentMatch{}
		}
		matches[providerID].incoming++
	}
	if len(matches) > 0 {
		rows, err := tx.QueryContext(ctx, `
			SELECT id, provider_remote_id, storage_path, sha256
			FROM attachments
			WHERE message_id = ? AND provider_remote_id != ''`, messageID)
		if err != nil {
			return fmt.Errorf("query existing attachments: %w", err)
		}
		for rows.Next() {
			var id int64
			var providerID, storagePath string
			var checksum sql.NullString
			if err := rows.Scan(&id, &providerID, &storagePath, &checksum); err != nil {
				rows.Close()
				return fmt.Errorf("scan existing attachment: %w", err)
			}
			if match := matches[strings.TrimSpace(providerID)]; match != nil {
				match.stored++
				match.id = id
				match.path = storagePath
				match.checksum = checksum
			}
		}
		if err := rows.Close(); err != nil {
			return fmt.Errorf("close existing attachments: %w", err)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read existing attachments: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE message_id = ?`, messageID); err != nil {
		return fmt.Errorf("delete attachments: %w", err)
	}
	if len(atts) > 0 {
		stmt, err := tx.PrepareContext(ctx,
			`INSERT INTO attachments (id, message_id, filename, content_type, size_bytes, content_id, inline, storage_path, provider_remote_id, sha256)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("prepare: %w", err)
		}
		defer stmt.Close()
		for _, a := range atts {
			// A NULL id lets SQLite allocate a fresh download URL for every other file.
			var id any
			var checksum sql.NullString
			if match := matches[strings.TrimSpace(a.ProviderRemoteID)]; match != nil && match.incoming == 1 && match.stored == 1 {
				id = match.id
				if strings.TrimSpace(a.StoragePath) == "" {
					a.StoragePath = match.path
				}
				if match.path != "" && a.StoragePath == match.path {
					checksum = match.checksum
				}
			}
			if _, err := stmt.ExecContext(ctx, id, messageID, a.Filename, a.ContentType, a.SizeBytes, a.ContentID, boolInt(a.Inline), a.StoragePath, a.ProviderRemoteID, checksum); err != nil {
				return fmt.Errorf("insert attachment: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE messages SET has_attachments = ? WHERE id = ?`, showsAttachments(atts), messageID); err != nil {
		return fmt.Errorf("update has_attachments: %w", err)
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

// RemoveAttachedFiles removes a message's attachments once Outlook reports
// none. Outlook doesn't count what belongs to the body: images and other files
// shown in it, and an invitation sent as another version of the text. Opening
// the message stores those, and they stay for as long as the body does.
func (db *DB) RemoveAttachedFiles(ctx context.Context, messageID int64) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	// An invitation in the body has no ID at Outlook. One with an ID was
	// attached as a file.
	if _, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE message_id = ? AND inline = 0
		AND (content_type != 'text/calendar' OR provider_remote_id != '')`, messageID); err != nil {
		return fmt.Errorf("delete attached files: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `SELECT filename, content_type, inline FROM attachments WHERE message_id = ?`, messageID)
	if err != nil {
		return fmt.Errorf("query files in the body: %w", err)
	}
	defer rows.Close()
	var kept []AttachmentRow
	for rows.Next() {
		var a AttachmentRow
		if err := rows.Scan(&a.Filename, &a.ContentType, &a.Inline); err != nil {
			return fmt.Errorf("scan file in the body: %w", err)
		}
		kept = append(kept, a)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read files in the body: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE messages SET has_attachments = ? WHERE id = ?`, showsAttachments(kept), messageID); err != nil {
		return fmt.Errorf("update has_attachments: %w", err)
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

type AttachmentRow struct {
	Filename         string
	ContentType      string
	SizeBytes        int64
	ContentID        string
	Inline           bool
	StoragePath      string
	ProviderRemoteID string
}

func (db *DB) GetAttachmentsInternal(ctx context.Context, messageID int64) ([]models.Attachment, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT id, filename, content_type, size_bytes, content_id, inline, storage_path
		 FROM attachments WHERE message_id = ?`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var atts []models.Attachment
	for rows.Next() {
		var a models.Attachment
		var inline int
		if err := rows.Scan(&a.ID, &a.Filename, &a.ContentType, &a.SizeBytes, &a.ContentID, &inline, &a.StoragePath); err != nil {
			return nil, err
		}
		a.Inline = inline == 1
		atts = append(atts, a)
	}
	return atts, nil
}

type AttachmentFetchInfo struct {
	ID                   int64
	MessageID            int64
	AccountID            string
	AccountProvider      string
	ProviderMessageID    string
	ProviderAttachmentID string
	Filename             string
	ContentType          string
	ContentID            string
	SizeBytes            int64
	StoragePath          string
}

func (db *DB) GetAttachmentFetchInfo(ctx context.Context, attachmentID int64) (*AttachmentFetchInfo, error) {
	row := db.Read().QueryRowContext(ctx, `
		SELECT att.id, att.message_id, m.account_id, a.provider, `+anyProviderCopyIDSQL("m")+`,
		       att.provider_remote_id, att.filename, att.content_type, COALESCE(att.content_id, ''), att.size_bytes, att.storage_path
		FROM attachments att
		JOIN messages m ON att.message_id = m.id
		JOIN accounts a ON m.account_id = a.id
		WHERE att.id = ?`, attachmentID,
	)
	return scanAttachmentFetchInfo(row)
}

func (db *DB) GetAttachmentFetchInfoForUser(ctx context.Context, attachmentID int64, userID string) (*AttachmentFetchInfo, error) {
	row := db.Read().QueryRowContext(ctx, `
		SELECT att.id, att.message_id, m.account_id, a.provider, `+anyProviderCopyIDSQL("m")+`,
		       att.provider_remote_id, att.filename, att.content_type, COALESCE(att.content_id, ''), att.size_bytes, att.storage_path
		FROM attachments att
		JOIN messages m ON att.message_id = m.id
		JOIN accounts a ON m.account_id = a.id
		WHERE att.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`, attachmentID, userID,
	)
	return scanAttachmentFetchInfo(row)
}

// GetComposeAttachmentForUser returns one of the user's stored attachments
// that a message being written may send again: one of the message it answers
// or forwards (sourceMessageID, its local id), or one of the draft it was
// saved as (draftMessageID, the draft's Message-ID). Any other attachment is
// nil, as one the HTML of a quoted message named could be anybody's choice.
func (db *DB) GetComposeAttachmentForUser(ctx context.Context, attachmentID int64, userID string, sourceMessageID int64, draftMessageID string) (*AttachmentFetchInfo, error) {
	draft := mailmessage.NormalizeMessageID(draftMessageID)
	if sourceMessageID <= 0 && draft == "" {
		return nil, nil
	}
	row := db.Read().QueryRowContext(ctx, `
		SELECT att.id, att.message_id, m.account_id, a.provider, `+anyProviderCopyIDSQL("m")+`,
		       att.provider_remote_id, att.filename, att.content_type, COALESCE(att.content_id, ''), att.size_bytes, att.storage_path
		FROM attachments att
		JOIN messages m ON att.message_id = m.id
		JOIN accounts a ON m.account_id = a.id
		WHERE att.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
		  AND (m.id = ? OR (? != '' AND m.message_id_normalized = ?))`, attachmentID, userID, sourceMessageID, draft, draft,
	)
	return scanAttachmentFetchInfo(row)
}

func (db *DB) GetAttachmentFetchInfoByContentID(ctx context.Context, messageID int64, contentID string) (*AttachmentFetchInfo, error) {
	contentID = strings.Trim(strings.TrimSpace(contentID), "<>")
	if messageID == 0 || contentID == "" {
		return nil, nil
	}
	row := db.Read().QueryRowContext(ctx, `
		SELECT att.id, att.message_id, m.account_id, a.provider, `+anyProviderCopyIDSQL("m")+`,
		       att.provider_remote_id, att.filename, att.content_type, COALESCE(att.content_id, ''), att.size_bytes, att.storage_path
		FROM attachments att
		JOIN messages m ON att.message_id = m.id
		JOIN accounts a ON m.account_id = a.id
		WHERE att.message_id = ? AND COALESCE(att.content_id, '') = ?
		LIMIT 1`, messageID, contentID,
	)
	return scanAttachmentFetchInfo(row)
}

func (db *DB) GetAttachmentFetchInfoByContentIDForUser(ctx context.Context, messageID int64, contentID, userID string) (*AttachmentFetchInfo, error) {
	contentID = strings.Trim(strings.TrimSpace(contentID), "<>")
	if messageID == 0 || contentID == "" || strings.TrimSpace(userID) == "" {
		return nil, nil
	}
	row := db.Read().QueryRowContext(ctx, `
		SELECT att.id, att.message_id, m.account_id, a.provider, `+anyProviderCopyIDSQL("m")+`,
		       att.provider_remote_id, att.filename, att.content_type, COALESCE(att.content_id, ''), att.size_bytes, att.storage_path
		FROM attachments att
		JOIN messages m ON att.message_id = m.id
		JOIN accounts a ON m.account_id = a.id
		WHERE att.message_id = ? AND COALESCE(att.content_id, '') = ?
		  AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
		LIMIT 1`, messageID, contentID, userID,
	)
	return scanAttachmentFetchInfo(row)
}

type attachmentFetchInfoScanner interface {
	Scan(dest ...any) error
}

func scanAttachmentFetchInfo(row attachmentFetchInfoScanner) (*AttachmentFetchInfo, error) {
	var info AttachmentFetchInfo
	var providerMessageID, providerAttachmentID sql.NullString
	err := row.Scan(&info.ID, &info.MessageID, &info.AccountID, &info.AccountProvider, &providerMessageID,
		&providerAttachmentID, &info.Filename, &info.ContentType, &info.ContentID, &info.SizeBytes, &info.StoragePath)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query attachment fetch info: %w", err)
	}
	if providerMessageID.Valid {
		info.ProviderMessageID = providerMessageID.String
	}
	if providerAttachmentID.Valid {
		info.ProviderAttachmentID = providerAttachmentID.String
	}
	return &info, nil
}

func (db *DB) UpdateAttachmentStoragePathInternal(ctx context.Context, attachmentID int64, storagePath string) error {
	_, err := db.Write().ExecContext(ctx,
		`UPDATE attachments SET storage_path = ? WHERE id = ?`, strings.TrimSpace(storagePath), attachmentID)
	return err
}

// PublishOutlookAttachment saves a download only while its message and file
// still belong to the same mailbox. If another reader got there first, both
// use that reader's file. A removed attachment cannot be published.
func (db *DB) PublishOutlookAttachment(ctx context.Context, source BodyAttachmentSource, info *AttachmentFetchInfo, path string) (string, error) {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	current, err := bodyAttachmentSource(ctx, tx, info.MessageID, info.AccountID)
	if err != nil {
		return "", fmt.Errorf("check download source: %w", err)
	}
	if current != source {
		return "", ErrMessageMutationSuperseded
	}
	var stored string
	if err := tx.QueryRowContext(ctx, `SELECT storage_path FROM attachments
		WHERE id = ? AND message_id = ? AND provider_remote_id = ?`,
		info.ID, info.MessageID, info.ProviderAttachmentID).Scan(&stored); err != nil {
		return "", fmt.Errorf("check downloaded attachment: %w", err)
	}
	if stored != info.StoragePath {
		return stored, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE attachments SET storage_path = ?, sha256 = NULL WHERE id = ?`, path, info.ID); err != nil {
		return "", fmt.Errorf("save downloaded attachment: %w", err)
	}
	return path, tx.Commit()
}

func (db *DB) GetMessageBodyPaths(ctx context.Context, messageID int64) (textPath, htmlPath sql.NullString, err error) {
	err = db.Read().QueryRowContext(ctx,
		`SELECT body_text_path, body_html_path FROM messages WHERE id = ?`, messageID,
	).Scan(&textPath, &htmlPath)
	return
}

type MessageMutationInfo struct {
	GraphMailbox    string
	AccountID       string
	AccountProvider string
	FolderID        string
	FolderRemoteID  string
	RemoteUID       uint32
	// FolderRole is the folder's role as it acts: a shared mailbox's
	// folder has its role in that mailbox, so its Trash is Trash.
	FolderRole string
	// RemoteMessageID is the provider id of the message's copy in the
	// folder or, while the provider has not named that copy, of another copy
	// with the same content. A change to the folder's copy alone goes by
	// CopyID instead, or it would reach the other copy.
	RemoteMessageID string
	// CopyID is the provider id of the copy in the folder, or "" while the
	// provider has not named it, as with the Sent copy of mail just sent.
	CopyID string
	// FolderCopyIDs are further provider copies of the message in the same
	// folder, which a change made there reaches too.
	FolderCopyIDs []string
	// OtherCopyIDs are the message's other provider copies in a folder,
	// which a label change reaches too.
	OtherCopyIDs      []string
	InternetMessageID string
	ThreadID          string
	ProviderThreadID  string
	IsRead            bool
	IsStarred         bool
	FlagColor         keywords.FlagColor
}

// ForFolderCopy returns info for a change to the copy in its folder alone,
// such as a delete or a move. While the provider has not named that copy,
// RemoteMessageID is empty and the id it had, another copy's, is among
// OtherCopyIDs, so the change waits or looks the copy up and never reaches
// the other one. A Gmail message in several folders is one message with one
// id, so there the id is kept.
func (info MessageMutationInfo) ForFolderCopy() MessageMutationInfo {
	if info.CopyID != "" || info.RemoteMessageID == "" || info.AccountProvider == MessageMutationProviderGmail {
		return info
	}
	info.OtherCopyIDs = append([]string{info.RemoteMessageID}, info.OtherCopyIDs...)
	info.RemoteMessageID = ""
	return info
}

type ThreadMessageMutationInfo struct {
	MessageID int64
	MessageMutationInfo
	IsRead    bool
	IsStarred bool
}

func (db *DB) GetMessageMutationInfoInternal(ctx context.Context, messageID int64) (*MessageMutationInfo, error) {
	return db.getMessageMutationInfo(ctx, messageID, "", nil, "", false)
}

func (db *DB) GetMessageMutationInfoForUser(ctx context.Context, messageID int64, userID string) (*MessageMutationInfo, error) {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return nil, nil
	}
	return db.getMessageMutationInfo(ctx, messageID, "", nil, userID, false)
}

// GetMessageContentInfoInternal is GetMessageMutationInfoInternal for
// downloading a message: its RemoteMessageID is the copy the message's
// details came from.
func (db *DB) GetMessageContentInfoInternal(ctx context.Context, messageID int64) (*MessageMutationInfo, error) {
	info, err := db.GetMessageMutationInfoInternal(ctx, messageID)
	return db.withContentCopy(ctx, messageID, info, err)
}

// GetMessageContentInfoForUser is GetMessageContentInfoInternal for one of
// the user's messages.
func (db *DB) GetMessageContentInfoForUser(ctx context.Context, messageID int64, userID string) (*MessageMutationInfo, error) {
	info, err := db.GetMessageMutationInfoForUser(ctx, messageID, userID)
	return db.withContentCopy(ctx, messageID, info, err)
}

func (db *DB) withContentCopy(ctx context.Context, messageID int64, info *MessageMutationInfo, err error) (*MessageMutationInfo, error) {
	if err != nil || info == nil {
		return info, err
	}
	if err := db.Read().QueryRowContext(ctx, `SELECT `+anyProviderCopyIDSQL("m")+` FROM messages m WHERE m.id = ?`, messageID).Scan(&info.RemoteMessageID); err != nil {
		return nil, fmt.Errorf("query content copy: %w", err)
	}
	return info, nil
}

func (db *DB) GetMessageMutationInfoForFolder(ctx context.Context, messageID int64, folderID string) (*MessageMutationInfo, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return db.GetMessageMutationInfoInternal(ctx, messageID)
	}

	info, err := db.getMessageMutationInfo(ctx, messageID, "mfs.folder_id = ?", []any{folderID}, "", false)
	if err != nil || info != nil {
		return info, err
	}

	if isUnifiedFolderID(folderID) && folderID != "starred" && folderID != "scheduled" {
		rolePredicate, roleArgs := unifiedFolderRolePredicate("f", folderID)
		info, err = db.getMessageMutationInfo(ctx, messageID, rolePredicate, roleArgs, "", false)
		if err != nil || info != nil {
			return info, err
		}
	}

	return db.GetMessageMutationInfoInternal(ctx, messageID)
}

func (db *DB) GetMessageMutationInfoForFolderForUser(ctx context.Context, messageID int64, folderID, userID string) (*MessageMutationInfo, error) {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return nil, nil
	}
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return db.GetMessageMutationInfoForUser(ctx, messageID, userID)
	}

	info, err := db.getMessageMutationInfo(ctx, messageID, "mfs.folder_id = ?", []any{folderID}, userID, false)
	if err != nil || info != nil {
		return info, err
	}

	if isUnifiedFolderID(folderID) && folderID != "starred" && folderID != "scheduled" {
		rolePredicate, roleArgs := unifiedFolderRolePredicate("f", folderID)
		info, err = db.getMessageMutationInfo(ctx, messageID, rolePredicate, roleArgs, userID, false)
		if err != nil || info != nil {
			return info, err
		}
	}

	return db.GetMessageMutationInfoForUser(ctx, messageID, userID)
}

func (db *DB) GetMessageMutationInfoInFolder(ctx context.Context, messageID int64, folderID string) (*MessageMutationInfo, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return nil, nil
	}
	return db.getMessageMutationInfo(ctx, messageID, "mfs.folder_id = ?", []any{folderID}, "", false)
}

func (db *DB) GetMessageMutationInfoIncludingDeletedInFolder(ctx context.Context, messageID int64, folderID string) (*MessageMutationInfo, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return nil, nil
	}
	return db.getMessageMutationInfo(ctx, messageID, "mfs.folder_id = ?", []any{folderID}, "", true)
}

func (db *DB) getMessageMutationInfo(ctx context.Context, messageID int64, folderPredicate string, folderArgs []any, userID string, includeDeleted bool) (*MessageMutationInfo, error) {
	var info MessageMutationInfo
	var remoteUID sql.NullInt64
	var role, folderMailbox string
	var remoteMessageID, internetMessageID, threadID, providerThreadID sql.NullString
	var isRead, isStarred int

	query := `SELECT m.graph_mailbox, f.shared_mailbox, m.account_id, a.provider, mfs.folder_id, f.remote_id, mfs.remote_uid, ` + effectiveFolderRoleSQL("f") + `,
	                 ` + stateOrAnyProviderCopyIDSQL("mfs", "m") + `, ` + providerCopyIDSQL("mfs") + `, m.internet_message_id, m.thread_id, m.provider_thread_id,
	                 mfs.is_read, mfs.is_starred, ` + flagColorSQL("mfs", "a.provider") + `
			  FROM messages m
			  JOIN accounts a ON m.account_id = a.id
			  JOIN message_folder_state mfs ON m.id = mfs.message_id
			  JOIN folders f ON mfs.folder_id = f.id
			  WHERE m.id = ?`
	args := []any{messageID}
	if userID != "" {
		query += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
		args = append(args, userID)
	}
	if !includeDeleted {
		query += ` AND mfs.is_deleted = 0`
	}
	if strings.TrimSpace(folderPredicate) != "" {
		query += ` AND (` + folderPredicate + `)`
		args = append(args, folderArgs...)
	}
	query += ` ORDER BY
			CASE WHEN mfs.remote_uid IS NOT NULL AND mfs.remote_uid > 0 THEN 0 ELSE 1 END,
			CASE f.role WHEN 'inbox' THEN 0 WHEN 'junk' THEN 1 WHEN 'spam' THEN 1 ELSE 2 END
		  LIMIT 1`

	err := db.Read().QueryRowContext(ctx,
		query, args...,
	).Scan(&info.GraphMailbox, &folderMailbox, &info.AccountID, &info.AccountProvider, &info.FolderID, &info.FolderRemoteID, &remoteUID, &role,
		&remoteMessageID, &info.CopyID, &internetMessageID, &threadID, &providerThreadID, &isRead, &isStarred, &info.FlagColor)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("query mutation info: %w", err)
	}

	if info.AccountProvider == providers.ProviderOutlook {
		// A Sent copy Outlook has not named yet has no id to compare. A change
		// to it looks the copy up in this mailbox.
		box := info.GraphMailbox
		if id := strings.TrimSpace(remoteMessageID.String); id != "" {
			box, _ = providers.GraphObject(id)
		}
		if info.GraphMailbox != box || box != folderMailbox {
			return nil, errors.New("Outlook message identity does not match the mailbox")
		}
		if box != "" {
			if active, err := db.OutlookSenderMailbox(ctx, info.AccountID, box); err != nil || active != box {
				return nil, errors.New("shared mailbox unavailable")
			}
		}
	}
	info.FolderRole = role
	if remoteUID.Valid {
		info.RemoteUID = uint32(remoteUID.Int64)
	}
	if remoteMessageID.Valid {
		info.RemoteMessageID = remoteMessageID.String
	}
	if internetMessageID.Valid {
		info.InternetMessageID = internetMessageID.String
	}
	if threadID.Valid {
		info.ThreadID = threadID.String
	}
	if providerThreadID.Valid {
		info.ProviderThreadID = providerThreadID.String
	}
	info.IsRead = isRead == 1
	info.IsStarred = isStarred == 1
	if info.FolderCopyIDs, err = folderCopyIDs(ctx, db.Read(), messageID, info.FolderID); err != nil {
		return nil, err
	}
	if info.OtherCopyIDs, err = otherLiveCopyIDs(ctx, db.Read(), messageID, info.RemoteMessageID); err != nil {
		return nil, err
	}
	return &info, nil
}

func (db *DB) GetThreadMutationInfos(ctx context.Context, accountID, threadID string) ([]ThreadMessageMutationInfo, error) {
	return db.getThreadMutationInfos(ctx, accountID, threadID, "", nil, "")
}

func (db *DB) GetThreadMutationInfosForUser(ctx context.Context, accountID, threadID, userID string) ([]ThreadMessageMutationInfo, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	return db.getThreadMutationInfos(ctx, accountID, threadID, "", nil, userID)
}

func (db *DB) GetThreadMutationInfosInFolder(ctx context.Context, accountID, threadID, folderID string) ([]ThreadMessageMutationInfo, error) {
	if strings.TrimSpace(folderID) == "" {
		return db.GetThreadMutationInfos(ctx, accountID, threadID)
	}
	return db.getThreadMutationInfos(ctx, accountID, threadID, "mfs.folder_id = ?", []any{folderID}, "")
}

func (db *DB) GetThreadMutationInfosForFolder(ctx context.Context, accountID, threadID, folderID string) ([]ThreadMessageMutationInfo, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return db.GetThreadMutationInfos(ctx, accountID, threadID)
	}

	infos, err := db.GetThreadMutationInfosInFolder(ctx, accountID, threadID, folderID)
	if err != nil || len(infos) > 0 {
		return infos, err
	}

	if isUnifiedFolderID(folderID) && folderID != "starred" && folderID != "scheduled" {
		rolePredicate, roleArgs := unifiedFolderRolePredicate("f", folderID)
		return db.getThreadMutationInfos(ctx, accountID, threadID, rolePredicate, roleArgs, "")
	}
	return infos, nil
}

func (db *DB) GetThreadMutationInfosForFolderForUser(ctx context.Context, accountID, threadID, folderID, userID string) ([]ThreadMessageMutationInfo, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, nil
	}
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return db.GetThreadMutationInfosForUser(ctx, accountID, threadID, userID)
	}

	infos, err := db.getThreadMutationInfos(ctx, accountID, threadID, "mfs.folder_id = ?", []any{folderID}, userID)
	if err != nil || len(infos) > 0 {
		return infos, err
	}

	if isUnifiedFolderID(folderID) && folderID != "starred" && folderID != "scheduled" {
		rolePredicate, roleArgs := unifiedFolderRolePredicate("f", folderID)
		return db.getThreadMutationInfos(ctx, accountID, threadID, rolePredicate, roleArgs, userID)
	}
	return infos, nil
}

func (db *DB) getThreadMutationInfos(ctx context.Context, accountID, threadID, folderPredicate string, folderArgs []any, userID string) ([]ThreadMessageMutationInfo, error) {
	if threadID == "" {
		return nil, nil
	}

	query := `SELECT m.id, m.graph_mailbox, m.account_id, a.provider, mfs.folder_id, f.remote_id, mfs.remote_uid, ` + effectiveFolderRoleSQL("f") + `,
	                 ` + stateOrAnyProviderCopyIDSQL("mfs", "m") + `, ` + providerCopyIDSQL("mfs") + `, m.internet_message_id, m.provider_thread_id,
	                 mfs.is_read, mfs.is_starred, ` + flagColorSQL("mfs", "a.provider") + `
			 FROM messages m
			 JOIN accounts a ON m.account_id = a.id
		 JOIN message_folder_state mfs ON m.id = mfs.message_id
		 JOIN folders f ON mfs.folder_id = f.id
		 WHERE m.account_id = ? AND m.thread_id = ? AND mfs.is_deleted = 0`
	args := []any{accountID, threadID}
	if userID != "" {
		query += ` AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`
		args = append(args, userID)
	}
	if strings.TrimSpace(folderPredicate) != "" {
		query += ` AND (` + folderPredicate + `)`
		args = append(args, folderArgs...)
	} else {
		// What is done to the whole conversation leaves out what it doesn't
		// show: mail in a shared mailbox the user turned off.
		query += ` AND ` + sharedMailboxOnSQL("f")
	}
	query += ` ORDER BY m.date_received ASC, m.id ASC`

	rows, err := db.Read().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var infos []ThreadMessageMutationInfo
	for rows.Next() {
		var info ThreadMessageMutationInfo
		var remoteUID sql.NullInt64
		var remoteMessageID, internetMessageID, providerThreadID sql.NullString
		var isRead, isStarred int
		if err := rows.Scan(&info.MessageID, &info.GraphMailbox, &info.AccountID, &info.AccountProvider, &info.FolderID, &info.FolderRemoteID, &remoteUID, &info.FolderRole, &remoteMessageID, &info.CopyID, &internetMessageID, &providerThreadID, &isRead, &isStarred, &info.FlagColor); err != nil {
			return nil, err
		}
		if remoteUID.Valid {
			info.RemoteUID = uint32(remoteUID.Int64)
		}
		if remoteMessageID.Valid {
			info.RemoteMessageID = remoteMessageID.String
		}
		if internetMessageID.Valid {
			info.InternetMessageID = internetMessageID.String
		}
		if providerThreadID.Valid {
			info.ProviderThreadID = providerThreadID.String
		}
		info.ThreadID = threadID
		info.IsRead = isRead == 1
		info.IsStarred = isStarred == 1
		infos = append(infos, info)
	}
	return infos, rows.Err()
}

// SetMessageProviderMessageID records a provider id found or assigned for a
// message without knowing its folder. Its folder states that have no id take
// it; a message with a single copy, such as a draft saved again, has that
// copy's id replaced. Other copies keep theirs.
func (db *DB) SetMessageProviderMessageID(ctx context.Context, messageID int64, providerMessageID string) error {
	providerMessageID = strings.TrimSpace(providerMessageID)
	if providerMessageID == "" {
		return nil
	}
	_, err := db.Write().ExecContext(ctx, `
		UPDATE message_folder_state SET remote_message_id = ?
		WHERE message_id = ? AND (COALESCE(remote_message_id, '') = '' OR (
			SELECT COUNT(DISTINCT copies.remote_message_id) FROM message_folder_state copies
			WHERE copies.message_id = message_folder_state.message_id AND COALESCE(copies.remote_message_id, '') != ''
		) = 1)`, providerMessageID, messageID)
	return err
}

// SetFolderCopyProviderID records the provider id found for the copy of a
// message in one folder. Its copies in other folders keep theirs, and so does
// this one when it already has an id.
func (db *DB) SetFolderCopyProviderID(ctx context.Context, messageID int64, folderID, providerMessageID string) error {
	_, err := db.Write().ExecContext(ctx, `UPDATE message_folder_state SET remote_message_id = ? WHERE message_id = ? AND folder_id = ? AND COALESCE(remote_message_id, '') = ''`,
		strings.TrimSpace(providerMessageID), messageID, folderID)
	return err
}

// ReplaceProviderMessageID gives the copy of a message with one provider id
// the new id a provider assigned it.
func (db *DB) ReplaceProviderMessageID(ctx context.Context, messageID int64, previousID, providerMessageID string) error {
	previousID = strings.TrimSpace(previousID)
	providerMessageID = strings.TrimSpace(providerMessageID)
	if providerMessageID == "" {
		return nil
	}
	if previousID == "" {
		return db.SetMessageProviderMessageID(ctx, messageID, providerMessageID)
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE message_folder_state SET remote_message_id = ? WHERE message_id = ? AND remote_message_id = ?`,
		providerMessageID, messageID, previousID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE OR IGNORE message_label_copies SET remote_message_id = ? WHERE message_id = ? AND remote_message_id = ?`,
		providerMessageID, messageID, previousID); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) ThreadHasUnread(ctx context.Context, accountID, threadID string) (bool, error) {
	if threadID == "" {
		return false, nil
	}
	var hasUnread int
	err := db.Read().QueryRowContext(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM messages m
			JOIN message_folder_state mfs ON m.id = mfs.message_id
			WHERE m.account_id = ? AND m.thread_id = ? AND mfs.is_deleted = 0 AND mfs.is_read = 0
		)`, accountID, threadID,
	).Scan(&hasUnread)
	return hasUnread == 1, err
}

func (db *DB) SetMessageRead(ctx context.Context, messageID int64, isRead bool) error {
	folderIDs, _ := db.messageFolderIDs(ctx, messageID)
	_, err := db.Write().ExecContext(ctx,
		`UPDATE message_folder_state SET is_read = ? WHERE message_id = ?`,
		isRead, messageID)
	if err != nil {
		return err
	}

	for _, folderID := range folderIDs {
		db.RefreshFolderUnreadCount(ctx, folderID)
	}
	return nil
}

func (db *DB) messageFolderIDs(ctx context.Context, messageID int64) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `SELECT DISTINCT folder_id FROM message_folder_state WHERE message_id = ?`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var folderIDs []string
	for rows.Next() {
		var folderID string
		if err := rows.Scan(&folderID); err != nil {
			return nil, err
		}
		folderIDs = append(folderIDs, folderID)
	}
	return folderIDs, rows.Err()
}

func (db *DB) SetThreadRead(ctx context.Context, accountID, threadID string, isRead bool) error {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT DISTINCT mfs.folder_id
		 FROM messages m
		 JOIN message_folder_state mfs ON m.id = mfs.message_id
		 WHERE m.account_id = ? AND m.thread_id = ? AND mfs.is_deleted = 0`, accountID, threadID)
	if err != nil {
		return err
	}
	defer rows.Close()

	var folderIDs []string
	for rows.Next() {
		var folderID string
		if err := rows.Scan(&folderID); err != nil {
			return err
		}
		folderIDs = append(folderIDs, folderID)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	_, err = db.Write().ExecContext(ctx,
		`UPDATE message_folder_state
		 SET is_read = ?
		 WHERE is_deleted = 0 AND message_id IN (SELECT id FROM messages WHERE account_id = ? AND thread_id = ?)`,
		isRead, accountID, threadID)
	if err != nil {
		return err
	}
	for _, folderID := range folderIDs {
		db.RefreshFolderUnreadCount(ctx, folderID)
	}
	return nil
}

func (db *DB) SetMessageStarred(ctx context.Context, messageID int64, isStarred bool) error {
	folderIDs, _ := db.messageFolderIDs(ctx, messageID)
	_, err := db.Write().ExecContext(ctx,
		`UPDATE message_folder_state SET is_starred = ? WHERE message_id = ?`,
		isStarred, messageID)
	if err != nil {
		return err
	}
	for _, folderID := range folderIDs {
		if err := db.RefreshFolderThreadState(ctx, folderID); err != nil {
			return err
		}
	}
	return err
}

func (db *DB) MarkMessageDeleted(ctx context.Context, messageID int64) error {
	folderIDs, _ := db.messageFolderIDs(ctx, messageID)
	_, err := db.Write().ExecContext(ctx,
		`UPDATE message_folder_state SET is_deleted = 1 WHERE message_id = ?`,
		messageID)
	if err != nil {
		return err
	}

	for _, folderID := range folderIDs {
		db.RefreshFolderUnreadCount(ctx, folderID)
	}
	return nil
}

func (db *DB) RemoveMessageFromFolder(ctx context.Context, messageID int64, folderID string) error {
	_, err := db.Write().ExecContext(ctx,
		`DELETE FROM message_folder_state WHERE message_id = ? AND folder_id = ?`,
		messageID, folderID)
	if err != nil {
		return err
	}
	db.RefreshFolderUnreadCount(ctx, folderID)
	return nil
}

func (db *DB) AddMessageToFolder(ctx context.Context, messageID int64, folderID string, remoteUID uint32, isRead, isStarred bool) error {
	if remoteUID == 0 {
		return db.AddMessageToFolderWithoutRemoteUID(ctx, messageID, folderID, isRead, isStarred)
	}
	_, err := db.Write().ExecContext(ctx,
		`DELETE FROM message_folder_state WHERE folder_id = ? AND remote_uid = ? AND message_id != ?`,
		folderID, remoteUID, messageID)
	if err != nil {
		return err
	}
	_, err = db.Write().ExecContext(ctx,
		`INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read, is_starred, is_flagged, is_draft, is_deleted, synced_at)
		 VALUES (?, ?, ?, ?, ?, 0, 0, 0, ?)
		 ON CONFLICT(message_id, folder_id) DO UPDATE SET
			remote_keywords = CASE WHEN message_folder_state.remote_uid = excluded.remote_uid THEN message_folder_state.remote_keywords END,
			remote_uid = excluded.remote_uid`,
		messageID, folderID, remoteUID, isRead, isStarred, time.Now().UTC())
	if err != nil {
		return err
	}
	db.RefreshFolderUnreadCount(ctx, folderID)
	return nil
}

func (db *DB) AddMessageToFolderWithoutRemoteUID(ctx context.Context, messageID int64, folderID string, isRead, isStarred bool) error {
	_, err := db.Write().ExecContext(ctx,
		`INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read, is_starred, is_flagged, is_draft, is_deleted, synced_at)
		 VALUES (?, ?, NULL, ?, ?, 0, 0, 0, ?)
		 ON CONFLICT(message_id, folder_id) DO UPDATE SET
			remote_uid = NULL,
			remote_keywords = NULL,
			is_read = excluded.is_read,
			is_starred = excluded.is_starred,
			is_deleted = 0,
			synced_at = excluded.synced_at`,
		messageID, folderID, isRead, isStarred, time.Now().UTC())
	if err != nil {
		return err
	}
	db.RefreshFolderUnreadCount(ctx, folderID)
	return nil
}

func (db *DB) SetMessageFolderRemoteUID(ctx context.Context, messageID int64, folderID string, remoteUID uint32) error {
	if messageID == 0 || strings.TrimSpace(folderID) == "" || remoteUID == 0 {
		return fmt.Errorf("message, folder, and remote uid are required")
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setMessageFolderRemoteUIDTx(ctx, tx, messageID, folderID, remoteUID); err != nil {
		return err
	}
	return tx.Commit()
}

func setMessageFolderRemoteUIDTx(ctx context.Context, tx *sql.Tx, messageID int64, folderID string, remoteUID uint32) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM message_folder_state
		WHERE folder_id = ? AND remote_uid = ? AND message_id != ?`, folderID, remoteUID, messageID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE message_folder_state
		SET remote_keywords = CASE WHEN remote_uid = ? THEN remote_keywords END, remote_uid = ?, synced_at = ?
		WHERE message_id = ? AND folder_id = ?`, remoteUID, remoteUID, time.Now().UTC(), messageID, folderID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (db *DB) SyncGmailInboxMembership(ctx context.Context, messageID int64, accountID string, labelIDs []string) error {
	accountID = strings.TrimSpace(accountID)
	if messageID == 0 || accountID == "" {
		return nil
	}
	inboxFolderID, _, err := db.GetFolderIDByRole(ctx, accountID, "inbox")
	if err != nil || inboxFolderID == "" {
		return err
	}

	hasInbox := false
	isRead := true
	isStarred := false
	for _, labelID := range labelIDs {
		switch strings.ToUpper(strings.TrimSpace(labelID)) {
		case "INBOX":
			hasInbox = true
		case "UNREAD":
			isRead = false
		case "STARRED":
			isStarred = true
		}
	}

	if hasInbox {
		_, err = db.Write().ExecContext(ctx,
			`INSERT INTO message_folder_state (message_id, folder_id, remote_uid, is_read, is_starred, is_flagged, is_draft, is_deleted, synced_at)
			 VALUES (?, ?, NULL, ?, ?, 0, 0, 0, ?)
			 ON CONFLICT(message_id, folder_id) DO UPDATE SET
				is_read = excluded.is_read,
				is_starred = excluded.is_starred,
				is_deleted = 0,
				synced_at = excluded.synced_at`,
			messageID, inboxFolderID, boolInt(isRead), boolInt(isStarred), time.Now().UTC())
	} else {
		_, err = db.Write().ExecContext(ctx,
			`DELETE FROM message_folder_state
			 WHERE message_id = ? AND folder_id = ? AND remote_uid IS NULL`,
			messageID, inboxFolderID)
	}
	if err != nil {
		return err
	}
	_, err = db.RefreshFolderUnreadCount(ctx, inboxFolderID)
	return err
}

type FolderSyncInfo struct {
	GraphInbox            bool
	GraphMailbox          string
	ID                    string
	AccountID             string
	RemoteID              string
	ProviderRemoteID      string
	Role                  string
	UIDValidity           uint32
	HighestSeenUID        uint32
	HighestModSeq         uint64
	LastFullSyncAt        sqliteNullTime
	LastIncrementalAt     sqliteNullTime
	SyncCursor            string
	SyncProgressCurrent   int
	SyncProgressStartedAt sqliteNullTime
	TotalCount            int
	// UIDNext is the server's UIDNEXT when the folder last synced in full,
	// zero when unknown. A poll compares it with the server's current STATUS.
	UIDNext                         uint32
	ProviderCountDriftFirstSeenAt   sqliteNullTime
	ProviderCountDriftLastSeenAt    sqliteNullTime
	ProviderCountDriftLocalCount    int
	ProviderCountDriftRemoteCount   int
	ProviderCountDriftCursor        string
	ProviderCountDriftConfirmations int
	// Name is the folder's own name, without the folders it's in.
	Name string
}

func (db *DB) GetSetting(ctx context.Context, userID string, key string) (string, error) {
	var value string
	err := db.Read().QueryRowContext(ctx,
		`SELECT value FROM app_settings WHERE user_id = ? AND key = ?`, userID, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return value, err
}

func (db *DB) SetSetting(ctx context.Context, userID string, key, value string) error {
	_, err := db.Write().ExecContext(ctx,
		`INSERT OR REPLACE INTO app_settings (key, user_id, value, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP)`, key, userID, value)
	return err
}

// DefaultIdleFolderRoles are the folders watched in real time for accounts
// whose owner has not chosen any. New mail lands in the Inbox; Sent also
// changes when mail is sent from other devices. Drafts change mostly through
// Gofer itself, and periodic polling covers them.
var DefaultIdleFolderRoles = []string{"inbox", "sent"}

func defaultIdleRoleSet() map[string]bool {
	roles := make(map[string]bool, len(DefaultIdleFolderRoles))
	for _, role := range DefaultIdleFolderRoles {
		roles[role] = true
	}
	return roles
}

func (db *DB) GetSyncInterval(ctx context.Context, userID string) int {
	val, err := db.GetSetting(ctx, userID, "sync_interval_minutes")
	if err != nil || val == "" {
		return 5
	}
	n, err := strconv.Atoi(val)
	if err != nil || n < 1 {
		return 5
	}
	return n
}

func (db *DB) GetIdleFoldersForAccount(ctx context.Context, userID string, accountID string) map[string]bool {
	val, err := db.GetSetting(ctx, userID, "idle_folders")
	if err != nil || val == "" {
		return defaultIdleRoleSet()
	}
	if val == "none" {
		return map[string]bool{}
	}

	var perAccount map[string][]string
	if err := json.Unmarshal([]byte(val), &perAccount); err == nil {
		roles := perAccount[accountID]
		if roles == nil {
			return defaultIdleRoleSet()
		}
		if len(roles) == 1 && roles[0] == "none" {
			return map[string]bool{}
		}
		result := make(map[string]bool)
		for _, role := range roles {
			if role != "" {
				result[role] = true
			}
		}
		return result
	}

	result := make(map[string]bool)
	for _, role := range strings.Split(val, ",") {
		role = strings.TrimSpace(role)
		if role != "" {
			result[role] = true
		}
	}
	return result
}

func (db *DB) GetIdleFolderIDsForAccount(ctx context.Context, userID string, accountID string) map[string]bool {
	val, err := db.GetSetting(ctx, userID, "idle_folders")
	if err != nil || val == "" {
		return db.idleFolderIDsForRoles(ctx, accountID, DefaultIdleFolderRoles)
	}
	if val == "none" {
		return map[string]bool{}
	}

	var perAccount map[string][]string
	if err := json.Unmarshal([]byte(val), &perAccount); err == nil {
		entries := perAccount[accountID]
		if entries == nil {
			return db.idleFolderIDsForRoles(ctx, accountID, DefaultIdleFolderRoles)
		}
		if len(entries) == 1 && entries[0] == "none" {
			return map[string]bool{}
		}
		return db.idleFolderIDsFromEntries(ctx, accountID, entries)
	}

	return db.idleFolderIDsFromEntries(ctx, accountID, strings.Split(val, ","))
}

func (db *DB) idleFolderIDsForRoles(ctx context.Context, accountID string, roles []string) map[string]bool {
	return db.idleFolderIDsFromEntries(ctx, accountID, roles)
}

func (db *DB) idleFolderIDsFromEntries(ctx context.Context, accountID string, entries []string) map[string]bool {
	folders, err := db.GetFoldersForAccount(ctx, accountID)
	if err != nil {
		return map[string]bool{}
	}
	folderIDs := make(map[string]bool, len(folders))
	folderIDsByRole := make(map[string][]string)
	for _, folder := range folders {
		// A shared Outlook mailbox is checked through Outlook on its own
		// schedule and can't be watched with IDLE.
		if folder.GraphMailbox != "" {
			continue
		}
		folderIDs[folder.ID] = true
		folderIDsByRole[folder.Role] = append(folderIDsByRole[folder.Role], folder.ID)
	}

	result := make(map[string]bool)
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" || entry == "none" {
			continue
		}
		if folderIDs[entry] {
			result[entry] = true
			continue
		}
		for _, folderID := range folderIDsByRole[entry] {
			result[folderID] = true
		}
	}
	return result
}

func (db *DB) SetIdleFoldersAll(ctx context.Context, userID string, perAccount map[string][]string) error {
	perAccount = normalizeIdleFolderEntriesAll(perAccount)
	val, err := json.Marshal(perAccount)
	if err != nil {
		return err
	}
	return db.SetSetting(ctx, userID, "idle_folders", string(val))
}

func normalizeIdleFolderEntriesAll(perAccount map[string][]string) map[string][]string {
	normalized := make(map[string][]string, len(perAccount))
	for accountID, entries := range perAccount {
		accountID = strings.TrimSpace(accountID)
		if accountID == "" {
			continue
		}
		seen := make(map[string]bool, len(entries))
		out := make([]string, 0, len(entries))
		for _, entry := range entries {
			entry = strings.TrimSpace(entry)
			if entry == "" || entry == "none" || seen[entry] {
				continue
			}
			seen[entry] = true
			out = append(out, entry)
		}
		if len(out) == 0 {
			out = []string{"none"}
		}
		normalized[accountID] = out
	}
	return normalized
}

// GetUISettings is userID's settings, with Gofer's built-in values for the
// ones they never saved, and, when ctx records it, what their policies set
// for their preferences.
func (db *DB) GetUISettings(ctx context.Context, userID string) map[string]string {
	settings := db.getStoredUISettings(ctx, userID)
	// The settings as saved are read again only when a default needs them,
	// to tell the person's own choices from built-in values.
	if policy, ok := PreferencePolicyFrom(ctx); ok && len(policy.Defaults)+len(policy.Locked) > 0 {
		stored := map[string]string{}
		if len(policy.Defaults) > 0 {
			stored = db.rawUISettings(ctx, userID)
		}
		ApplyPreferencePolicy(settings, stored, policy)
	}
	db.addVirtualFolderAppearances(ctx, userID, settings)
	db.addUnifiedTagAppearances(ctx, userID, settings)
	return settings
}

// rawUISettings is userID's settings as saved, without built-in values.
func (db *DB) rawUISettings(ctx context.Context, userID string) map[string]string {
	val, err := db.GetSetting(ctx, userID, "ui_settings")
	stored := map[string]string{}
	if err == nil && val != "" {
		_ = json.Unmarshal([]byte(val), &stored)
	}
	return stored
}

func (db *DB) getStoredUISettings(ctx context.Context, userID string) map[string]string {
	val, err := db.GetSetting(ctx, userID, "ui_settings")
	if err != nil || val == "" {
		return defaultUISettings()
	}
	var settings map[string]string
	if err := json.Unmarshal([]byte(val), &settings); err != nil {
		return defaultUISettings()
	}
	if settings["default_compose_view"] != "" {
		if settings["default_new_compose_view"] == "" {
			settings["default_new_compose_view"] = settings["default_compose_view"]
		}
		if settings["default_reply_compose_view"] == "" {
			settings["default_reply_compose_view"] = settings["default_compose_view"]
		}
	}
	for k, v := range defaultUISettings() {
		if settings[k] == "" {
			settings[k] = v
		}
	}
	return settings
}

func (db *DB) SetUISettings(ctx context.Context, userID string, settings map[string]string) error {
	val, err := json.Marshal(settings)
	if err != nil {
		return err
	}
	return db.SetSetting(ctx, userID, "ui_settings", string(val))
}

// MaxUISettingsBytes is the most one person's UI settings may take, as stored.
// It leaves plenty of room for a full list of Custom themes and columns and
// collapsed folders of their own for many hundreds of folders.
const MaxUISettingsBytes = 1 << 20

// ErrUISettingsTooLarge is a change that would take someone's UI settings over
// MaxUISettingsBytes. Every page loads them, so they can't grow without end.
var ErrUISettingsTooLarge = errors.New("the settings are too large to save")

// MergeUISettings serializes partial updates in the writer transaction so
// simultaneous requests cannot overwrite each other's unrelated preferences.
// One that would make the settings too large is ErrUISettingsTooLarge and
// changes nothing.
func (db *DB) MergeUISettings(ctx context.Context, userID string, updates map[string]string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var value string
	err = tx.QueryRowContext(ctx, `SELECT value FROM app_settings WHERE user_id = ? AND key = 'ui_settings'`, userID).Scan(&value)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	current := defaultUISettings()
	var stored map[string]string
	if value != "" && json.Unmarshal([]byte(value), &stored) == nil {
		for key, value := range stored {
			current[key] = value
		}
	}
	if legacy := current["default_compose_view"]; legacy != "" {
		if stored["default_new_compose_view"] == "" {
			current["default_new_compose_view"] = legacy
		}
		if stored["default_reply_compose_view"] == "" {
			current["default_reply_compose_view"] = legacy
		}
	}
	// Match GetUISettings: an empty stored preference resolves to its default
	// before applying this request's explicit updates.
	for key, value := range defaultUISettings() {
		if current[key] == "" {
			current[key] = value
		}
	}
	keepPreferenceChanges(ctx, updates, current, stored)
	for key, value := range updates {
		current[key] = value
	}
	withChosenPreferences(current, updates)
	payload, err := json.Marshal(current)
	if err != nil {
		return err
	}
	// Settings already over the limit can still be made smaller.
	if len(payload) > MaxUISettingsBytes && len(payload) >= len(value) {
		return ErrUISettingsTooLarge
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO app_settings (key, user_id, value, updated_at) VALUES ('ui_settings', ?, ?, CURRENT_TIMESTAMP)`, userID, string(payload)); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) ListSignatures(ctx context.Context, userID string) ([]models.Signature, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT id, name, html_body, text_body, created_at, updated_at
		 FROM signatures WHERE user_id = ? ORDER BY name COLLATE NOCASE, created_at`, userID)
	if err != nil {
		return nil, fmt.Errorf("query signatures: %w", err)
	}
	defer rows.Close()

	var signatures []models.Signature
	for rows.Next() {
		var sig models.Signature
		if err := rows.Scan(&sig.ID, &sig.Name, &sig.HTMLBody, &sig.TextBody, &sig.CreatedAt, &sig.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan signature: %w", err)
		}
		signatures = append(signatures, sig)
	}
	return signatures, rows.Err()
}

func (db *DB) SaveSignature(ctx context.Context, userID string, sig models.Signature) (models.Signature, error) {
	return db.SaveSignatureGuarded(ctx, userID, sig, nil)
}

// SaveSignatureGuarded rechecks routed ownership after acquiring the writer
// and before commit. The shared repository uses the same operation without a guard.
func (db *DB) SaveSignatureGuarded(ctx context.Context, userID string, sig models.Signature, guard func(*sql.Tx) error) (models.Signature, error) {
	sig.Name = strings.TrimSpace(sig.Name)
	if sig.Name == "" {
		return models.Signature{}, fmt.Errorf("signature name is required")
	}
	if strings.TrimSpace(sig.HTMLBody) == "" && strings.TrimSpace(sig.TextBody) == "" {
		return models.Signature{}, fmt.Errorf("signature body is required")
	}
	if sig.ID == "" {
		sig.ID = "sig_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return models.Signature{}, err
	}
	defer tx.Rollback()
	if guard != nil {
		if err := guard(tx); err != nil {
			return models.Signature{}, err
		}
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO signatures (id, user_id, name, html_body, text_body)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			html_body = excluded.html_body,
			text_body = excluded.text_body,
			updated_at = CURRENT_TIMESTAMP
		 WHERE user_id = excluded.user_id`, sig.ID, userID, sig.Name, sig.HTMLBody, sig.TextBody)
	if err != nil {
		return models.Signature{}, fmt.Errorf("save signature: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return models.Signature{}, err
	}
	if rows == 0 {
		return models.Signature{}, sql.ErrNoRows
	}

	sig, err = signatureFromRow(tx.QueryRowContext(ctx, `SELECT id, name, html_body, text_body, created_at, updated_at
 FROM signatures WHERE user_id = ? AND id = ?`, userID, sig.ID))
	if err != nil {
		return models.Signature{}, err
	}
	if guard != nil {
		if err := guard(tx); err != nil {
			return models.Signature{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return models.Signature{}, err
	}
	return sig, nil
}

func (db *DB) GetSignature(ctx context.Context, userID, signatureID string) (models.Signature, error) {
	return signatureFromRow(db.Read().QueryRowContext(ctx,
		`SELECT id, name, html_body, text_body, created_at, updated_at
		 FROM signatures WHERE user_id = ? AND id = ?`, userID, signatureID))
}

func signatureFromRow(row *sql.Row) (models.Signature, error) {
	var sig models.Signature
	err := row.Scan(&sig.ID, &sig.Name, &sig.HTMLBody, &sig.TextBody, &sig.CreatedAt, &sig.UpdatedAt)
	return sig, err
}

func (db *DB) DeleteSignature(ctx context.Context, userID, signatureID string) error {
	return db.DeleteSignatureGuarded(ctx, userID, signatureID, nil)
}

func (db *DB) DeleteSignatureGuarded(ctx context.Context, userID, signatureID string, guard func(*sql.Tx) error) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM signatures WHERE user_id = ? AND id = ?`, userID, signatureID)
	if err != nil {
		return err
	}
	if affected, err := result.RowsAffected(); err != nil {
		return err
	} else if affected != 1 {
		return sql.ErrNoRows
	}
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) GetAccountSignatureSettings(ctx context.Context, userID, accountID string) (models.AccountSignatureSettings, error) {
	settings := models.AccountSignatureSettings{AccountID: accountID, ReplyPlacement: "before", ForwardPlacement: "before"}
	var newID, replyID, forwardID sql.NullString
	var replyPlacement, forwardPlacement string
	var newEnabled, replyEnabled, forwardEnabled int
	err := db.Read().QueryRowContext(ctx, `
		SELECT COALESCE(s.new_enabled, 0), s.new_signature_id,
		       COALESCE(s.reply_enabled, 0), s.reply_signature_id,
		       COALESCE(s.forward_enabled, 0), s.forward_signature_id,
		       COALESCE(s.reply_placement, 'before'), COALESCE(s.forward_placement, 'before')
		FROM accounts a
		LEFT JOIN account_signature_settings s ON s.account_id = a.id
		WHERE a.user_id = ? AND a.id = ?`, userID, accountID).
		Scan(&newEnabled, &newID, &replyEnabled, &replyID, &forwardEnabled, &forwardID, &replyPlacement, &forwardPlacement)
	if err != nil {
		return settings, err
	}
	settings.NewEnabled = newEnabled == 1
	settings.ReplyEnabled = replyEnabled == 1
	settings.ForwardEnabled = forwardEnabled == 1
	settings.NewSignatureID = nullStringValue(newID)
	settings.ReplySignatureID = nullStringValue(replyID)
	settings.ForwardSignatureID = nullStringValue(forwardID)
	settings.ReplyPlacement = normalizeSignaturePlacement(replyPlacement)
	settings.ForwardPlacement = normalizeSignaturePlacement(forwardPlacement)
	return settings, nil
}

func (db *DB) SaveAccountSignatureSettings(ctx context.Context, userID string, settings models.AccountSignatureSettings) error {
	return db.SaveAccountSignatureSettingsGuarded(ctx, userID, settings, nil)
}

func (db *DB) SaveAccountSignatureSettingsGuarded(ctx context.Context, userID string, settings models.AccountSignatureSettings, guard func(*sql.Tx) error) error {
	if settings.AccountID == "" {
		return fmt.Errorf("account id is required")
	}
	settings.NewSignatureID = strings.TrimSpace(settings.NewSignatureID)
	settings.ReplySignatureID = strings.TrimSpace(settings.ReplySignatureID)
	settings.ForwardSignatureID = strings.TrimSpace(settings.ForwardSignatureID)
	settings.ReplyPlacement = normalizeSignaturePlacement(settings.ReplyPlacement)
	settings.ForwardPlacement = normalizeSignaturePlacement(settings.ForwardPlacement)
	settings.NewEnabled = settings.NewEnabled && settings.NewSignatureID != ""
	settings.ReplyEnabled = settings.ReplyEnabled && settings.ReplySignatureID != ""
	settings.ForwardEnabled = settings.ForwardEnabled && settings.ForwardSignatureID != ""
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM accounts WHERE user_id = ? AND id = ?`, userID, settings.AccountID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return sql.ErrNoRows
	}
	for _, signatureID := range []string{settings.NewSignatureID, settings.ReplySignatureID, settings.ForwardSignatureID} {
		signatureID = strings.TrimSpace(signatureID)
		if signatureID == "" {
			continue
		}
		var owned int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM signatures WHERE user_id = ? AND id = ?`, userID, signatureID).Scan(&owned); err != nil {
			return err
		}
		if owned == 0 {
			return sql.ErrNoRows
		}
	}

	normalizeSignatureID := func(id string, enabled bool) any {
		id = strings.TrimSpace(id)
		if !enabled || id == "" {
			return nil
		}
		return id
	}
	result, err := tx.ExecContext(ctx, `
		INSERT INTO account_signature_settings (
			account_id, new_signature_id, reply_signature_id, forward_signature_id,
			new_enabled, reply_enabled, forward_enabled, reply_placement, forward_placement, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(account_id) DO UPDATE SET
			new_signature_id = excluded.new_signature_id,
			reply_signature_id = excluded.reply_signature_id,
			forward_signature_id = excluded.forward_signature_id,
			new_enabled = excluded.new_enabled,
			reply_enabled = excluded.reply_enabled,
			forward_enabled = excluded.forward_enabled,
			reply_placement = excluded.reply_placement,
			forward_placement = excluded.forward_placement,
			updated_at = CURRENT_TIMESTAMP`,
		settings.AccountID,
		normalizeSignatureID(settings.NewSignatureID, settings.NewEnabled),
		normalizeSignatureID(settings.ReplySignatureID, settings.ReplyEnabled),
		normalizeSignatureID(settings.ForwardSignatureID, settings.ForwardEnabled),
		boolInt(settings.NewEnabled), boolInt(settings.ReplyEnabled), boolInt(settings.ForwardEnabled),
		settings.ReplyPlacement, settings.ForwardPlacement)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count != 1 {
		return sql.ErrNoRows
	}
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func normalizeSignaturePlacement(v string) string {
	if strings.EqualFold(strings.TrimSpace(v), "after") {
		return "after"
	}
	return "before"
}

func (db *DB) GetComposeSignature(ctx context.Context, userID, accountID, mode string) (*models.Signature, bool, error) {
	settings, err := db.GetAccountSignatureSettings(ctx, userID, accountID)
	if err != nil {
		return nil, false, err
	}
	signatureID := ""
	enabled := false
	switch mode {
	case "reply", "reply-all":
		signatureID = settings.ReplySignatureID
		enabled = settings.ReplyEnabled
	case "forward":
		signatureID = settings.ForwardSignatureID
		enabled = settings.ForwardEnabled
	default:
		signatureID = settings.NewSignatureID
		enabled = settings.NewEnabled
	}
	if !enabled || signatureID == "" {
		return nil, false, nil
	}
	sig, err := db.GetSignature(ctx, userID, signatureID)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &sig, true, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func clampNonNegative(v int) int {
	if v < 0 {
		return 0
	}
	return v
}

func defaultUISettings() map[string]string {
	return map[string]string{
		"theme":                             "dark",
		"theme_style":                       "classic",
		"scrollbars":                        "show",
		"prefetch_on_hover":                 "true",
		"default_compose_view":              "dialog",
		"default_new_compose_view":          "dialog",
		"default_reply_compose_view":        "dialog",
		"compose_format":                    "html",
		"compose_autosave_enabled":          "true",
		"compose_autosave_conditions":       "chars,attachment",
		"compose_autosave_min_chars":        "30",
		"compose_autosave_debounce":         "5",
		"sender_display":                    "name",
		"mail_pane_layout":                  "side",
		"contacts_pane_layout":              "side",
		"calendar_pane_layout":              "side",
		"mail_calendar_sidebar_enabled":     "false",
		"mail_calendar_sidebar_phones":      "false",
		"mail_calendar_width":               "300",
		"mail_calendar_open":                "true",
		"mail_single_click_open":            "false",
		"calendar_view":                     "month",
		"mail_list_width":                   "50%",
		"mail_list_height":                  "360",
		"mail_list_navigation":              "infinite",
		"mail_list_sort_by":                 "date",
		"mail_list_sort_order":              "desc",
		"contacts_list_sort_by":             "updated",
		"contacts_list_sort_order":          "desc",
		"unified_folders_enabled":           "true",
		"unified_folder_inbox_enabled":      "true",
		"unified_folder_starred_enabled":    "true",
		"unified_folder_sent_enabled":       "true",
		"unified_folder_drafts_enabled":     "true",
		"unified_folder_archive_enabled":    "true",
		"unified_folder_all_enabled":        "true",
		"unified_folder_spam_enabled":       "true",
		"unified_folder_trash_enabled":      "true",
		"auto_mark_read_after":              "0",
		"group_conversations":               "true",
		"subject_threading":                 "false",
		"subject_threading_window_days":     "7",
		"subject_threading_max_messages":    "100",
		"subject_threading_late_replies":    "true",
		"thread_order":                      "newest",
		"email_body_style":                  "theme",
		"attachment_position":               "top",
		"remote_images":                     "ask",
		"translation_button_enabled":        "true",
		"translation_provider":              "google_web_basic",
		"translation_target_language":       "auto",
		"desktop_notifications":             "false",
		"notification_mode":                 "auto",
		"notification_title":                "auto",
		"notification_content":              "subject",
		"notification_icon":                 "avatar",
		"title_unread_count":                "inboxes",
		"mail_card_fields":                  "avatar,thread,from,account,to,attachment,date,subject,preview,labels,starred",
		"mail_card_layout":                  "railTop:avatar|header:account,from,date|meta:attachment|railMiddle:|body:to|bodyBottom:subject|status:|railBottom:thread|footer:preview,labels|corner:starred|hidden:accountMarker,unread,cc",
		"mail_card_date_time":               "false",
		"mail_card_account_marker":          "true",
		"mail_card_actions_on_hover":        "true",
		"mail_highlight_unread":             "false",
		"mail_table_columns":                "accountMarker,starred,flagColor,attachment,thread,from,to,subject,date",
		"mail_table_column_widths":          "0.8,2,0.8,0.8,0.8,1,3,3,5,2",
		"sidebar_account_collapsed":         "{}",
		"sidebar_folder_collapsed":          "{}",
		"sidebar_tag_group_collapsed":       "{}",
		"contacts_auto_create_observed":     "true",
		"contacts_prevent_recreate_deleted": "true",
		"contacts_observed_sources":         "senders,recipients",
		"timezone":                          "local",
	}
}

func (db *DB) GetFoldersForAccount(ctx context.Context, accountID string) ([]FolderSyncInfo, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT f.id, f.account_id, f.remote_id, COALESCE(f.provider_remote_id, ''), f.role,
		        CASE WHEN a.provider='outlook' THEN f.shared_mailbox ELSE '' END,
		        a.provider='outlook' AND f.shared_mailbox<>'' AND f.shared_role='inbox',
		        COALESCE(f.uid_validity, 0), COALESCE(f.highest_seen_uid, 0), CASE WHEN f.flags_metadata_synced = 1 THEN COALESCE(f.highest_modseq, 0) ELSE 0 END,
		        f.last_full_sync_at, f.last_incremental_sync_at, COALESCE(f.sync_cursor, ''),
		        COALESCE(f.sync_progress_current, 0), f.sync_progress_started_at,
		        COALESCE(f.total_count, 0), COALESCE(f.uid_next, 0),
		        f.provider_count_drift_first_seen_at,
		        f.provider_count_drift_last_seen_at,
		        COALESCE(f.provider_count_drift_local_count, 0),
		        COALESCE(f.provider_count_drift_remote_count, 0),
		        COALESCE(f.provider_count_drift_cursor, ''),
		        COALESCE(f.provider_count_drift_confirmations, 0), COALESCE(f.name, '')
		 FROM folders f
		 JOIN accounts a ON a.id = f.account_id
		 WHERE f.account_id = ?
		   AND COALESCE(f.discovery_state, 'active') = 'active'
		   AND COALESCE(f.selectable, 1) = 1
		   AND f.shared_role NOT IN ('root', 'namespace')
		   AND `+sharedMailboxOnSQL("f")+`
		   AND (
		     a.provider != 'gmail'
		     OR COALESCE(f.provider_remote_id, '') = ''
		     OR f.provider_remote_id IN ('INBOX', 'SENT', 'DRAFT', 'TRASH', 'SPAM', 'ARCHIVE')
		   )
		 ORDER BY f.sort_order`, accountID)
	if err != nil {
		return nil, fmt.Errorf("query folders: %w", err)
	}
	defer rows.Close()

	var folders []FolderSyncInfo
	for rows.Next() {
		var f FolderSyncInfo
		if err := rows.Scan(&f.ID, &f.AccountID, &f.RemoteID, &f.ProviderRemoteID, &f.Role, &f.GraphMailbox, &f.GraphInbox,
			&f.UIDValidity, &f.HighestSeenUID, &f.HighestModSeq,
			&f.LastFullSyncAt, &f.LastIncrementalAt, &f.SyncCursor,
			&f.SyncProgressCurrent, &f.SyncProgressStartedAt,
			&f.TotalCount, &f.UIDNext,
			&f.ProviderCountDriftFirstSeenAt, &f.ProviderCountDriftLastSeenAt,
			&f.ProviderCountDriftLocalCount, &f.ProviderCountDriftRemoteCount,
			&f.ProviderCountDriftCursor, &f.ProviderCountDriftConfirmations, &f.Name); err != nil {
			return nil, fmt.Errorf("scan folder: %w", err)
		}
		folders = append(folders, f)
	}
	return folders, nil
}

func (db *DB) GetStoredUIDValidity(ctx context.Context, folderID string) (uint32, error) {
	var uidValidity sql.NullInt64
	err := db.Read().QueryRowContext(ctx,
		`SELECT uid_validity FROM folders WHERE id = ?`, folderID,
	).Scan(&uidValidity)
	if err != nil {
		return 0, err
	}
	if uidValidity.Valid {
		return uint32(uidValidity.Int64), nil
	}
	return 0, nil
}

func (db *DB) GetHighestModSeq(ctx context.Context, folderID string) (uint64, error) {
	var highestModSeq sql.NullInt64
	err := db.Read().QueryRowContext(ctx,
		`SELECT CASE WHEN flags_metadata_synced = 1 THEN highest_modseq END FROM folders WHERE id = ?`, folderID,
	).Scan(&highestModSeq)
	if err != nil {
		return 0, err
	}
	if highestModSeq.Valid && highestModSeq.Int64 > 0 {
		return uint64(highestModSeq.Int64), nil
	}
	return 0, nil
}

// FolderSyncedBefore reports whether a sync of the IMAP folder ever finished.
// Until then the folder may hold only part of its mail.
func (db *DB) FolderSyncedBefore(ctx context.Context, folderID string) (bool, error) {
	var synced bool
	err := db.Read().QueryRowContext(ctx,
		`SELECT last_full_sync_at IS NOT NULL OR last_incremental_sync_at IS NOT NULL FROM folders WHERE id = ?`, folderID,
	).Scan(&synced)
	return synced, err
}

// ResumeFolderSync prepares an IMAP folder for downloading all of its mail and
// returns the UIDs of the mail it has already, from a download that was
// interrupted. UIDs only say which message is which together with the
// folder's UIDVALIDITY, so it is saved here, before any mail, and mail saved
// under another one is dropped.
func (db *DB) ResumeFolderSync(ctx context.Context, folderID string, uidValidity uint32) ([]uint32, error) {
	stored, err := db.GetStoredUIDValidity(ctx, folderID)
	if err != nil {
		return nil, err
	}
	local, err := db.GetLocalUIDs(ctx, folderID)
	if err != nil {
		return nil, err
	}
	if stored != uidValidity && uidValidity > 0 {
		if len(local) > 0 {
			return nil, db.ResetFolderUIDState(ctx, folderID, uidValidity)
		}
		_, err := db.Write().ExecContext(ctx, `UPDATE folders SET uid_validity = ?, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, uidValidity, folderID)
		return nil, err
	}
	uids := make([]uint32, 0, len(local))
	for uid := range local {
		uids = append(uids, uid)
	}
	return uids, nil
}

func (db *DB) GetLocalUIDs(ctx context.Context, folderID string) (map[uint32]int64, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT mfs.remote_uid, mfs.message_id
		 FROM message_folder_state mfs
		 WHERE mfs.folder_id = ? AND mfs.remote_uid IS NOT NULL`, folderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[uint32]int64)
	for rows.Next() {
		var uid uint32
		var msgID int64
		if err := rows.Scan(&uid, &msgID); err != nil {
			return nil, err
		}
		result[uid] = msgID
	}
	return result, nil
}

// RemoveExpungedUIDs takes the messages with these UIDs, which the server no
// longer has, out of the folder and returns how many left it. A message with
// a further copy still in the folder stays, and so does one being moved into
// it or a draft being saved. A whole folder can go at once, more messages than
// SQLite takes parameters, so the UIDs go to each query as one JSON list.
func (db *DB) RemoveExpungedUIDs(ctx context.Context, folderID string, expungedUIDs []uint32) (int, error) {
	if len(expungedUIDs) == 0 {
		return 0, nil
	}
	encoded, err := json.Marshal(expungedUIDs)
	if err != nil {
		return 0, fmt.Errorf("encode expunged uids: %w", err)
	}
	uids := string(encoded)

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM message_mutations
		WHERE kind = 'delete' AND status = 'applied' AND EXISTS (
			SELECT 1 FROM message_folder_state mfs
			WHERE mfs.message_id = message_mutations.message_id
			  AND mfs.folder_id = ? AND mfs.remote_uid IN (SELECT value FROM json_each(?))
		)`, folderID, uids); err != nil {
		return 0, fmt.Errorf("confirm expunged deletes: %w", err)
	}

	if err := promoteIMAPFolderCopiesTx(ctx, tx, folderID, uids); err != nil {
		return 0, err
	}

	// A draft being saved keeps its row: the new revision is stored on the
	// server, and the old one removed, before the new UID is recorded here.
	res, err := tx.ExecContext(ctx,
		`DELETE FROM message_folder_state
		 WHERE folder_id = ? AND remote_uid IN (SELECT value FROM json_each(?))
		   AND NOT EXISTS (
		     SELECT 1 FROM message_mutations mm
		     WHERE mm.message_id = message_folder_state.message_id
		       AND mm.kind = 'move' AND mm.destination_folder_id = message_folder_state.folder_id
		   )
		   AND NOT EXISTS (
		     SELECT 1 FROM imap_draft_states ds
		     JOIN imap_draft_operations op ON op.account_id = ds.account_id AND op.draft_key = ds.draft_key
		     WHERE ds.local_message_id = message_folder_state.message_id
		   )`, folderID, uids)
	if err != nil {
		return 0, fmt.Errorf("delete expunged: %w", err)
	}
	removed, _ := res.RowsAffected()

	_, err = tx.ExecContext(ctx,
		`DELETE FROM messages WHERE id NOT IN (SELECT message_id FROM message_folder_state)`)
	if err != nil {
		return 0, fmt.Errorf("cleanup orphaned: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	if removed > 0 {
		db.RefreshFolderUnreadCount(ctx, folderID)
	}

	return int(removed), nil
}

// keptOnUIDResetSQL matches the rows of message_folder_state that stay when
// the server renumbers their folder: a move into the folder or a permanent
// delete that still has to reach the server, and a message whose send isn't
// finished. Dropping that last one would take the message away from its send,
// which would then go out at its time without showing in Scheduled, where it
// can be canceled.
const keptOnUIDResetSQL = `(EXISTS (
			SELECT 1 FROM message_mutations mm
			WHERE mm.message_id = message_folder_state.message_id
			  AND ((mm.kind = 'move' AND mm.destination_folder_id = message_folder_state.folder_id)
			    OR (mm.kind = 'delete' AND mm.folder_id = message_folder_state.folder_id))
		) OR (message_folder_state.is_deleted = 0 AND EXISTS (
			SELECT 1 FROM outgoing_sends os
			WHERE os.message_id = message_folder_state.message_id
			  AND os.status IN ('pending', 'sending', 'failed', 'ambiguous')
		)))`

// ResetFolderUIDState starts a folder over after its UIDVALIDITY changed: the
// UIDs stored for it no longer name the same messages, so its messages are
// dropped and the next sync fetches them again. The rows keptOnUIDResetSQL
// describes stay without a UID, and that sync gives them their new one.
func (db *DB) ResetFolderUIDState(ctx context.Context, folderID string, uidValidity uint32) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	// A scoped color edit names an IMAP copy. After its UID epoch ends, a
	// matching Message-ID in the rebuilt folder does not identify that copy.
	if _, err := tx.ExecContext(ctx, `DELETE FROM message_mutations
		WHERE folder_id = ? AND provider_type = 'imap' AND kind = 'starred' AND target_flag_color != 0
		  AND source_uid_validity != 0 AND source_uid_validity != ?`, folderID, uidValidity); err != nil {
		return fmt.Errorf("drop flag edits for obsolete IMAP UIDs: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		DELETE FROM message_folder_state
		WHERE folder_id = ? AND NOT `+keptOnUIDResetSQL, folderID)
	if err != nil {
		return fmt.Errorf("delete states: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM imap_folder_copies WHERE folder_id = ?`, folderID); err != nil {
		return fmt.Errorf("forget folder copies: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE message_folder_state SET remote_uid = NULL, remote_keywords = NULL, synced_at = CURRENT_TIMESTAMP
		WHERE folder_id = ?`, folderID); err != nil {
		return fmt.Errorf("reset kept message UIDs: %w", err)
	}

	// A draft saved in Gofer keeps its server copy's UID apart from the
	// folder. Forgetting it here lets the next save or discard remove the copy
	// under the UID the sync finds.
	if _, err := tx.ExecContext(ctx, `
		UPDATE imap_draft_states SET remote_uid = 0, uid_validity = 0, updated_at = CURRENT_TIMESTAMP
		WHERE folder_id = ? AND uid_validity != ?`, folderID, uidValidity); err != nil {
		return fmt.Errorf("reset draft copy UIDs: %w", err)
	}

	_, err = tx.ExecContext(ctx,
		`DELETE FROM messages WHERE id NOT IN (SELECT message_id FROM message_folder_state)`)
	if err != nil {
		return fmt.Errorf("cleanup orphaned: %w", err)
	}

	// The kept messages stay in the folder's list.
	if err := rebuildFolderThreadStateTx(ctx, tx, folderID); err != nil {
		return fmt.Errorf("rebuild thread states: %w", err)
	}

	_, err = tx.ExecContext(ctx,
		`UPDATE folders SET uid_validity = ?, highest_seen_uid = 0, uid_next = NULL, highest_modseq = NULL,
		 total_count = 0, unread_count = 0,
		 last_full_sync_at = NULL, last_incremental_sync_at = NULL, sync_error = NULL,
		 updated_at = CURRENT_TIMESTAMP WHERE id = ?`, uidValidity, folderID)
	if err != nil {
		return fmt.Errorf("reset folder state: %w", err)
	}

	return tx.Commit()
}

type FlagUpdate struct {
	UID             uint32
	IsRead          bool
	IsStarred       bool
	Labels          []LabelInput
	LabelsKnown     bool
	LabelProvider   string
	KeywordSnapshot []string // Nil when FLAGS was not returned.
}

func (db *DB) BatchUpdateFlags(ctx context.Context, folderID string, updates []FlagUpdate) (int, error) {
	return db.applyIMAPFlagUpdates(ctx, folderID, 0, updates, 0, false)
}

func (db *DB) ApplyIMAPFlagChanges(ctx context.Context, folderID string, expectedUIDValidity uint32, updates []FlagUpdate, highestModSeq uint64) (int, error) {
	if expectedUIDValidity == 0 || highestModSeq == 0 || highestModSeq > math.MaxInt64 {
		return 0, fmt.Errorf("IMAP flag checkpoint requires UIDVALIDITY and MODSEQ")
	}
	return db.applyIMAPFlagUpdates(ctx, folderID, expectedUIDValidity, updates, highestModSeq, true)
}

func (db *DB) applyIMAPFlagUpdates(ctx context.Context, folderID string, expectedUIDValidity uint32, updates []FlagUpdate, highestModSeq uint64, saveCheckpoint bool) (int, error) {
	if len(updates) == 0 && !saveCheckpoint {
		return 0, nil
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx,
		`UPDATE message_folder_state SET is_read = ?, is_starred = ?, remote_keywords = COALESCE(?, remote_keywords)
		 WHERE folder_id = ? AND remote_uid = ?`)
	if err != nil {
		return 0, fmt.Errorf("prepare: %w", err)
	}
	defer stmt.Close()

	changed := 0
	for _, u := range updates {
		var messageID int64
		var isRead, isStarred int
		var savedKeywords sql.NullString
		err := tx.QueryRow(
			`SELECT message_id, is_read, is_starred, remote_keywords FROM message_folder_state WHERE folder_id = ? AND remote_uid = ?`,
			folderID, u.UID).Scan(&messageID, &isRead, &isStarred, &savedKeywords)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			if saveCheckpoint {
				return 0, fmt.Errorf("load IMAP flag state for UID %d: %w", u.UID, err)
			}
			continue
		}

		newRead := 0
		incomingRead, incomingStarred := u.IsRead, u.IsStarred
		if err := resolveMessageMutationTargetsTx(ctx, tx, messageID, folderID, "", &incomingRead, &incomingStarred, u.KeywordSnapshot); err != nil {
			return 0, fmt.Errorf("protect pending IMAP flag mutation for UID %d: %w", u.UID, err)
		}
		if incomingRead {
			newRead = 1
		}
		newStarred := 0
		if incomingStarred {
			newStarred = 1
		}

		keywordSnapshot := encodeMetadata(u.KeywordSnapshot)
		if isRead != newRead || isStarred != newStarred || (keywordSnapshot.Valid && keywordSnapshot.String != savedKeywords.String) {
			if _, err := stmt.ExecContext(ctx, newRead, newStarred, keywordSnapshot, folderID, u.UID); err != nil {
				if saveCheckpoint {
					return 0, fmt.Errorf("update IMAP flags for UID %d: %w", u.UID, err)
				}
				continue
			}
			changed++
		}
		if u.LabelsKnown && strings.TrimSpace(u.LabelProvider) != "" {
			var accountID string
			if err := tx.QueryRowContext(ctx, `SELECT account_id FROM messages WHERE id = ?`, messageID).Scan(&accountID); err != nil {
				if saveCheckpoint {
					return 0, fmt.Errorf("load account for IMAP labels on UID %d: %w", u.UID, err)
				}
				continue
			}
			if err := db.replaceMessageLabelsForProviderTx(ctx, tx, messageID, accountID, u.LabelProvider, u.Labels); err != nil {
				return 0, err
			}
		}
	}
	if saveCheckpoint {
		result, err := tx.ExecContext(ctx, `
			UPDATE folders SET highest_modseq = ?, flags_metadata_synced = 1, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND COALESCE(uid_validity, 0) = ?`, int64(highestModSeq), folderID, expectedUIDValidity)
		if err != nil {
			return 0, fmt.Errorf("save IMAP flag checkpoint: %w", err)
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("check IMAP flag checkpoint: %w", err)
		}
		if updated != 1 {
			return 0, fmt.Errorf("folder UIDVALIDITY changed before the IMAP flag checkpoint was saved")
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	if changed > 0 {
		db.RefreshFolderUnreadCount(ctx, folderID)
	}

	return changed, nil
}

func (db *DB) GetMessageAllFolderStates(ctx context.Context, messageID int64) ([]struct {
	FolderID  string
	RemoteUID uint32
	IsRead    bool
	IsStarred bool
}, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT folder_id, remote_uid, is_read, is_starred FROM message_folder_state WHERE message_id = ?`, messageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []struct {
		FolderID  string
		RemoteUID uint32
		IsRead    bool
		IsStarred bool
	}
	for rows.Next() {
		var item struct {
			FolderID  string
			RemoteUID uint32
			IsRead    bool
			IsStarred bool
		}
		var isRead, isStarred int
		var remoteUID sql.NullInt64
		if err := rows.Scan(&item.FolderID, &remoteUID, &isRead, &isStarred); err != nil {
			return nil, err
		}
		if remoteUID.Valid {
			item.RemoteUID = uint32(remoteUID.Int64)
		}
		item.IsRead = isRead == 1
		item.IsStarred = isStarred == 1
		results = append(results, item)
	}
	return results, nil
}

// RemoteImagesSetting is the setting that says whether a message's remote
// content shows without asking: RemoteImagesAlways, or anything else to ask
// first.
const (
	RemoteImagesSetting = "remote_images"
	RemoteImagesAsk     = "ask"
	RemoteImagesAlways  = "always"
)

// ShowsRemoteContentForUser reports whether a message's remote content shows
// without asking. What the user chose for the message comes first, then for
// its sender, and then the setting for all mail. The setting leaves out mail
// in Spam, a shared mailbox's included, and mail that names no sender, who
// couldn't be blocked again.
func (db *DB) ShowsRemoteContentForUser(ctx context.Context, messageID int64, userID string) bool {
	if db.IsRemoteContentAllowedForMessageForUser(ctx, messageID, userID) {
		return true
	}
	sender, err := db.GetMessageSenderEmailForUser(ctx, messageID, userID)
	if err != nil || strings.TrimSpace(sender) == "" {
		return false
	}
	if db.IsRemoteContentAllowedForSenderForUser(ctx, sender, userID) {
		return true
	}
	if db.getStoredUISettings(ctx, userID)[RemoteImagesSetting] != RemoteImagesAlways {
		return false
	}
	if choice, err := db.remoteContentSenderChoice(ctx, sender, userID); err != nil || choice != "" {
		return false
	}
	var inSpam int
	err = db.Read().QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM message_folder_state mfs
			JOIN folders f ON f.id = mfs.folder_id
			WHERE mfs.message_id = ? AND COALESCE(mfs.is_deleted, 0) = 0 AND `+effectiveFolderRoleSQL("f")+` IN ('spam', 'junk')
		)`, messageID).Scan(&inSpam)
	return err == nil && inSpam == 0
}

// remoteContentSenderChoice is RemoteContentSenderAllowed,
// RemoteContentSenderBlocked, or "" for a sender without a choice.
func (db *DB) remoteContentSenderChoice(ctx context.Context, email, userID string) (string, error) {
	var choice string
	err := db.Read().QueryRowContext(ctx,
		`SELECT value FROM app_settings WHERE user_id = ? AND key = ?`,
		userID, remoteContentSenderSettingKey(email),
	).Scan(&choice)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return choice, err
}

// IsRemoteContentAllowedForSenderForUser reports whether the user chose to
// always show the remote content of this sender's mail.
func (db *DB) IsRemoteContentAllowedForSenderForUser(ctx context.Context, email, userID string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	userID = strings.TrimSpace(userID)
	if email == "" || userID == "" {
		return false
	}

	choice, err := db.remoteContentSenderChoice(ctx, email, userID)
	if err == nil && choice != "" {
		return choice == RemoteContentSenderAllowed
	}

	// Legacy sender approvals predate user ownership. Preserve them only while
	// the installation has a single account owner, and only for the owner with
	// an approved message from this sender. Multi-user installations must
	// re-approve the sender to create the per-user marker above.
	var allowed int
	err = db.Read().QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM remote_content_senders rcs
			JOIN messages m ON LOWER(m.from_email) = rcs.sender_email
			JOIN accounts a ON a.id = m.account_id
			JOIN remote_content_messages rcm ON rcm.message_id = m.id
			WHERE rcs.sender_email = ?
			  AND a.user_id = ?
			  AND COALESCE(a.is_deleting, 0) = 0
			  AND NOT EXISTS (
				  SELECT 1
				  FROM accounts other
				  WHERE other.user_id != ?
				    AND COALESCE(other.is_deleting, 0) = 0
			  )
		)`,
		email, userID, userID,
	).Scan(&allowed)
	return err == nil && allowed == 1
}

func remoteContentSenderSettingKey(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return RemoteContentSenderSettingPrefix + hex.EncodeToString(sum[:])
}

func (db *DB) IsRemoteContentAllowedForMessageForUser(ctx context.Context, messageID int64, userID string) bool {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return false
	}
	var allowed int
	err := db.Read().QueryRowContext(ctx, `
		SELECT EXISTS(
			SELECT 1
			FROM remote_content_messages rcm
			JOIN messages m ON m.id = rcm.message_id
			JOIN accounts a ON a.id = m.account_id
			WHERE rcm.message_id = ?
			  AND a.user_id = ?
			  AND COALESCE(a.is_deleting, 0) = 0
		)`,
		messageID, userID,
	).Scan(&allowed)
	return err == nil && allowed == 1
}

func (db *DB) AllowRemoteContentForMessageForUser(ctx context.Context, messageID int64, userID string) error {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return sql.ErrNoRows
	}
	result, err := db.Write().ExecContext(ctx, `
		INSERT OR IGNORE INTO remote_content_messages (message_id)
		SELECT m.id
		FROM messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE m.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`,
		messageID, userID,
	)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		var owned int
		if err := db.Read().QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1
				FROM messages m
				JOIN accounts a ON a.id = m.account_id
				WHERE m.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
			)`, messageID, userID).Scan(&owned); err != nil {
			return err
		}
		if owned != 1 {
			return sql.ErrNoRows
		}
	}
	return nil
}

func (db *DB) AllowRemoteContentForSenderFromMessageForUser(ctx context.Context, messageID int64, userID string) error {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return sql.ErrNoRows
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var senderEmail string
	err = tx.QueryRowContext(ctx, `
		SELECT LOWER(COALESCE(m.from_email, ''))
		FROM messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE m.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0
		`,
		messageID, userID,
	).Scan(&senderEmail)
	if err == sql.ErrNoRows {
		return sql.ErrNoRows
	}
	if err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO remote_content_messages (message_id) VALUES (?)`,
		messageID,
	); err != nil {
		return err
	}
	if senderEmail != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO app_settings (user_id, key, value, updated_at)
			VALUES (?, ?, '1', CURRENT_TIMESTAMP)
			ON CONFLICT(user_id, key) DO UPDATE SET
				value = excluded.value,
				updated_at = CURRENT_TIMESTAMP`,
			userID, remoteContentSenderSettingKey(senderEmail),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// BlockRemoteContentForSenderFromMessageForUser makes the mail of a message's
// sender ask before it shows remote content, also with the setting that shows
// it for all mail. It takes back what the user allowed before, for the sender
// and for any of their messages. An unknown message is sql.ErrNoRows.
func (db *DB) BlockRemoteContentForSenderFromMessageForUser(ctx context.Context, messageID int64, userID string) error {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return sql.ErrNoRows
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var senderEmail string
	if err := tx.QueryRowContext(ctx, `
		SELECT LOWER(TRIM(COALESCE(m.from_email, '')))
		FROM messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE m.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`,
		messageID, userID,
	).Scan(&senderEmail); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM remote_content_messages WHERE message_id = ?`, messageID); err != nil {
		return err
	}
	if senderEmail != "" {
		// The few allowed messages are read first, not all of the mail.
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM remote_content_messages WHERE message_id IN (
				SELECT rcm.message_id
				FROM remote_content_messages rcm
				CROSS JOIN messages m ON m.id = rcm.message_id
				JOIN accounts a ON a.id = m.account_id
				WHERE a.user_id = ? AND LOWER(TRIM(COALESCE(m.from_email, ''))) = ?
			)`, userID, senderEmail); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO app_settings (user_id, key, value, updated_at)
			VALUES (?, ?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(user_id, key) DO UPDATE SET
				value = excluded.value,
				updated_at = CURRENT_TIMESTAMP`,
			userID, remoteContentSenderSettingKey(senderEmail), RemoteContentSenderBlocked,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (db *DB) GetMessageSenderEmail(ctx context.Context, messageID int64) (string, error) {
	var email string
	err := db.Read().QueryRowContext(ctx,
		`SELECT from_email FROM messages WHERE id = ?`, messageID,
	).Scan(&email)
	return email, err
}

func (db *DB) GetMessageSenderEmailForUser(ctx context.Context, messageID int64, userID string) (string, error) {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return "", sql.ErrNoRows
	}

	var email string
	err := db.Read().QueryRowContext(ctx,
		`SELECT m.from_email
		 FROM messages m
		 JOIN accounts a ON a.id = m.account_id
		 WHERE m.id = ? AND a.user_id = ? AND COALESCE(a.is_deleting, 0) = 0`,
		messageID, userID,
	).Scan(&email)
	return email, err
}

func (db *DB) UpdateMessageBodyHTMLPath(ctx context.Context, messageID int64, htmlPath string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx,
		`UPDATE messages SET body_html_path = ? WHERE id = ?`, htmlPath, messageID,
	)
	if err != nil {
		return err
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) UpdateMessageBodyHTMLPathForUser(ctx context.Context, messageID int64, htmlPath, userID string) error {
	userID = strings.TrimSpace(userID)
	if messageID <= 0 || userID == "" {
		return sql.ErrNoRows
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		UPDATE messages
		SET body_html_path = ?
		WHERE id = ?
		  AND EXISTS (
			  SELECT 1
			  FROM accounts a
			  WHERE a.id = messages.account_id
			    AND a.user_id = ?
			    AND COALESCE(a.is_deleting, 0) = 0
		  )`,
		htmlPath, messageID, userID,
	)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return sql.ErrNoRows
	}
	if err := db.reindexMessagesSearchTx(ctx, tx, []int64{messageID}); err != nil {
		return err
	}
	return tx.Commit()
}
