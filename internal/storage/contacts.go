package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/google/uuid"
)

type ContactSettings struct {
	AutoCreateObserved     bool
	PreventRecreateDeleted bool
	ObserveSenders         bool
	ObserveRecipients      bool
}

type ContactSource struct {
	ContactID     string
	UserID        string
	Provider      string
	AccountID     string
	AddressBookID string
	RemoteID      string
	Etag          string
	SyncToken     string
}

type ContactSyncOperationPayload struct {
	Contact           models.Contact  `json:"contact"`
	Previous          *models.Contact `json:"previous,omitempty"`
	ExcludedAccountID string          `json:"excluded_account_id,omitempty"`
	// StoreTarget makes the operation write the contact once to this one
	// place, "account:<id>" or "book:<id>", Gofer Sync on or off: where a
	// vCard import stores its contacts. Its memberships are left out.
	StoreTarget string `json:"store_target,omitempty"`
}

type ContactSyncOperation struct {
	ID           string
	UserID       string
	ContactID    string
	Email        string
	Payload      ContactSyncOperationPayload
	Status       string
	AttemptCount int
	LastError    string
	LockedAt     time.Time
	NextAttempt  time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func normalizeContactEmail(email string) string {
	email = strings.TrimSpace(strings.TrimPrefix(email, "mailto:"))
	email = strings.Trim(email, "<>")
	email = strings.ToLower(email)
	if email == "" || !strings.Contains(email, "@") {
		return ""
	}
	return email
}

// A contact needs something to be found by, but not an email address: an
// address book can hold people you only call.
var (
	ErrContactEmpty        = errors.New("add a name, email address or phone number")
	ErrContactEmailInvalid = errors.New("enter a valid email address")
)

func contactDisplayName(name, email string) string {
	name = strings.TrimSpace(name)
	if name != "" {
		return name
	}
	return strings.TrimSpace(email)
}

// contactInitials are shown when a contact has no picture. A contact named
// only by its phone number gets "#" instead of two of its digits.
func contactInitials(contact models.Contact) string {
	name := contactDisplayName(contact.Name, contact.Email)
	if strings.IndexFunc(name, unicode.IsLetter) < 0 && strings.TrimSpace(name) != "" {
		return "#"
	}
	return initials(name)
}

func boolSetting(value string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		return fallback
	}
}

func (db *DB) GetContactSettings(ctx context.Context, userID string) ContactSettings {
	settings := db.GetUISettings(ctx, userID)
	sources := uiSettingCSV(settings["contacts_observed_sources"], "senders,recipients")
	return ContactSettings{
		AutoCreateObserved:     boolSetting(settings["contacts_auto_create_observed"], true),
		PreventRecreateDeleted: boolSetting(settings["contacts_prevent_recreate_deleted"], true),
		ObserveSenders:         sources["senders"],
		ObserveRecipients:      sources["recipients"],
	}
}

func (db *DB) LogContactActivity(ctx context.Context, userID, eventType, email, message string, count int) error {
	return db.logContactActivity(ctx, ContactActivityNotification{UserID: userID, EventType: eventType, Email: email, Message: message, Count: count})
}

func (db *DB) LogContactSyncActivity(ctx context.Context, userID, contactID, eventType, email, status, message, syncError string) error {
	return db.logContactActivity(ctx, ContactActivityNotification{
		UserID: userID, ContactID: strings.TrimSpace(contactID), EventType: eventType,
		Email: email, Status: strings.TrimSpace(status), Error: strings.TrimSpace(syncError), Message: message, Count: 1,
	})
}

func (db *DB) logContactActivity(ctx context.Context, event ContactActivityNotification) error {
	userID := strings.TrimSpace(event.UserID)
	eventType := strings.TrimSpace(event.EventType)
	if userID == "" || eventType == "" {
		return nil
	}
	if event.Count < 0 {
		event.Count = 0
	}
	event.UserID = userID
	event.EventType = eventType
	event.Email = strings.TrimSpace(event.Email)
	event.Message = strings.TrimSpace(event.Message)
	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO contact_activity_events (user_id, event_type, email, message, event_count)
		VALUES (?, ?, ?, ?, ?)`, event.UserID, event.EventType, event.Email, event.Message, event.Count)
	if err == nil {
		event.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		db.notifyContactActivity(event)
	}
	return err
}

func (db *DB) GetContactAdminStatus(ctx context.Context, userID string) (models.ContactAdminStatus, error) {
	return db.getContactAdminStatus(ctx, "user_id = ?", "event.user_id = ?", []any{userID}, false)
}

// GetInstanceContactAdminStatus returns diagnostics across every webmail
// user's contacts. User-scoped contact APIs continue to use
// GetContactAdminStatus instead.
func (db *DB) GetInstanceContactAdminStatus(ctx context.Context) (models.ContactAdminStatus, error) {
	return db.getContactAdminStatus(
		ctx,
		"user_id IN (SELECT id FROM users WHERE user_type = 'webmail')",
		"event.user_id IN (SELECT id FROM users WHERE user_type = 'webmail')",
		nil,
		true,
	)
}

func (db *DB) getContactAdminStatus(
	ctx context.Context, profileScope, eventScope string, scopeArgs []any, instanceWide bool,
) (models.ContactAdminStatus, error) {
	var status models.ContactAdminStatus
	counts := []struct {
		dest  *int
		query string
	}{
		{&status.Total, `SELECT COUNT(*) FROM contact_profiles WHERE ` + profileScope + ` AND is_deleted = 0`},
		{&status.Manual, `SELECT COUNT(*) FROM contact_profiles WHERE ` + profileScope + ` AND is_deleted = 0 AND origin = 'manual'`},
		{&status.Observed, `SELECT COUNT(*) FROM contact_profiles WHERE ` + profileScope + ` AND is_deleted = 0 AND origin = 'observed'`},
		{&status.Synced, `SELECT COUNT(*) FROM contact_profiles WHERE ` + profileScope + ` AND is_deleted = 0 AND origin LIKE 'synced:%'`},
		{&status.Suppressed, `SELECT COUNT(*) FROM contact_observations WHERE ` + profileScope + ` AND is_suppressed = 1 AND suppress_auto_create = 1`},
		{&status.AddedToday, `SELECT COUNT(*) FROM contact_activity_events event WHERE ` + eventScope + ` AND event.event_type IN ('manual_contact_added', 'observed_contact_added') AND event.created_at >= datetime('now', '-1 day')`},
		{&status.DeletedToday, `SELECT COALESCE(SUM(CASE WHEN event.event_count > 0 THEN event.event_count ELSE 1 END), 0) FROM contact_activity_events event WHERE ` + eventScope + ` AND event.event_type IN ('contact_deleted', 'observed_contacts_deleted') AND event.created_at >= datetime('now', '-1 day')`},
	}
	for _, item := range counts {
		if err := db.Read().QueryRowContext(ctx, item.query, scopeArgs...).Scan(item.dest); err != nil {
			return status, err
		}
	}

	var lastBackfillRaw sql.NullString
	if err := db.Read().QueryRowContext(ctx, `
		SELECT MAX(created_at)
		FROM contact_activity_events event
		WHERE `+eventScope+` AND event.event_type = 'backfill_completed'`, scopeArgs...).Scan(&lastBackfillRaw); err != nil {
		return status, err
	}
	if lastBackfillRaw.Valid {
		if t, ok := parseSQLiteDateTime(lastBackfillRaw.String); ok {
			status.LastBackfill = t
		}
	}

	rows, err := db.Read().QueryContext(ctx, `
		SELECT event.event_type, COALESCE(owner.username, ''), event.email,
		       event.message, event.event_count, event.created_at
		FROM contact_activity_events event
		LEFT JOIN users owner ON owner.id = event.user_id
		WHERE `+eventScope+`
		ORDER BY event.created_at DESC
		LIMIT 50`, scopeArgs...)
	if err != nil {
		return status, err
	}
	defer rows.Close()
	for rows.Next() {
		var event models.ContactActivityEvent
		var createdAt string
		if err := rows.Scan(&event.Type, &event.Username, &event.Email, &event.Message, &event.Count, &createdAt); err != nil {
			return status, err
		}
		if t, ok := parseSQLiteDateTime(createdAt); ok {
			event.CreatedAt = t
		}
		status.RecentEvents = append(status.RecentEvents, event)
	}
	if err := rows.Err(); err != nil {
		return status, err
	}

	var accountSync []models.ContactSyncStatus
	if instanceWide {
		accountSync, err = db.ListInstanceContactSyncStatuses(ctx)
	} else {
		accountSync, err = db.listContactSyncStatuses(ctx, "a.user_id = ?", scopeArgs)
	}
	if err != nil {
		return status, err
	}
	status.AccountSync = accountSync
	return status, nil
}

func (db *DB) ListContactSyncStatuses(ctx context.Context, userID string) ([]models.ContactSyncStatus, error) {
	return db.listContactSyncStatuses(ctx, "a.user_id = ?", []any{userID})
}

// ListInstanceContactSyncStatuses returns contact-sync diagnostics for every
// non-deleting mailbox account without changing mailbox ownership rules.
func (db *DB) ListInstanceContactSyncStatuses(ctx context.Context) ([]models.ContactSyncStatus, error) {
	return db.listContactSyncStatuses(ctx, "owner.user_type = 'webmail'", nil)
}

func (db *DB) listContactSyncStatuses(
	ctx context.Context, scope string, scopeArgs []any,
) ([]models.ContactSyncStatus, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT a.id,
		       COALESCE(owner.username, ''),
		       COALESCE(NULLIF(a.display_name, ''), a.email_address) AS account_name,
		       a.email_address,
		       CASE WHEN a.provider IN ('gmail', 'outlook') THEN a.provider ELSE COALESCE(acc.provider, '') END AS contact_provider,
		       CASE WHEN a.provider IN ('gmail', 'outlook') THEN COALESCE(acc.enabled, 1) ELSE COALESCE(acc.enabled, 0) END AS enabled,
		       CASE WHEN a.provider IN ('gmail', 'outlook') OR acc.account_id IS NOT NULL THEN 1 ELSE 0 END AS capable,
		       acc.last_started_at,
		       acc.last_success_at,
		       COALESCE(acc.last_import_count, 0),
		       COALESCE(acc.last_error, '')
		FROM accounts a
		LEFT JOIN users owner ON owner.id = a.user_id
		LEFT JOIN account_contact_sync_configs acc ON acc.account_id = a.id AND acc.user_id = a.user_id
		WHERE `+scope+`
		  AND COALESCE(a.is_deleting, 0) = 0
		  AND (a.provider IN ('gmail', 'outlook') OR acc.account_id IS NOT NULL)
		ORDER BY owner.username COLLATE NOCASE, a.email_address COLLATE NOCASE`, scopeArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var statuses []models.ContactSyncStatus
	for rows.Next() {
		var status models.ContactSyncStatus
		var enabled, capable int
		var lastStarted, lastSuccess sql.NullString
		if err := rows.Scan(&status.AccountID, &status.OwnerUsername, &status.AccountName, &status.AccountEmail, &status.Provider, &enabled, &capable, &lastStarted, &lastSuccess, &status.LastImportCount, &status.LastError); err != nil {
			return nil, err
		}
		status.Enabled = enabled == 1
		status.Capable = capable == 1
		if lastStarted.Valid {
			if t, ok := parseSQLiteDateTime(lastStarted.String); ok {
				status.LastStartedAt = t
			}
		}
		if lastSuccess.Valid {
			if t, ok := parseSQLiteDateTime(lastSuccess.String); ok {
				status.LastSuccessAt = t
			}
		}
		statuses = append(statuses, status)
	}
	return statuses, rows.Err()
}

func (db *DB) MarkContactSyncStarted(ctx context.Context, userID, accountID, provider string) error {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "carddav"
	}
	enabled := 0
	if isBuiltinContactSyncProvider(provider) {
		enabled = 1
		_ = db.Read().QueryRowContext(ctx, `SELECT COALESCE(enabled, 1) FROM account_contact_sync_configs WHERE account_id = ? AND user_id = ?`, accountID, userID).Scan(&enabled)
	}
	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO account_contact_sync_configs (account_id, user_id, provider, enabled, last_started_at)
		VALUES (?, ?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(account_id) DO UPDATE SET
			user_id = excluded.user_id,
			provider = excluded.provider,
			enabled = account_contact_sync_configs.enabled,
			last_started_at = CURRENT_TIMESTAMP,
			updated_at = CURRENT_TIMESTAMP`, accountID, userID, provider, enabled)
	return err
}

func (db *DB) MarkContactSyncSuccess(ctx context.Context, userID, accountID, provider, syncToken string, importCount int) error {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "carddav"
	}
	if importCount < 0 {
		importCount = 0
	}
	enabled := 0
	if isBuiltinContactSyncProvider(provider) {
		enabled = 1
		_ = db.Read().QueryRowContext(ctx, `SELECT COALESCE(enabled, 1) FROM account_contact_sync_configs WHERE account_id = ? AND user_id = ?`, accountID, userID).Scan(&enabled)
	}
	syncToken = strings.TrimSpace(syncToken)
	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO account_contact_sync_configs (account_id, user_id, provider, enabled, last_sync_token, last_success_at, last_import_count, last_error)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, ?, '')
		ON CONFLICT(account_id) DO UPDATE SET
			user_id = excluded.user_id,
			provider = excluded.provider,
			enabled = account_contact_sync_configs.enabled,
			last_sync_token = CASE WHEN excluded.last_sync_token != '' THEN excluded.last_sync_token ELSE account_contact_sync_configs.last_sync_token END,
			last_success_at = CURRENT_TIMESTAMP,
			last_import_count = excluded.last_import_count,
			last_error = '',
			updated_at = CURRENT_TIMESTAMP`, accountID, userID, provider, enabled, syncToken, importCount)
	return err
}

func (db *DB) MarkContactSyncError(ctx context.Context, userID, accountID, provider, message string) error {
	provider = strings.TrimSpace(provider)
	if provider == "" {
		provider = "carddav"
	}
	enabled := 0
	if isBuiltinContactSyncProvider(provider) {
		enabled = 1
		_ = db.Read().QueryRowContext(ctx, `SELECT COALESCE(enabled, 1) FROM account_contact_sync_configs WHERE account_id = ? AND user_id = ?`, accountID, userID).Scan(&enabled)
	}
	message = strings.TrimSpace(message)
	_, err := db.Write().ExecContext(ctx, `
		INSERT INTO account_contact_sync_configs (account_id, user_id, provider, enabled, last_error)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(account_id) DO UPDATE SET
			user_id = excluded.user_id,
			provider = excluded.provider,
			enabled = account_contact_sync_configs.enabled,
			last_error = excluded.last_error,
			updated_at = CURRENT_TIMESTAMP`, accountID, userID, provider, enabled, message)
	return err
}

func isBuiltinContactSyncProvider(provider string) bool {
	switch strings.TrimSpace(provider) {
	case "gmail", "outlook":
		return true
	default:
		return false
	}
}

func uiSettingCSV(value, fallback string) map[string]bool {
	if strings.TrimSpace(value) == "" {
		value = fallback
	}
	result := make(map[string]bool)
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			result[part] = true
		}
	}
	return result
}

func (db *DB) ListContacts(ctx context.Context, userID string, filters models.ContactFilters, limit, offset int) ([]models.Contact, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	windowLimit := offset + limit
	contacts, err := db.listProfileContacts(ctx, userID, filters, windowLimit)
	if err != nil {
		return nil, err
	}
	sortContactsForList(contacts, filters)
	if offset >= len(contacts) {
		return nil, nil
	}
	end := offset + limit
	if end > len(contacts) {
		end = len(contacts)
	}
	contacts = contacts[offset:end]
	db.hydrateContactListRows(ctx, userID, contacts)
	return contacts, nil
}

