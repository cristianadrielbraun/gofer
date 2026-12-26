package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	avatarresolver "github.com/cristianadrielbraun/gofer/internal/avatar"
	"github.com/cristianadrielbraun/gofer/internal/models"
)

type SenderAvatarRecord struct {
	EmailHash        string
	Email            string
	Source           string
	Status           string
	ContentType      string
	ImageData        []byte
	StoragePath      string
	ExpiresAt        time.Time
	ExpiresAtValid   bool
	NextRetryAt      time.Time
	NextRetryAtValid bool
	Error            string
}

type SenderAvatarCandidate struct {
	EmailHash string
	Email     string
}

type SenderAvatarStats struct {
	Total           int                         `json:"total"`
	Pending         int                         `json:"pending"`
	Found           int                         `json:"found"`
	Missing         int                         `json:"missing"`
	Error           int                         `json:"error"`
	Due             int                         `json:"due"`
	GravatarChecked int                         `json:"gravatar_checked"`
	GravatarFound   int                         `json:"gravatar_found"`
	GravatarMissing int                         `json:"gravatar_missing"`
	GravatarError   int                         `json:"gravatar_error"`
	BIMIChecked     int                         `json:"bimi_checked"`
	BIMIFound       int                         `json:"bimi_found"`
	BIMIMissing     int                         `json:"bimi_missing"`
	BIMIError       int                         `json:"bimi_error"`
	BIMISkipped     int                         `json:"bimi_skipped"`
	OtherFound      int                         `json:"other_found"`
	ProviderStats   []SenderAvatarProviderStats `json:"provider_stats"`
}

type SenderAvatarProviderStats struct {
	Provider string `json:"provider"`
	InUse    int    `json:"in_use"`
	Checked  int    `json:"checked"`
	Found    int    `json:"found"`
	Missing  int    `json:"missing"`
	Skipped  int    `json:"skipped"`
	Error    int    `json:"error"`
}

type SenderAvatarAttemptLog struct {
	Email     string
	Provider  string
	Status    string
	Message   string
	CreatedAt time.Time
}

type SenderAvatarAttemptLogFilter struct {
	UserID string
	// VisibleEmails replaces legacy ownership joins with an explicit snapshot.
	// Nil keeps existing/global behavior; a non-nil empty slice selects no rows.
	VisibleEmails []string
	ErrorsOnly    bool
	Query         string
	Provider      string
	Status        string
	Limit         int
	Offset        int
}

type SenderAvatarProviderState struct {
	Provider  string
	Status    string
	Message   string
	CheckedAt time.Time
	Checked   bool
}

type SenderAvatarRow struct {
	Email            string
	EmailHash        string
	Status           string
	Source           string
	ContentType      string
	ImageData        []byte
	StoragePath      string
	Error            string
	FetchedAt        time.Time
	FetchedAtValid   bool
	ExpiresAt        time.Time
	ExpiresAtValid   bool
	NextRetryAt      time.Time
	NextRetryAtValid bool
	UpdatedAt        time.Time
	Providers        []SenderAvatarProviderState
}

type SenderAvatarRowFilter struct {
	UserID        string
	VisibleEmails []string
	Query         string
	Status        string
	Source        string
	Provider      string
	ErrorsOnly    bool
	Limit         int
	Offset        int
}

