package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

// A service account is an administrator that nobody signs in as: scripts
// and other systems use its API tokens instead. It's a management user with
// a role and a scope, like any administrator, so permissions, scopes and
// the audit log treat it the same, plus a service_accounts row that marks
// it. It has no password, passkey, authenticator app or linked account,
// and nothing gives it one. Its role is never Super admin, so it never
// manages administrators and never counts as the last one.

// APITokenPrefix starts every API token, so secret scanners can spot one.
const APITokenPrefix = "gofer_at_"

const (
	// apiTokenRandomBytes is how much randomness a token carries.
	apiTokenRandomBytes = 32
	// apiTokenHintLength is how much of a token's end lists show.
	apiTokenHintLength = 4
	// apiTokenUseInterval is how often a token's last use is written: a
	// script calling many times a second doesn't write each time.
	apiTokenUseInterval = time.Minute
	// MaxServiceAccountDescription bounds a service account's description.
	MaxServiceAccountDescription = 200
	// MaxAPITokenName bounds a token's name.
	MaxAPITokenName = 60
	// maxAPITokenClient bounds the client description kept for a token.
	maxAPITokenClient = 200
)

// APITokenLifetimes are how long a new token may last: 30 days, 90 days
// (the default) or a year. Zero, a token that never expires, is allowed
// too, at the administrator's choice.
var APITokenLifetimes = []time.Duration{30 * 24 * time.Hour, 90 * 24 * time.Hour, 365 * 24 * time.Hour}

// Errors from service accounts and their tokens.
var (
	// ErrServiceAccountNotFound: no service account has that ID.
	ErrServiceAccountNotFound = errors.New("service account not found")
	// ErrServiceAccountRoleInvalid: a service account may have any role
	// but Super admin.
	ErrServiceAccountRoleInvalid = errors.New("a service account can't be a Super admin")
	// ErrServiceAccountSignIn: a service account never signs in, so it
	// gets no way to.
	ErrServiceAccountSignIn = errors.New("service accounts don't sign in")
	// ErrAPITokenNotFound: the service account has no such token, or it
	// was revoked already.
	ErrAPITokenNotFound = errors.New("API token not found")
	// ErrAPITokenInvalid: the token isn't one, or it was revoked, it
	// expired, or its service account was disabled.
	ErrAPITokenInvalid = errors.New("API token is not valid")
	// ErrAPITokenLifetimeInvalid: a token lasts 30 days, 90 days, a year,
	// or never expires.
	ErrAPITokenLifetimeInvalid = errors.New("API token lifetime is not one of the choices")
)

// What's wrong with a field of a service account or token, as
// ServiceAccountValidationError says it.
const (
	// FieldInvalid: the name doesn't follow the username rules, or the
	// text has control characters.
	FieldInvalid = "invalid"
	// FieldTaken: someone or something already has the name.
	FieldTaken = "taken"
	// FieldTooLong: the text is longer than its limit.
	FieldTooLong = "too_long"
	// FieldRequired: the field is empty.
	FieldRequired = "required"
)

// ServiceAccountValidationError lists the fields of a service account or
// token that aren't right, by field name, each with one of the Field
// codes.
type ServiceAccountValidationError struct {
	Fields map[string]string
}

func (err *ServiceAccountValidationError) Error() string {
	return "invalid service account details"
}

// ServiceAccount is a service account as administrators see it.
type ServiceAccount struct {
	ID          string
	Name        string
	Description string
	Status      UserStatus
	Role        AdministratorRole
	CreatedAt   time.Time
	// CreatedBy is the username of whoever made it, "" when they're gone.
	CreatedBy string
	// Tokens counts the tokens that still work.
	Tokens int
	// LastUsedAt is when one of its tokens was last used, if ever.
	LastUsedAt *time.Time
}

// APIToken is one of a service account's tokens, without the token
// itself, which is only ever shown when it's made.
type APIToken struct {
	ID        string
	Name      string
	Hint      string
	CreatedAt time.Time
	CreatedBy string
	// ExpiresAt is nil for a token that never expires.
	ExpiresAt      *time.Time
	LastUsedAt     *time.Time
	LastUsedClient string
	RevokedAt      *time.Time
}