func (db *DB) CountContacts(ctx context.Context, userID string, filters models.ContactFilters) (int, error) {
	return db.countProfileContacts(ctx, userID, filters)
}

// ListContactsForSelection gives every contact the list shows under these
// filters, in list order, up to limit, with what the list rows show of them;
// truncated says more matched.
func (db *DB) ListContactsForSelection(ctx context.Context, userID string, filters models.ContactFilters, limit int) (contacts []models.Contact, truncated bool, err error) {
	contacts, err = db.listProfileContacts(ctx, userID, filters, limit+1)
	if err != nil {
		return nil, false, err
	}
	sortContactsForList(contacts, filters)
	if len(contacts) > limit {
		contacts, truncated = contacts[:limit], true
	}
	return contacts, truncated, nil
}

func (db *DB) ListContactsForExport(ctx context.Context, userID string) ([]models.Contact, error) {
	contacts, err := db.listProfileContacts(ctx, userID, models.ContactFilters{}, 1000000)
	if err != nil {
		return nil, err
	}
	db.hydrateContactListRows(ctx, userID, contacts)
	return contacts, nil
}

func (db *DB) listProfileContacts(ctx context.Context, userID string, filters models.ContactFilters, limit int) ([]models.Contact, error) {
	if !profileContactsIncluded(filters) {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	where, args := contactProfileFilterSQL(userID, filters)
	args = append(args, limit)
	rows, err := db.Read().QueryContext(ctx, `
		SELECT p.id, p.display_name,
		       COALESCE((SELECT email.value
		                   FROM contact_fields email
		                  WHERE email.profile_id = p.id
		                    AND email.user_id = p.user_id
		                    AND email.kind = 'email'
		                    AND email.is_primary = 1
		                  ORDER BY email.ordinal, email.id
		                  LIMIT 1), p.primary_email),
		       COALESCE((SELECT phone.value
		                   FROM contact_fields phone
		                  WHERE phone.profile_id = p.id
		                    AND phone.user_id = p.user_id
		                    AND phone.kind = 'phone'
		                  ORDER BY CASE WHEN p.sync_enabled = 1 AND phone.source = 'canonical' THEN 0 ELSE 1 END,
		                           phone.is_primary DESC, phone.ordinal, phone.id
		                  LIMIT 1), ''),
		       p.avatar_url, p.is_deleted,
		       p.origin AS source,
		       CASE WHEN p.origin = 'manual' THEN 1 ELSE 0 END AS is_manual,
		       COALESCE((SELECT SUM(co.message_count) FROM contact_identities ci INDEXED BY idx_contact_identities_profile JOIN contact_observations co ON co.user_id = ci.user_id AND co.normalized_email = ci.normalized_value AND co.is_suppressed = 0 WHERE ci.user_id = p.user_id AND ci.profile_id = p.id AND ci.kind = 'email'), 0) AS message_count,
		       (SELECT MAX(co.last_seen_at) FROM contact_identities ci INDEXED BY idx_contact_identities_profile JOIN contact_observations co ON co.user_id = ci.user_id AND co.normalized_email = ci.normalized_value AND co.is_suppressed = 0 WHERE ci.user_id = p.user_id AND ci.profile_id = p.id AND ci.kind = 'email') AS last_seen_at,
		       p.created_at, p.updated_at, p.trashed_at, p.home,
		       COALESCE((SELECT group_concat(d.place, ',') FROM contact_remote_deletions d WHERE d.user_id = p.user_id AND d.profile_id = p.id), '') AS deleted_from
		FROM contact_profiles p
		WHERE `+where+`
		ORDER BY `+contactListOrderSQL(filters, true)+`
		LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("query contact profiles: %w", err)
	}
	defer rows.Close()

	var contacts []models.Contact
	loc := timezoneLocationFromContext(ctx)
	for rows.Next() {
		contact, err := scanProfileContactRow(ctx, rows, loc)
		if err != nil {
			return nil, err
		}
		contacts = append(contacts, contact)
	}
	return contacts, rows.Err()
}

func (db *DB) countProfileContacts(ctx context.Context, userID string, filters models.ContactFilters) (int, error) {
	if !profileContactsIncluded(filters) {
		return 0, nil
	}
	where, args := contactProfileFilterSQL(userID, filters)
	var count int
	query := `
		SELECT COUNT(*)
		FROM contact_profiles p
		WHERE ` + where
	if strings.TrimSpace(filters.Query) != "" {
		query = `
			SELECT COUNT(*)
			FROM contact_profiles p
			WHERE ` + where
	}
	err := db.Read().QueryRowContext(ctx, query, args...).Scan(&count)
	return count, err
}

func profileContactsIncluded(filters models.ContactFilters) bool {
	switch {
	case filters.Source == "observed":
		return true
	case filters.Source == "synced" || strings.HasPrefix(filters.Source, "synced:") || strings.HasPrefix(filters.Source, "book:"):
		return true
	default:
		return true
	}
}

func contactProfileFilterSQL(userID string, filters models.ContactFilters) (string, []any) {
	query := strings.TrimSpace(filters.Query)
	// Contacts still to resolve are listed with the others, marked; the
	// Unresolved filter lists them alone.
	where := `p.user_id = ? AND p.is_deleted = 0`
	if filters.Trash {
		where = `p.user_id = ? AND p.is_deleted = 1 AND p.trashed_at IS NOT NULL`
	} else if filters.Unresolved {
		where = `p.user_id = ? AND p.is_deleted = 0 AND ` + contactUnresolvedSQL("p")
	}
	args := []any{userID}
	if query != "" {
		where += ` AND (p.display_name LIKE ? OR p.primary_email LIKE ? OR EXISTS (
			SELECT 1
			FROM contact_fields email
			WHERE email.profile_id = p.id
			  AND email.user_id = p.user_id
			  AND email.kind IN ('email', 'phone')
			  AND (email.value LIKE ? OR email.normalized_value LIKE ?)
		))`
		like := "%" + query + "%"
		args = append(args, like, like, like, strings.ToLower(like))
	}
	if filters.WithEmail {
		where += ` AND (p.primary_email != '' OR EXISTS (
			SELECT 1 FROM contact_fields email
			WHERE email.profile_id = p.id AND email.user_id = p.user_id AND email.kind = 'email'
		))`
	}
	// Each filter matches a contact that matches any of its values.
	anyOf := func(clauses []string) {
		if len(clauses) > 0 {
			where += ` AND (` + strings.Join(clauses, ` OR `) + `)`
		}
	}
	var clauses []string
	for _, source := range models.ContactFilterValues(filters.Source) {
		switch source {
		case "manual":
			clauses = append(clauses, `p.origin = 'manual'`)
		case "observed":
			clauses = append(clauses, `p.origin = 'observed'`)
		case models.ContactOriginImported:
			clauses = append(clauses, `p.origin = 'imported'`)
		case "synced":
			clauses = append(clauses, `p.origin LIKE 'synced:%'`)
		default:
			if strings.HasPrefix(source, "synced:") {
				clauses = append(clauses, `p.origin = ?`)
				args = append(args, source)
			} else if bookID, ok := strings.CutPrefix(source, "book:"); ok && bookID != "" {
				// Origin only records the account, so a book's own imports are the
				// contacts from that account with a synced card in the book. Cards
				// pushed into the book from elsewhere fail the origin check.
				clauses = append(clauses, `EXISTS (
				SELECT 1 FROM contact_cards cc
				JOIN account_contact_address_books b ON b.id = cc.address_book_id AND b.user_id = cc.user_id
				WHERE cc.user_id = p.user_id AND cc.profile_id = p.id AND cc.kind = 'provider' AND cc.is_deleted = 0
				  AND cc.address_book_id = ? AND p.origin = 'synced:' || b.account_id
			)`)
				args = append(args, bookID)
			}
		}
	}
	anyOf(clauses)

	activity := models.ContactFilterValues(filters.Activity)
	if len(activity) == 1 {
		// Both values together match every contact.
		messages := `COALESCE((SELECT SUM(co.message_count) FROM contact_identities ci INDEXED BY idx_contact_identities_profile JOIN contact_observations co ON co.user_id = ci.user_id AND co.normalized_email = ci.normalized_value AND co.is_suppressed = 0 WHERE ci.user_id = p.user_id AND ci.profile_id = p.id AND ci.kind = 'email'), 0)`
		if activity[0] == "none" {
			where += ` AND ` + messages + ` = 0`
		} else if activity[0] == "seen" {
			where += ` AND ` + messages + ` > 0`
		}
	}

	clauses = nil
	for _, target := range models.ContactFilterValues(filters.SaveTarget) {
		if target == "local" {
			clauses = append(clauses, `EXISTS (SELECT 1 FROM contact_cards cc WHERE cc.user_id = p.user_id AND cc.profile_id = p.id AND cc.kind = 'local' AND cc.is_deleted = 0)`)
		} else if accountID, ok := strings.CutPrefix(target, "account:"); ok && accountID != "" {
			clauses = append(clauses, `EXISTS (SELECT 1 FROM contact_sync_memberships csm WHERE csm.user_id = p.user_id AND csm.profile_id = p.id AND csm.account_id = ? AND csm.enabled = 1)`)
			args = append(args, accountID)
		} else if bookID, ok := strings.CutPrefix(target, "book:"); ok && bookID != "" {
			clauses = append(clauses, `EXISTS (SELECT 1 FROM contact_sync_memberships csm WHERE csm.user_id = p.user_id AND csm.profile_id = p.id AND csm.address_book_id = ? AND csm.enabled = 1)`)
			args = append(args, bookID)
		}
	}
	anyOf(clauses)

	// Stored in is the contact's home, its main location, as the list shows
	// it. A copy Gofer Sync writes elsewhere doesn't count, and a home whose
	// copy the provider deleted still does, so the contact stays findable
	// while that deletion is to be resolved. An account also matches the
	// contacts living in one of its address books.
	clauses = nil
	for _, place := range models.ContactFilterValues(filters.StoredIn) {
		if place == contactHomeLocal {
			clauses = append(clauses, `p.home = 'local'`)
		} else if accountID, ok := strings.CutPrefix(place, "account:"); ok && accountID != "" {
			clauses = append(clauses, `(p.home = ? OR p.home IN (
				SELECT 'book:' || b.id FROM account_contact_address_books b WHERE b.user_id = p.user_id AND b.account_id = ?
			))`)
			args = append(args, place, accountID)
		} else if bookID, ok := strings.CutPrefix(place, "book:"); ok && bookID != "" {
			clauses = append(clauses, `p.home = ?`)
			args = append(args, place)
		}
	}
	anyOf(clauses)
	return where, args
}

func scanProfileContactRow(ctx context.Context, scanner interface{ Scan(dest ...any) error }, loc *time.Location) (models.Contact, error) {
	var c models.Contact
	var isDeleted, isManual int
	var messageCount int
	var source string
	var lastSeen, createdAt, updatedAt, trashedAt sql.NullString
	var deletedFrom string
	if err := scanner.Scan(&c.ID, &c.Name, &c.Email, &c.Phone, &c.AvatarURL, &isDeleted, &source, &isManual, &messageCount, &lastSeen, &createdAt, &updatedAt, &trashedAt, &c.StoredIn, &deletedFrom); err != nil {
		return c, err
	}
	if deletedFrom != "" {
		c.DeletedFrom = strings.Split(deletedFrom, ",")
	}
	if trashedAt.Valid {
		c.TrashedAt, c.TrashPurgeAt = contactTrashDates(ctx, trashedAt.String, loc)
	}
	c.Source = source
	c.IsManual = isManual == 1
	c.IsDeleted = isDeleted == 1
	c.MessageCount = messageCount
	c.Initials = contactInitials(c)
	c.AvatarHash = avatarresolver.GravatarHash(c.Email)
	if strings.TrimSpace(c.AvatarURL) != "" {
		c.AvatarSource = "provider_contact"
	}
	if lastSeen.Valid {
		c.LastSeenSort = lastSeen.String
		c.LastSeenAt = formatContactTime(ctx, lastSeen.String, loc)
	}
	if createdAt.Valid {
		c.CreatedSort = createdAt.String
		c.CreatedAt = formatContactTime(ctx, createdAt.String, loc)
	}
	if updatedAt.Valid {
		c.UpdatedSort = updatedAt.String
		c.UpdatedAt = formatContactTime(ctx, updatedAt.String, loc)
	}
	return c, nil
}

func contactListOrderSQL(filters models.ContactFilters, profile bool) string {
	direction := "DESC"
	if filters.SortOrder == "asc" {
		direction = "ASC"
	}
	nameColumn := "c.display_name"
	updatedColumn := "c.updated_at"
	createdColumn := "c.created_at"
	lastSeenColumn := "ce.last_seen_at"
	if profile {
		nameColumn = "p.display_name"
		updatedColumn = "p.updated_at"
		createdColumn = "p.created_at"
		lastSeenColumn = "(SELECT MAX(co.last_seen_at) FROM contact_identities ci INDEXED BY idx_contact_identities_profile JOIN contact_observations co ON co.user_id = ci.user_id AND co.normalized_email = ci.normalized_value AND co.is_suppressed = 0 WHERE ci.user_id = p.user_id AND ci.profile_id = p.id AND ci.kind = 'email')"
	}
	switch filters.SortBy {
	case "name":
		return nameColumn + " COLLATE NOCASE " + direction + ", " + updatedColumn + " DESC"
	case "created":
		return createdColumn + " " + direction + ", " + nameColumn + " COLLATE NOCASE ASC"
	case "last_interaction":
		return "(" + lastSeenColumn + " IS NULL) ASC, " + lastSeenColumn + " " + direction + ", " + nameColumn + " COLLATE NOCASE ASC"
	default:
		return updatedColumn + " " + direction + ", " + nameColumn + " COLLATE NOCASE ASC"
	}
}

func sortContactsForList(contacts []models.Contact, filters models.ContactFilters) {
	sort.SliceStable(contacts, func(i, j int) bool {
		left, right := contacts[i], contacts[j]
		var leftValue, rightValue string
		switch filters.SortBy {
		case "name":
			leftValue, rightValue = strings.ToLower(left.Name), strings.ToLower(right.Name)
		case "created":
			leftValue, rightValue = left.CreatedSort, right.CreatedSort
		case "last_interaction":
			leftValue, rightValue = left.LastSeenSort, right.LastSeenSort
		default:
			leftValue, rightValue = left.UpdatedSort, right.UpdatedSort
		}
		if leftValue != rightValue {
			if leftValue == "" {
				return false
			}
			if rightValue == "" {
				return true
			}
			if filters.SortOrder == "asc" {
				return leftValue < rightValue
			}
			return leftValue > rightValue
		}
		return strings.ToLower(left.Name) < strings.ToLower(right.Name)
	})
}

func (db *DB) SearchContacts(ctx context.Context, userID, query string, limit int) ([]models.Contact, error) {
	if limit <= 0 || limit > 50 {
		limit = 12
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	// Several contacts may share an address; it is suggested once, from the
	// contact changed last. Ask for more to fill the limit after that.
	contacts, err := db.listProfileContacts(ctx, userID, models.ContactFilters{Query: query, WithEmail: true}, limit*3)
	if err != nil {
		return nil, err
	}
	sortContactsForList(contacts, models.ContactFilters{SortBy: "updated", SortOrder: "desc"})
	seen := make(map[string]bool, len(contacts))
	unique := contacts[:0]
	for _, contact := range contacts {
		email := normalizeContactEmail(contact.Email)
		if email != "" {
			if seen[email] {
				continue
			}
			seen[email] = true
		}
		unique = append(unique, contact)
	}
	contacts = unique
	if len(contacts) > limit {
		contacts = contacts[:limit]
	}
	db.hydrateContactListRows(ctx, userID, contacts)
	return contacts, nil
}

func (db *DB) hydrateContactListRows(ctx context.Context, userID string, contacts []models.Contact) {
	if len(contacts) == 0 {
		return
	}
	db.hydrateContactAvatars(ctx, contacts)
	if err := db.hydrateContactWorkForList(ctx, userID, contacts); err != nil {
		return
	}
	if err := db.hydrateContactSyncForList(ctx, userID, contacts); err != nil {
		return
	}
	if err := db.hydrateContactAddressBooksForList(ctx, userID, contacts); err != nil {
		return
	}
}

// hydrateContactWorkForList fills the organization, job title and notes the
// list can show, chosen as the contact's own page chooses them: among its synced
// values when Gofer Sync is on, the best one (bestContactProfileField).
func (db *DB) hydrateContactWorkForList(ctx context.Context, userID string, contacts []models.Contact) error {
	ids := make([]any, 0, len(contacts)+1)
	ids = append(ids, userID)
	byID := make(map[string]int, len(contacts))
	for i := range contacts {
		byID[contacts[i].ID] = i
		ids = append(ids, contacts[i].ID)
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT f.profile_id, f.kind, f.value, f.source, f.is_primary,
		       p.sync_enabled = 1 AND EXISTS (
		           SELECT 1 FROM contact_fields c
		            WHERE c.user_id = f.user_id AND c.profile_id = f.profile_id AND c.source = 'canonical'
		       )
		FROM contact_fields f
		JOIN contact_profiles p ON p.user_id = f.user_id AND p.id = f.profile_id
		WHERE f.user_id = ? AND f.profile_id IN (`+sqlPlaceholders(len(contacts))+`)
		  AND f.kind IN ('organization', 'title', 'notes', 'note')
		ORDER BY f.profile_id, f.kind, f.ordinal, f.value COLLATE NOCASE`, ids...)
	if err != nil {
		return fmt.Errorf("query contact work fields: %w", err)
	}
	defer rows.Close()
	fields := make(map[string][]models.ContactField)
	for rows.Next() {
		var profileID string
		var field models.ContactField
		var canonicalOnly bool
		if err := rows.Scan(&profileID, &field.Kind, &field.Value, &field.Source, &field.IsPrimary, &canonicalOnly); err != nil {
			return err
		}
		if canonicalOnly && field.Source != "canonical" {
			continue
		}
		fields[profileID] = append(fields[profileID], field)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for profileID, profileFields := range fields {
		i, ok := byID[profileID]
		if !ok {
			continue
		}
		if contacts[i].Organization == "" {
			contacts[i].Organization = bestContactProfileFieldValue(profileFields, "organization")
		}
		if contacts[i].Title == "" {
			contacts[i].Title = bestContactProfileFieldValue(profileFields, "title")
		}
		if contacts[i].Notes == "" {
			contacts[i].Notes = bestContactProfileFieldValue(profileFields, "notes")
		}
		if contacts[i].Notes == "" {
			contacts[i].Notes = bestContactProfileFieldValue(profileFields, "note")
		}
	}
	return nil
}

// hydrateContactSyncForList fills whether the list's contacts have Gofer
// Sync on, and how their last sync went, as the contact's page says it.
func (db *DB) hydrateContactSyncForList(ctx context.Context, userID string, contacts []models.Contact) error {
	args := make([]any, 0, len(contacts)+1)
	args = append(args, userID)
	byID := make(map[string]int, len(contacts))
	for i := range contacts {
		byID[contacts[i].ID] = i
		args = append(args, contacts[i].ID)
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT p.id, p.sync_enabled, COALESCE(op.status, ''), COALESCE(op.last_error, '')
		FROM contact_profiles p
		LEFT JOIN (
			SELECT contact_id, status, last_error,
			       ROW_NUMBER() OVER (PARTITION BY contact_id ORDER BY created_at DESC, updated_at DESC) AS latest
			FROM contact_sync_operations
			WHERE user_id = ?1
		) op ON op.contact_id = p.id AND op.latest = 1
		WHERE p.user_id = ?1 AND p.id IN (`+sqlPlaceholders(len(contacts))+`)`, args...)
	if err != nil {
		return fmt.Errorf("query contact sync states: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, status, lastError string
		var enabled bool
		if err := rows.Scan(&id, &enabled, &status, &lastError); err != nil {
			return err
		}
		if i, ok := byID[id]; ok {
			contacts[i].GoferSyncEnabled = enabled
			contacts[i].SyncStatus = status
			contacts[i].SyncError = lastError
		}
	}
	return rows.Err()
}

func (db *DB) hydrateContactAvatars(ctx context.Context, contacts []models.Contact) {
	pointers := make([]*models.Contact, len(contacts))
	for i := range contacts {
		pointers[i] = &contacts[i]
	}
	db.hydrateContactAvatarsFor(ctx, pointers)
}

// hydrateContactAvatarsFor fills avatar status and URL for many contacts with
// one query, reading whether an image is stored but not the image itself.
// A contact with a provider photo keeps it; one without a known avatar gets
// the status "unknown".
func (db *DB) hydrateContactAvatarsFor(ctx context.Context, contacts []*models.Contact) {
	indexesByHash := make(map[string][]int)
	var hashes []string
	for i, contact := range contacts {
		if contact == nil {
			continue
		}
		if strings.TrimSpace(contact.AvatarURL) != "" {
			if strings.TrimSpace(contact.AvatarSource) == "" {
				contact.AvatarSource = "provider_contact"
			}
			continue
		}
		hash := strings.ToLower(strings.TrimSpace(contact.AvatarHash))
		if hash == "" {
			continue
		}
		contact.AvatarStatus = "unknown"
		if _, ok := indexesByHash[hash]; !ok {
			hashes = append(hashes, hash)
		}
		indexesByHash[hash] = append(indexesByHash[hash], i)
	}
	if len(hashes) == 0 {
		return
	}
	cache := db
	if db.senderAvatarCache != nil {
		cache = db.senderAvatarCache
	}
	rows, err := cache.Read().QueryContext(ctx, `
		SELECT email_hash, source, status, storage_path, image_data IS NOT NULL, expires_at
		FROM sender_avatars
		WHERE email_hash IN (`+sqlPlaceholders(len(hashes))+`)`, stringsToAny(hashes)...)
	if err != nil {
		return
	}
	defer rows.Close()
	now := time.Now()
	for rows.Next() {
		var hash, source, status, storagePath string
		var hasImage int
		var expiresAt sql.NullTime
		if err := rows.Scan(&hash, &source, &status, &storagePath, &hasImage, &expiresAt); err != nil {
			return
		}
		hash = strings.ToLower(strings.TrimSpace(hash))
		for _, idx := range indexesByHash[hash] {
			contacts[idx].AvatarStatus = status
			contacts[idx].AvatarSource = source
			if status == "found" && (storagePath != "" || hasImage != 0) && (!expiresAt.Valid || now.Before(expiresAt.Time)) {
				contacts[idx].AvatarURL = senderAvatarURL(hash, expiresAtVersion(expiresAt))
			}
		}
	}
}

func expiresAtVersion(expiresAt sql.NullTime) int64 {
	if expiresAt.Valid {
		return expiresAt.Time.Unix()
	}
	return 0
}

func (db *DB) hydrateContactAddressBooksForList(ctx context.Context, userID string, contacts []models.Contact) error {
	indexesByID := make(map[string][]int)
	var ids []string
	for i := range contacts {
		id := strings.TrimSpace(contacts[i].ID)
		if id == "" {
			continue
		}
		if _, ok := indexesByID[id]; !ok {
			ids = append(ids, id)
		}
		indexesByID[id] = append(indexesByID[id], i)
	}
	if len(ids) == 0 {
		return nil
	}
	args := append([]any{userID}, stringsToAny(ids)...)
	rows, err := db.Read().QueryContext(ctx, `
		SELECT DISTINCT cc.profile_id, ab.id, ab.account_id, COALESCE(NULLIF(a.display_name, ''), a.email_address), ab.name, ab.url, ab.is_default
		FROM contact_cards cc
		JOIN account_contact_address_books ab ON ab.account_id = cc.account_id
		JOIN accounts a ON a.id = ab.account_id
		WHERE cc.user_id = ?
		  AND cc.profile_id IN (`+sqlPlaceholders(len(ids))+`)
		  AND cc.kind = 'provider' AND cc.provider IN ('carddav', 'jmap') AND cc.is_deleted = 0
		  AND (cc.address_book_id = ab.id OR (cc.provider = 'carddav' AND cc.address_book_id = '' AND cc.remote_id LIKE ab.url || '%'))
		ORDER BY cc.profile_id, a.email_address COLLATE NOCASE, ab.is_default DESC, ab.name COLLATE NOCASE, ab.url`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var contactID string
		var book models.ContactAddressBook
		var isDefault int
		if err := rows.Scan(&contactID, &book.ID, &book.AccountID, &book.AccountName, &book.Name, &book.URL, &isDefault); err != nil {
			return err
		}
		book.Selected = true
		book.Default = isDefault == 1
		for _, idx := range indexesByID[contactID] {
			contacts[idx].SourceBooks = append(contacts[idx].SourceBooks, book)
		}
	}
	return rows.Err()
}

func (db *DB) GetContact(ctx context.Context, userID, contactID string) (*models.Contact, error) {
	contact, _, err := db.GetContactWithProfile(ctx, userID, contactID)
	return contact, err
}

func (db *DB) GetContactWithProfile(ctx context.Context, userID, contactID string) (*models.Contact, *models.ContactProfile, error) {
	return db.getContactWithProfile(ctx, userID, contactID, false)
}

// GetContactWithProfileIncludingTrash is GetContactWithProfile that also
// finds a contact in the Trash.
func (db *DB) GetContactWithProfileIncludingTrash(ctx context.Context, userID, contactID string) (*models.Contact, *models.ContactProfile, error) {
	return db.getContactWithProfile(ctx, userID, contactID, true)
}

// GetContactIncludingTrash is GetContact that also finds a contact in the
// Trash, which is shown read-only, to restore or delete for good.
func (db *DB) GetContactIncludingTrash(ctx context.Context, userID, contactID string) (*models.Contact, error) {
	contact, _, err := db.getContactWithProfile(ctx, userID, contactID, true)
	return contact, err
}

func (db *DB) getContactWithProfile(ctx context.Context, userID, contactID string, includeTrash bool) (*models.Contact, *models.ContactProfile, error) {
	if contactID == "" {
		return nil, nil, nil
	}
	profile, err := db.GetContactProfile(ctx, userID, contactID)
	if err != nil {
		return nil, nil, err
	}
	if profile == nil || (profile.IsDeleted && !(includeTrash && profile.TrashedAt != "")) {
		return nil, nil, nil
	}
	contact, err := db.contactFromProfile(ctx, userID, *profile)
	if err != nil {
		return nil, nil, err
	}
	if profile.TrashedAt != "" {
		contact.TrashedAt, contact.TrashPurgeAt = contactTrashDates(ctx, profile.TrashedAt, timezoneLocationFromContext(ctx))
	}
	db.hydrateContactAvatar(ctx, &contact)
	contact.SaveTargets, _ = db.GetContactSaveTargets(ctx, userID, contactID)
	_ = db.hydrateContactAddressBooks(ctx, userID, &contact)
	_ = db.hydrateContactSyncState(ctx, userID, &contact)
	if deletions, err := db.ContactRemoteDeletions(ctx, userID, contactID); err == nil {
		for _, deletion := range deletions {
			contact.DeletedFrom = append(contact.DeletedFrom, deletion.Place)
		}
	}
	return &contact, profile, nil
}

// Mail activity belongs to an address: every contact with it shows the
// messages exchanged with it. The queries go from a contact's addresses,
// INDEXED BY its identities by contact, to the one observation of each:
// SQLite otherwise walks every address of the user for every contact.
func (db *DB) contactFromProfile(ctx context.Context, userID string, profile models.ContactProfile) (models.Contact, error) {
	contact := contactValuesFromProfile(ctx, profile)
	if strings.TrimSpace(contact.AvatarURL) == "" {
		contact.AvatarURL = db.providerContactAvatarFallback(ctx, userID, profile, contact.Email)
	}
	var messageCount int
	var lastSeen sql.NullString
	if err := db.Read().QueryRowContext(ctx, `
		SELECT
			COALESCE((SELECT SUM(co.message_count) FROM contact_identities ci INDEXED BY idx_contact_identities_profile JOIN contact_observations co ON co.user_id = ci.user_id AND co.normalized_email = ci.normalized_value AND co.is_suppressed = 0 WHERE ci.user_id = ? AND ci.profile_id = ? AND ci.kind = 'email'), 0),
			(SELECT MAX(co.last_seen_at) FROM contact_identities ci INDEXED BY idx_contact_identities_profile JOIN contact_observations co ON co.user_id = ci.user_id AND co.normalized_email = ci.normalized_value AND co.is_suppressed = 0 WHERE ci.user_id = ? AND ci.profile_id = ? AND ci.kind = 'email')`,
		userID, profile.ID, userID, profile.ID).Scan(&messageCount, &lastSeen); err != nil {
		return contact, err
	}
	contact.MessageCount = messageCount
	if lastSeen.Valid {
		contact.LastSeenAt = formatContactTime(ctx, lastSeen.String, timezoneLocationFromContext(ctx))
	}
	contact.Initials = contactInitials(contact)
	contact.AvatarHash = avatarresolver.GravatarHash(contact.Email)
	if strings.TrimSpace(contact.AvatarURL) != "" {
		contact.AvatarSource = "provider_contact"
	}
	return contact, nil
}

// contactValuesFromProfile projects provider-writable fields without opening a
// database. UI hydration is performed by contactFromProfile; an outbound worker
// can project the same canonical fields inside its snapshot transaction.
func contactValuesFromProfile(ctx context.Context, profile models.ContactProfile) models.Contact {
	effectiveFields := profile.Fields
	if profile.SyncEnabled {
		canonicalFields := make([]models.ContactField, 0, len(profile.Fields))
		for _, field := range profile.Fields {
			if field.Source == "canonical" {
				canonicalFields = append(canonicalFields, field)
			}
		}
		if len(canonicalFields) > 0 {
			effectiveFields = canonicalFields
		}
	}
	contact := models.Contact{
		ID:               profile.ID,
		Name:             profile.DisplayName,
		Email:            profile.PrimaryEmail,
		AvatarURL:        strings.TrimSpace(profile.AvatarURL),
		Source:           profile.Origin,
		StoredIn:         profile.Home,
		IsManual:         profile.Origin == "manual",
		GoferSyncEnabled: profile.SyncEnabled,
		IsDeleted:        profile.IsDeleted,
	}
	loc := timezoneLocationFromContext(ctx)
	contact.CreatedSort = profile.CreatedAt
	contact.CreatedAt = formatContactTime(ctx, profile.CreatedAt, loc)
	contact.UpdatedSort = profile.UpdatedAt
	contact.UpdatedAt = formatContactTime(ctx, profile.UpdatedAt, loc)
	if contact.Email == "" {
		contact.Email = bestContactProfileFieldValue(effectiveFields, "email")
	}
	emailField := bestContactProfileField(effectiveFields, "email")
	if contact.Email == "" {
		contact.Email = strings.TrimSpace(emailField.Value)
	}
	contact.EmailLabel = contactStoredFieldLabel(emailField.Label, "primary")
	phoneField := bestContactProfileField(effectiveFields, "phone")
	contact.Phone = strings.TrimSpace(phoneField.Value)
	contact.PhoneLabel = contactStoredFieldLabel(phoneField.Label, "primary")
	contact.Organization = bestContactProfileFieldValue(effectiveFields, "organization")
	contact.Title = bestContactProfileFieldValue(effectiveFields, "title")
	contact.Notes = bestContactProfileFieldValue(effectiveFields, "notes")
	if contact.Notes == "" {
		contact.Notes = bestContactProfileFieldValue(effectiveFields, "note")
	}
	for _, field := range effectiveFields {
		switch field.Kind {
		case "email":
			if !sameContactValue(field.Value, contact.Email) {
				before := len(contact.AdditionalEmails)
				contact.AdditionalEmails = appendContactValue(contact.AdditionalEmails, field.Value)
				if len(contact.AdditionalEmails) > before {
					contact.AdditionalEmailLabels = append(contact.AdditionalEmailLabels, contactStoredFieldLabel(field.Label, "alternate"))
				}
			}
		case "phone":
			if !sameContactValue(field.Value, contact.Phone) {
				before := len(contact.AdditionalPhones)
				contact.AdditionalPhones = appendContactValue(contact.AdditionalPhones, field.Value)
				if len(contact.AdditionalPhones) > before {
					contact.AdditionalPhoneLabels = append(contact.AdditionalPhoneLabels, contactStoredFieldLabel(field.Label, "alternate"))
				}
			}
		}
	}
	return contact
}

func (db *DB) providerContactAvatarFallback(ctx context.Context, userID string, profile models.ContactProfile, email string) string {
	// Each contact is its own: another one with the address doesn't lend
	// it its photo, only this contact's own copies on accounts do.
	if userID == "" {
		return ""
	}
	for _, card := range profile.Cards {
		if card.IsDeleted || strings.TrimSpace(card.Provider) == "" || strings.TrimSpace(card.AccountID) == "" || strings.TrimSpace(card.RemoteID) == "" {
			continue
		}
		var providerAccountID string
		if err := db.Read().QueryRowContext(ctx, `
			SELECT provider_account_id
			FROM accounts
			WHERE user_id = ? AND id = ? AND provider = ?`, userID, card.AccountID, card.Provider).Scan(&providerAccountID); err != nil || strings.TrimSpace(providerAccountID) == "" {
			continue
		}
		var avatarURL string
		err := db.Read().QueryRowContext(ctx, `
			SELECT cp.avatar_url
			FROM contact_cards cc
			JOIN contact_profiles cp ON cp.id = cc.profile_id AND cp.user_id = cc.user_id
			JOIN accounts a ON a.id = cc.account_id AND a.user_id = cc.user_id
			WHERE cc.provider = ?
			  AND cc.remote_id = ?
			  AND a.provider_account_id = ?
			  AND a.provider = ?
			  AND cp.is_deleted = 0
			  AND cp.avatar_url != ''
			ORDER BY cp.updated_at DESC
			LIMIT 1`, card.Provider, card.RemoteID, providerAccountID, card.Provider).Scan(&avatarURL)
		if err == nil && strings.TrimSpace(avatarURL) != "" {
			return strings.TrimSpace(avatarURL)
		}
	}
	return ""
}

func (db *DB) hydrateContactSyncState(ctx context.Context, userID string, contact *models.Contact) error {
	if contact == nil || strings.TrimSpace(contact.ID) == "" {
		return nil
	}
	op, err := db.LatestContactSyncOperationForContact(ctx, userID, contact.ID)
	if err != nil || op == nil {
		return err
	}
	contact.SyncStatus = op.Status
	contact.SyncError = op.LastError
	if !op.UpdatedAt.IsZero() {
		contact.SyncUpdatedAt = i18n.Dates(ctx).DateTime(op.UpdatedAt.In(timezoneLocationFromContext(ctx)))
	}
	return nil
}

func (db *DB) hydrateContactAddressBooks(ctx context.Context, userID string, contact *models.Contact) error {
	if contact == nil || strings.TrimSpace(contact.ID) == "" {
		return nil
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT DISTINCT ab.id, ab.account_id, COALESCE(NULLIF(a.display_name, ''), a.email_address), ab.name, ab.url, ab.is_default
		FROM contact_cards cc
		JOIN account_contact_address_books ab ON ab.account_id = cc.account_id
		JOIN accounts a ON a.id = ab.account_id
		WHERE cc.user_id = ?
		  AND cc.profile_id = ?
		  AND cc.kind = 'provider' AND cc.provider IN ('carddav', 'jmap') AND cc.is_deleted = 0
		  AND (cc.address_book_id = ab.id OR (cc.provider = 'carddav' AND cc.address_book_id = '' AND cc.remote_id LIKE ab.url || '%'))
		ORDER BY a.email_address COLLATE NOCASE, ab.is_default DESC, ab.name COLLATE NOCASE, ab.url`, userID, contact.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	contact.SourceBooks = nil
	for rows.Next() {
		var book models.ContactAddressBook
		var isDefault int
		if err := rows.Scan(&book.ID, &book.AccountID, &book.AccountName, &book.Name, &book.URL, &isDefault); err != nil {
			return err
		}
		book.Selected = true
		book.Default = isDefault == 1
		contact.SourceBooks = append(contact.SourceBooks, book)
	}
	return rows.Err()
}

func (db *DB) ListContactAddressBooks(ctx context.Context, userID string) ([]models.ContactAddressBook, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT ab.id, ab.account_id, COALESCE(NULLIF(a.display_name, ''), a.email_address), ab.name, ab.url, ab.is_default, ab.last_sync_token
		FROM account_contact_address_books ab
		JOIN accounts a ON a.id = ab.account_id
		JOIN account_contact_sync_configs acc ON acc.account_id = ab.account_id AND acc.user_id = ab.user_id
		WHERE ab.user_id = ? AND acc.enabled = 1 AND COALESCE(a.is_deleting, 0) = 0
		ORDER BY a.email_address COLLATE NOCASE, ab.is_default DESC, ab.name COLLATE NOCASE, ab.url`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var books []models.ContactAddressBook
	for rows.Next() {
		var book models.ContactAddressBook
		var isDefault int
		if err := rows.Scan(&book.ID, &book.AccountID, &book.AccountName, &book.Name, &book.URL, &isDefault, &book.LastSyncToken); err != nil {
			return nil, err
		}
		book.Selected = true
		book.Default = isDefault == 1
		books = append(books, book)
	}
	return books, rows.Err()
}

func (db *DB) GetContactAddressBook(ctx context.Context, userID, bookID string) (models.ContactAddressBook, error) {
	var book models.ContactAddressBook
	var isDefault int
	err := db.Read().QueryRowContext(ctx, `
		SELECT ab.id, ab.account_id, COALESCE(NULLIF(a.display_name, ''), a.email_address), ab.name, ab.url, ab.is_default, ab.last_sync_token
		FROM account_contact_address_books ab
		JOIN accounts a ON a.id = ab.account_id
		JOIN account_contact_sync_configs acc ON acc.account_id = ab.account_id AND acc.user_id = ab.user_id
		WHERE ab.user_id = ? AND ab.id = ? AND acc.enabled = 1 AND COALESCE(a.is_deleting, 0) = 0`, userID, bookID).Scan(&book.ID, &book.AccountID, &book.AccountName, &book.Name, &book.URL, &isDefault, &book.LastSyncToken)
	if err != nil {
		return book, err
	}
	book.Selected = true
	book.Default = isDefault == 1
	return book, nil
}

func (db *DB) RecentContactEmails(ctx context.Context, userID, email string, limit int) ([]models.Email, error) {
	normalized := normalizeContactEmail(email)
	if userID == "" || normalized == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 50 {
		limit = 10
	}

	rows, err := db.Read().QueryContext(ctx, `
		WITH matches AS (
			SELECT m.id, m.account_id, a.color AS account_color, m.subject, m.from_name, m.from_email,
			       m.date_received, m.snippet, m.has_attachments, m.body_text_path, m.body_html_path,
			       mfs.folder_id, mfs.is_read, mfs.is_starred, m.thread_id, f.shared_mailbox != '' AS is_shared,
			       ROW_NUMBER() OVER (
			         PARTITION BY m.id
			         ORDER BY CASE f.role WHEN 'inbox' THEN 0 WHEN 'sent' THEN 1 WHEN 'archive' THEN 2 ELSE 3 END, f.sort_order, f.name
			       ) AS folder_rank
			FROM messages m
			JOIN accounts a ON m.account_id = a.id
			JOIN message_folder_state mfs ON m.id = mfs.message_id
			JOIN folders f ON mfs.folder_id = f.id AND f.account_id = m.account_id
			WHERE a.user_id = ?
			  AND mfs.is_deleted = 0
			  AND (
			    lower(trim(m.from_email)) = ?
			    OR EXISTS (
			      SELECT 1 FROM message_recipients mr
			      WHERE mr.message_id = m.id AND lower(trim(mr.email)) = ?
			    )
			  )
		)
		SELECT id, account_id, account_color, subject, from_name, from_email, date_received, snippet, has_attachments, body_text_path, body_html_path,
		       has_attachments AS thread_has_attachments, folder_id, is_read, is_starred, thread_id, 1 AS thread_count, 0 AS multiple_mailboxes, is_shared
		FROM matches
		WHERE folder_rank = 1
		ORDER BY date_received DESC, id DESC
		LIMIT ?`, userID, normalized, normalized, limit)
	if err != nil {
		return nil, fmt.Errorf("recent contact emails: %w", err)
	}
	defer rows.Close()
	return db.scanEmailRows(ctx, rows)
}

func (db *DB) GetContactSaveTargets(ctx context.Context, userID, contactID string) ([]string, error) {
	if targets, ok, err := db.getProfileContactSaveTargets(ctx, userID, contactID); err != nil {
		return nil, err
	} else if ok {
		return targets, nil
	}
	return nil, nil
}

func (db *DB) getProfileContactSaveTargets(ctx context.Context, userID, profileID string) ([]string, bool, error) {
	var exists int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_profiles WHERE user_id = ? AND id = ?`, userID, profileID).Scan(&exists); err != nil {
		return nil, false, err
	}
	if exists == 0 {
		return nil, false, nil
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT account_id, address_book_id
		FROM contact_sync_memberships
		WHERE user_id = ? AND profile_id = ? AND enabled = 1
		ORDER BY account_id, address_book_id`, userID, profileID)
	if err != nil {
		return nil, true, err
	}
	defer rows.Close()
	seen := make(map[string]bool)
	var targets []string
	var localCount int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_cards WHERE user_id = ? AND profile_id = ? AND kind = 'local' AND is_deleted = 0`, userID, profileID).Scan(&localCount); err != nil {
		return nil, true, err
	}
	if localCount > 0 {
		seen["local"] = true
		targets = append(targets, "local")
	}
	for rows.Next() {
		var accountID, bookID string
		if err := rows.Scan(&accountID, &bookID); err != nil {
			return nil, true, err
		}
		target := ""
		switch {
		case strings.TrimSpace(bookID) != "":
			target = "book:" + strings.TrimSpace(bookID)
		case strings.TrimSpace(accountID) != "":
			target = "account:" + strings.TrimSpace(accountID)
		}
		if target != "" && !seen[target] {
			seen[target] = true
			targets = append(targets, target)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	return targets, true, nil
}

func (db *DB) AddContactSaveTarget(ctx context.Context, userID, contactID, target string) error {
	target = strings.TrimSpace(target)
	if userID == "" || contactID == "" || target == "" {
		return nil
	}
	profile, err := db.GetContactProfile(ctx, userID, contactID)
	if err != nil {
		return err
	}
	if profile == nil {
		return sql.ErrNoRows
	}
	if target == "local" {
		return db.upsertContactCard(ctx, models.ContactCard{UserID: userID, ProfileID: contactID, Kind: "local"})
	}
	if !strings.HasPrefix(target, "account:") && !strings.HasPrefix(target, "book:") {
		return nil
	}
	current, err := db.GetContactSaveTargets(ctx, userID, contactID)
	if err != nil {
		return err
	}
	return db.ReplaceContactSyncMemberships(ctx, userID, contactID, append(current, target))
}

func normalizeContactSaveTargets(targets []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(targets)+1)
	for _, target := range targets {
		target = strings.TrimSpace(target)
		if target == "" || seen[target] {
			continue
		}
		seen[target] = true
		out = append(out, target)
	}
	if len(out) == 0 {
		out = append(out, "local")
	}
	return out
}

func (db *DB) UpsertContactSource(ctx context.Context, source ContactSource) error {
	if strings.TrimSpace(source.UserID) == "" || strings.TrimSpace(source.ContactID) == "" || strings.TrimSpace(source.Provider) == "" || strings.TrimSpace(source.AccountID) == "" {
		return nil
	}
	profile, err := db.GetContactProfile(ctx, source.UserID, source.ContactID)
	if err != nil {
		return err
	}
	if profile == nil {
		return sql.ErrNoRows
	}
	return db.upsertContactCard(ctx, models.ContactCard{
		UserID:        strings.TrimSpace(source.UserID),
		ProfileID:     strings.TrimSpace(source.ContactID),
		Kind:          "provider",
		Provider:      strings.TrimSpace(source.Provider),
		AccountID:     strings.TrimSpace(source.AccountID),
		AddressBookID: strings.TrimSpace(source.AddressBookID),
		RemoteID:      strings.TrimSpace(source.RemoteID),
		Etag:          strings.TrimSpace(source.Etag),
	})
}

func (db *DB) upsertContactCard(ctx context.Context, card models.ContactCard) error {
	if strings.TrimSpace(card.UserID) == "" || strings.TrimSpace(card.ProfileID) == "" || strings.TrimSpace(card.Kind) == "" {
		return nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := upsertContactCardTx(ctx, tx, card); err != nil {
		return err
	}
	return tx.Commit()
}

func upsertContactCardTx(ctx context.Context, tx *sql.Tx, card models.ContactCard) error {
	card.UserID = strings.TrimSpace(card.UserID)
	card.ProfileID = strings.TrimSpace(card.ProfileID)
	card.Kind = strings.TrimSpace(card.Kind)
	card.Provider = strings.TrimSpace(card.Provider)
	card.AccountID = strings.TrimSpace(card.AccountID)
	card.AddressBookID = strings.TrimSpace(card.AddressBookID)
	card.RemoteID = strings.TrimSpace(card.RemoteID)
	card.Etag = strings.TrimSpace(card.Etag)
	if card.UserID == "" || card.ProfileID == "" || card.Kind == "" {
		return nil
	}
	card.ID = strings.TrimSpace(card.ID)
	if card.ID == "" {
		query := `
			SELECT id
			FROM contact_cards
			WHERE user_id = ? AND profile_id = ? AND kind = ?
			  AND provider = ? AND account_id = ? AND address_book_id = ? AND remote_id = ?
			ORDER BY updated_at DESC
			LIMIT 1`
		err := tx.QueryRowContext(ctx, query, card.UserID, card.ProfileID, card.Kind, card.Provider, card.AccountID, card.AddressBookID, card.RemoteID).Scan(&card.ID)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if card.ID == "" && card.Kind == "provider" && card.RemoteID != "" {
			err = tx.QueryRowContext(ctx, `
				SELECT id
				FROM contact_cards
				WHERE user_id = ? AND kind = 'provider' AND provider = ? AND account_id = ? AND remote_id = ?
				ORDER BY updated_at DESC
				LIMIT 1`, card.UserID, card.Provider, card.AccountID, card.RemoteID).Scan(&card.ID)
			if err != nil && err != sql.ErrNoRows {
				return err
			}
		}
		if card.ID == "" {
			card.ID = uuid.NewString()
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO contact_cards (id, user_id, profile_id, kind, provider, account_id, address_book_id, remote_id, etag, raw_payload, raw_payload_type, sync_status, last_error, is_deleted)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
		ON CONFLICT(id) DO UPDATE SET
			profile_id = excluded.profile_id,
			kind = excluded.kind,
			provider = excluded.provider,
			account_id = excluded.account_id,
			address_book_id = excluded.address_book_id,
			remote_id = excluded.remote_id,
			etag = excluded.etag,
			raw_payload = excluded.raw_payload,
			raw_payload_type = excluded.raw_payload_type,
			sync_status = excluded.sync_status,
			last_error = excluded.last_error,
			is_deleted = 0,
			updated_at = CURRENT_TIMESTAMP`,
		card.ID, card.UserID, card.ProfileID, card.Kind, card.Provider, card.AccountID, card.AddressBookID, card.RemoteID, card.Etag, card.RawPayload, card.RawPayloadType, card.SyncStatus, card.LastError); err != nil {
		return err
	}
	if card.Kind == "provider" {
		return contactHomeForAccountTx(ctx, tx, card.UserID, card.ProfileID, card.AccountID, card.AddressBookID)
	}
	return nil
}

func (db *DB) GetContactSource(ctx context.Context, userID, contactID, provider, accountID string) (*ContactSource, error) {
	var source ContactSource
	err := db.Read().QueryRowContext(ctx, `
		SELECT profile_id, user_id, provider, account_id, address_book_id, remote_id, etag, '' AS sync_token
		FROM contact_cards
		WHERE user_id = ? AND profile_id = ? AND provider = ? AND account_id = ? AND kind = 'provider' AND is_deleted = 0
		ORDER BY updated_at DESC
		LIMIT 1`, userID, contactID, provider, accountID).Scan(&source.ContactID, &source.UserID, &source.Provider, &source.AccountID, &source.AddressBookID, &source.RemoteID, &source.Etag, &source.SyncToken)
	if err == nil {
		return &source, nil
	}
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &source, nil
}

func (db *DB) GetContactSources(ctx context.Context, userID, contactID, provider string) ([]ContactSource, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT profile_id, user_id, provider, account_id, address_book_id, remote_id, etag, '' AS sync_token
		FROM contact_cards
		WHERE user_id = ? AND profile_id = ? AND provider = ? AND kind = 'provider' AND is_deleted = 0
		ORDER BY account_id, address_book_id, remote_id`, userID, contactID, provider)
	if err != nil {
		return nil, err
	}
	return scanContactSourceRows(rows)
}

func (db *DB) GetContactSourceByRemoteID(ctx context.Context, userID, provider, accountID, remoteID string) (*ContactSource, error) {
	var source ContactSource
	err := db.Read().QueryRowContext(ctx, `
		SELECT profile_id, user_id, provider, account_id, address_book_id, remote_id, etag, '' AS sync_token
		FROM contact_cards
		WHERE user_id = ? AND provider = ? AND account_id = ? AND remote_id = ? AND kind = 'provider' AND is_deleted = 0`, userID, provider, accountID, remoteID).Scan(&source.ContactID, &source.UserID, &source.Provider, &source.AccountID, &source.AddressBookID, &source.RemoteID, &source.Etag, &source.SyncToken)
	if err == nil {
		return &source, nil
	}
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &source, nil
}

func (db *DB) ListContactSourcesForAccount(ctx context.Context, userID, provider, accountID string) ([]ContactSource, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT profile_id, user_id, provider, account_id, address_book_id, remote_id, etag, '' AS sync_token
		FROM contact_cards
		WHERE user_id = ? AND provider = ? AND account_id = ? AND kind = 'provider' AND is_deleted = 0
		ORDER BY remote_id`, userID, provider, accountID)
	if err != nil {
		return nil, err
	}
	return scanContactSourceRows(rows)
}

func (db *DB) ListContactSourcesForEmail(ctx context.Context, userID, provider, accountID, email string) ([]ContactSource, error) {
	normalized := normalizeContactEmail(email)
	if userID == "" || provider == "" || accountID == "" || normalized == "" {
		return nil, nil
	}
	rows, err := db.Read().QueryContext(ctx, `
		SELECT cc.profile_id, cc.user_id, cc.provider, cc.account_id, cc.address_book_id, cc.remote_id, cc.etag, '' AS sync_token
		FROM contact_cards cc
		JOIN contact_fields cf ON cf.profile_id = cc.profile_id AND cf.user_id = cc.user_id
		JOIN contact_profiles cp ON cp.id = cc.profile_id AND cp.user_id = cc.user_id
		WHERE cc.user_id = ? AND cc.provider = ? AND cc.account_id = ? AND cf.kind = 'email' AND cf.normalized_value = ? AND cc.kind = 'provider' AND cc.is_deleted = 0 AND cp.is_deleted = 0
		ORDER BY cc.remote_id`, userID, provider, accountID, normalized)
	if err != nil {
		return nil, err
	}
	return scanContactSourceRows(rows)
}

func scanContactSourceRows(rows *sql.Rows) ([]ContactSource, error) {
	defer rows.Close()
	var sources []ContactSource
	for rows.Next() {
		var source ContactSource
		if err := rows.Scan(&source.ContactID, &source.UserID, &source.Provider, &source.AccountID, &source.AddressBookID, &source.RemoteID, &source.Etag, &source.SyncToken); err != nil {
			return nil, err
		}
		sources = append(sources, source)
	}
	return sources, rows.Err()
}

func (db *DB) EnqueueContactSyncOperation(ctx context.Context, userID string, contact models.Contact, previous *models.Contact) (string, error) {
	return db.EnqueueContactSyncOperationFromAccount(ctx, userID, contact, previous, "")
}

func (db *DB) EnqueueContactSyncOperationFromAccount(ctx context.Context, userID string, contact models.Contact, previous *models.Contact, excludedAccountID string) (string, error) {
	return enqueueContactSyncOperation(ctx, db.Write(), userID, contact, previous, excludedAccountID)
}

type contactSyncWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// EnqueueContactStoreOperation queues the one write of contact to target,
// an account or address book, that stores an imported contact there.
func (db *DB) EnqueueContactStoreOperation(ctx context.Context, userID string, contact models.Contact, target string) (string, error) {
	if !contactStoreTargetValid(target) {
		return "", ErrContactPublication
	}
	return enqueueContactOperation(ctx, db.Write(), userID, contact, ContactSyncOperationPayload{Contact: contact, StoreTarget: strings.TrimSpace(target)})
}

func contactStoreTargetValid(target string) bool {
	target = strings.TrimSpace(target)
	account, accountOK := strings.CutPrefix(target, "account:")
	book, bookOK := strings.CutPrefix(target, "book:")
	return (accountOK && account != "") || (bookOK && book != "")
}

func enqueueContactSyncOperation(ctx context.Context, writer contactSyncWriter, userID string, contact models.Contact, previous *models.Contact, excludedAccountID string) (string, error) {
	return enqueueContactOperation(ctx, writer, userID, contact, ContactSyncOperationPayload{Contact: contact, Previous: previous, ExcludedAccountID: strings.TrimSpace(excludedAccountID)})
}

func enqueueContactOperation(ctx context.Context, writer contactSyncWriter, userID string, contact models.Contact, op ContactSyncOperationPayload) (string, error) {
	if userID == "" || strings.TrimSpace(contact.ID) == "" || !contact.HasDetails() {
		return "", nil
	}
	payload, err := json.Marshal(op)
	if err != nil {
		return "", err
	}
	id := uuid.NewString()
	_, err = writer.ExecContext(ctx, `
		INSERT INTO contact_sync_operations (id, user_id, contact_id, email, payload_json, status, next_attempt_at)
		VALUES (?, ?, ?, ?, ?, 'pending', CURRENT_TIMESTAMP)`, id, userID, contact.ID, strings.TrimSpace(contact.Email), string(payload))
	if err != nil {
		return "", err
	}
	return id, nil
}

// ClaimContactSyncOperations is an internal worker boundary. Its handler
// re-reads the user-owned contact and current target accounts before any
// provider call. Claims require the operation's user to remain active.
func (db *DB) ClaimContactSyncOperations(ctx context.Context, limit int, lockTimeout time.Duration) ([]ContactSyncOperation, error) {
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	if lockTimeout <= 0 {
		lockTimeout = 5 * time.Minute
	}
	cutoff := time.Now().UTC().Add(-lockTimeout).Format("2006-01-02 15:04:05")
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `
		SELECT id
		FROM contact_sync_operations
		WHERE (status = 'pending' OR (status = 'running' AND locked_at <= ?))
		  AND next_attempt_at <= CURRENT_TIMESTAMP
		  AND EXISTS (SELECT 1 FROM users u WHERE u.id = contact_sync_operations.user_id AND u.status = 'active')
		  AND `+contactOperationNotPausedSQL+`
		ORDER BY created_at
		LIMIT ?`, cutoff, limit)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(ids) == 0 {
		return nil, tx.Commit()
	}

	ops := make([]ContactSyncOperation, 0, len(ids))
	for _, id := range ids {
		res, err := tx.ExecContext(ctx, `
			UPDATE contact_sync_operations
			SET status = 'running', locked_at = CURRENT_TIMESTAMP, attempt_count = attempt_count + 1, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND (status = 'pending' OR (status = 'running' AND locked_at <= ?))
			  AND EXISTS (SELECT 1 FROM users u WHERE u.id = contact_sync_operations.user_id AND u.status = 'active')`, id, cutoff)
		if err != nil {
			return nil, err
		}
		affected, _ := res.RowsAffected()
		if affected == 0 {
			continue
		}
		op, err := scanContactSyncOperationTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, tx.Commit()
}

func scanContactSyncOperationTx(ctx context.Context, tx *sql.Tx, id string) (ContactSyncOperation, error) {
	var op ContactSyncOperation
	var payloadRaw string
	var lockedAt, nextAttempt, createdAt, updatedAt sql.NullString
	err := tx.QueryRowContext(ctx, `
		SELECT id, user_id, contact_id, email, payload_json, status, attempt_count, last_error,
		       locked_at, next_attempt_at, created_at, updated_at
		FROM contact_sync_operations
		WHERE id = ?`, id).Scan(&op.ID, &op.UserID, &op.ContactID, &op.Email, &payloadRaw, &op.Status, &op.AttemptCount, &op.LastError, &lockedAt, &nextAttempt, &createdAt, &updatedAt)
	if err != nil {
		return op, err
	}
	if err := json.Unmarshal([]byte(payloadRaw), &op.Payload); err != nil {
		return op, err
	}
	op.LockedAt = nullableSQLiteTime(lockedAt)
	op.NextAttempt = nullableSQLiteTime(nextAttempt)
	op.CreatedAt = nullableSQLiteTime(createdAt)
	op.UpdatedAt = nullableSQLiteTime(updatedAt)
	return op, nil
}

func nullableSQLiteTime(raw sql.NullString) time.Time {
	if !raw.Valid {
		return time.Time{}
	}
	if t, ok := parseSQLiteDateTime(raw.String); ok {
		return t
	}
	return time.Time{}
}

func (db *DB) MarkContactSyncOperationSuccess(ctx context.Context, operationID string) error {
	if strings.TrimSpace(operationID) == "" {
		return nil
	}
	_, err := db.Write().ExecContext(ctx, `
		UPDATE contact_sync_operations
		SET status = 'done', locked_at = NULL, last_error = '', updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, operationID)
	return err
}

func (db *DB) MarkContactSyncOperationError(ctx context.Context, operationID, message string, retry bool) error {
	if strings.TrimSpace(operationID) == "" {
		return nil
	}
	status := "error"
	nextAttemptExpr := "CURRENT_TIMESTAMP"
	if retry {
		status = "pending"
		nextAttemptExpr = "datetime('now', '+2 minutes')"
	}
	_, err := db.Write().ExecContext(ctx, `
		UPDATE contact_sync_operations
		SET status = ?, locked_at = NULL, last_error = ?, next_attempt_at = `+nextAttemptExpr+`, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, status, strings.TrimSpace(message), operationID)
	return err
}

func (db *DB) LatestContactSyncOperationForContact(ctx context.Context, userID, contactID string) (*ContactSyncOperation, error) {
	var id string
	err := db.Read().QueryRowContext(ctx, `
		SELECT id
		FROM contact_sync_operations
		WHERE user_id = ? AND contact_id = ?
		ORDER BY created_at DESC, updated_at DESC
		LIMIT 1`, userID, contactID).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tx, err := db.Read().BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	op, err := scanContactSyncOperationTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return &op, tx.Commit()
}

func (db *DB) DeleteContactSourceByRemoteID(ctx context.Context, userID, provider, accountID, remoteID string) error {
	source, err := db.GetContactSourceByRemoteID(ctx, userID, provider, accountID, remoteID)
	if err != nil || source == nil {
		return err
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM contact_cards
		WHERE user_id = ? AND provider = ? AND account_id = ? AND remote_id = ? AND kind = 'provider'`, userID, provider, accountID, remoteID); err != nil {
		return err
	}
	var remaining int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM contact_cards
		WHERE user_id = ? AND profile_id = ? AND provider = ? AND account_id = ? AND kind = 'provider' AND is_deleted = 0`, userID, source.ContactID, provider, accountID).Scan(&remaining); err != nil {
		return err
	}
	if remaining > 0 {
		return tx.Commit()
	}
	return tx.Commit()
}

func (db *DB) DeleteContactSource(ctx context.Context, userID, contactID, provider, accountID string) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM contact_cards
		WHERE user_id = ? AND profile_id = ? AND provider = ? AND account_id = ? AND kind = 'provider'`, userID, contactID, provider, accountID); err != nil {
		return err
	}
	return tx.Commit()
}

func scanContactRow(ctx context.Context, scanner interface{ Scan(dest ...any) error }, loc *time.Location) (models.Contact, error) {
	var c models.Contact
	var isManual, isDeleted int
	var lastSeen, createdAt, updatedAt sql.NullString
	if err := scanner.Scan(&c.ID, &c.Name, &c.Email, &c.Source, &isManual, &isDeleted, &c.MessageCount, &lastSeen, &createdAt, &updatedAt); err != nil {
		return c, err
	}
	c.IsManual = isManual == 1
	c.IsDeleted = isDeleted == 1
	c.Initials = contactInitials(c)
	c.AvatarHash = avatarresolver.GravatarHash(c.Email)
	if lastSeen.Valid {
		c.LastSeenSort = lastSeen.String
		c.LastSeenAt = formatContactTime(ctx, lastSeen.String, loc)
	}
	if createdAt.Valid {
		c.CreatedSort = createdAt.String
		c.CreatedAt = formatContactTime(ctx, createdAt.String, loc)
	}
	if updatedAt.Valid {
		c.UpdatedSort = updatedAt.String
		c.UpdatedAt = formatContactTime(ctx, updatedAt.String, loc)
	}
	return c, nil
}

func formatContactTime(ctx context.Context, raw string, loc *time.Location) string {
	if t, ok := parseSQLiteDateTime(raw); ok {
		if loc == nil {
			loc = time.Local
		}
		return i18n.Dates(ctx).Date(t.In(loc))
	}
	return raw
}

func (db *DB) SaveContact(ctx context.Context, userID string, contact models.Contact) (models.Contact, error) {
	email := strings.TrimSpace(contact.Email)
	normalized := normalizeContactEmail(email)
	if email != "" && normalized == "" {
		return models.Contact{}, ErrContactEmailInvalid
	}
	if !contact.HasDetails() {
		return models.Contact{}, ErrContactEmpty
	}
	name := contact.FallbackName()
	// A contact without an ID is a new one, whatever its address: contacts
	// may share one, each living in its own place.
	contactID := strings.TrimSpace(contact.ID)
	created := false
	var existingProfile *models.ContactProfile
	if contactID == "" {
		created = true
	} else {
		if existing, err := db.GetContactProfile(ctx, userID, contactID); err != nil {
			return models.Contact{}, err
		} else if existing == nil {
			created = true
		} else {
			existingProfile = existing
		}
	}

	contact.ID = contactID
	profile, targets := contactProfileForSave(userID, contact, existingProfile)
	savedProfile, err := db.SaveContactProfile(ctx, userID, profile)
	if err != nil {
		return models.Contact{}, err
	}
	if err := db.ReplaceContactSyncMemberships(ctx, userID, savedProfile.ID, targets); err != nil {
		return models.Contact{}, err
	}
	if contact.GoferSyncEnabled {
		contact.ID = savedProfile.ID
		contact.Name = name
		contact.Email = email
		if err := db.ReplaceCanonicalContact(ctx, userID, savedProfile.ID, contact); err != nil {
			return models.Contact{}, err
		}
	}
	saved, err := db.GetContact(ctx, userID, savedProfile.ID)
	if err != nil || saved == nil {
		return models.Contact{}, err
	}
	if created {
		_ = db.LogContactActivity(ctx, userID, "manual_contact_added", email, "Manual contact added", 1)
	}
	return *saved, nil
}

// contactProfileForSave keeps the shared and owned editor's field/avatar rules
// identical. The copied old cards are never mutated in a retained snapshot.
func contactProfileForSave(userID string, contact models.Contact, existingProfile *models.ContactProfile) (models.ContactProfile, []string) {
	email := strings.TrimSpace(contact.Email)
	name := contact.FallbackName()
	contactID := strings.TrimSpace(contact.ID)
	profile := models.ContactProfile{
		ID:           contactID,
		UserID:       userID,
		DisplayName:  name,
		SortName:     name,
		PrimaryEmail: email,
		Notes:        strings.TrimSpace(contact.Notes),
		SyncEnabled:  contact.GoferSyncEnabled,
		Cards:        nil,
	}
	// Origin and home are written only when the contact is created.
	if strings.TrimSpace(contact.Source) == models.ContactOriginImported {
		profile.Origin = models.ContactOriginImported
	}
	profile.Home = strings.TrimSpace(contact.StoredIn)
	if email != "" {
		profile.Fields = append(profile.Fields, models.ContactField{
			Kind:      "email",
			Label:     contactStoredFieldLabel(contact.EmailLabel, "primary"),
			Value:     email,
			IsPrimary: true,
			Source:    "manual",
		})
	}
	profile.Fields = append(profile.Fields, models.ContactField{Kind: "name", Value: name, IsPrimary: true, Source: "manual"})
	targets := normalizeContactSaveTargets(contact.SaveTargets)
	// An account home stays among the places Gofer Sync writes to, so a
	// change made anywhere reaches it too; a Local home keeps its card.
	home := strings.TrimSpace(contact.StoredIn)
	if existingProfile != nil && existingProfile.Home != "" {
		home = existingProfile.Home
	}
	if home != "" && home != contactHomeLocal && contactStoreTargetValid(home) && !slices.Contains(targets, home) {
		targets = append(targets, home)
	}
	// Places left empty used to mean Gofer Local. The home now says where a
	// contact lives, so one living elsewhere gets a Local copy only when Local
	// is chosen.
	explicitLocal := false
	for _, target := range contact.SaveTargets {
		if strings.TrimSpace(target) == "local" {
			explicitLocal = true
		}
	}
	if home != "" && home != contactHomeLocal && !explicitLocal {
		targets = slices.DeleteFunc(targets, func(target string) bool { return target == "local" })
	}
	localSelected := false
	for _, target := range targets {
		if target == "local" {
			localSelected = true
			break
		}
	}
	if existingProfile != nil {
		profile.Cards = append([]models.ContactCard(nil), existingProfile.Cards...)
		foundLocal := false
		for i := range profile.Cards {
			if profile.Cards[i].Kind == "local" {
				profile.Cards[i].IsDeleted = !localSelected
				foundLocal = true
			}
		}
		if localSelected && !foundLocal {
			profile.Cards = append(profile.Cards, models.ContactCard{UserID: userID, ProfileID: contactID, Kind: "local"})
		}
	} else {
		if localSelected {
			profile.Cards = []models.ContactCard{{UserID: userID, ProfileID: contactID, Kind: "local"}}
		}
	}
	if avatarURL := strings.TrimSpace(contact.AvatarURL); avatarURL != "" {
		profile.AvatarURL = avatarURL
		profile.Fields = append(profile.Fields, models.ContactField{Kind: "avatar", Value: avatarURL, IsPrimary: true, Source: "manual"})
	} else if existingProfile != nil && !contact.RemoveAvatar {
		profile.AvatarURL = existingProfile.AvatarURL
	}
	if phone := strings.TrimSpace(contact.Phone); phone != "" {
		profile.Fields = append(profile.Fields, models.ContactField{Kind: "phone", Label: contactStoredFieldLabel(contact.PhoneLabel, "primary"), Value: phone, IsPrimary: true, Source: "manual"})
	}
	for i, email := range normalizedAdditionalContactValues(contact.AdditionalEmails, email) {
		profile.Fields = append(profile.Fields, models.ContactField{Kind: "email", Label: contactAdditionalFieldLabel(contact.AdditionalEmailLabels, i), Value: email, Source: "manual"})
	}
	for i, phone := range normalizedAdditionalContactValues(contact.AdditionalPhones, contact.Phone) {
		profile.Fields = append(profile.Fields, models.ContactField{Kind: "phone", Label: contactAdditionalFieldLabel(contact.AdditionalPhoneLabels, i), Value: phone, Source: "manual"})
	}
	if organization := strings.TrimSpace(contact.Organization); organization != "" {
		profile.Fields = append(profile.Fields, models.ContactField{Kind: "organization", Value: organization, IsPrimary: true, Source: "manual"})
	}
	if title := strings.TrimSpace(contact.Title); title != "" {
		profile.Fields = append(profile.Fields, models.ContactField{Kind: "title", Value: title, IsPrimary: true, Source: "manual"})
	}
	if notes := strings.TrimSpace(contact.Notes); notes != "" {
		profile.Fields = append(profile.Fields, models.ContactField{Kind: "notes", Value: notes, IsPrimary: true, Source: "manual"})
	}
	if existingProfile != nil {
		manualKinds := make(map[string]bool)
		for _, field := range profile.Fields {
			if field.Source == "manual" {
				manualKinds[field.Kind] = true
			}
		}
		for _, field := range existingProfile.Fields {
			if field.Source == "manual" {
				if field.Kind == "avatar" && strings.TrimSpace(contact.AvatarURL) == "" && !contact.RemoveAvatar {
					profile.Fields = append(profile.Fields, field)
				}
				continue
			}
			if manualKinds[field.Kind] {
				field.IsPrimary = false
			}
			profile.Fields = append(profile.Fields, field)
		}
	}
	return profile, targets
}

func (db *DB) UpsertSyncedContact(ctx context.Context, userID, accountID, name, email string) (string, bool, error) {
	return db.UpsertSyncedContactFromContact(ctx, userID, accountID, models.Contact{Name: name, Email: email})
}

func (db *DB) UpsertSyncedContactFromContact(ctx context.Context, userID, accountID string, contact models.Contact) (string, bool, error) {
	contactID, created, _, err := db.UpsertSyncedContactFromContactWithChange(ctx, userID, accountID, contact)
	return contactID, created, err
}

func (db *DB) UpsertSyncedContactFromContactWithChange(ctx context.Context, userID, accountID string, contact models.Contact) (string, bool, bool, error) {
	return db.upsertSyncedContactFromContactWithChange(ctx, userID, accountID, "", contact)
}

// UpsertSyncedContactForProfileWithChange applies a provider snapshot to a
// profile already linked by remote ID. That stable link is required when the
// provider-side edit changes the contact's primary email address.
func (db *DB) UpsertSyncedContactForProfileWithChange(ctx context.Context, userID, accountID, profileID string, contact models.Contact) (string, bool, bool, error) {
	return db.upsertSyncedContactFromContactWithChange(ctx, userID, accountID, profileID, contact)
}

func (db *DB) upsertSyncedContactFromContactWithChange(ctx context.Context, userID, accountID, preferredProfileID string, contact models.Contact) (string, bool, bool, error) {
	if userID == "" || strings.TrimSpace(accountID) == "" || !contact.HasDetails() {
		return "", false, false, nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return "", false, false, err
	}
	defer tx.Rollback()
	id, created, canonicalChanged, err := upsertSyncedContactTx(ctx, tx, userID, accountID, preferredProfileID, contact)
	if err != nil {
		return "", false, false, err
	}
	if err := tx.Commit(); err != nil {
		return "", false, false, err
	}
	return id, created, canonicalChanged, nil
}

func upsertSyncedContactTx(ctx context.Context, tx *sql.Tx, userID, accountID, preferredProfileID string, contact models.Contact) (string, bool, bool, error) {
	email := strings.TrimSpace(contact.Email)
	normalized := normalizeContactEmail(email)
	if normalized == "" {
		// Phone-only contacts are kept; an address that isn't one is not.
		email = ""
		contact.Email = ""
	}
	accountID = strings.TrimSpace(accountID)
	if userID == "" || accountID == "" || !contact.HasDetails() {
		return "", false, false, nil
	}
	display := contact.FallbackName()
	avatarURL := strings.TrimSpace(contact.AvatarURL)
	source := "synced:" + accountID

	var err error

	contactID := strings.TrimSpace(preferredProfileID)
	var currentDisplay string
	manualCount := 0
	manualAvatarCount := 0
	if contactID != "" {
		err = tx.QueryRowContext(ctx, `
			SELECT display_name
			FROM contact_profiles
			WHERE user_id = ? AND id = ? AND is_deleted = 0`, userID, contactID).Scan(&currentDisplay)
		if err == sql.ErrNoRows {
			contactID = ""
		} else if err != nil {
			return "", false, false, err
		}
	}
	// A contact is one copy in one home, so the same address on another
	// contact is no match: this one joins a contact only when Gofer Sync
	// links that contact to this account and it has no copy here yet. Any
	// other becomes its own contact, and later pulls find it again by its
	// remote ID.
	if contactID == "" && normalized != "" && accountID != "" {
		err = tx.QueryRowContext(ctx, `
			SELECT ci.profile_id, cp.display_name
			FROM contact_identities ci
			JOIN contact_profiles cp ON cp.id = ci.profile_id AND cp.user_id = ci.user_id
			WHERE ci.user_id = ? AND ci.kind = 'email' AND ci.normalized_value = ? AND cp.is_deleted = 0 AND cp.sync_enabled = 1
			  AND EXISTS (SELECT 1 FROM contact_sync_memberships m WHERE m.user_id = cp.user_id AND m.profile_id = cp.id AND m.account_id = ? AND m.enabled = 1)
			  AND NOT EXISTS (SELECT 1 FROM contact_cards c WHERE c.user_id = cp.user_id AND c.profile_id = cp.id AND c.kind = 'provider' AND c.account_id = ? AND c.is_deleted = 0)
			ORDER BY cp.created_at, cp.id
			LIMIT 1`, userID, normalized, accountID, accountID).Scan(&contactID, &currentDisplay)
		if err != nil && err != sql.ErrNoRows {
			return "", false, false, err
		}
	}
	created := false
	if contactID == "" {
		contactID = uuid.NewString()
		// A contact first found on an account lives there; the copy that
		// follows names its address book.
		home := contactHomeLocal
		if accountID != "" {
			home = "account:" + accountID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO contact_profiles (id, user_id, display_name, sort_name, primary_email, avatar_url, origin, is_deleted, home)
			VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?)`, contactID, userID, display, display, email, avatarURL, source, home); err != nil {
			return "", false, false, err
		}
		created = true
	} else {
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(SUM(CASE WHEN kind = 'avatar' THEN 1 ELSE 0 END), 0)
			FROM contact_fields
			WHERE user_id = ? AND profile_id = ? AND source = 'manual'`, userID, contactID).Scan(&manualCount, &manualAvatarCount); err != nil {
			return "", false, false, err
		}
		if manualAvatarCount > 0 {
			avatarURL = ""
		}
		if manualCount > 0 || (strings.TrimSpace(currentDisplay) != "" && normalizeContactEmail(currentDisplay) != normalized) {
			display = currentDisplay
		}
		home := contactHomeLocal
		if accountID != "" {
			home = "account:" + accountID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO contact_profiles (id, user_id, display_name, sort_name, primary_email, avatar_url, origin, is_deleted, home)
			VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?)
			ON CONFLICT(id) DO UPDATE SET
				display_name = excluded.display_name,
				sort_name = excluded.sort_name,
				primary_email = CASE WHEN contact_profiles.primary_email = '' THEN excluded.primary_email ELSE contact_profiles.primary_email END,
				avatar_url = CASE WHEN excluded.avatar_url != '' THEN excluded.avatar_url ELSE contact_profiles.avatar_url END,
				is_deleted = 0,
				updated_at = CURRENT_TIMESTAMP`, contactID, userID, display, display, email, avatarURL, source, home); err != nil {
			return "", false, false, err
		}
	}

	sourceChanged, err := contactFieldsForSourceChangedTx(ctx, tx, userID, contactID, source, contact)
	if err != nil {
		return "", false, false, err
	}
	if err := replaceSyncedContactFieldsTx(ctx, tx, userID, contactID, source, contact); err != nil {
		return "", false, false, err
	}
	if normalized != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO contact_identities (user_id, profile_id, kind, normalized_value, confidence)
			VALUES (?, ?, 'email', ?, 0.9)
			ON CONFLICT(user_id, kind, normalized_value, profile_id) DO UPDATE SET
				confidence = MAX(contact_identities.confidence, excluded.confidence),
				updated_at = CURRENT_TIMESTAMP`, userID, contactID, normalized); err != nil {
			return "", false, false, err
		}
	}
	canonicalChanged := false
	if sourceChanged {
		var syncEnabled, membershipEnabled int
		if err := tx.QueryRowContext(ctx, `SELECT sync_enabled FROM contact_profiles WHERE user_id = ? AND id = ?`, userID, contactID).Scan(&syncEnabled); err != nil {
			return "", false, false, err
		}
		if syncEnabled == 1 {
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
				SELECT 1 FROM contact_sync_memberships
				WHERE user_id = ? AND profile_id = ? AND account_id = ? AND enabled = 1
			)`, userID, contactID, accountID).Scan(&membershipEnabled); err != nil {
				return "", false, false, err
			}
		}
		if syncEnabled == 1 && membershipEnabled == 1 {
			canonicalChanged, err = contactFieldsForSourceChangedTx(ctx, tx, userID, contactID, "canonical", contact)
			if err != nil {
				return "", false, false, err
			}
			if canonicalChanged {
				if err := replaceCanonicalContactFieldsTx(ctx, tx, userID, contactID, contact); err != nil {
					return "", false, false, err
				}
			}
		}
	}
	return contactID, created, canonicalChanged, nil
}

type contactFieldSnapshotValue struct {
	kind      string
	label     string
	value     string
	isPrimary bool
}

func contactFieldSnapshotValues(contact models.Contact) []contactFieldSnapshotValue {
	fields := []contactFieldSnapshotValue{
		{kind: "name", value: contact.Name, isPrimary: true},
		{kind: "email", label: contactStoredFieldLabel(contact.EmailLabel, "primary"), value: contact.Email, isPrimary: true},
		{kind: "phone", label: contactStoredFieldLabel(contact.PhoneLabel, "primary"), value: contact.Phone, isPrimary: true},
		{kind: "organization", value: contact.Organization, isPrimary: true},
		{kind: "title", value: contact.Title, isPrimary: true},
		{kind: "notes", value: contact.Notes, isPrimary: true},
	}
	for i, email := range normalizedAdditionalContactValues(contact.AdditionalEmails, contact.Email) {
		fields = append(fields, contactFieldSnapshotValue{kind: "email", label: contactAdditionalFieldLabel(contact.AdditionalEmailLabels, i), value: email})
	}
	for i, phone := range normalizedAdditionalContactValues(contact.AdditionalPhones, contact.Phone) {
		fields = append(fields, contactFieldSnapshotValue{kind: "phone", label: contactAdditionalFieldLabel(contact.AdditionalPhoneLabels, i), value: phone})
	}
	return fields
}

func contactFieldSnapshotKey(kind, label, normalized string, primary bool) string {
	return strings.Join([]string{strings.ToLower(strings.TrimSpace(kind)), strings.ToLower(strings.TrimSpace(label)), strings.TrimSpace(normalized), fmt.Sprintf("%t", primary)}, "\x00")
}

func contactFieldsForSourceChangedTx(ctx context.Context, tx *sql.Tx, userID, profileID, source string, contact models.Contact) (bool, error) {
	expected := map[string]int{}
	for _, field := range contactFieldSnapshotValues(contact) {
		value := strings.TrimSpace(field.value)
		normalized := normalizeContactFieldValue(field.kind, value)
		if normalized == "" {
			continue
		}
		expected[contactFieldSnapshotKey(field.kind, field.label, normalized, field.isPrimary)]++
	}
	actual := map[string]int{}
	rows, err := tx.QueryContext(ctx, `
		SELECT kind, label, normalized_value, is_primary
		FROM contact_fields
		WHERE user_id = ? AND profile_id = ? AND source = ?
		  AND kind IN ('name', 'email', 'phone', 'organization', 'title', 'notes')`, userID, profileID, source)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, label, normalized string
		var primary int
		if err := rows.Scan(&kind, &label, &normalized, &primary); err != nil {
			return false, err
		}
		actual[contactFieldSnapshotKey(kind, label, normalized, primary == 1)]++
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	if len(expected) != len(actual) {
		return true, nil
	}
	for key, count := range expected {
		if actual[key] != count {
			return true, nil
		}
	}
	return false, nil
}

func replaceContactFieldsForSourceTx(ctx context.Context, tx *sql.Tx, userID, profileID, source string, contact models.Contact, confidence float64) error {
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM contact_fields
		WHERE user_id = ? AND profile_id = ? AND source = ? AND kind IN ('name', 'email', 'phone', 'organization', 'title', 'notes')`, userID, profileID, source); err != nil {
		return err
	}
	fields := contactFieldSnapshotValues(contact)
	for i, field := range fields {
		value := strings.TrimSpace(field.value)
		if value == "" {
			continue
		}
		normalized := normalizeContactFieldValue(field.kind, value)
		if normalized == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO contact_fields (id, user_id, profile_id, kind, label, value, normalized_value, is_primary, ordinal, source, confidence)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			uuid.NewString(), userID, profileID, field.kind, field.label, value, normalized, boolInt(field.isPrimary), i+1, source, confidence); err != nil {
			return err
		}
	}
	return nil
}

