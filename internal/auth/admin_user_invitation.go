package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

const administratorUserInvitationActionReferenceContext = "gofer/auth/administrator-user-invitation-action-reference/v1"

var (
	ErrAdministratorUserInvitationTargetInvalid = errors.New("administrator user invitation target is invalid")
	ErrAdministratorUserInvitationNotActive     = errors.New("administrator user invitation is not active")
)

type AdministratorUserInvitationState string

const (
	AdministratorUserInvitationNotIssued AdministratorUserInvitationState = "not_issued"
	AdministratorUserInvitationActive    AdministratorUserInvitationState = "active"
	AdministratorUserInvitationExpired   AdministratorUserInvitationState = "expired"
	AdministratorUserInvitationRevoked   AdministratorUserInvitationState = "revoked"
)

// AdministratorUserInvitationValidationError reports only fields that an
// administrator can correct. It never contains stored account data.
type AdministratorUserInvitationValidationError struct {
	Fields map[string]string
}

func (err *AdministratorUserInvitationValidationError) Error() string {
	return "invalid user invitation details"
}

// ErrInvitationGroupRequired: an administrator limited to some groups
// invites people only into one of them, or the person would be out of
// their reach the moment they're invited.
var ErrInvitationGroupRequired = errors.New("the invitation needs one of the administrator's groups")

type CreateAdministratorUserInvitationOptions struct {
	ActorUserID    string
	ActorSessionID string
	Name           string
	Username       string
	// GroupID, for a mail user, is a group to put them in. An
	// administrator limited to some groups must name one of them.
	GroupID  string
	Lifetime time.Duration
	// Role, for an administrator, is their role, Super administrator when
	// empty, over the people in RoleGroupIDs, or everyone when there are
	// none.
	Role         authz.Role
	RoleGroupIDs []string
	// WithMailAccount, for a mail user, has them join by signing in with
	// their mail account: MailAddress and its password, on the mail server
	// approved for its domain. They get no token then.
	WithMailAccount bool
	MailAddress     string
}

// AdministratorUserInvitation is someone invited, who joins with Token or, when
// MailAddress is set, by signing in with that address.
type AdministratorUserInvitation struct {
	User        AdministratorUserSummary
	Name        string
	Token       EnrollmentToken
	MailAddress string
}

type RotateAdministratorUserInvitationOptions struct {
	ActorUserID     string
	ActorSessionID  string
	ActionReference string
	Lifetime        time.Duration
}

type administratorUserInvitationTarget struct {
	ID       string
	Name     string
	Username string
	// Administrator is a pending administrator, whose invitation only
	// someone who may manage administrators changes.
	Administrator bool
}