// CreatedAPIToken is a new token, with the token to show once.
type CreatedAPIToken struct {
	APIToken
	Token string
}

// APITokenActor is who a request made with a token acts as.
type APITokenActor struct {
	ServiceAccountID string
	Name             string
	TokenID          string
}

// CreateServiceAccountOptions describes a new service account: a name
// that follows the username rules, what it's for, and its role, over the
// people in GroupIDs or everyone when there are none.
type CreateServiceAccountOptions struct {
	ActorUserID    string
	ActorSessionID string
	Name           string
	Description    string
	Role           authz.Role
	GroupIDs       []string
}

// CreateServiceAccount makes a service account, for a Super admin whose
// session verified recently. Its name is taken from the usernames, so it
// can't be someone's.
func (m *Manager) CreateServiceAccount(ctx context.Context, options CreateServiceAccountOptions) (ServiceAccount, error) {
	actorUserID, actorSessionID := strings.TrimSpace(options.ActorUserID), strings.TrimSpace(options.ActorSessionID)
	fields := map[string]string{}
	name, normalized, err := PrepareUsername(options.Name)
	if err != nil {
		fields["name"] = FieldInvalid
	}
	description, problem := cleanServiceAccountText(options.Description, MaxServiceAccountDescription)
	if problem != "" {
		fields["description"] = problem
	}
	if len(fields) > 0 {
		return ServiceAccount{}, &ServiceAccountValidationError{Fields: fields}
	}
	if options.Role == authz.RoleSuperAdmin {
		return ServiceAccount{}, ErrServiceAccountRoleInvalid
	}
	id, err := m.tokens.ID()
	if err != nil {
		return ServiceAccount{}, fmt.Errorf("generate service account ID: %w", err)
	}
	now := m.clock.Now().UTC()
	var created ServiceAccount
	err = m.runSecurityTransition(ctx, SecurityTransitionPolicyChange, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now); err != nil {
			return err
		}
		collisions, err := administratorInvitationIdentifierCollisions(ctx, tx, normalized)
		if err != nil {
			return err
		}
		if len(collisions) > 0 {
			return &ServiceAccountValidationError{Fields: map[string]string{"name": FieldTaken}}
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO users (id, username, username_normalized, name, status, auth_version, mfa_required, user_type, is_admin, created_at, updated_at)
			VALUES (?, ?, ?, '', 'active', 1, 0, 'management', 1, ?, ?)`, id, name, normalized, now, now); err != nil {
			return fmt.Errorf("create the service account: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_accounts (user_id, description, created_at, created_by) VALUES (?, ?, ?, ?)`,
			id, description, now, actorUserID); err != nil {
			return fmt.Errorf("mark the service account: %w", err)
		}
		if err := setAdministratorRoleTx(ctx, tx, id, options.Role, options.GroupIDs, actorUserID, now); err != nil {
			return err
		}
		created, err = readServiceAccount(ctx, tx, id, now)
		if err != nil {
			return err
		}
		return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action: "service_account.created",
			Target: audit.Target{Kind: auditTargetUser, ID: id, Label: name},
			Changes: map[string]audit.Change{
				"role":   {From: nil, To: string(created.Role.Role)},
				"groups": {From: nil, To: groupNames(created.Role.Groups)},
			},
		})
	})
	if err != nil {
		return ServiceAccount{}, err
	}
	return created, nil
}

// ServiceAccounts lists the service accounts by name, for an administrator
// who may see administrators.
func (m *Manager) ServiceAccounts(ctx context.Context, actorUserID string) ([]ServiceAccount, error) {
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin service accounts: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := authz.Require(ctx, tx, strings.TrimSpace(actorUserID), authz.AdminsRead); err != nil {
		return nil, err
	}
	return readServiceAccounts(ctx, tx, "", m.clock.Now().UTC())
}