func replaceSyncedContactFieldsTx(ctx context.Context, tx *sql.Tx, userID, profileID, source string, contact models.Contact) error {
	return replaceContactFieldsForSourceTx(ctx, tx, userID, profileID, source, contact, 0.9)
}

func replaceCanonicalContactFieldsTx(ctx context.Context, tx *sql.Tx, userID, profileID string, contact models.Contact) error {
	if err := replaceContactFieldsForSourceTx(ctx, tx, userID, profileID, "canonical", contact, 1); err != nil {
		return err
	}
	display := contactDisplayName(contact.Name, contact.Email)
	_, err := tx.ExecContext(ctx, `
		UPDATE contact_profiles
		SET display_name = ?, sort_name = ?, primary_email = ?, notes = ?, updated_at = CURRENT_TIMESTAMP
		WHERE user_id = ? AND id = ?`, display, display, strings.TrimSpace(contact.Email), strings.TrimSpace(contact.Notes), userID, profileID)
	return err
}

func (db *DB) ReplaceCanonicalContact(ctx context.Context, userID, profileID string, contact models.Contact) error {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(profileID) == "" {
		return fmt.Errorf("user and profile are required")
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := replaceCanonicalContactFieldsTx(ctx, tx, userID, profileID, contact); err != nil {
		return err
	}
	return tx.Commit()
}

type canonicalContactValueGroup struct {
	fields []models.ContactField
}

func canonicalContactValueGroups(fields []models.ContactField, kind string) []canonicalContactValueGroup {
	groups := []canonicalContactValueGroup{}
	indexes := map[string]int{}
	for _, field := range fields {
		if field.Source == "canonical" || strings.ToLower(strings.TrimSpace(field.Kind)) != kind {
			continue
		}
		key := strings.TrimSpace(field.NormalizedValue)
		if key == "" {
			key = normalizeContactFieldValue(kind, field.Value)
		}
		if key == "" {
			continue
		}
		index, ok := indexes[key]
		if !ok {
			index = len(groups)
			indexes[key] = index
			groups = append(groups, canonicalContactValueGroup{})
		}
		groups[index].fields = append(groups[index].fields, field)
	}
	return groups
}

func canonicalContactGroupField(group canonicalContactValueGroup, selectedID string) models.ContactField {
	for _, field := range group.fields {
		if selectedID != "" && field.ID == selectedID {
			return field
		}
	}
	for _, field := range group.fields {
		if field.IsPrimary {
			return field
		}
	}
	for _, field := range group.fields {
		if field.Source == "manual" {
			return field
		}
	}
	if len(group.fields) > 0 {
		return group.fields[0]
	}
	return models.ContactField{}
}

func canonicalContactPrimaryGroup(groups []canonicalContactValueGroup, selectedID string) int {
	if selectedID != "" {
		for index, group := range groups {
			for _, field := range group.fields {
				if field.ID == selectedID {
					return index
				}
			}
		}
	}
	for index, group := range groups {
		for _, field := range group.fields {
			if field.IsPrimary {
				return index
			}
		}
	}
	for index, group := range groups {
		for _, field := range group.fields {
			if field.Source == "manual" {
				return index
			}
		}
	}
	if len(groups) > 0 {
		return 0
	}
	return -1
}

// InitializeContactCanonicalFields turns the one-time setup choices into the
// contact's current canonical state. The selected field IDs are not retained as
// an authority rule after this method returns.
func (db *DB) InitializeContactCanonicalFields(ctx context.Context, userID, profileID string, selectedFieldIDs map[string]string) error {
	profile, err := db.GetContactProfile(ctx, userID, profileID)
	if err != nil {
		return err
	}
	if profile == nil {
		return fmt.Errorf("contact profile not found")
	}
	canonical, err := contactSetupCanonicalValues(*profile, selectedFieldIDs)
	if err != nil {
		return err
	}
	return db.ReplaceCanonicalContact(ctx, userID, profileID, canonical)
}

// contactSetupCanonicalValues preserves setup's primary choices, deduplication,
// secondary labels and manual-field preference without reading or writing SQL.
func contactSetupCanonicalValues(profile models.ContactProfile, selectedFieldIDs map[string]string) (models.Contact, error) {
	selectedByKind := map[string]string{}
	for kind, fieldID := range selectedFieldIDs {
		kind = strings.ToLower(strings.TrimSpace(kind))
		fieldID = strings.TrimSpace(fieldID)
		if kind == "" || fieldID == "" {
			continue
		}
		found := false
		for _, field := range profile.Fields {
			if field.ID == fieldID && strings.EqualFold(field.Kind, kind) {
				found = true
				break
			}
		}
		if !found {
			return models.Contact{}, fmt.Errorf("selected %s value is not part of this contact", kind)
		}
		selectedByKind[kind] = fieldID
	}
	canonical := models.Contact{ID: profile.ID, AvatarURL: profile.AvatarURL}
	for _, kind := range []string{"name", "email", "phone", "organization", "title", "notes"} {
		groups := canonicalContactValueGroups(profile.Fields, kind)
		primaryIndex := canonicalContactPrimaryGroup(groups, selectedByKind[kind])
		if primaryIndex < 0 {
			continue
		}
		primary := canonicalContactGroupField(groups[primaryIndex], selectedByKind[kind])
		switch kind {
		case "name":
			canonical.Name = primary.Value
		case "organization":
			canonical.Organization = primary.Value
		case "title":
			canonical.Title = primary.Value
		case "notes":
			canonical.Notes = primary.Value
		case "email":
			canonical.Email = primary.Value
			canonical.EmailLabel = contactStoredFieldLabel(primary.Label, "primary")
			for index, group := range groups {
				if index == primaryIndex {
					continue
				}
				field := canonicalContactGroupField(group, "")
				canonical.AdditionalEmails = append(canonical.AdditionalEmails, field.Value)
				canonical.AdditionalEmailLabels = append(canonical.AdditionalEmailLabels, contactStoredFieldLabel(field.Label, "alternate"))
			}
		case "phone":
			canonical.Phone = primary.Value
			canonical.PhoneLabel = contactStoredFieldLabel(primary.Label, "primary")
			for index, group := range groups {
				if index == primaryIndex {
					continue
				}
				field := canonicalContactGroupField(group, "")
				canonical.AdditionalPhones = append(canonical.AdditionalPhones, field.Value)
				canonical.AdditionalPhoneLabels = append(canonical.AdditionalPhoneLabels, contactStoredFieldLabel(field.Label, "alternate"))
			}
		}
	}
	if !canonical.HasDetails() {
		return models.Contact{}, ErrContactEmpty
	}
	return canonical, nil
}

func (db *DB) ReplaceSyncedContactFieldsForProfile(ctx context.Context, userID, profileID, accountID string, contact models.Contact) error {
	userID = strings.TrimSpace(userID)
	profileID = strings.TrimSpace(profileID)
	accountID = strings.TrimSpace(accountID)
	if userID == "" || profileID == "" || accountID == "" {
		return fmt.Errorf("user, profile, and account are required")
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_profiles WHERE user_id = ? AND id = ? AND is_deleted = 0`, userID, profileID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return fmt.Errorf("contact profile not found")
	}
	if err := replaceSyncedContactFieldsTx(ctx, tx, userID, profileID, "synced:"+accountID, contact); err != nil {
		return err
	}
	return tx.Commit()
}

func normalizedAdditionalContactValues(values []string, primary string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	if primary = strings.TrimSpace(primary); primary != "" {
		seen[strings.ToLower(primary)] = true
	}
	for _, value := range values {
		out = appendContactValueWithSeen(out, value, seen)
	}
	return out
}

func appendContactValue(values []string, value string) []string {
	return appendContactValueWithSeen(values, value, contactValueSet(values))
}

func appendContactValueWithSeen(values []string, value string, seen map[string]bool) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return values
	}
	key := strings.ToLower(value)
	if seen[key] {
		return values
	}
	seen[key] = true
	return append(values, value)
}

func contactValueSet(values []string) map[string]bool {
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" {
			seen[strings.ToLower(value)] = true
		}
	}
	return seen
}

func sameContactValue(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

func bestContactProfileFieldValue(fields []models.ContactField, kind string) string {
	return strings.TrimSpace(bestContactProfileField(fields, kind).Value)
}

func bestContactProfileField(fields []models.ContactField, kind string) models.ContactField {
	var best models.ContactField
	bestScore := -1
	for _, field := range fields {
		if field.Kind != kind || strings.TrimSpace(field.Value) == "" {
			continue
		}
		score := 0
		if strings.HasPrefix(field.Source, "synced:") {
			score = 10
		}
		if field.IsPrimary {
			score += 20
		}
		if field.Source == "manual" {
			score += 40
		}
		if score > bestScore {
			best = field
			bestScore = score
		}
	}
	return best
}

func contactStoredFieldLabel(value, fallback string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		value = fallback
	}
	return value
}

func contactAdditionalFieldLabel(labels []string, index int) string {
	if index >= 0 && index < len(labels) {
		return contactStoredFieldLabel(labels[index], "alternate")
	}
	return "alternate"
}

func (db *DB) DeleteContact(ctx context.Context, userID, contactID string, preventRecreate bool) error {
	if contactID == "" {
		return nil
	}
	profile, err := db.GetContactProfile(ctx, userID, contactID)
	if err != nil {
		return err
	}
	if profile == nil {
		return nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var manualCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_fields WHERE user_id = ? AND profile_id = ? AND source = 'manual'`, userID, contactID).Scan(&manualCount); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE contact_profiles
		SET is_deleted = 1, trashed_at = NULL, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND user_id = ?`, contactID, userID)
	if err != nil {
		return err
	}
	if manualCount == 0 && preventRecreate {
		if _, err := tx.ExecContext(ctx, `
			UPDATE contact_observations
			SET is_suppressed = 1, suppress_auto_create = 1, updated_at = CURRENT_TIMESTAMP
			WHERE user_id = ? AND profile_id = ?`, userID, contactID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if affected, _ := res.RowsAffected(); affected > 0 {
		_ = db.LogContactActivity(ctx, userID, "contact_deleted", profile.PrimaryEmail, "Contact deleted", 1)
	}
	return nil
}

func (db *DB) DeleteObservedContacts(ctx context.Context, userID string, preventRecreate bool) (int64, error) {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var targetIDs []string
	rows, err := tx.QueryContext(ctx, `
		SELECT DISTINCT co.profile_id
		FROM contact_observations co
		WHERE co.user_id = ? AND co.is_suppressed = 0 AND co.profile_id != ''
		  AND NOT EXISTS (
			SELECT 1 FROM contact_fields cf
			WHERE cf.user_id = co.user_id AND cf.profile_id = co.profile_id AND cf.source = 'manual'
		  )`, userID)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		targetIDs = append(targetIDs, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	for _, profileID := range targetIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE contact_profiles SET is_deleted = 1, updated_at = CURRENT_TIMESTAMP WHERE user_id = ? AND id = ?`, userID, profileID); err != nil {
			return 0, err
		}
	}
	if preventRecreate {
		if _, err := tx.ExecContext(ctx, `
			UPDATE contact_observations
			SET is_suppressed = 1, suppress_auto_create = 1, updated_at = CURRENT_TIMESTAMP
			WHERE user_id = ? AND profile_id IN (`+sqlPlaceholders(len(targetIDs))+`)`, append([]any{userID}, stringsToAny(targetIDs)...)...); err != nil && len(targetIDs) > 0 {
			return 0, err
		}
	} else if len(targetIDs) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM contact_observations WHERE user_id = ? AND profile_id IN (`+sqlPlaceholders(len(targetIDs))+`)`, append([]any{userID}, stringsToAny(targetIDs)...)...); err != nil {
			return 0, err
		}
	}
	if len(targetIDs) > 0 {
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		msg := "Discovered contacts deleted"
		eventType := "observed_contacts_deleted"
		if preventRecreate {
			msg = "Discovered contacts deleted and suppressed"
		}
		_ = db.LogContactActivity(ctx, userID, eventType, "", msg, len(targetIDs))
		return int64(len(targetIDs)), nil
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return 0, nil
}

func sqlPlaceholders(count int) string {
	if count <= 0 {
		return "NULL"
	}
	return strings.TrimRight(strings.Repeat("?,", count), ",")
}

func stringsToAny(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

func (db *DB) ListSuppressedContacts(ctx context.Context, userID string, limit int) ([]models.Contact, error) {
	return listSuppressedContacts(ctx, db.Read(), userID, limit)
}

func listSuppressedContacts(ctx context.Context, query contactProfileQuery, userID string, limit int) ([]models.Contact, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := query.QueryContext(ctx, `
		SELECT COALESCE(NULLIF(co.profile_id, ''), co.id), COALESCE(NULLIF(p.display_name, ''), NULLIF(co.observed_name, ''), co.email),
		       co.email, 'observed', 0, 1, co.message_count, co.last_seen_at, co.created_at, co.updated_at
		FROM contact_observations co
		LEFT JOIN contact_profiles p ON p.user_id = co.user_id AND p.id = co.profile_id
		WHERE co.user_id = ? AND co.is_suppressed = 1 AND co.suppress_auto_create = 1
		ORDER BY co.updated_at DESC, COALESCE(NULLIF(p.display_name, ''), co.observed_name, co.email) COLLATE NOCASE
		LIMIT ?`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("query suppressed contacts: %w", err)
	}
	defer rows.Close()

	var contacts []models.Contact
	loc := timezoneLocationFromContext(ctx)
	for rows.Next() {
		c, err := scanContactRow(ctx, rows, loc)
		if err != nil {
			return nil, err
		}
		contacts = append(contacts, c)
	}
	return contacts, rows.Err()
}

func (db *DB) CountSuppressedContacts(ctx context.Context, userID string) (int, error) {
	var count int
	err := db.Read().QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM contact_observations
		WHERE user_id = ? AND is_suppressed = 1 AND suppress_auto_create = 1`, userID).Scan(&count)
	return count, err
}