// CreateAdministratorUserInvitation creates an ordinary pending Gofer user
// and its first enrollment token in one security transition. The raw token is
// returned only from this call; SQLite stores only its SHA-256 hash. With
// options.WithMailAccount the person gets no token, and signs in with their mail
// account instead; that waits for them for as long as it takes.
func (m *Manager) CreateAdministratorUserInvitation(ctx context.Context, options CreateAdministratorUserInvitationOptions) (*AdministratorUserInvitation, error) {
	actorUserID := strings.TrimSpace(options.ActorUserID)
	actorSessionID := strings.TrimSpace(options.ActorSessionID)
	if actorUserID == "" {
		return nil, ErrAdministratorRequired
	}
	if !hasSessionOrToken(ctx, actorSessionID) {
		return nil, ErrRecentStepUpRequired
	}

	address, addressProblem := "", ""
	if options.WithMailAccount {
		address, addressProblem = cleanMailSetupAddress(options.MailAddress)
	}
	invitation, err := m.newUserInvitation(options.Name, options.Username, options.Lifetime, actorUserID)
	if addressProblem != "" {
		// Every field that isn't right is shown at once.
		invalid := &AdministratorUserInvitationValidationError{}
		if err != nil && !errors.As(err, &invalid) {
			return nil, err
		}
		if invalid.Fields == nil {
			invalid.Fields = map[string]string{}
		}
		invalid.Fields["address"] = addressProblem
		return nil, invalid
	}
	if err != nil {
		return nil, err
	}
	invitation.withoutToken = options.WithMailAccount
	eventID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate invitation event ID: %w", err)
	}
	now := invitation.result.Token.CreatedAt

	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.UsersInvite, now); err != nil {
			return err
		}
		group, err := m.invitationGroup(ctx, tx, actorUserID, actorSessionID, options.GroupID, now)
		if err != nil {
			return err
		}
		if err := insertUserInvitation(ctx, tx, invitation); err != nil {
			return err
		}
		changes := map[string]audit.Change{
			"name":     {To: invitation.result.Name},
			"username": {To: invitation.result.User.Username},
			"status":   {To: UserStatusPending},
		}
		if group != nil {
			if _, err := directory.AddMembers(ctx, tx, group.ID, []string{invitation.result.User.ID}, actorUserID, now); err != nil {
				return err
			}
			changes["groups"] = audit.Change{To: []string{group.Name}}
		}
		if options.WithMailAccount {
			// Their group's policies count, so it comes after joining it.
			login, err := m.setUpMailLogin(ctx, tx, invitation.result.User.ID, address, now)
			if err != nil {
				return err
			}
			return m.recordMailLoginSetup(ctx, tx, actorUserID, actorSessionID, "user.invited_with_mail", login, changes)
		}

		metadata, err := enrollmentTokenEventJSON(invitation.result.Token.ID, invitation.result.Token.Purpose, 0)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_events (
				id, occurred_at, actor_user_id, subject_user_id, session_id, event_type,
				success, reason, metadata_json
			) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			eventID, now, actorUserID, invitation.result.User.ID, nullableIdentifier(actorSessionID),
			AuthEventEnrollmentIssued, AuthEventReasonAdministratorAction, metadata,
		); err != nil {
			return fmt.Errorf("record invited user enrollment issuance: %w", err)
		}
		if err := m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action:        "user.invited",
			Target:        audit.Target{Kind: auditTargetUser, ID: invitation.result.User.ID, Label: invitation.result.User.Username},
			Changes:       changes,
			Metadata:      map[string]any{"invitation_expires_at": invitation.result.Token.ExpiresAt.UTC()},
			CorrelationID: eventID,
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if options.WithMailAccount {
		invitation.result.Token, invitation.result.MailAddress = EnrollmentToken{}, address
	}
	return invitation.result, nil
}

// invitationGroup is the group an invitation puts the new person in, or
// nil for none. An administrator limited to some groups must name one of
// theirs; a group they can't reach is refused as one that doesn't exist.
// Putting someone in a group a policy gives security settings takes
// managing security policies too, as it does for anyone already there.
func (m *Manager) invitationGroup(ctx context.Context, tx *sql.Tx, actorUserID, actorSessionID, groupID string, now time.Time) (*directory.Group, error) {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		scope, err := authz.ActiveScope(ctx, tx, actorUserID)
		if err != nil {
			return nil, err
		}
		if scope != authz.ScopeEveryone {
			return nil, ErrInvitationGroupRequired
		}
		return nil, nil
	}
	if err := requireGroupInScope(ctx, tx, actorUserID, groupID); err != nil {
		return nil, err
	}
	group, err := directory.Get(ctx, tx, groupID)
	if err != nil {
		return nil, err
	}
	protected, err := policy.ProtectedGroups(ctx, tx)
	if err != nil {
		return nil, err
	}
	if protected[group.ID] {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.PoliciesManageSecurity, now); err != nil {
			return nil, err
		}
	}
	return &group, nil
}

