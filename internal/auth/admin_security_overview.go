package auth

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// FewRecoveryCodes is how many unused recovery codes an administrator can
// have left before the Security overview counts them as running low.
const FewRecoveryCodes = 3

// SecurityOverview is what the console's Security overview counts about
// sign-in: working sessions by how they were signed in, failed sign-ins,
// and the administrators' ways to sign in.
type SecurityOverview struct {
	// Sessions are the working sessions by assurance level: "passkey"
	// (phishing resistant), "two_factor", "password" (a single factor)
	// and "legacy" (from before Gofer recorded it).
	Sessions map[string]int
	// Failed and Throttled count failed sign-in events, of which those
	// refused for too many attempts, in the last day and the last week.
	FailedDay, ThrottledDay   int
	FailedWeek, ThrottledWeek int
	// Administrators are the active administrators; of them, those with no
	// passkey and those with FewRecoveryCodes or fewer unused codes left.
	Administrators          int
	AdministratorsNoPasskey int
	AdministratorsFewCodes  int
}

// SecurityOverview counts sign-in security for an administrator who may see
// security settings (security.read). It reads only the central database.
func (m *Manager) SecurityOverview(ctx context.Context, actorUserID string) (SecurityOverview, error) {
	overview := SecurityOverview{Sessions: map[string]int{}}
	now := m.clock.Now().UTC()
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return overview, fmt.Errorf("begin security overview: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := authz.Require(ctx, tx, strings.TrimSpace(actorUserID), authz.SecurityRead); err != nil {
		return overview, err
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT assurance_level, COUNT(*) FROM sessions
		WHERE revoked_at IS NULL AND idle_expires_at > ? AND absolute_expires_at > ?
		GROUP BY assurance_level`, now, now)
	if err != nil {
		return overview, fmt.Errorf("count working sessions: %w", err)
	}
	for rows.Next() {
		var level AssuranceLevel
		var count int
		if err := rows.Scan(&level, &count); err != nil {
			rows.Close()
			return overview, fmt.Errorf("read working sessions: %w", err)
		}
		overview.Sessions[securityOverviewSessionKind(level)] += count
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return overview, fmt.Errorf("read working sessions: %w", err)
	}

	for _, window := range []struct {
		since             time.Time
		failed, throttled *int
	}{
		{now.Add(-24 * time.Hour), &overview.FailedDay, &overview.ThrottledDay},
		{now.Add(-7 * 24 * time.Hour), &overview.FailedWeek, &overview.ThrottledWeek},
	} {
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*), COALESCE(SUM(reason = ?), 0) FROM auth_events
			WHERE success = 0 AND occurred_at >= ?`, string(AuthEventReasonThrottled), window.since,
		).Scan(window.failed, window.throttled); err != nil {
			return overview, fmt.Errorf("count failed sign-ins: %w", err)
		}
	}

	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(NOT EXISTS (
		           SELECT 1 FROM webauthn_credentials passkey WHERE passkey.user_id = u.id AND passkey.revoked_at IS NULL)), 0),
		       COALESCE(SUM((
		           SELECT COUNT(*) FROM recovery_codes code
		           WHERE code.user_id = u.id AND code.used_at IS NULL AND code.revoked_at IS NULL) <= ?), 0)
		FROM users u
		WHERE u.user_type = 'management' AND u.is_admin = 1 AND u.status = 'active'
		  AND `+notServiceAccountSQL("u.id"), FewRecoveryCodes,
	).Scan(&overview.Administrators, &overview.AdministratorsNoPasskey, &overview.AdministratorsFewCodes); err != nil {
		return overview, fmt.Errorf("count administrators' ways to sign in: %w", err)
	}
	return overview, nil
}

// securityOverviewSessionKind names an assurance level as the overview
// counts it.
func securityOverviewSessionKind(level AssuranceLevel) string {
	switch level {
	case AssuranceLevelPhishingResistant:
		return "passkey"
	case AssuranceLevelMultiFactor:
		return "two_factor"
	case AssuranceLevelSingleFactor:
		return "password"
	}
	return "legacy"
}