// ServiceAccount returns one service account and its tokens, newest
// first, revoked ones included, for an administrator who may see
// administrators. An unknown one is ErrServiceAccountNotFound.
func (m *Manager) ServiceAccount(ctx context.Context, actorUserID, serviceAccountID string) (ServiceAccount, []APIToken, error) {
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ServiceAccount{}, nil, fmt.Errorf("begin service account: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := authz.Require(ctx, tx, strings.TrimSpace(actorUserID), authz.AdminsRead); err != nil {
		return ServiceAccount{}, nil, err
	}
	now := m.clock.Now().UTC()
	account, err := readServiceAccount(ctx, tx, strings.TrimSpace(serviceAccountID), now)
	if err != nil {
		return ServiceAccount{}, nil, err
	}
	tokens, err := readAPITokens(ctx, tx, account.ID)
	if err != nil {
		return ServiceAccount{}, nil, err
	}
	return account, tokens, nil
}

// SetServiceAccountDisabled disables a service account, which stops all
// its tokens at once, or enables it again, for a Super admin whose session
// verified recently. A change that changes nothing isn't recorded.
func (m *Manager) SetServiceAccountDisabled(ctx context.Context, actorUserID, actorSessionID, serviceAccountID string, disabled bool) error {
	actorUserID, actorSessionID, serviceAccountID = strings.TrimSpace(actorUserID), strings.TrimSpace(actorSessionID), strings.TrimSpace(serviceAccountID)
	now := m.clock.Now().UTC()
	return m.runSecurityTransition(ctx, SecurityTransitionUserStatus, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now); err != nil {
			return err
		}
		account, err := readServiceAccount(ctx, tx, serviceAccountID, now)
		if err != nil {
			return err
		}
		if (account.Status == UserStatusDisabled) == disabled {
			return nil
		}
		action, status := "service_account.enabled", UserStatusActive
		var disabledAt, disabledBy any
		if disabled {
			action, status, disabledAt, disabledBy = "service_account.disabled", UserStatusDisabled, now, actorUserID
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET status = ?, disabled_at = ?, disabled_by = ?, updated_at = ? WHERE id = ?`,
			string(status), disabledAt, disabledBy, now, serviceAccountID); err != nil {
			return fmt.Errorf("change the service account's status: %w", err)
		}
		return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action:  action,
			Target:  audit.Target{Kind: auditTargetUser, ID: serviceAccountID, Label: account.Name},
			Changes: map[string]audit.Change{"status": {From: string(account.Status), To: string(status)}},
		})
	})
}

// DeleteServiceAccount deletes a service account and its tokens, for a
// Super admin whose session verified recently. What it did stays in the
// audit log under its name.
func (m *Manager) DeleteServiceAccount(ctx context.Context, actorUserID, actorSessionID, serviceAccountID string) error {
	actorUserID, actorSessionID, serviceAccountID = strings.TrimSpace(actorUserID), strings.TrimSpace(actorSessionID), strings.TrimSpace(serviceAccountID)
	now := m.clock.Now().UTC()
	return m.runSecurityTransition(ctx, SecurityTransitionUserDeletion, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now); err != nil {
			return err
		}
		account, err := readServiceAccount(ctx, tx, serviceAccountID, now)
		if err != nil {
			return err
		}
		if err := m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action:   "service_account.deleted",
			Target:   audit.Target{Kind: auditTargetUser, ID: serviceAccountID, Label: account.Name},
			Metadata: map[string]any{"tokens": account.Tokens},
		}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id = ?`, serviceAccountID); err != nil {
			return fmt.Errorf("delete the service account: %w", err)
		}
		return nil
	})
}

// CreateAPITokenOptions describes a new token for a service account. A
// zero Lifetime is a token that never expires; otherwise it's one of
// APITokenLifetimes.
type CreateAPITokenOptions struct {
	ActorUserID      string
	ActorSessionID   string
	ServiceAccountID string
	Name             string
	Lifetime         time.Duration
}