// CreateAdministratorInvitation invites someone to be an administrator: a
// pending administrator and their invitation, in one security transition.
// Only the administrator sign-up accepts the invitation, where they choose a
// password; their first sign-in then has them set up two-factor
// authentication, which every administrator needs. The raw token is
// returned only from this call.
func (m *Manager) CreateAdministratorInvitation(ctx context.Context, options CreateAdministratorUserInvitationOptions) (*AdministratorUserInvitation, error) {
	actorUserID := strings.TrimSpace(options.ActorUserID)
	actorSessionID := strings.TrimSpace(options.ActorSessionID)
	if actorUserID == "" {
		return nil, ErrAdministratorRequired
	}
	if actorSessionID == "" {
		return nil, ErrRecentStepUpRequired
	}
	invitation, err := m.newUserInvitation(options.Name, options.Username, options.Lifetime, actorUserID)
	if err != nil {
		return nil, err
	}
	invitation.administrator = true
	invitation.result.User.UserType, invitation.result.User.IsAdmin = UserTypeManagement, true
	eventID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate administrator invitation event ID: %w", err)
	}
	now := invitation.result.Token.CreatedAt
	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now); err != nil {
			return err
		}
		if err := insertUserInvitation(ctx, tx, invitation); err != nil {
			return err
		}
		role := options.Role
		if role == "" {
			role = authz.RoleSuperAdmin
		}
		if err := setAdministratorRoleTx(ctx, tx, invitation.result.User.ID, role, options.RoleGroupIDs, actorUserID, now); err != nil {
			return err
		}
		assigned, err := readAdministratorRole(ctx, tx, invitation.result.User.ID)
		if err != nil {
			return err
		}
		metadata, err := enrollmentTokenEventJSON(invitation.result.Token.ID, invitation.result.Token.Purpose, 0)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_events (
				id, occurred_at, actor_user_id, subject_user_id, session_id, event_type,
				success, reason, metadata_json
			) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			eventID, now, actorUserID, invitation.result.User.ID, nullableIdentifier(actorSessionID),
			AuthEventEnrollmentIssued, AuthEventReasonAdministratorAction, metadata,
		); err != nil {
			return fmt.Errorf("record administrator invitation issuance: %w", err)
		}
		return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action: "user.administrator_invited",
			Target: audit.Target{Kind: auditTargetUser, ID: invitation.result.User.ID, Label: invitation.result.User.Username},
			Changes: map[string]audit.Change{
				"name":     {To: invitation.result.Name},
				"username": {To: invitation.result.User.Username},
				"status":   {To: UserStatusPending},
				"role":     {To: string(assigned.Role)},
				"groups":   {To: groupNames(assigned.Groups)},
			},
			Metadata:      map[string]any{"invitation_expires_at": invitation.result.Token.ExpiresAt.UTC()},
			CorrelationID: eventID,
		})
	})
	if err != nil {
		return nil, err
	}
	return invitation.result, nil
}

// preparedUserInvitation is a validated invitation whose raw token has not
// been stored yet. usernameNormalized never leaves this package.
type preparedUserInvitation struct {
	result             *AdministratorUserInvitation
	usernameNormalized string
	// administrator makes the pending person an administrator, whom only
	// the administrator sign-up accepts.
	administrator bool
	// withoutToken leaves the token out: the person joins with their mail
	// account.
	withoutToken bool
}

// newUserInvitation validates the invited user's details and generates the
// pending user's ID and first enrollment token. createdBy is empty when a
// local operator, not a signed-in administrator, issues the invitation.
func (m *Manager) newUserInvitation(rawName, rawUsername string, requestedLifetime time.Duration, createdBy string) (*preparedUserInvitation, error) {
	fieldErrors := make(map[string]string)
	name, err := PrepareDisplayName(rawName)
	if err != nil {
		fieldErrors["name"] = err.Error()
	}
	username, usernameNormalized, err := PrepareUsername(rawUsername)
	if err != nil {
		fieldErrors["username"] = err.Error()
	}
	if len(fieldErrors) != 0 {
		return nil, &AdministratorUserInvitationValidationError{Fields: fieldErrors}
	}

	lifetime, err := enrollmentTokenLifetime(EnrollmentTokenPurposeEnrollment, requestedLifetime)
	if err != nil {
		return nil, err
	}
	userID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate invited user ID: %w", err)
	}
	tokenID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate invitation token ID: %w", err)
	}
	rawToken, err := m.tokens.Token(32)
	if err != nil {
		return nil, fmt.Errorf("generate invitation token: %w", err)
	}

	now := m.clock.Now().UTC()
	return &preparedUserInvitation{
		usernameNormalized: usernameNormalized,
		result: &AdministratorUserInvitation{
			Name: name,
			User: AdministratorUserSummary{
				ID: userID, Username: username, Status: UserStatusPending,
			},
			Token: EnrollmentToken{
				ID: tokenID, Token: rawToken, UserID: userID, CreatedBy: createdBy,
				Purpose: EnrollmentTokenPurposeEnrollment, CreatedAt: now, ExpiresAt: now.Add(lifetime),
			},
		},
	}, nil
}