func (db *DB) EnsureSenderAvatarCandidates(ctx context.Context) (int, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT DISTINCT lower(trim(from_email))
		 FROM messages
		 WHERE trim(from_email) != '' AND instr(from_email, '@') > 1
		 ORDER BY 1`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	count := 0
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return count, err
		}
		if err := db.UpsertSenderAvatarCandidate(ctx, email); err != nil {
			return count, err
		}
		count++
	}
	return count, rows.Err()
}

func (db *DB) UpsertSenderAvatarCandidate(ctx context.Context, email string) error {
	email = strings.ToLower(strings.TrimSpace(email))
	hash := avatarresolver.GravatarHash(email)
	if hash == "" {
		return nil
	}
	_, err := db.Write().ExecContext(ctx,
		`INSERT INTO sender_avatars (email_hash, email, status)
		 VALUES (?, ?, 'pending')
		 ON CONFLICT(email_hash) DO UPDATE SET
		 	email = CASE WHEN sender_avatars.email = '' THEN excluded.email ELSE sender_avatars.email END,
		 	updated_at = CURRENT_TIMESTAMP`, hash, email)
	return err
}

func (db *DB) GetSenderAvatarByHash(ctx context.Context, hash string) (*SenderAvatarRecord, error) {
	if db.senderAvatarCache != nil {
		return db.senderAvatarCache.GetSenderAvatarByHash(ctx, hash)
	}
	var rec SenderAvatarRecord
	var expiresAt, nextRetryAt sql.NullTime
	err := db.Read().QueryRowContext(ctx,
		`SELECT email_hash, email, source, status, content_type, image_data, storage_path, expires_at, next_retry_at, error
		 FROM sender_avatars
		 WHERE email_hash = ?`, strings.ToLower(strings.TrimSpace(hash))).Scan(
		&rec.EmailHash,
		&rec.Email,
		&rec.Source,
		&rec.Status,
		&rec.ContentType,
		&rec.ImageData,
		&rec.StoragePath,
		&expiresAt,
		&nextRetryAt,
		&rec.Error,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if expiresAt.Valid {
		rec.ExpiresAt = expiresAt.Time
		rec.ExpiresAtValid = true
	}
	if nextRetryAt.Valid {
		rec.NextRetryAt = nextRetryAt.Time
		rec.NextRetryAtValid = true
	}
	return &rec, nil
}

func (db *DB) GetSenderAvatarByHashForUser(ctx context.Context, hash, userID string) (*SenderAvatarRecord, error) {
	rec, err := db.GetSenderAvatarByHash(ctx, hash)
	if err != nil || rec == nil {
		return rec, err
	}
	visible, err := db.IsSenderAvatarEmailVisibleToUser(ctx, rec.Email, userID)
	if err != nil || !visible {
		return nil, err
	}
	return rec, nil
}

func (db *DB) IsSenderAvatarEmailVisibleToUser(ctx context.Context, email, userID string) (bool, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	userID = strings.TrimSpace(userID)
	if email == "" || userID == "" {
		return false, nil
	}
	var visible int
	err := db.Read().QueryRowContext(ctx, `
		SELECT CASE WHEN
			EXISTS (
				SELECT 1
				FROM messages m
				JOIN accounts a ON a.id = m.account_id
				WHERE a.user_id = ?
				  AND COALESCE(a.is_deleting, 0) = 0
				  AND lower(trim(m.from_email)) = ?
			) OR EXISTS (
				SELECT 1
				FROM contact_fields cf
				JOIN contact_profiles cp ON cp.id = cf.profile_id AND cp.user_id = cf.user_id
				WHERE cf.user_id = ? AND cp.is_deleted = 0
				  AND cf.kind = 'email' AND cf.normalized_value = ?
			) OR EXISTS (
				SELECT 1 FROM contact_profiles cp
				WHERE cp.user_id = ? AND cp.is_deleted = 0 AND lower(trim(cp.primary_email)) = ?
			)
		THEN 1 ELSE 0 END`, userID, email, userID, email, userID, email).Scan(&visible)
	return visible != 0, err
}

func senderAvatarVisibleToUserClause(emailExpression string) string {
	return `(EXISTS (
		SELECT 1 FROM messages visible_message
		JOIN accounts visible_account ON visible_account.id = visible_message.account_id
		WHERE visible_account.user_id = ?
		  AND COALESCE(visible_account.is_deleting, 0) = 0
		  AND lower(trim(visible_message.from_email)) = lower(trim(` + emailExpression + `))
	) OR EXISTS (
		SELECT 1 FROM contact_identities visible_identity
		JOIN contact_profiles visible_profile
		  ON visible_profile.id = visible_identity.profile_id
		 AND visible_profile.user_id = visible_identity.user_id
		WHERE visible_identity.user_id = ?
		  AND visible_identity.kind = 'email'
		  AND visible_profile.is_deleted = 0
		  AND visible_identity.normalized_value = lower(trim(` + emailExpression + `))
	) OR EXISTS (
		SELECT 1 FROM contact_profiles visible_primary
		WHERE visible_primary.user_id = ?
		  AND visible_primary.is_deleted = 0
		  AND lower(trim(visible_primary.primary_email)) = lower(trim(` + emailExpression + `))
	))`
}

func senderAvatarVisibility(emailExpression, userID string, emails []string) (string, []any) {
	if emails != nil {
		encoded, _ := json.Marshal(emails)
		return "lower(trim(" + emailExpression + ")) IN (SELECT value FROM json_each(?))", []any{string(encoded)}
	}
	if userID = strings.TrimSpace(userID); userID != "" {
		return senderAvatarVisibleToUserClause(emailExpression), []any{userID, userID, userID}
	}
	return "", nil
}

// listAdminAvatarEmails preserves the legacy admin visibility rule without
// joining the central cache to mailbox tables. The result is copied before the
// caller releases its user-store lease.
func (db *DB) listAdminAvatarEmails(ctx context.Context, owner string) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
 SELECT lower(trim(m.from_email)) AS email FROM messages m
 JOIN accounts a ON a.id=m.account_id WHERE a.user_id=? AND COALESCE(a.is_deleting,0)=0
 UNION SELECT ci.normalized_value FROM contact_identities ci
 JOIN contact_profiles cp ON cp.id=ci.profile_id AND cp.user_id=ci.user_id
 WHERE ci.user_id=? AND ci.kind='email' AND cp.is_deleted=0
 UNION SELECT lower(trim(primary_email)) FROM contact_profiles
 WHERE user_id=? AND is_deleted=0
 ORDER BY email`, owner, owner, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	emails := []string{}
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, err
		}
		if email != "" {
			emails = append(emails, email)
		}
	}
	return emails, rows.Err()
}

// IsProviderAvatarURLVisibleToUser reports whether rawURL is the photo of one
// of the user's contacts, those in Trash included, or the user's own picture.
func (db *DB) IsProviderAvatarURLVisibleToUser(ctx context.Context, rawURL, userID string) (bool, error) {
	rawURL = strings.TrimSpace(rawURL)
	userID = strings.TrimSpace(userID)
	if rawURL == "" || userID == "" {
		return false, nil
	}
	if db.senderAvatarCache != nil {
		var visible bool
		if err := db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contact_profiles WHERE user_id=? AND (is_deleted=0 OR trashed_at IS NOT NULL) AND avatar_url=?)`, userID, rawURL).Scan(&visible); err != nil || visible {
			return visible, err
		}
		err := db.senderAvatarCache.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id=? AND avatar_url=? AND status='active' AND deletion_pending=0)`, userID, rawURL).Scan(&visible)
		return visible, err
	}
	var visible int
	err := db.Read().QueryRowContext(ctx, `
		SELECT CASE WHEN
			EXISTS (
				SELECT 1 FROM contact_profiles
				WHERE user_id = ? AND (is_deleted = 0 OR trashed_at IS NOT NULL) AND avatar_url = ?
			) OR EXISTS (
				SELECT 1 FROM users WHERE id = ? AND avatar_url = ?
			)
		THEN 1 ELSE 0 END`, userID, rawURL, userID, rawURL).Scan(&visible)
	return visible != 0, err
}

