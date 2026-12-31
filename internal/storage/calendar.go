package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const CalendarSourceProviderCalDAV = "caldav"

var ErrCalendarSourceSelection = errors.New("calendar source does not belong to account")
var ErrCalendarSourcesNotConfigured = errors.New("no live calendar sources configured")

// CalendarSource is the local representation of one provider calendar. A
// source is kept even when it is not selected so a later discovery can
// preserve the user's choice.
type CalendarSource struct {
	ID            string
	UserID        string
	AccountID     string
	Provider      string
	RemoteID      string
	Name          string
	Description   string
	TimeZone      string
	Color         string
	AccessRole    string
	IsPrimary     bool
	IsSelected    bool
	IsHidden      bool // Display preference only; hidden sources still sync.
	IsDeleted     bool
	SyncState     string
	SyncAttempt   int
	SyncError     string
	LastStartedAt *time.Time
	LastSuccessAt *time.Time
	NextAttemptAt *time.Time
	WindowStart   *time.Time
	WindowEnd     *time.Time
	// CreatedInGofer is set for a calendar created from Gofer.
	CreatedInGofer bool
	// RefreshMinutes is how often a calendar subscription is read again;
	// other calendars follow the owner's sync interval and leave it 0.
	RefreshMinutes int
	// ChosenColor is a color picked in Gofer that the provider didn't take,
	// shown instead of Color until discovery finds the provider's color
	// changed. Discovery never reads it.
	ChosenColor string
	// SyncPaused is set while the person has the calendar's account paused:
	// the calendar is refreshed only when they ask.
	SyncPaused bool
}

// ShownColor is the color Gofer shows for the calendar: the one picked in
// Gofer, or else the provider's.
func (s CalendarSource) ShownColor() string {
	if s.ChosenColor != "" {
		return s.ChosenColor
	}
	return s.Color
}

// UndeletableReason says why the calendar can't be deleted from its
// provider, or is empty when it can: a Google or Microsoft account's main
// calendar can't be, nor Google's family calendar, which belongs to the
// family group. Google marks that one only by its id.
func (s CalendarSource) UndeletableReason() string {
	switch {
	case s.IsPrimary && (s.Provider == "gmail" || s.Provider == "outlook"):
		return "The account's main calendar can't be deleted."
	case s.Provider == "gmail" && strings.HasPrefix(s.RemoteID, "family") && strings.HasSuffix(s.RemoteID, "@group.calendar.google.com"):
		return "Google's family calendar can't be deleted."
	}
	return ""
}

// CalendarEvent is the local representation of one normalized provider
// event. Provider-specific JSON is retained so the read-only cache does not
// discard recurrence, attendee, or online-meeting details needed later.
type CalendarEvent struct {
	ID                string
	UserID            string
	SourceID          string
	RemoteID          string
	ICalUID           string
	SeriesRemoteID    string
	ETag              string
	Status            string
	Summary           string
	Description       string
	Location          string
	OrganizerName     string
	OrganizerEmail    string
	ResponseStatus    string
	AllDay            bool
	StartDate         string
	EndDate           string
	StartAt           *time.Time
	EndAt             *time.Time
	StartTimeZone     string
	EndTimeZone       string
	RecurrenceJSON    string
	AttendeesJSON     string
	OnlineMeetingJSON string
	// ReminderMinutes is the event's reminder, in minutes before it starts;
	// nil when it has none.
	ReminderMinutes *int
	// ShowAs is how the event marks its time: busy, free, tentative, oof or
	// working_elsewhere (the last three only on Outlook); empty when unknown.
	ShowAs string
	// Private hides the event's details from people who share the calendar.
	Private bool
	// EventType is the provider's kind of event when it isn't an ordinary
	// one, such as Google's "birthday"; empty otherwise.
	EventType         string
	HTMLLink          string
	ProviderCreatedAt *time.Time
	ProviderUpdatedAt *time.Time
	IsDeleted         bool
	SourceName        string
	SourceColor       string
	SourceHidden      bool
	SourceProvider    string // Read-only context from the source/account joins.
	AccountEmail      string
	// OrganizerIsIdentity is read-only context too: the organizer is one of
	// the account's identities, and the event is not an invitation from it
	// (calendarOrganizerIsIdentitySQL).
	OrganizerIsIdentity bool
	// InvitedIdentity is read-only context as well: the identity of the
	// account that someone else's event invites, when it doesn't invite the
	// account's own address (calendarInvitedIdentitySQL). Empty otherwise.
	InvitedIdentity string
}

// OrganizerIsOwn reports whether the event is organized from the account's
// own address or one of its identities, so that it can be changed here and
// its guests' replies count.
func (e CalendarEvent) OrganizerIsOwn() bool {
	return e.OrganizerEmail != "" && (e.OrganizerIsIdentity || strings.EqualFold(e.OrganizerEmail, e.AccountEmail))
}