func (db *DB) ClearSuppressedContacts(ctx context.Context, userID string) (int64, error) {
	res, err := db.Write().ExecContext(ctx, `
		DELETE FROM contact_observations
		WHERE user_id = ? AND is_suppressed = 1 AND suppress_auto_create = 1`, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (db *DB) ClearSuppressedContact(ctx context.Context, userID, contactID string) error {
	if contactID == "" {
		return sql.ErrNoRows
	}
	result, err := db.Write().ExecContext(ctx, `
		DELETE FROM contact_observations
		WHERE user_id = ? AND is_suppressed = 1 AND suppress_auto_create = 1 AND (profile_id = ? OR id = ?)`, userID, contactID, contactID)
	if err != nil {
		return err
	}
	if affected, err := result.RowsAffected(); err != nil {
		return err
	} else if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (db *DB) UpsertObservedContact(ctx context.Context, userID, name, email string, seenAt time.Time) error {
	settings := db.GetContactSettings(ctx, userID)
	return db.upsertObservedContact(ctx, userID, name, email, seenAt, settings)
}

func (db *DB) upsertObservedContact(ctx context.Context, userID, name, email string, seenAt time.Time, settings ContactSettings) error {
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	created, err := db.upsertObservedContactTx(ctx, tx, userID, name, email, seenAt, settings)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if created {
		db.notifyObservedContact(userID, email)
	}
	return nil
}

func (db *DB) notifyObservedContact(owner, email string) {
	db.notifyContactActivity(ContactActivityNotification{UserID: owner, EventType: "observed_contact_added", Email: strings.TrimSpace(email), Message: "Observed contact added", Count: 1, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)})
}

// upsertObservedContactTx records a person seen in mail, counting their
// messages from the mail itself (contact_message_counts.go).
func (db *DB) upsertObservedContactTx(ctx context.Context, tx *sql.Tx, userID, name, email string, seenAt time.Time, settings ContactSettings) (bool, error) {
	email = strings.TrimSpace(email)
	normalized := normalizeContactEmail(email)
	if userID == "" || normalized == "" {
		return false, nil
	}
	if seenAt.IsZero() {
		seenAt = time.Now().UTC()
	}
	display := contactDisplayName(name, email)

	var observationID, profileID string
	var isSuppressed, suppressAuto int
	err := tx.QueryRowContext(ctx, `
		SELECT id, profile_id, is_suppressed, suppress_auto_create
		FROM contact_observations
		WHERE user_id = ? AND normalized_email = ?`, userID, normalized).Scan(&observationID, &profileID, &isSuppressed, &suppressAuto)
	if err != nil && err != sql.ErrNoRows {
		return false, err
	}
	observationCreated := err == sql.ErrNoRows

	if isSuppressed == 1 {
		if settings.PreventRecreateDeleted && suppressAuto == 1 {
			return false, nil
		}
		if !settings.AutoCreateObserved {
			return false, nil
		}
	}

	if profileID == "" {
		// Any contact with the address will do: mail activity belongs to the
		// address and shows on every contact that has it.
		err := tx.QueryRowContext(ctx, `SELECT ci.profile_id FROM contact_identities ci
 JOIN contact_profiles cp ON cp.id=ci.profile_id AND cp.user_id=ci.user_id
 WHERE ci.user_id=? AND ci.kind='email' AND ci.normalized_value=? AND cp.is_deleted=0 ORDER BY cp.created_at, cp.id LIMIT 1`, userID, normalized).Scan(&profileID)
		if err != nil && err != sql.ErrNoRows {
			return false, err
		}
	}

	if profileID == "" {
		if !settings.AutoCreateObserved {
			return false, nil
		}
		profile, err := saveContactProfileTx(ctx, tx, userID, models.ContactProfile{
			DisplayName:  display,
			SortName:     display,
			PrimaryEmail: email,
			Origin:       "observed",
			Cards:        []models.ContactCard{{Kind: "local"}},
			Fields: []models.ContactField{{
				Kind:      "email",
				Label:     "observed",
				Value:     email,
				IsPrimary: true,
				Source:    "observed",
			}},
		})
		if err != nil {
			return false, err
		}
		profileID = profile.ID
	} else {
		if !settings.AutoCreateObserved && isSuppressed == 1 {
			return false, nil
		}
		// A contact in the Trash stays there: new mail only counts toward it.
		trashed, trashErr := contactInTrash(ctx, tx, userID, profileID)
		if trashErr != nil {
			return false, trashErr
		}
		if trashed {
			if _, err := tx.ExecContext(ctx, `
				UPDATE contact_observations
				SET last_seen_at = MAX(COALESCE(last_seen_at, ?), ?), updated_at = CURRENT_TIMESTAMP
				WHERE user_id = ? AND normalized_email = ?`, seenAt, seenAt, userID, normalized); err != nil {
				return false, err
			}
			return false, recountContactObservationTx(ctx, tx, userID, normalized)
		}
		// Mail is activity, not an edit: only bringing back a deleted contact
		// counts as updating it.
		if _, err := tx.ExecContext(ctx, `UPDATE contact_profiles SET is_deleted = 0, updated_at = CURRENT_TIMESTAMP WHERE user_id = ? AND id = ? AND is_deleted = 1`, userID, profileID); err != nil {
			return false, err
		}
		var manualCount int
		var currentDisplay string
		err := tx.QueryRowContext(ctx, `
			SELECT p.display_name, (SELECT COUNT(*) FROM contact_fields cf WHERE cf.user_id = p.user_id AND cf.profile_id = p.id AND cf.source = 'manual')
			FROM contact_profiles p
			WHERE p.user_id = ? AND p.id = ?`, userID, profileID).Scan(&currentDisplay, &manualCount)
		if err != nil {
			return false, err
		}
		if manualCount == 0 && (strings.TrimSpace(currentDisplay) == "" || normalizeContactEmail(currentDisplay) == normalized) {
			if _, err := tx.ExecContext(ctx, `UPDATE contact_profiles SET display_name = ?, sort_name = ?, updated_at = CURRENT_TIMESTAMP WHERE user_id = ? AND id = ? AND (display_name <> ? OR sort_name <> ?)`, display, display, userID, profileID, display, display); err != nil {
				return false, err
			}
		}
	}

	if observationID == "" {
		observationID = uuid.NewString()
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO contact_observations (id, user_id, profile_id, email, normalized_email, observed_name, message_count, last_seen_at, is_suppressed, suppress_auto_create)
		VALUES (?, ?, ?, ?, ?, ?, 0, ?, 0, 0)
		ON CONFLICT(user_id, normalized_email) DO UPDATE SET
			profile_id = excluded.profile_id,
			email = excluded.email,
			observed_name = excluded.observed_name,
			last_seen_at = MAX(COALESCE(contact_observations.last_seen_at, excluded.last_seen_at), excluded.last_seen_at),
			is_suppressed = 0,
			suppress_auto_create = 0,
			updated_at = CURRENT_TIMESTAMP`, observationID, userID, profileID, email, normalized, strings.TrimSpace(name), seenAt)
	if err != nil {
		return false, err
	}
	if err := recountContactObservationTx(ctx, tx, userID, normalized); err != nil {
		return false, err
	}
	if observationCreated {
		if _, err := tx.ExecContext(ctx, `INSERT INTO contact_activity_events(user_id,event_type,email,message,event_count)
 VALUES (?,'observed_contact_added',?,'Observed contact added',1)`, userID, email); err != nil {
			return false, err
		}
	}
	return observationCreated, nil
}

// observedContactBatchSize bounds how long one backfill transaction holds the
// writer.
const observedContactBatchSize = 200

func (db *DB) BackfillObservedContacts(ctx context.Context, userID string) error {
	return db.BackfillObservedContactsWithProgress(ctx, userID, nil)
}

func (db *DB) BackfillObservedContactsWithProgress(ctx context.Context, userID string, progress func(processed int)) error {
	settings := db.GetContactSettings(ctx, userID)
	if !settings.AutoCreateObserved || (!settings.ObserveSenders && !settings.ObserveRecipients) {
		return nil
	}
	_ = db.LogContactActivity(ctx, userID, "backfill_started", "", "Observed contact backfill started", 0)
	parts := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if settings.ObserveSenders {
		parts = append(parts, `SELECT m.from_name AS name, m.from_email AS email, COALESCE(m.date_received, m.date_sent, m.created_at) AS seen_at
			FROM messages m
			JOIN accounts a ON m.account_id = a.id
			WHERE a.user_id = ? AND m.from_email != ''`)
		args = append(args, userID)
	}
	if settings.ObserveRecipients {
		parts = append(parts, `SELECT mr.name, mr.email, COALESCE(m.date_received, m.date_sent, m.created_at) AS seen_at
			FROM message_recipients mr
			JOIN messages m ON mr.message_id = m.id
			JOIN accounts a ON m.account_id = a.id
			WHERE a.user_id = ? AND mr.email != ''`)
		args = append(args, userID)
	}
	query := `
		WITH participants AS (` + strings.Join(parts, " UNION ALL ") + `), ranked AS (
			SELECT lower(trim(email)) AS normalized_email, email, name, seen_at,
			       ROW_NUMBER() OVER (PARTITION BY lower(trim(email)) ORDER BY seen_at DESC) AS rn,
			       MAX(seen_at) OVER (PARTITION BY lower(trim(email))) AS last_seen_at
			FROM participants
		)
		SELECT name, email, last_seen_at FROM ranked WHERE rn = 1`
	rows, err := db.Read().QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	processed := 0
	batch := observedContacts{}
	flush := func() error {
		if err := db.recordObservedContacts(ctx, userID, batch, settings); err != nil {
			return err
		}
		processed += len(batch)
		batch = observedContacts{}
		if progress != nil {
			progress(processed)
		}
		return nil
	}
	for rows.Next() {
		var name, email string
		var lastSeenRaw string
		if err := rows.Scan(&name, &email, &lastSeenRaw); err != nil {
			return err
		}
		seenAt := time.Now().UTC()
		if t, ok := parseSQLiteDateTime(lastSeenRaw); ok {
			seenAt = t
		}
		batch.add(name, email, seenAt)
		if len(batch) >= observedContactBatchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(batch) > 0 {
		if err := flush(); err != nil {
			return err
		}
	}
	_ = db.LogContactActivity(ctx, userID, "backfill_completed", "", "Observed contact backfill completed", processed)
	return nil
}

func (db *DB) CountObservedContactBackfillCandidates(ctx context.Context, userID string) (int, error) {
	settings := db.GetContactSettings(ctx, userID)
	if !settings.AutoCreateObserved || (!settings.ObserveSenders && !settings.ObserveRecipients) {
		return 0, nil
	}
	parts := make([]string, 0, 2)
	args := make([]any, 0, 2)
	if settings.ObserveSenders {
		parts = append(parts, `SELECT lower(trim(m.from_email)) AS normalized_email
			FROM messages m
			JOIN accounts a ON m.account_id = a.id
			WHERE a.user_id = ? AND m.from_email != ''`)
		args = append(args, userID)
	}
	if settings.ObserveRecipients {
		parts = append(parts, `SELECT lower(trim(mr.email)) AS normalized_email
			FROM message_recipients mr
			JOIN messages m ON mr.message_id = m.id
			JOIN accounts a ON m.account_id = a.id
			WHERE a.user_id = ? AND mr.email != ''`)
		args = append(args, userID)
	}
	var total int
	err := db.Read().QueryRowContext(ctx, `SELECT COUNT(DISTINCT normalized_email) FROM (`+strings.Join(parts, " UNION ALL ")+`)`, args...).Scan(&total)
	return total, err
}

// ListContactBackfillUserIDs returns the webmail users that own at least one
// non-deleting mailbox. It is used by the instance administration backfill;
// ordinary contact operations remain scoped to one user.
func (db *DB) ListContactBackfillUserIDs(ctx context.Context) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT DISTINCT accounts.user_id
		FROM accounts
		JOIN users ON users.id = accounts.user_id
		WHERE users.user_type = 'webmail'
		  AND COALESCE(accounts.is_deleting, 0) = 0
		ORDER BY accounts.user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var userIDs []string
	for rows.Next() {
		var userID string
		if err := rows.Scan(&userID); err != nil {
			return nil, err
		}
		userIDs = append(userIDs, userID)
	}
	return userIDs, rows.Err()
}

func (db *DB) UpsertObservedContactsForMessage(ctx context.Context, accountID, fromName, fromEmail string, to, cc, bcc []Recipient, seenAt time.Time) {
	userID, err := db.GetAccountUserID(ctx, accountID)
	if err != nil || userID == "" {
		return
	}
	settings := db.GetContactSettings(ctx, userID)
	contacts := observedContacts{}
	contacts.addMessage(settings, fromName, fromEmail, to, cc, bcc, seenAt)
	_ = db.recordObservedContacts(ctx, userID, contacts, settings)
}

// observedContacts gathers the people in a batch of messages, keyed by
// normalized address, so each is recorded once per batch. The name kept is the
// one from the most recent message.
type observedContacts map[string]observedContact

type observedContact struct {
	name   string
	email  string
	seenAt time.Time
}

func (c observedContacts) add(name, email string, seenAt time.Time) {
	normalized := normalizeContactEmail(email)
	if normalized == "" {
		return
	}
	contact := c[normalized]
	if contact.email == "" || seenAt.After(contact.seenAt) {
		contact.name, contact.email, contact.seenAt = name, email, seenAt
	}
	c[normalized] = contact
}

func (c observedContacts) addMessage(settings ContactSettings, fromName, fromEmail string, to, cc, bcc []Recipient, seenAt time.Time) {
	if settings.ObserveSenders {
		c.add(fromName, fromEmail, seenAt)
	}
	if settings.ObserveRecipients {
		for _, recipients := range [][]Recipient{to, cc, bcc} {
			for _, r := range recipients {
				c.add(r.Name, r.Email, seenAt)
			}
		}
	}
}

// recordObservedContacts saves a batch in one transaction. If the batch
// fails, each contact is retried on its own so one bad address does not lose
// the others; the first error is returned.
func (db *DB) recordObservedContacts(ctx context.Context, userID string, contacts observedContacts, settings ContactSettings) error {
	if userID == "" || len(contacts) == 0 {
		return nil
	}
	keys := make([]string, 0, len(contacts))
	for key := range contacts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	created, err := func() ([]string, error) {
		tx, err := db.Write().BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		var created []string
		for _, key := range keys {
			contact := contacts[key]
			added, err := db.upsertObservedContactTx(ctx, tx, userID, contact.name, contact.email, contact.seenAt, settings)
			if err != nil {
				return nil, err
			}
			if added {
				created = append(created, contact.email)
			}
		}
		return created, tx.Commit()
	}()
	if err == nil {
		for _, email := range created {
			db.notifyObservedContact(userID, email)
		}
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	var first error
	for _, key := range keys {
		contact := contacts[key]
		if err := db.upsertObservedContact(ctx, userID, contact.name, contact.email, contact.seenAt, settings); err != nil && first == nil {
			first = err
		}
	}
	return first
}