func (db *DB) GetSenderAvatarUserIDs(ctx context.Context, email string) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx, `
		SELECT DISTINCT a.user_id
		FROM messages m
		JOIN accounts a ON a.id = m.account_id
		WHERE lower(trim(m.from_email)) = lower(trim(?))
		  AND COALESCE(a.is_deleting, 0) = 0
		ORDER BY a.user_id`, email)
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

func (db *DB) GetReusableDomainIconAvatar(ctx context.Context, hash, email string) (*SenderAvatarRecord, error) {
	domain := avatarresolver.EmailDomain(email)
	if domain == "" || avatarresolver.IsPublicMailboxDomain(domain) {
		return nil, nil
	}
	domainSuffix := "@" + domain

	var rec SenderAvatarRecord
	var expiresAt, nextRetryAt sql.NullTime
	err := db.Read().QueryRowContext(ctx,
		`SELECT email_hash, email, source, status, content_type, image_data, storage_path, expires_at, next_retry_at, error
		 FROM sender_avatars
		 WHERE status = 'found'
		  AND source = 'domain_icon'
		  AND email_hash != ?
		  AND substr(lower(trim(email)), -length(?)) = ?
		  AND expires_at IS NOT NULL
		  AND expires_at > CURRENT_TIMESTAMP
		  AND (storage_path != '' OR image_data IS NOT NULL)
		 ORDER BY fetched_at DESC, updated_at DESC
		 LIMIT 1`, strings.ToLower(strings.TrimSpace(hash)), domainSuffix, domainSuffix).Scan(
		&rec.EmailHash,
		&rec.Email,
		&rec.Source,
		&rec.Status,
		&rec.ContentType,
		&rec.ImageData,
		&rec.StoragePath,
		&expiresAt,
		&nextRetryAt,
		&rec.Error,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !expiresAt.Valid {
		return nil, nil
	}
	rec.ExpiresAt = expiresAt.Time
	rec.ExpiresAtValid = true
	if nextRetryAt.Valid {
		rec.NextRetryAt = nextRetryAt.Time
		rec.NextRetryAtValid = true
	}
	return &rec, nil
}

func (db *DB) hydrateContactAvatar(ctx context.Context, contact *models.Contact) {
	if contact == nil || contact.AvatarHash == "" {
		return
	}
	db.hydrateContactAvatarsFor(ctx, []*models.Contact{contact})
}

func (r SenderAvatarRecord) FetchedAtVersion() int64 {
	if r.ExpiresAtValid {
		return r.ExpiresAt.Unix()
	}
	return 0
}

func senderAvatarURL(hash string, version int64) string {
	if version > 0 {
		return "/api/avatars/" + strings.ToLower(strings.TrimSpace(hash)) + "?v=" + strconv.FormatInt(version, 10)
	}
	return "/api/avatars/" + strings.ToLower(strings.TrimSpace(hash))
}

func (db *DB) GetDueSenderAvatarCandidates(ctx context.Context, limit int) ([]SenderAvatarCandidate, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := db.Read().QueryContext(ctx,
		`SELECT email_hash, email
		 FROM sender_avatars
		 WHERE status = 'pending'
		 	OR (status = 'error' AND (next_retry_at IS NULL OR next_retry_at <= CURRENT_TIMESTAMP))
		 	OR (status IN ('found', 'missing') AND (expires_at IS NULL OR expires_at <= CURRENT_TIMESTAMP))
		 ORDER BY updated_at ASC
		 LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var candidates []SenderAvatarCandidate
	for rows.Next() {
		var c SenderAvatarCandidate
		if err := rows.Scan(&c.EmailHash, &c.Email); err != nil {
			return nil, err
		}
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

func (db *DB) GetAllSenderAvatarCandidates(ctx context.Context, limit, offset int) ([]SenderAvatarCandidate, error) {
	if limit <= 0 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := db.Read().QueryContext(ctx,
		`SELECT email_hash, email
		 FROM sender_avatars
		 WHERE trim(email) != ''
		 ORDER BY email_hash ASC
		 LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var candidates []SenderAvatarCandidate
	for rows.Next() {
		var c SenderAvatarCandidate
		if err := rows.Scan(&c.EmailHash, &c.Email); err != nil {
			return nil, err
		}
		candidates = append(candidates, c)
	}
	return candidates, rows.Err()
}

func normalizeProviderStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "found", "missing", "error", "skipped":
		return strings.ToLower(strings.TrimSpace(status))
	default:
		return "unchecked"
	}
}

func (db *DB) RecordSenderAvatarAttempt(ctx context.Context, hash, email, provider, status, message string) error {
	provider = strings.ToLower(strings.TrimSpace(provider))
	status = normalizeProviderStatus(status)
	if provider == "" || status == "unchecked" {
		return nil
	}
	tx, err := db.Write().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO avatar_attempt_logs (email_hash, email, provider, status, message)
		 VALUES (?, ?, ?, ?, ?)`, strings.ToLower(strings.TrimSpace(hash)), strings.ToLower(strings.TrimSpace(email)), provider, status, message); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO avatar_provider_states (email_hash, email, provider, status, message, checked_at)
		 VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
		 ON CONFLICT(email_hash, provider) DO UPDATE SET
		 	email = CASE WHEN excluded.email != '' THEN excluded.email ELSE avatar_provider_states.email END,
		 	status = excluded.status,
		 	message = excluded.message,
		 	checked_at = CURRENT_TIMESTAMP,
		 	updated_at = CURRENT_TIMESTAMP`, strings.ToLower(strings.TrimSpace(hash)), strings.ToLower(strings.TrimSpace(email)), provider, status, message); err != nil {
		return err
	}
	return tx.Commit()
}