// calendarOrganizerIsIdentitySQL is the condition that an event was organized
// from an identity of its account. It takes the query's names for the event,
// the source and the account. An address can be shared, such as a team's
// support address: when another address of the account is among the guests,
// a colleague invited the user from it, and the event stays an invitation.
// Google and Outlook say themselves who organizes an event.
func calendarOrganizerIsIdentitySQL(event, source, account string) string {
	return strings.NewReplacer("{e}", event, "{s}", source, "{a}", account).Replace(`({s}.provider IN ('caldav','jmap') AND {e}.organizer_email<>''
 AND EXISTS(SELECT 1 FROM account_identities own WHERE own.account_id={a}.id AND lower(own.email)=lower({e}.organizer_email))
 AND NOT EXISTS(SELECT 1 FROM (
  SELECT lower(CASE WHEN json_valid(person.value) THEN json_extract(person.value,'$.email') END) AS email
  FROM json_each(CASE WHEN json_valid({e}.attendees_json) THEN {e}.attendees_json ELSE '[]' END) person) invited
  WHERE invited.email<>lower({e}.organizer_email) AND (invited.email=lower({a}.email_address)
   OR EXISTS(SELECT 1 FROM account_identities own WHERE own.account_id={a}.id AND lower(own.email)=invited.email))))`)
}

// calendarInvitedIdentitySQL is CalendarEvent.InvitedIdentity as an
// expression. With several identities invited, it is the first in the
// account's order.
func calendarInvitedIdentitySQL(event, source, account string) string {
	return strings.NewReplacer("{e}", event, "{s}", source, "{a}", account).Replace(`COALESCE((SELECT lower(own.email) FROM account_identities own
 WHERE own.account_id={a}.id AND {s}.provider IN ('caldav','jmap') AND {e}.organizer_email<>''
 AND lower({e}.organizer_email) NOT IN (lower({a}.email_address),lower(own.email))
 AND lower(own.email) IN (SELECT lower(CASE WHEN json_valid(person.value) THEN json_extract(person.value,'$.email') END)
  FROM json_each(CASE WHEN json_valid({e}.attendees_json) THEN {e}.attendees_json ELSE '[]' END) person)
 AND NOT EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid({e}.attendees_json) THEN {e}.attendees_json ELSE '[]' END) person
  WHERE lower(CASE WHEN json_valid(person.value) THEN json_extract(person.value,'$.email') END)=lower({a}.email_address))
 ORDER BY own.sort_order,own.created_at,own.id LIMIT 1),'')`)
}

// calendarOrganizerIsOwnSQL is CalendarEvent.OrganizerIsOwn as a condition.
func calendarOrganizerIsOwnSQL(event, source, account string) string {
	return `(lower(` + event + `.organizer_email)=lower(` + account + `.email_address) OR ` + calendarOrganizerIsIdentitySQL(event, source, account) + `)`
}

// ReplaceCalendarSources reconciles one provider account's discovered
// calendars. Existing selection state is preserved; new sources use the
// caller's default selection. Sources no longer returned by the provider are
// soft-deleted and deselected.
func (db *DB) ReplaceCalendarSources(ctx context.Context, userID, accountID, provider string, sources []CalendarSource) error {
	userID = strings.TrimSpace(userID)
	accountID = strings.TrimSpace(accountID)
	provider = strings.TrimSpace(provider)
	if userID == "" || accountID == "" || provider == "" {
		return fmt.Errorf("calendar source reconciliation requires user, account, and provider")
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin calendar source reconciliation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := replaceCalendarSourcesTx(ctx, tx, userID, accountID, provider, sources); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit calendar source reconciliation: %w", err)
	}
	return nil
}