// CreateAPIToken makes a token for a service account, for a Super admin
// whose session verified recently. The token is in the result, and nowhere
// else: only its hash is kept.
func (m *Manager) CreateAPIToken(ctx context.Context, options CreateAPITokenOptions) (CreatedAPIToken, error) {
	actorUserID, actorSessionID := strings.TrimSpace(options.ActorUserID), strings.TrimSpace(options.ActorSessionID)
	serviceAccountID := strings.TrimSpace(options.ServiceAccountID)
	name, problem := cleanServiceAccountText(options.Name, MaxAPITokenName)
	if problem == "" && name == "" {
		problem = FieldRequired
	}
	if problem != "" {
		return CreatedAPIToken{}, &ServiceAccountValidationError{Fields: map[string]string{"name": problem}}
	}
	if options.Lifetime != 0 && !validAPITokenLifetime(options.Lifetime) {
		return CreatedAPIToken{}, ErrAPITokenLifetimeInvalid
	}
	id, err := m.tokens.ID()
	if err != nil {
		return CreatedAPIToken{}, fmt.Errorf("generate API token ID: %w", err)
	}
	secret, err := m.tokens.Token(apiTokenRandomBytes)
	if err != nil {
		return CreatedAPIToken{}, fmt.Errorf("generate API token: %w", err)
	}
	raw := APITokenPrefix + secret
	now := m.clock.Now().UTC()
	created := CreatedAPIToken{
		APIToken: APIToken{ID: id, Name: name, Hint: raw[len(raw)-apiTokenHintLength:], CreatedAt: now},
		Token:    raw,
	}
	if options.Lifetime != 0 {
		expires := now.Add(options.Lifetime)
		created.ExpiresAt = &expires
	}
	err = m.runSecurityTransition(ctx, SecurityTransitionCredentialChange, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now); err != nil {
			return err
		}
		account, err := readServiceAccount(ctx, tx, serviceAccountID, now)
		if err != nil {
			return err
		}
		var expiresAt any
		if created.ExpiresAt != nil {
			expiresAt = *created.ExpiresAt
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO api_tokens (id, service_account_id, name, token_hash, hint, created_at, created_by, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, serviceAccountID, name, hashToken(raw), created.Hint, now, actorUserID, expiresAt); err != nil {
			return fmt.Errorf("store the API token: %w", err)
		}
		created.CreatedBy, err = usernameForAudit(ctx, tx, actorUserID)
		if err != nil {
			return err
		}
		metadata := map[string]any{"token_id": id, "token": name, "hint": created.Hint, "expires_at": nil}
		if created.ExpiresAt != nil {
			metadata["expires_at"] = created.ExpiresAt.Format(time.RFC3339)
		}
		return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action:   "service_account.token_created",
			Target:   audit.Target{Kind: auditTargetUser, ID: serviceAccountID, Label: account.Name},
			Metadata: metadata,
		})
	})
	if err != nil {
		return CreatedAPIToken{}, err
	}
	return created, nil
}

// RevokeAPIToken stops one of a service account's tokens for good, for a
// Super admin whose session verified recently. A token already revoked,
// or someone else's, is ErrAPITokenNotFound.
func (m *Manager) RevokeAPIToken(ctx context.Context, actorUserID, actorSessionID, serviceAccountID, tokenID string) error {
	actorUserID, actorSessionID = strings.TrimSpace(actorUserID), strings.TrimSpace(actorSessionID)
	serviceAccountID, tokenID = strings.TrimSpace(serviceAccountID), strings.TrimSpace(tokenID)
	now := m.clock.Now().UTC()
	return m.runSecurityTransition(ctx, SecurityTransitionCredentialChange, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now); err != nil {
			return err
		}
		account, err := readServiceAccount(ctx, tx, serviceAccountID, now)
		if err != nil {
			return err
		}
		var name, hint string
		err = tx.QueryRowContext(ctx, `
			UPDATE api_tokens SET revoked_at = ?, revoked_by = ?
			WHERE id = ? AND service_account_id = ? AND revoked_at IS NULL
			RETURNING name, hint`, now, actorUserID, tokenID, serviceAccountID).Scan(&name, &hint)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAPITokenNotFound
		}
		if err != nil {
			return fmt.Errorf("revoke the API token: %w", err)
		}
		return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action:   "service_account.token_revoked",
			Target:   audit.Target{Kind: auditTargetUser, ID: serviceAccountID, Label: account.Name},
			Metadata: map[string]any{"token_id": tokenID, "token": name, "hint": hint},
		})
	})
}