// insertUserInvitation stores the pending user and the hash of its first
// enrollment token. The caller records the matching auth event.
func insertUserInvitation(ctx context.Context, tx *sql.Tx, invitation *preparedUserInvitation) error {
	result := invitation.result
	collisions, err := administratorInvitationIdentifierCollisions(ctx, tx, invitation.usernameNormalized)
	if err != nil {
		return err
	}
	if len(collisions) != 0 {
		return &AdministratorUserInvitationValidationError{Fields: collisions}
	}

	userType, isAdmin := UserTypeWebmail, 0
	if invitation.administrator {
		userType, isAdmin = UserTypeManagement, 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO users (
			id, username, username_normalized, name,
			status, auth_version, mfa_required, user_type, is_admin, created_at, updated_at
		) VALUES (?, ?, ?, ?, 'pending', 1, 0, ?, ?, ?, ?)`,
		result.User.ID, result.User.Username, invitation.usernameNormalized, result.Name,
		userType, isAdmin, result.Token.CreatedAt, result.Token.CreatedAt,
	); err != nil {
		return fmt.Errorf("create pending invited user: %w", err)
	}
	if invitation.administrator {
		// Every administrator is a super administrator until the
		// invitation lets you choose.
		if err := assignAdministratorRole(ctx, tx, result.User.ID, authz.RoleSuperAdmin, result.Token.CreatedBy, result.Token.CreatedAt); err != nil {
			return err
		}
	}
	if invitation.withoutToken {
		return nil
	}
	var createdBy any
	if result.Token.CreatedBy != "" {
		createdBy = result.Token.CreatedBy
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO user_enrollment_tokens (
			id, user_id, created_by, token_hash, purpose, created_at, expires_at
		) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		result.Token.ID, result.Token.UserID, createdBy,
		hashToken(result.Token.Token), result.Token.Purpose,
		result.Token.CreatedAt, result.Token.ExpiresAt,
	); err != nil {
		return fmt.Errorf("create invited user enrollment token: %w", err)
	}
	return nil
}

func administratorInvitationIdentifierCollisions(ctx context.Context, tx *sql.Tx, usernameNormalized string) (map[string]string, error) {
	fields := make(map[string]string)
	var conflictingID string
	err := tx.QueryRowContext(ctx, `
		SELECT id FROM users
		WHERE username_normalized = ?
		ORDER BY id LIMIT 1`, usernameNormalized).Scan(&conflictingID)
	if errors.Is(err, sql.ErrNoRows) {
		return fields, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check invited user username collision: %w", err)
	}
	fields["username"] = "That username is already used by another Gofer user."
	return fields, nil
}

func (m *Manager) administratorUserInvitationActionReference(actorSessionID, targetUserID string) (string, error) {
	if len(m.bucketHashKey) < minimumBucketHashKeyBytes {
		return "", fmt.Errorf("administrator invitation action key must be at least %d bytes", minimumBucketHashKeyBytes)
	}
	actorDigest := sha256.Sum256([]byte(actorSessionID))
	targetDigest := sha256.Sum256([]byte(targetUserID))
	mac := hmac.New(sha256.New, m.bucketHashKey)
	_, _ = mac.Write([]byte(administratorUserInvitationActionReferenceContext))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write(actorDigest[:])
	_, _ = mac.Write(targetDigest[:])
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func canonicalAdministratorUserInvitationActionReference(reference string) bool {
	if len(reference) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(reference)
	return err == nil && len(decoded) == sha256.Size &&
		base64.RawURLEncoding.EncodeToString(decoded) == reference
}

// AdministratorInvitationUserID is the pending person whose invitation the
// opaque reference names, as the administrator's session sees it, for
// showing a change before it's made. The change resolves the reference
// again.
func (m *Manager) AdministratorInvitationUserID(ctx context.Context, actorUserID, actorSessionID, actionReference string) (string, error) {
	if !canonicalAdministratorUserInvitationActionReference(actionReference) {
		return "", ErrAdministratorUserInvitationTargetInvalid
	}
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return "", fmt.Errorf("begin administrator invitation lookup: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := authz.Require(ctx, tx, strings.TrimSpace(actorUserID), authz.UsersRead); err != nil {
		return "", err
	}
	target, err := m.administratorUserInvitationTarget(ctx, tx, strings.TrimSpace(actorUserID), strings.TrimSpace(actorSessionID), actionReference)
	if err != nil {
		return "", err
	}
	return target.ID, nil
}

// administratorUserInvitationTarget is the person actionReference names,
// among those invited and not yet signed up whom the administrator's scope
// reaches.
func (m *Manager) administratorUserInvitationTarget(
	ctx context.Context, tx *sql.Tx, actorUserID, actorSessionID, actionReference string,
) (*administratorUserInvitationTarget, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, name, username, user_type = 'management'
		FROM users
		WHERE status = 'pending' AND deletion_pending = 0
		  AND ((user_type = 'webmail' AND is_admin = 0) OR (user_type = 'management' AND is_admin = 1))
		ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list administrator invitation targets: %w", err)
	}
	defer rows.Close()
	var target *administratorUserInvitationTarget
	for rows.Next() {
		candidate := &administratorUserInvitationTarget{}
		if err := rows.Scan(&candidate.ID, &candidate.Name, &candidate.Username, &candidate.Administrator); err != nil {
			return nil, fmt.Errorf("scan administrator invitation target: %w", err)
		}
		candidateReference, err := m.administratorUserInvitationActionReference(actorSessionID, candidate.ID)
		if err != nil {
			return nil, err
		}
		if hmac.Equal([]byte(candidateReference), []byte(actionReference)) {
			target = candidate
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate administrator invitation targets: %w", err)
	}
	if target == nil {
		return nil, ErrAdministratorUserInvitationTargetInvalid
	}
	if err := requirePersonInScope(ctx, tx, actorUserID, target.ID, ErrAdministratorUserInvitationTargetInvalid); err != nil {
		return nil, err
	}
	return target, nil
}

// RevokeAdministratorUserInvitation invalidates every currently redeemable
// enrollment invitation for one pending standard user selected through an
// opaque reference bound to the exact administrator session. Someone set up
// with their mail account can't sign in with it any more.
func (m *Manager) RevokeAdministratorUserInvitation(
	ctx context.Context, actorUserID, actorSessionID, actionReference string,
) error {
	actorUserID = strings.TrimSpace(actorUserID)
	actorSessionID = strings.TrimSpace(actorSessionID)
	actionReference = strings.TrimSpace(actionReference)
	if actorUserID == "" {
		return ErrAdministratorRequired
	}
	if actorSessionID == "" {
		return ErrRecentStepUpRequired
	}
	if !canonicalAdministratorUserInvitationActionReference(actionReference) {
		return ErrAdministratorUserInvitationTargetInvalid
	}
	eventID, err := m.tokens.ID()
	if err != nil {
		return fmt.Errorf("generate administrator invitation revocation event ID: %w", err)
	}
	now := m.clock.Now().UTC()
	return m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.UsersInvite, now); err != nil {
			return err
		}
		target, err := m.administratorUserInvitationTarget(ctx, tx, actorUserID, actorSessionID, actionReference)
		if err != nil {
			return err
		}
		if target.Administrator {
			if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now); err != nil {
				return err
			}
		}
		// Whoever isn't invited any more can't join as someone new instead.
		if err := keepMailAddressesOut(ctx, tx, target.ID, nil, now); err != nil {
			return err
		}
		if waiting, err := removeMailLoginSetup(ctx, tx, target.ID); err != nil {
			return err
		} else if waiting {
			if err := m.appendTransitionEvent(ctx, tx, actorUserID, target.ID, actorSessionID, AuthEventEnrollmentRevoked, true,
				AuthEventReasonAdministratorAction, transitionEventMetadata{Method: AuthenticationMethodMailPassword}); err != nil {
				return err
			}
			return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
				Action: "invitation.revoked",
				Target: audit.Target{Kind: auditTargetUser, ID: target.ID, Label: target.Username},
			})
		}
		var tokenID string
		if err := tx.QueryRowContext(ctx, `
			SELECT id FROM user_enrollment_tokens
			WHERE user_id = ? AND purpose = 'enrollment'
			  AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?
			ORDER BY created_at DESC, id DESC LIMIT 1`, target.ID, now,
		).Scan(&tokenID); errors.Is(err, sql.ErrNoRows) {
			return ErrAdministratorUserInvitationNotActive
		} else if err != nil {
			return fmt.Errorf("load active administrator invitation: %w", err)
		}
		revoked, err := tx.ExecContext(ctx, `
			UPDATE user_enrollment_tokens SET revoked_at = ?
			WHERE user_id = ? AND purpose = 'enrollment'
			  AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?`,
			now, target.ID, now,
		)
		if err != nil {
			return fmt.Errorf("revoke administrator invitation: %w", err)
		}
		revokedCount, err := revoked.RowsAffected()
		if err != nil {
			return fmt.Errorf("count revoked administrator invitations: %w", err)
		}
		if revokedCount == 0 {
			return ErrAdministratorUserInvitationNotActive
		}
		metadata, err := json.Marshal(struct {
			TokenID      string                 `json:"token_id"`
			Purpose      EnrollmentTokenPurpose `json:"purpose"`
			RevokedCount int64                  `json:"revoked_count"`
		}{TokenID: tokenID, Purpose: EnrollmentTokenPurposeEnrollment, RevokedCount: revokedCount})
		if err != nil {
			return fmt.Errorf("encode administrator invitation revocation metadata: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_events (
				id, occurred_at, actor_user_id, subject_user_id, session_id, event_type,
				success, reason, metadata_json
			) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			eventID, now, actorUserID, target.ID, nullableIdentifier(actorSessionID),
			AuthEventEnrollmentRevoked, AuthEventReasonAdministratorAction, string(metadata),
		); err != nil {
			return fmt.Errorf("record administrator invitation revocation: %w", err)
		}
		if err := m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action:        "invitation.revoked",
			Target:        audit.Target{Kind: auditTargetUser, ID: target.ID, Label: target.Username},
			Metadata:      map[string]any{"revoked_count": revokedCount},
			CorrelationID: eventID,
		}); err != nil {
			return err
		}
		return nil
	})
}

// RotateAdministratorUserInvitation revokes every prior unused invitation and
// creates one replacement. The raw replacement token is returned exactly once;
// only its SHA-256 hash is persisted. Someone set up with their mail account
// joins with the token instead.
func (m *Manager) RotateAdministratorUserInvitation(
	ctx context.Context, options RotateAdministratorUserInvitationOptions,
) (*AdministratorUserInvitation, error) {
	actorUserID := strings.TrimSpace(options.ActorUserID)
	actorSessionID := strings.TrimSpace(options.ActorSessionID)
	actionReference := strings.TrimSpace(options.ActionReference)
	if actorUserID == "" {
		return nil, ErrAdministratorRequired
	}
	if actorSessionID == "" {
		return nil, ErrRecentStepUpRequired
	}
	if !canonicalAdministratorUserInvitationActionReference(actionReference) {
		return nil, ErrAdministratorUserInvitationTargetInvalid
	}
	lifetime, err := enrollmentTokenLifetime(EnrollmentTokenPurposeEnrollment, options.Lifetime)
	if err != nil {
		return nil, err
	}
	tokenID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate rotated administrator invitation token ID: %w", err)
	}
	rawToken, err := m.tokens.Token(32)
	if err != nil {
		return nil, fmt.Errorf("generate rotated administrator invitation token: %w", err)
	}
	eventID, err := m.tokens.ID()
	if err != nil {
		return nil, fmt.Errorf("generate rotated administrator invitation event ID: %w", err)
	}
	now := m.clock.Now().UTC()
	var invitation *AdministratorUserInvitation
	err = m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.UsersInvite, now); err != nil {
			return err
		}
		target, err := m.administratorUserInvitationTarget(ctx, tx, actorUserID, actorSessionID, actionReference)
		if err != nil {
			return err
		}
		if target.Administrator {
			if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.AdminsManage, now); err != nil {
				return err
			}
		}
		// Replacing a working invitation is a rotation; one that expired or
		// was revoked gets a new one issued.
		var working int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM user_enrollment_tokens
			WHERE user_id = ? AND purpose = 'enrollment'
			  AND used_at IS NULL AND revoked_at IS NULL AND expires_at > ?`, target.ID, now,
		).Scan(&working); err != nil {
			return fmt.Errorf("check working administrator invitations: %w", err)
		}
		// They join with the link now, not as someone new besides.
		if err := keepMailAddressesOut(ctx, tx, target.ID, nil, now); err != nil {
			return err
		}
		if waiting, err := removeMailLoginSetup(ctx, tx, target.ID); err != nil {
			return err
		} else if waiting {
			working++
		}
		replaced, err := tx.ExecContext(ctx, `
			UPDATE user_enrollment_tokens SET revoked_at = ?
			WHERE user_id = ? AND purpose = 'enrollment'
			  AND used_at IS NULL AND revoked_at IS NULL`, now, target.ID)
		if err != nil {
			return fmt.Errorf("revoke prior administrator invitations: %w", err)
		}
		replacedCount, err := replaced.RowsAffected()
		if err != nil {
			return fmt.Errorf("count replaced administrator invitations: %w", err)
		}
		token := EnrollmentToken{
			ID: tokenID, Token: rawToken, UserID: target.ID, CreatedBy: actorUserID,
			Purpose: EnrollmentTokenPurposeEnrollment, CreatedAt: now, ExpiresAt: now.Add(lifetime),
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO user_enrollment_tokens (
				id, user_id, created_by, token_hash, purpose, created_at, expires_at
			) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			token.ID, token.UserID, token.CreatedBy, hashToken(token.Token), token.Purpose,
			token.CreatedAt, token.ExpiresAt,
		); err != nil {
			return fmt.Errorf("insert rotated administrator invitation: %w", err)
		}
		metadata, err := enrollmentTokenEventJSON(token.ID, token.Purpose, replacedCount)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO auth_events (
				id, occurred_at, actor_user_id, subject_user_id, session_id, event_type,
				success, reason, metadata_json
			) VALUES (?, ?, ?, ?, ?, ?, 1, ?, ?)`,
			eventID, now, actorUserID, target.ID, nullableIdentifier(actorSessionID),
			AuthEventEnrollmentIssued, AuthEventReasonAdministratorAction, metadata,
		); err != nil {
			return fmt.Errorf("record rotated administrator invitation: %w", err)
		}
		action := "invitation.issued"
		if working > 0 {
			action = "invitation.rotated"
		}
		if err := m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
			Action:        action,
			Target:        audit.Target{Kind: auditTargetUser, ID: target.ID, Label: target.Username},
			Metadata:      map[string]any{"replaced_count": replacedCount, "invitation_expires_at": token.ExpiresAt.UTC()},
			CorrelationID: eventID,
		}); err != nil {
			return err
		}
		invitation = &AdministratorUserInvitation{
			Name: target.Name,
			User: AdministratorUserSummary{
				ID: target.ID, Username: target.Username,
				Status: UserStatusPending, UserType: UserTypeWebmail,
			},
			Token: token,
		}
		if target.Administrator {
			invitation.User.UserType, invitation.User.IsAdmin = UserTypeManagement, true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return invitation, nil
}
