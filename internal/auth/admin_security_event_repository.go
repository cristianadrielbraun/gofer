package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/authz"
)

const administratorSecurityEventPageSize int64 = 50

type AdministratorSecurityEventFilter string

const (
	AdministratorSecurityEventFilterAll        AdministratorSecurityEventFilter = ""
	AdministratorSecurityEventFilterFailures   AdministratorSecurityEventFilter = "failures"
	AdministratorSecurityEventFilterRecovery   AdministratorSecurityEventFilter = "recovery"
	AdministratorSecurityEventFilterPolicy     AdministratorSecurityEventFilter = "policy"
	AdministratorSecurityEventFilterIdentities AdministratorSecurityEventFilter = "identities"
	AdministratorSecurityEventFilterSessions   AdministratorSecurityEventFilter = "sessions"
)

func (filter AdministratorSecurityEventFilter) Valid() bool {
	switch filter {
	case AdministratorSecurityEventFilterAll,
		AdministratorSecurityEventFilterFailures,
		AdministratorSecurityEventFilterRecovery,
		AdministratorSecurityEventFilterPolicy,
		AdministratorSecurityEventFilterIdentities,
		AdministratorSecurityEventFilterSessions:
		return true
	default:
		return false
	}
}

// AdministratorSecurityEventSummary is the complete event projection allowed
// outside the authentication domain. Event IDs, user IDs, session IDs, source
// hashes, request IDs, and raw metadata are deliberately omitted.
type AdministratorSecurityEventSummary struct {
	OccurredAt      time.Time
	EventType       AuthEventType
	Success         bool
	Reason          AuthEventReason
	UserAgent       string
	ActorUsername   string
	SubjectUsername string
	SubjectDeleted  bool
}

type AdministratorSecurityEventPage struct {
	Events      []AdministratorSecurityEventSummary
	TotalEvents int64
	Page        int64
	TotalPages  int64
	PageSize    int64
}

// ListAdministratorSecurityEventPage returns a bounded newest-first page of
// instance-wide authentication events to one exact, recently verified
// management administrator session. Raw audit metadata never crosses this
// boundary; the retained username for a deleted user is the only whitelisted
// metadata field projected from deletion events.
func (m *Manager) ListAdministratorSecurityEventPage(
	ctx context.Context,
	actorUserID string,
	actorSessionID string,
	filter AdministratorSecurityEventFilter,
	requestedPage int64,
) (*AdministratorSecurityEventPage, error) {
	actorUserID = strings.TrimSpace(actorUserID)
	actorSessionID = strings.TrimSpace(actorSessionID)
	if actorUserID == "" {
		return nil, ErrAdministratorRequired
	}
	if actorSessionID == "" {
		return nil, ErrRecentStepUpRequired
	}
	if !filter.Valid() {
		return nil, fmt.Errorf("invalid administrator security event filter %q", filter)
	}

	tx, err := m.db.Read().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin administrator security event page: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.ActivityRead, m.clock.Now().UTC()); err != nil {
		return nil, err
	}

	filterClause, filterArguments := administratorSecurityEventFilterQuery(filter)
	// An administrator limited to some groups sees the activity of the
	// people in them.
	if scope, err := authz.ActiveScope(ctx, tx, actorUserID); err != nil {
		return nil, err
	} else if scope != authz.ScopeEveryone {
		if filterClause == "" {
			filterClause = " WHERE "
		} else {
			filterClause += " AND "
		}
		filterClause += `event.subject_user_id IN (
			SELECT member.user_id FROM directory_group_members member
			JOIN admin_role_scope_groups chosen ON chosen.group_id = member.group_id
			WHERE chosen.user_id = ?)`
		filterArguments = append(filterArguments, actorUserID)
	}
	var totalEvents int64
	if err := tx.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM auth_events event`+filterClause, filterArguments...,
	).Scan(&totalEvents); err != nil {
		return nil, fmt.Errorf("count administrator security events: %w", err)
	}
	totalPages := int64(1)
	if totalEvents > 0 {
		totalPages = (totalEvents-1)/administratorSecurityEventPageSize + 1
	}
	page := requestedPage
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}
	offset := (page - 1) * administratorSecurityEventPageSize
	queryArguments := append(append([]any{}, filterArguments...), administratorSecurityEventPageSize, offset)
	rows, err := tx.QueryContext(ctx, `
		SELECT event.occurred_at, event.event_type, event.success, event.reason,
		       event.user_agent, actor.username, subject.username, event.metadata_json
		FROM auth_events event
		LEFT JOIN users actor ON actor.id = event.actor_user_id
		LEFT JOIN users subject ON subject.id = event.subject_user_id
		`+filterClause+`
		ORDER BY event.occurred_at DESC, event.id DESC
		LIMIT ? OFFSET ?`, queryArguments...,
	)
	if err != nil {
		return nil, fmt.Errorf("list administrator security events: %w", err)
	}
	defer rows.Close()
	result := &AdministratorSecurityEventPage{
		Events:      make([]AdministratorSecurityEventSummary, 0, int(administratorSecurityEventPageSize)),
		TotalEvents: totalEvents,
		Page:        page,
		TotalPages:  totalPages,
		PageSize:    administratorSecurityEventPageSize,
	}
	if result.Events, err = scanAdministratorSecurityEvents(rows, result.Events); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close administrator security events: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit administrator security event page: %w", err)
	}
	return result, nil
}

// scanAdministratorSecurityEvents appends the events rows hold to events.
// The rows are occurred_at, event_type, success, reason, user_agent, the
// actor's and subject's usernames and metadata_json.
func scanAdministratorSecurityEvents(rows *sql.Rows, events []AdministratorSecurityEventSummary) ([]AdministratorSecurityEventSummary, error) {
	for rows.Next() {
		var event AdministratorSecurityEventSummary
		var success int
		var actorUsername, subjectUsername sql.NullString
		var metadata string
		if err := rows.Scan(
			&event.OccurredAt, &event.EventType, &success, &event.Reason,
			&event.UserAgent, &actorUsername, &subjectUsername, &metadata,
		); err != nil {
			return nil, fmt.Errorf("scan administrator security event: %w", err)
		}
		event.Success = success == 1
		if actorUsername.Valid {
			event.ActorUsername = strings.TrimSpace(actorUsername.String)
		}
		if subjectUsername.Valid {
			event.SubjectUsername = strings.TrimSpace(subjectUsername.String)
		} else if username := deletedSecurityEventUsername(event.EventType, metadata); username != "" {
			event.SubjectUsername = username
			event.SubjectDeleted = true
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate administrator security events: %w", err)
	}
	return events, nil
}

// ListAdministratorUserSecurityEvents returns the limit newest sign-in and
// security events about userID, or that they did, to a recently verified
// administrator, as ListAdministratorSecurityEventPage shows them.
func (m *Manager) ListAdministratorUserSecurityEvents(ctx context.Context, actorUserID, actorSessionID, userID string, limit int) ([]AdministratorSecurityEventSummary, error) {
	actorUserID, actorSessionID, userID = strings.TrimSpace(actorUserID), strings.TrimSpace(actorSessionID), strings.TrimSpace(userID)
	if actorUserID == "" {
		return nil, ErrAdministratorRequired
	}
	if actorSessionID == "" {
		return nil, ErrRecentStepUpRequired
	}
	if limit < 1 || int64(limit) > administratorSecurityEventPageSize {
		limit = int(administratorSecurityEventPageSize)
	}
	tx, err := m.db.Read().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin administrator user security events: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.ActivityRead, m.clock.Now().UTC()); err != nil {
		return nil, err
	}
	if err := requirePersonInScope(ctx, tx, actorUserID, userID, ErrAdministratorUserNotFound); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT event.occurred_at, event.event_type, event.success, event.reason,
		       event.user_agent, actor.username, subject.username, event.metadata_json
		FROM auth_events event
		LEFT JOIN users actor ON actor.id = event.actor_user_id
		LEFT JOIN users subject ON subject.id = event.subject_user_id
		WHERE event.subject_user_id = ? OR event.actor_user_id = ?
		ORDER BY event.occurred_at DESC, event.id DESC
		LIMIT ?`, userID, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list administrator user security events: %w", err)
	}
	defer rows.Close()
	events, err := scanAdministratorSecurityEvents(rows, make([]AdministratorSecurityEventSummary, 0, limit))
	if err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close administrator user security events: %w", err)
	}
	return events, tx.Commit()
}