// AuthenticateAPIToken says which service account the token raw acts as.
// A token that isn't one, was revoked or expired, or whose service account
// is disabled, is ErrAPITokenInvalid, with nothing to tell them apart.
// client describes the caller (its User-Agent) for the token's last use,
// which is written at most once a minute.
func (m *Manager) AuthenticateAPIToken(ctx context.Context, raw, client string) (APITokenActor, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, APITokenPrefix) || len(raw) != len(APITokenPrefix)+2*apiTokenRandomBytes {
		return APITokenActor{}, ErrAPITokenInvalid
	}
	now := m.clock.Now().UTC()
	var actor APITokenActor
	var lastUsed sql.NullTime
	err := m.db.Read().QueryRowContext(ctx, `
		SELECT token.id, token.service_account_id, users.username, token.last_used_at
		FROM api_tokens token
		JOIN service_accounts account ON account.user_id = token.service_account_id
		JOIN users ON users.id = account.user_id
		WHERE token.token_hash = ? AND token.revoked_at IS NULL
		  AND (token.expires_at IS NULL OR token.expires_at > ?)
		  AND users.status = 'active'`, hashToken(raw), now).Scan(&actor.TokenID, &actor.ServiceAccountID, &actor.Name, &lastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return APITokenActor{}, ErrAPITokenInvalid
	}
	if err != nil {
		return APITokenActor{}, fmt.Errorf("check the API token: %w", err)
	}
	if !lastUsed.Valid || now.Sub(lastUsed.Time) >= apiTokenUseInterval {
		// Two requests at once may both write; that's fine, and cheaper
		// than keeping them apart.
		if _, err := m.db.Write().ExecContext(ctx, `UPDATE api_tokens SET last_used_at = ?, last_used_client = ? WHERE id = ?`,
			now, cleanAPITokenClient(client), actor.TokenID); err != nil {
			return APITokenActor{}, fmt.Errorf("note the API token's use: %w", err)
		}
	}
	return actor, nil
}