// SenderAvatarLastRetryWait returns how long the sender's last lookup, which
// found no picture, waited before the next one, or 0 when the last lookup
// found a picture or there was none.
func (db *DB) SenderAvatarLastRetryWait(ctx context.Context, hash string) (time.Duration, error) {
	var status string
	var fetchedAt, expiresAt, nextRetryAt sql.NullTime
	err := db.Read().QueryRowContext(ctx,
		`SELECT status, fetched_at, expires_at, next_retry_at FROM sender_avatars WHERE email_hash = ?`,
		strings.ToLower(strings.TrimSpace(hash))).Scan(&status, &fetchedAt, &expiresAt, &nextRetryAt)
	if err == sql.ErrNoRows || !fetchedAt.Valid {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	switch {
	case status == "missing" && expiresAt.Valid:
		return max(0, expiresAt.Time.Sub(fetchedAt.Time)), nil
	case status == "error" && nextRetryAt.Valid:
		return max(0, nextRetryAt.Time.Sub(fetchedAt.Time)), nil
	}
	return 0, nil
}

// CountFailedSenderAvatarLookupsSince counts the lookups for a sender since a
// time that found no picture. A lookup logs one row for each source it tried,
// all at the same moment, so rows are grouped by that moment; a lookup that
// found a picture doesn't count, since only senders without one are retried
// often.
func (db *DB) CountFailedSenderAvatarLookupsSince(ctx context.Context, hash string, since time.Time) (int, error) {
	var count int
	err := db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM (
		   SELECT created_at
		   FROM avatar_attempt_logs
		   WHERE email_hash = ?
		    AND status IN ('found', 'missing', 'error')
		    AND created_at >= ?
		   GROUP BY created_at
		   HAVING SUM(status = 'found') = 0
		 )`, strings.ToLower(strings.TrimSpace(hash)), formatDBTime(since)).Scan(&count)
	return count, err
}

// SaveSenderAvatarFound saves a sender's picture, to be looked up again after
// expiresAt. The times of all three SaveSenderAvatar functions are saved in
// UTC, because the queries compare them as text with SQLite's
// CURRENT_TIMESTAMP, which is UTC: a time saved with the server's own offset
// came due hours early or late on a server that isn't on UTC.
func (db *DB) SaveSenderAvatarFound(ctx context.Context, hash, email, source, contentType, storagePath string, data []byte, expiresAt time.Time, gravatarStatus, bimiStatus string) error {
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "" {
		source = "unknown"
	}
	gravatarStatus = normalizeProviderStatus(gravatarStatus)
	bimiStatus = normalizeProviderStatus(bimiStatus)
	_, err := db.Write().ExecContext(ctx,
		`INSERT INTO sender_avatars (email_hash, email, source, gravatar_status, gravatar_checked_at, bimi_status, bimi_checked_at, status, content_type, image_data, storage_path, fetched_at, expires_at, next_retry_at, error)
		 VALUES (?, ?, ?, ?, CASE WHEN ? IN ('found', 'missing', 'error') THEN CURRENT_TIMESTAMP ELSE NULL END, ?, CASE WHEN ? IN ('found', 'missing', 'error') THEN CURRENT_TIMESTAMP ELSE NULL END, 'found', ?, ?, ?, CURRENT_TIMESTAMP, ?, NULL, '')
		 ON CONFLICT(email_hash) DO UPDATE SET
		 	email = CASE WHEN excluded.email != '' THEN excluded.email ELSE sender_avatars.email END,
		 	source = excluded.source,
		 	gravatar_status = excluded.gravatar_status,
		 	gravatar_checked_at = excluded.gravatar_checked_at,
		 	bimi_status = excluded.bimi_status,
		 	bimi_checked_at = excluded.bimi_checked_at,
		 	status = 'found',
		 	content_type = excluded.content_type,
		 	image_data = excluded.image_data,
		 	storage_path = excluded.storage_path,
		 	fetched_at = CURRENT_TIMESTAMP,
		 	expires_at = excluded.expires_at,
		 	next_retry_at = NULL,
		 	error = '',
		 	updated_at = CURRENT_TIMESTAMP`, strings.ToLower(strings.TrimSpace(hash)), strings.ToLower(strings.TrimSpace(email)), source, gravatarStatus, gravatarStatus, bimiStatus, bimiStatus, contentType, data, storagePath, formatDBTime(expiresAt))
	return err
}

func SenderAvatarURL(hash string, expiresAt time.Time) string {
	version := int64(0)
	if !expiresAt.IsZero() {
		version = expiresAt.Unix()
	}
	return senderAvatarURL(hash, version)
}

// SaveSenderAvatarMissing saves that no picture was found for a sender, to be
// looked up again after expiresAt.
func (db *DB) SaveSenderAvatarMissing(ctx context.Context, hash, email, source string, expiresAt time.Time, gravatarStatus, bimiStatus string) error {
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "" {
		source = "none"
	}
	gravatarStatus = normalizeProviderStatus(gravatarStatus)
	bimiStatus = normalizeProviderStatus(bimiStatus)
	_, err := db.Write().ExecContext(ctx,
		`INSERT INTO sender_avatars (email_hash, email, source, gravatar_status, gravatar_checked_at, bimi_status, bimi_checked_at, status, content_type, image_data, storage_path, fetched_at, expires_at, next_retry_at, error)
		 VALUES (?, ?, ?, ?, CASE WHEN ? IN ('found', 'missing', 'error') THEN CURRENT_TIMESTAMP ELSE NULL END, ?, CASE WHEN ? IN ('found', 'missing', 'error') THEN CURRENT_TIMESTAMP ELSE NULL END, 'missing', '', NULL, '', CURRENT_TIMESTAMP, ?, NULL, '')
		 ON CONFLICT(email_hash) DO UPDATE SET
		 	email = CASE WHEN excluded.email != '' THEN excluded.email ELSE sender_avatars.email END,
		 	source = excluded.source,
		 	gravatar_status = excluded.gravatar_status,
		 	gravatar_checked_at = excluded.gravatar_checked_at,
		 	bimi_status = excluded.bimi_status,
		 	bimi_checked_at = excluded.bimi_checked_at,
		 	status = 'missing',
		 	content_type = '',
		 	image_data = NULL,
		 	storage_path = '',
		 	fetched_at = CURRENT_TIMESTAMP,
		 	expires_at = excluded.expires_at,
		 	next_retry_at = NULL,
		 	error = '',
		 	updated_at = CURRENT_TIMESTAMP`, strings.ToLower(strings.TrimSpace(hash)), strings.ToLower(strings.TrimSpace(email)), source, gravatarStatus, gravatarStatus, bimiStatus, bimiStatus, formatDBTime(expiresAt))
	return err
}

// SaveSenderAvatarError saves a failed lookup for a sender, to be tried again
// after nextRetryAt.
func (db *DB) SaveSenderAvatarError(ctx context.Context, hash, email, source, message string, nextRetryAt time.Time, gravatarStatus, bimiStatus string) error {
	source = strings.ToLower(strings.TrimSpace(source))
	if source == "" {
		source = "unknown"
	}
	gravatarStatus = normalizeProviderStatus(gravatarStatus)
	bimiStatus = normalizeProviderStatus(bimiStatus)
	_, err := db.Write().ExecContext(ctx,
		`INSERT INTO sender_avatars (email_hash, email, source, gravatar_status, gravatar_checked_at, bimi_status, bimi_checked_at, status, content_type, image_data, storage_path, fetched_at, expires_at, next_retry_at, error)
		 VALUES (?, ?, ?, ?, CASE WHEN ? IN ('found', 'missing', 'error') THEN CURRENT_TIMESTAMP ELSE NULL END, ?, CASE WHEN ? IN ('found', 'missing', 'error') THEN CURRENT_TIMESTAMP ELSE NULL END, 'error', '', NULL, '', CURRENT_TIMESTAMP, NULL, ?, ?)
		 ON CONFLICT(email_hash) DO UPDATE SET
		 	email = CASE WHEN excluded.email != '' THEN excluded.email ELSE sender_avatars.email END,
		 	source = excluded.source,
		 	gravatar_status = excluded.gravatar_status,
		 	gravatar_checked_at = excluded.gravatar_checked_at,
		 	bimi_status = excluded.bimi_status,
		 	bimi_checked_at = excluded.bimi_checked_at,
		 	status = 'error',
		 	content_type = '',
		 	image_data = NULL,
		 	storage_path = '',
		 	fetched_at = CURRENT_TIMESTAMP,
		 	expires_at = NULL,
		 	next_retry_at = excluded.next_retry_at,
		 	error = excluded.error,
		 	updated_at = CURRENT_TIMESTAMP`, strings.ToLower(strings.TrimSpace(hash)), strings.ToLower(strings.TrimSpace(email)), source, gravatarStatus, gravatarStatus, bimiStatus, bimiStatus, formatDBTime(nextRetryAt), message)
	return err
}

func (db *DB) GetRecentSenderAvatarAttemptLogs(ctx context.Context, limit int) ([]SenderAvatarAttemptLog, error) {
	logs, _, err := db.GetSenderAvatarAttemptLogs(ctx, SenderAvatarAttemptLogFilter{Limit: limit})
	return logs, err
}

func (db *DB) GetRecentSenderAvatarErrorLogs(ctx context.Context, limit int) ([]SenderAvatarAttemptLog, error) {
	logs, _, err := db.GetSenderAvatarAttemptLogs(ctx, SenderAvatarAttemptLogFilter{ErrorsOnly: true, Limit: limit})
	return logs, err
}

func (db *DB) GetSenderAvatarAttemptLogs(ctx context.Context, filter SenderAvatarAttemptLogFilter) ([]SenderAvatarAttemptLog, int, error) {
	if filter.Limit <= 0 {
		filter.Limit = 50
	}
	if filter.Limit > 200 {
		filter.Limit = 200
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}

	clauses := []string{}
	args := []any{}
	if clause, scopeArgs := senderAvatarVisibility("log.email", filter.UserID, filter.VisibleEmails); clause != "" {
		clauses = append(clauses, clause)
		args = append(args, scopeArgs...)
	}
	if filter.ErrorsOnly {
		clauses = append(clauses, "log.status = 'error'")
	}
	if filter.Query = strings.ToLower(strings.TrimSpace(filter.Query)); filter.Query != "" {
		clauses = append(clauses, "lower(log.email) LIKE ?")
		args = append(args, "%"+filter.Query+"%")
	}
	if filter.Provider = strings.ToLower(strings.TrimSpace(filter.Provider)); filter.Provider != "" && filter.Provider != "all" {
		clauses = append(clauses, "log.provider = ?")
		args = append(args, filter.Provider)
	}
	if filter.Status = strings.ToLower(strings.TrimSpace(filter.Status)); filter.Status != "" && filter.Status != "all" {
		clauses = append(clauses, "log.status = ?")
		args = append(args, filter.Status)
	}

	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}

	var total int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM avatar_attempt_logs log`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	query := `SELECT log.email, log.provider, log.status, log.message, log.created_at
		 FROM avatar_attempt_logs log` + where + `
		 ORDER BY log.created_at DESC, log.id DESC
		 LIMIT ? OFFSET ?`
	queryArgs := append(append([]any{}, args...), filter.Limit, filter.Offset)
	rows, err := db.Read().QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var logs []SenderAvatarAttemptLog
	for rows.Next() {
		var entry SenderAvatarAttemptLog
		if err := rows.Scan(&entry.Email, &entry.Provider, &entry.Status, &entry.Message, &entry.CreatedAt); err != nil {
			return nil, 0, err
		}
		logs = append(logs, entry)
	}
	return logs, total, rows.Err()
}

func (db *DB) GetSenderAvatarRows(ctx context.Context, filter SenderAvatarRowFilter) ([]SenderAvatarRow, int, error) {
	if filter.Limit <= 0 {
		filter.Limit = 80
	}
	if filter.Limit > 200 {
		filter.Limit = 200
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}

	clauses := []string{}
	args := []any{}
	if clause, scopeArgs := senderAvatarVisibility("sa.email", filter.UserID, filter.VisibleEmails); clause != "" {
		clauses = append(clauses, clause)
		args = append(args, scopeArgs...)
	}
	if filter.Query = strings.ToLower(strings.TrimSpace(filter.Query)); filter.Query != "" {
		clauses = append(clauses, "lower(sa.email) LIKE ?")
		args = append(args, "%"+filter.Query+"%")
	}
	if filter.Status = strings.ToLower(strings.TrimSpace(filter.Status)); filter.Status != "" && filter.Status != "all" {
		clauses = append(clauses, "sa.status = ?")
		args = append(args, filter.Status)
	}
	if filter.Source = strings.ToLower(strings.TrimSpace(filter.Source)); filter.Source != "" && filter.Source != "all" {
		clauses = append(clauses, "sa.source = ?")
		args = append(args, filter.Source)
	}
	if filter.Provider = strings.ToLower(strings.TrimSpace(filter.Provider)); filter.Provider != "" && filter.Provider != "all" {
		clauses = append(clauses, "EXISTS (SELECT 1 FROM avatar_provider_states aps WHERE aps.email_hash = sa.email_hash AND aps.provider = ?)")
		args = append(args, filter.Provider)
	}
	if filter.ErrorsOnly {
		clauses = append(clauses, "(sa.status = 'error' OR EXISTS (SELECT 1 FROM avatar_provider_states aps2 WHERE aps2.email_hash = sa.email_hash AND aps2.status = 'error'))")
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE " + strings.Join(clauses, " AND ")
	}

	var total int
	if err := db.Read().QueryRowContext(ctx, `SELECT COUNT(*) FROM sender_avatars sa`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	query := `SELECT sa.email_hash, sa.email, sa.status, sa.source, sa.content_type, sa.image_data, sa.storage_path, sa.error, sa.fetched_at, sa.expires_at, sa.next_retry_at, sa.updated_at
		 FROM sender_avatars sa` + where + `
		 ORDER BY sa.updated_at DESC, sa.email ASC
		 LIMIT ? OFFSET ?`
	queryArgs := append(append([]any{}, args...), filter.Limit, filter.Offset)
	rows, err := db.Read().QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	results := []SenderAvatarRow{}
	for rows.Next() {
		var row SenderAvatarRow
		var fetchedAt, expiresAt, nextRetryAt sql.NullTime
		if err := rows.Scan(&row.EmailHash, &row.Email, &row.Status, &row.Source, &row.ContentType, &row.ImageData, &row.StoragePath, &row.Error, &fetchedAt, &expiresAt, &nextRetryAt, &row.UpdatedAt); err != nil {
			return nil, 0, err
		}
		if fetchedAt.Valid {
			row.FetchedAt = fetchedAt.Time
			row.FetchedAtValid = true
		}
		if expiresAt.Valid {
			row.ExpiresAt = expiresAt.Time
			row.ExpiresAtValid = true
		}
		if nextRetryAt.Valid {
			row.NextRetryAt = nextRetryAt.Time
			row.NextRetryAtValid = true
		}
		providers, err := db.GetSenderAvatarProviderStates(ctx, row.EmailHash)
		if err != nil {
			return nil, 0, err
		}
		row.Providers = providers
		results = append(results, row)
	}
	return results, total, rows.Err()
}

func (db *DB) GetSenderAvatarProviderStates(ctx context.Context, hash string) ([]SenderAvatarProviderState, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT provider, status, message, checked_at
		 FROM avatar_provider_states
		 WHERE email_hash = ?
		 ORDER BY provider ASC`, strings.ToLower(strings.TrimSpace(hash)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	states := []SenderAvatarProviderState{}
	for rows.Next() {
		var state SenderAvatarProviderState
		var checkedAt sql.NullTime
		if err := rows.Scan(&state.Provider, &state.Status, &state.Message, &checkedAt); err != nil {
			return nil, err
		}
		if checkedAt.Valid {
			state.CheckedAt = checkedAt.Time
			state.Checked = true
		}
		states = append(states, state)
	}
	return states, rows.Err()
}

func (db *DB) GetAvatarProviderNames(ctx context.Context) ([]string, error) {
	rows, err := db.Read().QueryContext(ctx,
		`SELECT provider
		 FROM avatar_provider_states
		 GROUP BY provider
		 ORDER BY provider ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	providers := []string{}
	for rows.Next() {
		var provider string
		if err := rows.Scan(&provider); err != nil {
			return nil, err
		}
		providers = append(providers, provider)
	}
	return providers, rows.Err()
}

func (db *DB) GetProviderContactAvatarsByEmail(ctx context.Context, userID string, emails []string) (map[string]string, error) {
	if userID == "" {
		return map[string]string{}, nil
	}
	return db.getProviderContactAvatarsByEmail(ctx, userID, false, emails)
}

func (db *DB) GetInstanceProviderContactAvatarsByEmail(ctx context.Context, emails []string) (map[string]string, error) {
	return db.getProviderContactAvatarsByEmail(ctx, "", true, emails)
}

func (db *DB) getProviderContactAvatarsByEmail(ctx context.Context, userID string, instanceWide bool, emails []string) (map[string]string, error) {
	out := map[string]string{}
	normalized := make([]string, 0, len(emails))
	seen := map[string]bool{}
	for _, email := range emails {
		email = normalizeContactEmail(email)
		if email == "" || seen[email] {
			continue
		}
		seen[email] = true
		normalized = append(normalized, email)
	}
	if len(normalized) == 0 {
		return out, nil
	}
	directOwnerJoin := ""
	directOwnerFilter := "ci.user_id = ?"
	args := []any{userID}
	if instanceWide {
		directOwnerJoin = "JOIN users contact_owner ON contact_owner.id = ci.user_id"
		directOwnerFilter = "contact_owner.user_type = 'webmail'"
		args = nil
	}
	args = append(args, stringsToAny(normalized)...)
	rows, err := db.Read().QueryContext(ctx, `
		SELECT ci.normalized_value, cp.avatar_url
		FROM contact_identities ci
		JOIN contact_profiles cp ON cp.id = ci.profile_id AND cp.user_id = ci.user_id
		`+directOwnerJoin+`
		WHERE `+directOwnerFilter+`
		  AND ci.kind = 'email'
		  AND ci.normalized_value IN (`+sqlPlaceholders(len(normalized))+`)
		  AND cp.is_deleted = 0
		  AND cp.avatar_url != ''
		ORDER BY cp.updated_at DESC`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var email, avatarURL string
		if err := rows.Scan(&email, &avatarURL); err != nil {
			return out, err
		}
		email = normalizeContactEmail(email)
		avatarURL = strings.TrimSpace(avatarURL)
		if email != "" && avatarURL != "" && strings.TrimSpace(out[email]) == "" {
			out[email] = avatarURL
		}
	}
	if err := rows.Err(); err != nil {
		return out, err
	}

	missing := make([]string, 0, len(normalized))
	for _, email := range normalized {
		if strings.TrimSpace(out[email]) == "" {
			missing = append(missing, email)
		}
	}
	if len(missing) == 0 {
		return out, nil
	}

	fallbackOwnerJoins := ""
	fallbackOwnerFilter := "current_identity.user_id = ?"
	args = []any{userID}
	if instanceWide {
		fallbackOwnerJoins = `JOIN users current_owner ON current_owner.id = current_identity.user_id
		JOIN users source_owner ON source_owner.id = source_profile.user_id`
		fallbackOwnerFilter = "current_owner.user_type = 'webmail' AND source_owner.user_type = 'webmail'"
		args = nil
	}
	args = append(args, stringsToAny(missing)...)
	fallbackRows, err := db.Read().QueryContext(ctx, `
		SELECT current_identity.normalized_value, source_profile.avatar_url
		FROM contact_identities current_identity
		JOIN contact_profiles current_profile ON current_profile.id = current_identity.profile_id
		  AND current_profile.user_id = current_identity.user_id
		JOIN contact_cards current_card ON current_card.user_id = current_identity.user_id
		  AND current_card.profile_id = current_identity.profile_id
		  AND current_card.provider != ''
		  AND current_card.remote_id != ''
		JOIN accounts current_account ON current_account.user_id = current_card.user_id
		  AND current_account.id = current_card.account_id
		  AND current_account.provider = current_card.provider
		  AND current_account.provider_account_id != ''
		JOIN contact_cards source_card ON source_card.provider = current_card.provider
		  AND source_card.remote_id = current_card.remote_id
		JOIN accounts source_account ON source_account.user_id = source_card.user_id
		  AND source_account.id = source_card.account_id
		  AND source_account.provider = current_account.provider
		  AND source_account.provider_account_id = current_account.provider_account_id
		JOIN contact_profiles source_profile ON source_profile.id = source_card.profile_id
		  AND source_profile.user_id = source_card.user_id
		`+fallbackOwnerJoins+`
		WHERE `+fallbackOwnerFilter+`
		  AND current_identity.kind = 'email'
		  AND current_identity.normalized_value IN (`+sqlPlaceholders(len(missing))+`)
		  AND current_profile.is_deleted = 0
		  AND source_profile.is_deleted = 0
		  AND source_profile.avatar_url != ''
		ORDER BY source_profile.updated_at DESC`, args...)
	if err != nil {
		return out, err
	}
	defer fallbackRows.Close()
	for fallbackRows.Next() {
		var email, avatarURL string
		if err := fallbackRows.Scan(&email, &avatarURL); err != nil {
			return out, err
		}
		email = normalizeContactEmail(email)
		avatarURL = strings.TrimSpace(avatarURL)
		if email != "" && avatarURL != "" && strings.TrimSpace(out[email]) == "" {
			out[email] = avatarURL
		}
	}
	return out, fallbackRows.Err()
}

func (db *DB) GetSenderAvatarStats(ctx context.Context) (SenderAvatarStats, error) {
	return db.getSenderAvatarStats(ctx, "")
}

func (db *DB) GetSenderAvatarStatsForUser(ctx context.Context, userID string) (SenderAvatarStats, error) {
	return db.getSenderAvatarStats(ctx, strings.TrimSpace(userID))
}

func (db *DB) getSenderAvatarStats(ctx context.Context, userID string) (SenderAvatarStats, error) {
	return db.getSenderAvatarStatsWithVisibility(ctx, userID, nil)
}

func (db *DB) GetSenderAvatarStatsForEmails(ctx context.Context, emails []string) (SenderAvatarStats, error) {
	if emails == nil {
		emails = []string{}
	}
	return db.getSenderAvatarStatsWithVisibility(ctx, "", emails)
}

func (db *DB) getSenderAvatarStatsWithVisibility(ctx context.Context, userID string, emails []string) (SenderAvatarStats, error) {
	var stats SenderAvatarStats
	avatarWhere := ""
	avatarAnd := " WHERE "
	avatarArgs := []any{}
	providerJoin := ""
	providerWhere := ""
	providerArgs := []any{}
	if clause, args := senderAvatarVisibility("sa.email", userID, emails); clause != "" {
		avatarWhere = " WHERE " + clause
		avatarAnd = avatarWhere + " AND "
		avatarArgs = args
		providerJoin = " JOIN sender_avatars sa ON sa.email_hash = aps.email_hash"
		providerWhere = " WHERE " + clause
		providerArgs = args
	}
	providerStats := map[string]*SenderAvatarProviderStats{}
	providerStat := func(provider string) *SenderAvatarProviderStats {
		provider = strings.ToLower(strings.TrimSpace(provider))
		if provider == "" {
			provider = "unknown"
		}
		if existing := providerStats[provider]; existing != nil {
			return existing
		}
		entry := &SenderAvatarProviderStats{Provider: provider}
		providerStats[provider] = entry
		return entry
	}
	rows, err := db.Read().QueryContext(ctx, `SELECT sa.status, COUNT(*) FROM sender_avatars sa`+avatarWhere+` GROUP BY sa.status`, avatarArgs...)
	if err != nil {
		return stats, err
	}
	defer rows.Close()

	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return stats, err
		}
		stats.Total += count
		switch status {
		case "pending":
			stats.Pending = count
		case "found":
			stats.Found = count
		case "missing":
			stats.Missing = count
		case "error":
			stats.Error = count
		}
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}

	rows, err = db.Read().QueryContext(ctx, `SELECT sa.source, COUNT(*) FROM sender_avatars sa`+avatarAnd+`sa.status = 'found' GROUP BY sa.source`, avatarArgs...)
	if err != nil {
		return stats, err
	}
	defer rows.Close()

	for rows.Next() {
		var source string
		var count int
		if err := rows.Scan(&source, &count); err != nil {
			return stats, err
		}
		source = strings.ToLower(strings.TrimSpace(source))
		providerStat(source).InUse = count
		switch source {
		case "gravatar":
			stats.GravatarFound = count
		case "libravatar", "domain_icon":
		case "bimi":
			stats.BIMIFound = count
		default:
			stats.OtherFound += count
		}
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}

	rows, err = db.Read().QueryContext(ctx, `SELECT aps.provider, aps.status, COUNT(*) FROM avatar_provider_states aps`+providerJoin+providerWhere+` GROUP BY aps.provider, aps.status`, providerArgs...)
	if err != nil {
		return stats, err
	}
	defer rows.Close()

	for rows.Next() {
		var provider, status string
		var count int
		if err := rows.Scan(&provider, &status, &count); err != nil {
			return stats, err
		}
		entry := providerStat(provider)
		switch strings.ToLower(strings.TrimSpace(status)) {
		case "found":
			entry.Checked += count
			entry.Found = count
		case "missing":
			entry.Checked += count
			entry.Missing = count
		case "error":
			entry.Checked += count
			entry.Error = count
		case "skipped":
			entry.Skipped = count
		}
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}

	rows, err = db.Read().QueryContext(ctx, `SELECT sa.gravatar_status, COUNT(*) FROM sender_avatars sa`+avatarWhere+` GROUP BY sa.gravatar_status`, avatarArgs...)
	if err != nil {
		return stats, err
	}
	defer rows.Close()

	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return stats, err
		}
		switch strings.ToLower(strings.TrimSpace(status)) {
		case "found":
			stats.GravatarChecked += count
			stats.GravatarFound = count
		case "missing":
			stats.GravatarChecked += count
			stats.GravatarMissing = count
		case "error":
			stats.GravatarChecked += count
			stats.GravatarError = count
		}
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}

	rows, err = db.Read().QueryContext(ctx, `SELECT sa.bimi_status, COUNT(*) FROM sender_avatars sa`+avatarWhere+` GROUP BY sa.bimi_status`, avatarArgs...)
	if err != nil {
		return stats, err
	}
	defer rows.Close()

	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return stats, err
		}
		switch strings.ToLower(strings.TrimSpace(status)) {
		case "found":
			stats.BIMIChecked += count
			stats.BIMIFound = count
		case "missing":
			stats.BIMIChecked += count
			stats.BIMIMissing = count
		case "error":
			stats.BIMIChecked += count
			stats.BIMIError = count
		case "skipped":
			stats.BIMISkipped = count
		}
	}
	if err := rows.Err(); err != nil {
		return stats, err
	}

	err = db.Read().QueryRowContext(ctx,
		`SELECT COUNT(*)
		 FROM sender_avatars sa`+avatarAnd+`(sa.status = 'pending'
			OR (sa.status = 'error' AND (sa.next_retry_at IS NULL OR sa.next_retry_at <= CURRENT_TIMESTAMP))
			OR (sa.status IN ('found', 'missing') AND (sa.expires_at IS NULL OR sa.expires_at <= CURRENT_TIMESTAMP)))`, avatarArgs...).Scan(&stats.Due)
	if err != nil {
		return stats, err
	}
	for _, entry := range providerStats {
		stats.ProviderStats = append(stats.ProviderStats, *entry)
	}
	sort.Slice(stats.ProviderStats, func(i, j int) bool {
		return stats.ProviderStats[i].Provider < stats.ProviderStats[j].Provider
	})
	return stats, err
}