func administratorSecurityEventFilterQuery(filter AdministratorSecurityEventFilter) (string, []any) {
	switch filter {
	case AdministratorSecurityEventFilterFailures:
		return " WHERE event.success = 0", nil
	case AdministratorSecurityEventFilterRecovery:
		return " WHERE event.event_type IN (?, ?, ?, ?)", []any{
			AuthEventRecoveryUsed,
			AuthEventCredentialResetRequested,
			AuthEventCredentialResetCompleted,
			AuthEventLocalRecoveryStarted,
		}
	case AdministratorSecurityEventFilterPolicy:
		return " WHERE event.event_type IN (?, ?)", []any{AuthEventSecurityPolicyChanged, AuthEventPasswordChangeRequired}
	case AdministratorSecurityEventFilterIdentities:
		return " WHERE event.event_type IN (?, ?, ?, ?)", []any{
			AuthEventIdentityLinked,
			AuthEventIdentityUnlinked,
			AuthEventMailLoginOn,
			AuthEventMailLoginOff,
		}
	case AdministratorSecurityEventFilterSessions:
		return " WHERE event.event_type IN (?, ?, ?, ?, ?, ?)", []any{
			AuthEventPrimaryVerified,
			AuthEventLoginSucceeded,
			AuthEventLoginFailed,
			AuthEventSessionRevoked,
			AuthEventStepUpSucceeded,
			AuthEventStepUpFailed,
		}
	default:
		return "", nil
	}
}

func deletedSecurityEventUsername(eventType AuthEventType, metadata string) string {
	if eventType != AuthEventUserDeletionStarted && eventType != AuthEventUserDeleted {
		return ""
	}
	var value struct {
		TargetUsername string `json:"target_username"`
	}
	if err := json.Unmarshal([]byte(metadata), &value); err != nil {
		return ""
	}
	username := strings.TrimSpace(value.TargetUsername)
	if len([]rune(username)) > usernameMaximumLength {
		return ""
	}
	return username
}