// isServiceAccount says whether userID is a service account.
func isServiceAccount(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, userID string) (bool, error) {
	var found bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM service_accounts WHERE user_id = ?)`, userID).Scan(&found); err != nil {
		return false, fmt.Errorf("check for a service account: %w", err)
	}
	return found, nil
}

// notServiceAccountSQL is a condition that leaves service accounts out of
// a query about people, for column, a users.id.
func notServiceAccountSQL(column string) string {
	return `NOT EXISTS (SELECT 1 FROM service_accounts WHERE service_accounts.user_id = ` + column + `)`
}

func validAPITokenLifetime(lifetime time.Duration) bool {
	for _, allowed := range APITokenLifetimes {
		if lifetime == allowed {
			return true
		}
	}
	return false
}

// cleanServiceAccountText trims text, or says with a Field code why it
// can't be used: it's longer than limit characters or has control
// characters.
func cleanServiceAccountText(text string, limit int) (string, string) {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > limit {
		return "", FieldTooLong
	}
	if strings.IndexFunc(text, unicode.IsControl) >= 0 || !utf8.ValidString(text) {
		return "", FieldInvalid
	}
	return text, ""
}

// cleanAPITokenClient keeps a printable, bounded client description.
func cleanAPITokenClient(client string) string {
	client = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(client, ""))
	client = strings.TrimSpace(client)
	for utf8.RuneCountInString(client) > maxAPITokenClient {
		_, size := utf8.DecodeLastRuneInString(client)
		client = client[:len(client)-size]
	}
	return client
}

const serviceAccountSelect = `
	SELECT users.id, users.username, account.description, users.status, account.created_at,
		COALESCE(creator.username, ''),
		(SELECT COUNT(*) FROM api_tokens token WHERE token.service_account_id = users.id
			AND token.revoked_at IS NULL AND (token.expires_at IS NULL OR token.expires_at > ?))
	FROM service_accounts account
	JOIN users ON users.id = account.user_id
	LEFT JOIN users creator ON creator.id = account.created_by`

// readServiceAccounts reads every service account by name, or only id's
// when it's given.
func readServiceAccounts(ctx context.Context, tx *sql.Tx, id string, now time.Time) ([]ServiceAccount, error) {
	rows, err := tx.QueryContext(ctx, serviceAccountSelect+`
		WHERE ? = '' OR users.id = ?
		ORDER BY users.username_normalized`, now, id, id)
	if err != nil {
		return nil, fmt.Errorf("read service accounts: %w", err)
	}
	var accounts []ServiceAccount
	for rows.Next() {
		var account ServiceAccount
		var status string
		if err := rows.Scan(&account.ID, &account.Name, &account.Description, &status, &account.CreatedAt,
			&account.CreatedBy, &account.Tokens); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read a service account: %w", err)
		}
		account.Status = UserStatus(status)
		accounts = append(accounts, account)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	lastUsed, err := readAPITokensLastUsed(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	roles, err := readAdministratorRoles(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	for i := range accounts {
		accounts[i].Role = roles[accounts[i].ID]
		if at, ok := lastUsed[accounts[i].ID]; ok {
			accounts[i].LastUsedAt = &at
		}
	}
	return accounts, nil
}

// readAPITokensLastUsed is when each service account's tokens were last
// used, or only id's when it's given. It's worked out here rather than
// with MAX, which hands back text instead of a time.
func readAPITokensLastUsed(ctx context.Context, tx *sql.Tx, id string) (map[string]time.Time, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT service_account_id, last_used_at FROM api_tokens
		WHERE last_used_at IS NOT NULL AND (? = '' OR service_account_id = ?)`, id, id)
	if err != nil {
		return nil, fmt.Errorf("read when API tokens were used: %w", err)
	}
	defer rows.Close()
	last := map[string]time.Time{}
	for rows.Next() {
		var accountID string
		var at time.Time
		if err := rows.Scan(&accountID, &at); err != nil {
			return nil, fmt.Errorf("read when an API token was used: %w", err)
		}
		if at.After(last[accountID]) {
			last[accountID] = at.UTC()
		}
	}
	return last, rows.Err()
}

// readServiceAccount reads one service account, or
// ErrServiceAccountNotFound.
func readServiceAccount(ctx context.Context, tx *sql.Tx, id string, now time.Time) (ServiceAccount, error) {
	if id == "" {
		return ServiceAccount{}, ErrServiceAccountNotFound
	}
	accounts, err := readServiceAccounts(ctx, tx, id, now)
	if err != nil {
		return ServiceAccount{}, err
	}
	if len(accounts) == 0 {
		return ServiceAccount{}, ErrServiceAccountNotFound
	}
	return accounts[0], nil
}

// readAPITokens reads a service account's tokens, newest first.
func readAPITokens(ctx context.Context, tx *sql.Tx, serviceAccountID string) ([]APIToken, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT token.id, token.name, token.hint, token.created_at, COALESCE(creator.username, ''),
			token.expires_at, token.last_used_at, token.last_used_client, token.revoked_at
		FROM api_tokens token
		LEFT JOIN users creator ON creator.id = token.created_by
		WHERE token.service_account_id = ?
		ORDER BY token.created_at DESC, token.id`, serviceAccountID)
	if err != nil {
		return nil, fmt.Errorf("read API tokens: %w", err)
	}
	defer rows.Close()
	var tokens []APIToken
	for rows.Next() {
		var token APIToken
		var expires, lastUsed, revoked sql.NullTime
		if err := rows.Scan(&token.ID, &token.Name, &token.Hint, &token.CreatedAt, &token.CreatedBy,
			&expires, &lastUsed, &token.LastUsedClient, &revoked); err != nil {
			return nil, fmt.Errorf("read an API token: %w", err)
		}
		token.ExpiresAt, token.LastUsedAt, token.RevokedAt = nullTimePointer(expires), nullTimePointer(lastUsed), nullTimePointer(revoked)
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}