func replaceCalendarSourcesTx(ctx context.Context, tx *sql.Tx, userID, accountID, provider string, sources []CalendarSource) error {
	var accountProvider string
	if err := tx.QueryRowContext(ctx, `
		SELECT provider
		FROM accounts
		WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`,
		accountID, userID).Scan(&accountProvider); err != nil {
		if err == sql.ErrNoRows {
			return sql.ErrNoRows
		}
		return fmt.Errorf("verify calendar account: %w", err)
	}
	if accountProvider != provider && !(provider == CalendarSourceProviderCalDAV && (accountProvider == "imap" || accountProvider == "jmap" || accountProvider == "dav")) &&
		!(provider == CalendarSourceProviderJMAP && accountProvider == "jmap") {
		return sql.ErrNoRows
	}

	remoteIDs := make([]string, 0, len(sources))
	seen := make(map[string]struct{}, len(sources))
	for _, source := range sources {
		remoteID := strings.TrimSpace(source.RemoteID)
		if remoteID == "" {
			continue
		}
		if _, exists := seen[remoteID]; exists {
			return fmt.Errorf("duplicate calendar remote id %q", remoteID)
		}
		seen[remoteID] = struct{}{}
		remoteIDs = append(remoteIDs, remoteID)

		sourceID := strings.TrimSpace(source.ID)
		selected := source.IsSelected
		var existingSelected int
		err := tx.QueryRowContext(ctx, `
			SELECT id, is_selected
			FROM calendar_sources
			WHERE account_id = ? AND remote_id = ?`, accountID, remoteID).Scan(&sourceID, &existingSelected)
		if err == nil {
			selected = existingSelected == 1
		} else if err != sql.ErrNoRows {
			return fmt.Errorf("load calendar source %q: %w", remoteID, err)
		}
		if sourceID == "" {
			sourceID = uuid.NewString()
		}

		if _, err = tx.ExecContext(ctx, `
			INSERT INTO calendar_sources (
				id, user_id, account_id, provider, remote_id, name, description,
				timezone, color, access_role, is_primary, is_selected, is_deleted
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
			ON CONFLICT(account_id, remote_id) DO UPDATE SET
				user_id = excluded.user_id,
				provider = excluded.provider,
				name = excluded.name,
				description = excluded.description,
				timezone = excluded.timezone,
				color = excluded.color,
				-- A color kept in Gofer stays until the provider's changes,
				-- a newer change than it: the latest change wins.
				chosen_color = CASE WHEN lower(calendar_sources.color) = lower(excluded.color)
					THEN calendar_sources.chosen_color ELSE '' END,
				access_role = excluded.access_role,
				is_primary = excluded.is_primary,
				is_selected = excluded.is_selected,
				is_deleted = 0,
				updated_at = CURRENT_TIMESTAMP`,
			sourceID, userID, accountID, provider, remoteID,
			strings.TrimSpace(source.Name), strings.TrimSpace(source.Description),
			strings.TrimSpace(source.TimeZone), strings.TrimSpace(source.Color), strings.TrimSpace(source.AccessRole),
			calendarBoolInt(source.IsPrimary), calendarBoolInt(selected)); err != nil {
			return fmt.Errorf("upsert calendar source %q: %w", remoteID, err)
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO calendar_sync_state (source_id)
			VALUES (?)
			ON CONFLICT(source_id) DO NOTHING`, sourceID); err != nil {
			return fmt.Errorf("create calendar sync state %q: %w", sourceID, err)
		}
	}

	// A mail-server account uses CalDAV or JMAP calendars, not both, so
	// switching drops the calendars of the other.
	markMissingQuery := `
		UPDATE calendar_sources
		SET is_deleted = 1, is_selected = 0, updated_at = CURRENT_TIMESTAMP
		WHERE user_id = ? AND account_id = ? AND (provider = ? OR (? AND provider IN ('caldav', 'jmap')))`
	markMissingArgs := []any{userID, accountID, provider, CalendarSourceMailServer(provider)}
	if len(remoteIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(remoteIDs)), ",")
		markMissingQuery += ` AND remote_id NOT IN (` + placeholders + `)`
		for _, remoteID := range remoteIDs {
			markMissingArgs = append(markMissingArgs, remoteID)
		}
	}
	if _, err := tx.ExecContext(ctx, markMissingQuery, markMissingArgs...); err != nil {
		return fmt.Errorf("mark missing calendar sources: %w", err)
	}

	return nil
}

func (db *DB) ListCalendarSourcesForAccount(ctx context.Context, userID, accountID string) ([]CalendarSource, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT id, user_id, account_id, provider, remote_id, name, description,
		       timezone, color, access_role, is_primary, is_selected, is_deleted, is_hidden, chosen_color
		FROM calendar_sources
		WHERE user_id = ? AND account_id = ? AND is_deleted = 0
		ORDER BY is_primary DESC, name COLLATE NOCASE, remote_id`, userID, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sources []CalendarSource
	for rows.Next() {
		var source CalendarSource
		var isPrimary, isSelected, isDeleted, isHidden int
		if err := rows.Scan(
			&source.ID, &source.UserID, &source.AccountID, &source.Provider,
			&source.RemoteID, &source.Name, &source.Description, &source.TimeZone,
			&source.Color, &source.AccessRole, &isPrimary, &isSelected, &isDeleted, &isHidden, &source.ChosenColor,
		); err != nil {
			return nil, err
		}
		source.IsPrimary = isPrimary == 1
		source.IsSelected = isSelected == 1
		source.IsDeleted = isDeleted == 1
		source.IsHidden = isHidden == 1
		sources = append(sources, source)
	}
	return sources, rows.Err()
}

// SetCalendarSourceSelection replaces the selected source set for one
// account. Source IDs are validated inside the same transaction so callers
// cannot select a calendar belonging to another account.
func (db *DB) SetCalendarSourceSelection(ctx context.Context, userID, accountID string, selectedSourceIDs []string) error {
	return db.setCalendarSourceSelection(ctx, userID, accountID, selectedSourceIDs, nil)
}

func (db *DB) setCalendarSourceSelection(ctx context.Context, userID, accountID string, selectedSourceIDs []string, guard func(*sql.Tx) error) error {
	userID = strings.TrimSpace(userID)
	accountID = strings.TrimSpace(accountID)
	if userID == "" || accountID == "" {
		return fmt.Errorf("calendar source selection requires user and account")
	}

	selected := make(map[string]struct{}, len(selectedSourceIDs))
	for _, sourceID := range selectedSourceIDs {
		sourceID = strings.TrimSpace(sourceID)
		if sourceID != "" {
			selected[sourceID] = struct{}{}
		}
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin calendar source selection: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if guard != nil {
		if err := guard(tx); err != nil {
			return err
		}
	}

	var accountExists int
	if err := tx.QueryRowContext(ctx, `
		SELECT 1
		FROM accounts
		WHERE id = ? AND user_id = ? AND COALESCE(is_deleting, 0) = 0`, accountID, userID).Scan(&accountExists); err != nil {
		if err == sql.ErrNoRows {
			return sql.ErrNoRows
		}
		return fmt.Errorf("verify calendar source account: %w", err)
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT id
		FROM calendar_sources
		WHERE account_id = ? AND user_id = ? AND is_deleted = 0`, accountID, userID)
	if err != nil {
		return fmt.Errorf("list calendar sources for selection: %w", err)
	}
	available := make(map[string]struct{})
	for rows.Next() {
		var sourceID string
		if err := rows.Scan(&sourceID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan calendar source for selection: %w", err)
		}
		available[sourceID] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("read calendar sources for selection: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close calendar source selection rows: %w", err)
	}
	for sourceID := range selected {
		if _, ok := available[sourceID]; !ok {
			return fmt.Errorf("calendar source %q does not belong to account: %w", sourceID, ErrCalendarSourceSelection)
		}
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE calendar_sources
		SET is_selected = 0, updated_at = CURRENT_TIMESTAMP
		WHERE account_id = ? AND user_id = ? AND is_deleted = 0`, accountID, userID); err != nil {
		return fmt.Errorf("clear calendar source selection: %w", err)
	}
	if len(selected) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(selected)), ",")
		args := make([]any, 0, len(selected)+2)
		args = append(args, accountID, userID)
		for sourceID := range selected {
			args = append(args, sourceID)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE calendar_sources
			SET is_selected = 1, updated_at = CURRENT_TIMESTAMP
			WHERE account_id = ? AND user_id = ? AND is_deleted = 0 AND id IN (`+placeholders+`)`, args...); err != nil {
			return fmt.Errorf("set calendar source selection: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit calendar source selection: %w", err)
	}
	return nil
}

// ListSelectedCalendarSources returns active sources selected for sync,
// including sources hidden in the UI. Sources remain account-scoped so provider
// tokens can be resolved without exposing unselected calendars.
func (db *DB) ListSelectedCalendarSources(ctx context.Context, userID string) ([]CalendarSource, error) {
	return db.listSelectedCalendarSources(ctx, userID, false)
}

// ListUnselectedCalendarSources returns the user's calendars that were
// discovered but aren't synced, for the Calendar sidebar to offer.
func (db *DB) ListUnselectedCalendarSources(ctx context.Context, userID string) ([]CalendarSource, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT source.id, source.account_id, source.provider, source.name, source.color, source.chosen_color,
		       COALESCE(account.sync_paused, 0)
		FROM calendar_sources source
		JOIN accounts account ON account.id = source.account_id AND account.user_id = source.user_id
		WHERE source.user_id = ? AND COALESCE(account.is_deleting, 0) = 0
		  AND source.is_deleted = 0 AND source.is_selected = 0
		ORDER BY source.name COLLATE NOCASE, source.remote_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sources []CalendarSource
	for rows.Next() {
		var source CalendarSource
		source.UserID = userID
		if err := rows.Scan(&source.ID, &source.AccountID, &source.Provider, &source.Name, &source.Color, &source.ChosenColor, &source.SyncPaused); err != nil {
			return nil, err
		}
		sources = append(sources, source)
	}
	return sources, rows.Err()
}

// ListInstanceCalendarSyncSources is for the server worker, never an HTTP audience.
func (db *DB) ListInstanceCalendarSyncSources(ctx context.Context) ([]CalendarSource, error) {
	return db.listSelectedCalendarSources(ctx, "", true)
}

func (db *DB) listSelectedCalendarSources(ctx context.Context, userID string, instance bool) ([]CalendarSource, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT source.id, source.user_id, source.account_id, source.provider,
		       source.remote_id, source.name, source.description, source.timezone,
		       source.color, source.access_role, source.is_primary,
		       source.is_selected, source.is_deleted, source.is_hidden,
		       COALESCE(sync.state, 'pending'), COALESCE(sync.attempt_count, 0), COALESCE(sync.last_error, ''),
		       sync.last_started_at, sync.last_success_at, sync.next_attempt_at,
		       sync.window_start, sync.window_end, source.created_in_gofer, source.refresh_minutes, source.chosen_color,
		       COALESCE(account.sync_paused, 0)
		FROM calendar_sources source
		JOIN accounts account ON account.id = source.account_id
		LEFT JOIN calendar_sync_state sync ON sync.source_id = source.id
		WHERE (? = 1 OR source.user_id = ?)
		  AND account.user_id = source.user_id
		  AND COALESCE(account.is_deleting, 0) = 0
		  AND source.is_deleted = 0
		  AND source.is_selected = 1
		ORDER BY source.is_primary DESC, source.name COLLATE NOCASE, source.remote_id`, calendarBoolInt(instance), userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sources []CalendarSource
	for rows.Next() {
		var source CalendarSource
		var isPrimary, isSelected, isDeleted, isHidden int
		var started, success, next, windowStart, windowEnd sqliteNullTime
		if err := rows.Scan(
			&source.ID, &source.UserID, &source.AccountID, &source.Provider,
			&source.RemoteID, &source.Name, &source.Description, &source.TimeZone,
			&source.Color, &source.AccessRole, &isPrimary, &isSelected, &isDeleted, &isHidden,
			&source.SyncState, &source.SyncAttempt, &source.SyncError, &started, &success, &next, &windowStart, &windowEnd, &source.CreatedInGofer, &source.RefreshMinutes, &source.ChosenColor, &source.SyncPaused,
		); err != nil {
			return nil, err
		}
		source.IsPrimary = isPrimary == 1
		source.IsSelected = isSelected == 1
		source.IsDeleted = isDeleted == 1
		source.IsHidden = isHidden == 1
		source.LastStartedAt = calendarTimePointer(started)
		source.LastSuccessAt = calendarTimePointer(success)
		source.NextAttemptAt = calendarTimePointer(next)
		source.WindowStart = calendarTimePointer(windowStart)
		source.WindowEnd = calendarTimePointer(windowEnd)
		sources = append(sources, source)
	}
	return sources, rows.Err()
}

func calendarTimePointer(value sqliteNullTime) *time.Time {
	if !value.Valid {
		return nil
	}
	return &value.Time
}

func (db *DB) ScheduleCalendarSync(ctx context.Context, userID, sourceID string, next time.Time) error {
	_, err := db.Write().ExecContext(ctx, `
		UPDATE calendar_sync_state SET next_attempt_at = ?
		WHERE source_id IN (
			SELECT source.id FROM calendar_sources source
			JOIN accounts account ON account.id = source.account_id AND account.user_id = source.user_id
			WHERE source.id = ? AND source.user_id = ? AND source.is_selected = 1
			  AND source.is_deleted = 0 AND COALESCE(account.is_deleting, 0) = 0
		)`, formatDBTime(next), sourceID, userID)
	return err
}

// SetCalendarSourceVisibility changes presentation only. It deliberately leaves
// source selection, cached events, and sync state untouched.
func (db *DB) SetCalendarSourceVisibility(ctx context.Context, userID, sourceID string, visible bool) error {
	return setCalendarSourceVisibility(ctx, db.Write(), userID, sourceID, visible)
}

type calendarControlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func setCalendarSourceVisibility(ctx context.Context, tx calendarControlExecutor, userID, sourceID string, visible bool) error {
	result, err := tx.ExecContext(ctx, `
		UPDATE calendar_sources SET is_hidden = ?
		WHERE id = ? AND user_id = ? AND is_selected = 1 AND is_deleted = 0
		  AND EXISTS (
			SELECT 1 FROM accounts
			WHERE accounts.id = calendar_sources.account_id
			  AND accounts.user_id = calendar_sources.user_id
			  AND COALESCE(accounts.is_deleting, 0) = 0
		  )`, calendarBoolInt(!visible), sourceID, userID)
	if err != nil {
		return fmt.Errorf("save calendar visibility: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// StartCalendarSync and FailCalendarSync retain progress and errors per owned
// source. Cached events and last_success_at are left intact on failure.
func (db *DB) StartCalendarSync(ctx context.Context, userID, sourceID string) error {
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO calendar_sync_state (source_id)
		SELECT source.id FROM calendar_sources source
		JOIN accounts account ON account.id = source.account_id AND account.user_id = source.user_id
		WHERE source.id = ? AND source.user_id = ? AND source.is_selected = 1
		  AND source.is_deleted = 0 AND COALESCE(account.is_deleting, 0) = 0
		ON CONFLICT(source_id) DO NOTHING`, sourceID, userID); err != nil {
		return err
	}
	return db.setCalendarSyncState(ctx, userID, sourceID, "syncing", "")
}

func (db *DB) FailCalendarSync(ctx context.Context, userID, sourceID, message string) error {
	return db.setCalendarSyncState(ctx, userID, sourceID, "failed", message)
}

func (db *DB) setCalendarSyncState(ctx context.Context, userID, sourceID, state, message string) error {
	result, err := db.Write().ExecContext(ctx, `
		UPDATE calendar_sync_state
		SET state = ?, last_error = ?, updated_at = CURRENT_TIMESTAMP,
			attempt_count = attempt_count + CASE WHEN ? = 'syncing' THEN 1 ELSE 0 END,
			last_started_at = CASE WHEN ? = 'syncing' THEN CURRENT_TIMESTAMP ELSE last_started_at END
		WHERE source_id IN (
			SELECT source.id FROM calendar_sources source
			JOIN accounts account ON account.id = source.account_id AND account.user_id = source.user_id
			WHERE source.id = ? AND source.user_id = ? AND source.is_selected = 1
			  AND source.is_deleted = 0 AND COALESCE(account.is_deleting, 0) = 0
		)`, state, message, state, state, sourceID, userID)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// CalendarUnread are the events a provider has that couldn't be read.
type CalendarUnread struct {
	// RemoteIDs are the events' remote ids, or their dates' series ids.
	RemoteIDs []string
	// Names is how to name them to the calendar's owner.
	Names string
}

// ReplaceCalendarEvents reconciles one source for a complete time window.
// Events absent from the provider response inside that window are soft
// deleted, which keeps moved and cancelled events out of the cache without
// destroying their provider identity. The unread ones, if any, stay as they
// were, and the calendar's last error is their names: it did sync.
func (db *DB) ReplaceCalendarEvents(ctx context.Context, userID, sourceID string, events []CalendarEvent, windowStart, windowEnd time.Time, unread ...CalendarUnread) error {
	var kept CalendarUnread
	if len(unread) > 0 {
		kept = unread[0]
	}
	userID = strings.TrimSpace(userID)
	sourceID = strings.TrimSpace(sourceID)
	if userID == "" || sourceID == "" {
		return fmt.Errorf("calendar event reconciliation requires user and source")
	}
	if windowStart.IsZero() || windowEnd.IsZero() || !windowEnd.After(windowStart) {
		return fmt.Errorf("calendar event reconciliation requires a valid time window")
	}

	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin calendar event reconciliation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := replaceCalendarEventsTx(ctx, tx, userID, sourceID, events, kept, windowStart, windowEnd); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit calendar event reconciliation: %w", err)
	}
	return nil
}

func replaceCalendarEventsTx(ctx context.Context, tx *sql.Tx, userID, sourceID string, events []CalendarEvent, unread CalendarUnread, windowStart, windowEnd time.Time) error {
	var sourceExists int
	if err := tx.QueryRowContext(ctx, `
		SELECT 1
		FROM calendar_sources source
		JOIN accounts account ON account.id = source.account_id
		WHERE source.id = ? AND source.user_id = ?
		  AND source.is_selected = 1 AND source.is_deleted = 0
		  AND account.user_id = source.user_id
		  AND COALESCE(account.is_deleting, 0) = 0`, sourceID, userID).Scan(&sourceExists); err != nil {
		if err == sql.ErrNoRows {
			return sql.ErrNoRows
		}
		return fmt.Errorf("verify calendar source: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO calendar_sync_state (source_id)
		VALUES (?)
		ON CONFLICT(source_id) DO NOTHING`, sourceID); err != nil {
		return fmt.Errorf("ensure calendar sync state: %w", err)
	}

	remoteIDs := make([]string, 0, len(events))
	seen := make(map[string]struct{}, len(events))
	for _, event := range events {
		remoteID := strings.TrimSpace(event.RemoteID)
		if remoteID == "" {
			continue
		}
		if _, exists := seen[remoteID]; exists {
			return fmt.Errorf("duplicate calendar event remote id %q", remoteID)
		}
		seen[remoteID] = struct{}{}
		remoteIDs = append(remoteIDs, remoteID)

		eventID := strings.TrimSpace(event.ID)
		var existingID string
		if err := tx.QueryRowContext(ctx, `
			SELECT id FROM calendar_events WHERE source_id = ? AND remote_id = ?`, sourceID, remoteID).Scan(&existingID); err == nil {
			eventID = existingID
		} else if err != sql.ErrNoRows {
			return fmt.Errorf("load calendar event %q: %w", remoteID, err)
		}
		if eventID == "" {
			eventID = uuid.NewString()
		}

		status := normalizeCalendarEventStatus(event.Status, event.IsDeleted)
		allDay := calendarBoolInt(event.AllDay)
		startDate := strings.TrimSpace(event.StartDate)
		endDate := strings.TrimSpace(event.EndDate)
		startAt := calendarEventTimeValue(event.StartAt)
		endAt := calendarEventTimeValue(event.EndAt)
		if !event.IsDeleted {
			if event.AllDay {
				if startDate == "" || endDate == "" || startDate >= endDate {
					return fmt.Errorf("calendar all-day event %q has an invalid date range", remoteID)
				}
				startAt = nil
				endAt = nil
			} else if event.StartAt == nil || event.EndAt == nil || event.EndAt.Before(*event.StartAt) {
				return fmt.Errorf("calendar timed event %q has an invalid time range", remoteID)
			} else {
				startDate = ""
				endDate = ""
			}
		}

		result, err := tx.ExecContext(ctx, `
			INSERT INTO calendar_events (
				id, user_id, source_id, remote_id, ical_uid, series_remote_id, etag,
				status, summary, description, location, organizer_name, organizer_email,
				all_day, start_date, end_date, start_at, end_at, start_timezone,
				end_timezone, recurrence_json, attendees_json, online_meeting_json,
				html_link, provider_created_at, provider_updated_at, is_deleted, response_status, reminder_minutes, show_as, is_private, event_type
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(source_id, remote_id) DO UPDATE SET
				user_id = excluded.user_id,
				ical_uid = excluded.ical_uid,
				series_remote_id = excluded.series_remote_id,
				etag = excluded.etag,
				status = excluded.status,
				summary = excluded.summary,
				description = excluded.description,
				location = excluded.location,
				organizer_name = excluded.organizer_name,
				organizer_email = excluded.organizer_email,
				all_day = excluded.all_day,
				start_date = excluded.start_date,
				end_date = excluded.end_date,
				start_at = excluded.start_at,
				end_at = excluded.end_at,
				start_timezone = excluded.start_timezone,
				end_timezone = excluded.end_timezone,
				recurrence_json = excluded.recurrence_json,
				attendees_json = excluded.attendees_json,
				online_meeting_json = excluded.online_meeting_json,
				html_link = excluded.html_link,
				provider_created_at = excluded.provider_created_at,
				provider_updated_at = excluded.provider_updated_at,
				is_deleted = excluded.is_deleted,
				response_status = excluded.response_status,
				reminder_minutes = excluded.reminder_minutes,
				show_as = excluded.show_as,
				is_private = excluded.is_private,
				event_type = excluded.event_type,
				updated_at = CURRENT_TIMESTAMP`,
			eventID, userID, sourceID, remoteID,
			strings.TrimSpace(event.ICalUID), strings.TrimSpace(event.SeriesRemoteID), strings.TrimSpace(event.ETag),
			status, strings.TrimSpace(event.Summary), strings.TrimSpace(event.Description), strings.TrimSpace(event.Location),
			strings.TrimSpace(event.OrganizerName), strings.TrimSpace(event.OrganizerEmail), allDay,
			nullableCalendarString(startDate), nullableCalendarString(endDate), startAt, endAt,
			strings.TrimSpace(event.StartTimeZone), strings.TrimSpace(event.EndTimeZone),
			calendarJSON(event.RecurrenceJSON, "[]"), calendarJSON(event.AttendeesJSON, "[]"),
			calendarJSON(event.OnlineMeetingJSON, "{}"), strings.TrimSpace(event.HTMLLink),
			calendarEventTimeValue(event.ProviderCreatedAt), calendarEventTimeValue(event.ProviderUpdatedAt), calendarBoolInt(event.IsDeleted), event.ResponseStatus, calendarReminderValue(event.ReminderMinutes), CalendarShowAsValue(event.ShowAs), calendarBoolInt(event.Private), strings.TrimSpace(event.EventType))
		if err := calendarSyncOneRow(result, err); err != nil {
			return fmt.Errorf("upsert calendar event %q: %w", remoteID, err)
		}
	}

	windowStartDate := windowStart.Format("2006-01-02")
	windowEndDate := windowEnd.Format("2006-01-02")
	missingPredicate := `WHERE user_id = ? AND source_id = ? AND is_deleted = 0
		  AND (
			(all_day = 1 AND start_date < ? AND end_date > ?)
			OR (all_day = 0 AND start_at < ? AND (end_at > ? OR (start_at = end_at AND start_at >= ?)))
		  )`
	markMissingArgs := []any{
		userID, sourceID, windowEndDate, windowStartDate,
		formatDBTime(windowEnd.UTC()), formatDBTime(windowStart.UTC()),
		formatDBTime(windowStart.UTC()),
	}
	if len(remoteIDs) > 0 {
		// A complete window can exceed SQLite's bound-variable limit. Keep the
		// identity set in one JSON parameter, rather than one parameter per event.
		identities, err := json.Marshal(remoteIDs)
		if err != nil {
			return err
		}
		missingPredicate += ` AND remote_id NOT IN (SELECT value FROM json_each(?))`
		markMissingArgs = append(markMissingArgs, string(identities))
	}
	if len(unread.RemoteIDs) > 0 {
		identities, err := json.Marshal(unread.RemoteIDs)
		if err != nil {
			return err
		}
		missingPredicate += ` AND remote_id NOT IN (SELECT value FROM json_each(?)) AND series_remote_id NOT IN (SELECT value FROM json_each(?))`
		markMissingArgs = append(markMissingArgs, string(identities), string(identities))
	}
	if _, err := tx.ExecContext(ctx, `UPDATE calendar_events SET is_deleted=1,updated_at=CURRENT_TIMESTAMP `+missingPredicate, markMissingArgs...); err != nil {
		return fmt.Errorf("mark missing calendar events: %w", err)
	}
	var stillMissing int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM calendar_events `+missingPredicate, markMissingArgs...).Scan(&stillMissing); err != nil {
		return fmt.Errorf("verify missing calendar events: %w", err)
	}
	if stillMissing != 0 {
		return ErrCalendarSyncChanged
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE calendar_sync_state
		SET state = 'ok', window_start = ?, window_end = ?, full_sync_required = 0,
			last_success_at = CURRENT_TIMESTAMP, next_attempt_at = CURRENT_TIMESTAMP,
			last_error = ?, updated_at = CURRENT_TIMESTAMP
		WHERE source_id = ?`, formatDBTime(windowStart.UTC()), formatDBTime(windowEnd.UTC()), unread.Names, sourceID)
	if err := calendarSyncOneRow(result, err); err != nil {
		return fmt.Errorf("update calendar sync state: %w", err)
	}

	return nil
}

var calendarEventSelect = calendarEventColumns + calendarEventFrom + ` AND event.is_deleted = 0`

var calendarEventColumns = `
		SELECT event.id, event.user_id, event.source_id, event.remote_id,
		       event.ical_uid, event.series_remote_id, event.etag, event.status,
		       event.summary, event.description, event.location, event.organizer_name,
		       event.organizer_email, event.all_day, event.start_date, event.end_date,
		       event.start_at, event.end_at, event.start_timezone, event.end_timezone,
		       event.recurrence_json, event.attendees_json, event.online_meeting_json,
		       event.html_link, event.provider_created_at, event.provider_updated_at,
		       event.is_deleted, source.name, ` + calendarShownColorSQL + `, source.is_hidden, event.response_status,
		       source.provider, account.email_address, event.reminder_minutes, event.show_as, event.is_private, event.event_type, ` + calendarOrganizerIsIdentitySQL("event", "source", "account") + `, ` + calendarInvitedIdentitySQL("event", "source", "account")

const calendarEventFrom = `
		FROM calendar_events event
		JOIN calendar_sources source ON source.id = event.source_id
		JOIN accounts account ON account.id = source.account_id
		WHERE event.user_id = ?
		  AND source.user_id = event.user_id
		  AND account.user_id = event.user_id
		  AND source.is_deleted = 0
		  AND source.is_selected = 1
		  AND COALESCE(account.is_deleting, 0) = 0`

// GetCalendarEvent returns one owned cached event on a selected calendar.
// UI visibility is not an access restriction; deselected/deleted sources are.
func (db *DB) GetCalendarEvent(ctx context.Context, userID, eventID string) (CalendarEvent, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(eventID) == "" {
		return CalendarEvent{}, sql.ErrNoRows
	}
	return scanCalendarEvent(db.Read().QueryRowContext(ctx, calendarEventSelect+` AND event.id = ?`, userID, eventID))
}

// GetCalendarSeriesOccurrence returns one cached date of a series. A new
// series is cached only as its dates, which carry the series' meeting.
func (db *DB) GetCalendarSeriesOccurrence(ctx context.Context, userID, sourceID, seriesRemoteID string) (CalendarEvent, error) {
	if strings.TrimSpace(userID) == "" || strings.TrimSpace(sourceID) == "" || strings.TrimSpace(seriesRemoteID) == "" {
		return CalendarEvent{}, sql.ErrNoRows
	}
	return scanCalendarEvent(db.Read().QueryRowContext(ctx, calendarEventSelect+` AND event.source_id = ? AND event.series_remote_id = ? AND event.is_deleted = 0 ORDER BY event.id LIMIT 1`, userID, sourceID, seriesRemoteID))
}

// ListCalendarEvents returns cached events that overlap the requested window
// on selected, active sources.
func (db *DB) ListCalendarEvents(ctx context.Context, userID string, windowStart, windowEnd time.Time) ([]CalendarEvent, error) {
	if strings.TrimSpace(userID) == "" || windowStart.IsZero() || windowEnd.IsZero() || !windowEnd.After(windowStart) {
		return nil, fmt.Errorf("calendar event listing requires user and valid time window")
	}

	rows, err := db.Read().QueryContext(ctx, calendarEventSelect+`
		  AND (
			(event.all_day = 1 AND event.start_date < ? AND event.end_date > ?)
			OR (event.all_day = 0 AND event.start_at < ? AND (event.end_at > ? OR (event.start_at = event.end_at AND event.start_at >= ?)))
		  )
		ORDER BY CASE WHEN event.all_day = 1 THEN event.start_date ELSE event.start_at END,
		         event.summary COLLATE NOCASE, event.id`,
		userID,
		windowEnd.Format("2006-01-02"), windowStart.Format("2006-01-02"),
		formatDBTime(windowEnd.UTC()), formatDBTime(windowStart.UTC()), formatDBTime(windowStart.UTC()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []CalendarEvent
	for rows.Next() {
		event, err := scanCalendarEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func scanCalendarEvent(row interface{ Scan(...any) error }) (CalendarEvent, error) {
	var event CalendarEvent
	var allDay, isDeleted, sourceHidden int
	var startDate, endDate sql.NullString
	var startAt, endAt sqliteNullTime
	var providerCreatedAt, providerUpdatedAt sqliteNullTime
	var reminder, private int
	if err := row.Scan(
		&event.ID, &event.UserID, &event.SourceID, &event.RemoteID,
		&event.ICalUID, &event.SeriesRemoteID, &event.ETag, &event.Status,
		&event.Summary, &event.Description, &event.Location, &event.OrganizerName,
		&event.OrganizerEmail, &allDay, &startDate, &endDate, &startAt, &endAt,
		&event.StartTimeZone, &event.EndTimeZone, &event.RecurrenceJSON, &event.AttendeesJSON,
		&event.OnlineMeetingJSON, &event.HTMLLink, &providerCreatedAt, &providerUpdatedAt,
		&isDeleted, &event.SourceName, &event.SourceColor, &sourceHidden,
		&event.ResponseStatus,
		&event.SourceProvider, &event.AccountEmail, &reminder, &event.ShowAs, &private, &event.EventType, &event.OrganizerIsIdentity, &event.InvitedIdentity,
	); err != nil {
		return CalendarEvent{}, err
	}
	if reminder >= 0 {
		event.ReminderMinutes = &reminder
	}
	event.Private = private == 1
	event.AllDay = allDay == 1
	event.IsDeleted = isDeleted == 1
	event.SourceHidden = sourceHidden == 1
	event.StartDate, event.EndDate = startDate.String, endDate.String
	if startAt.Valid {
		event.StartAt = &startAt.Time
	}
	if endAt.Valid {
		event.EndAt = &endAt.Time
	}
	if providerCreatedAt.Valid {
		event.ProviderCreatedAt = &providerCreatedAt.Time
	}
	if providerUpdatedAt.Valid {
		event.ProviderUpdatedAt = &providerUpdatedAt.Time
	}
	return event, nil
}

func normalizeCalendarEventStatus(status string, deleted bool) string {
	if deleted || strings.EqualFold(strings.TrimSpace(status), "cancelled") {
		return "cancelled"
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "tentative":
		return "tentative"
	default:
		return "confirmed"
	}
}

func calendarEventTimeValue(value *time.Time) any {
	if value == nil || value.IsZero() {
		return nil
	}
	return formatDBTime(value.UTC())
}

func nullableCalendarString(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return strings.TrimSpace(value)
}

func calendarJSON(value, fallback string) string {
	value = strings.TrimSpace(value)
	if value == "" || !json.Valid([]byte(value)) {
		return fallback
	}
	return value
}

func calendarBoolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// calendarReminderValue stores a reminder, or -1 for none.
func calendarReminderValue(minutes *int) int {
	if minutes == nil || *minutes < 0 {
		return -1
	}
	return *minutes
}
