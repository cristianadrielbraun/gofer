package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
)

var (
	// ErrMailLoginAccountUnsuitable means the account can't sign anyone in:
	// only an IMAP or JMAP account with a username and a password can.
	ErrMailLoginAccountUnsuitable = errors.New("this account can't be used to sign in")
	// ErrMailLoginAddressTaken means the address already signs someone else
	// in.
	ErrMailLoginAddressTaken = errors.New("the address already signs someone else in")
	// ErrMailLoginStale means the account isn't as the administrator was
	// shown it.
	ErrMailLoginStale = errors.New("the account was changed since it was shown")
	// ErrMailLoginTargetInvalid means the person can't have a login account:
	// they aren't an active mail user, or are gone.
	ErrMailLoginTargetInvalid = errors.New("this person can't have a login account")
	// ErrMailLoginServerUnavailable means the account's mail server couldn't
	// say whether its saved password is right.
	ErrMailLoginServerUnavailable = errors.New("the account's mail server couldn't be asked")
	// ErrMailLoginOff means the person has no login account to turn off.
	ErrMailLoginOff = errors.New("this person has no login account")
)

// Reference names login as it is, server and username included, so a change
// can say which account it was decided for.
func (login MailLogin) Reference() string {
	// MailLogin has only text and numbers, so it always encodes.
	encoded, _ := json.Marshal(login)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// Server is where login's password goes, for the activity.
func (login MailLogin) Server() string {
	if login.JMAPSessionURL != "" {
		return login.JMAPSessionURL
	}
	return fmt.Sprintf("%s:%d", login.IMAPHost, login.IMAPPort)
}

// AdministratorMailLoginOptions is an administrator turning someone's login
// account on or off. AccountID and Reference, the account and how it was
// shown (MailLogin.Reference), are for turning it on.
type AdministratorMailLoginOptions struct {
	ActorUserID    string
	ActorSessionID string
	TargetUserID   string
	AccountID      string
	Reference      string
}

// MailLoginChange is what turning a login account on or off did.
type MailLoginChange struct {
	Address string
	// EndedSessions is how many sessions that began with the login account
	// turned off, or replaced, were signed out.
	EndedSessions int64
}

// MailLoginAccount reads an account as it is now, to show it before it's
// made its owner's login account.
func (m *Manager) MailLoginAccount(ctx context.Context, userID, accountID string) (MailLogin, error) {
	accounts := m.mailLogin.accounts.Load()
	if accounts == nil {
		return MailLogin{}, ErrMailLoginAccountUnsuitable
	}
	return (*accounts).ReadMailLogin(ctx, userID, accountID)
}

// MailLoginAddressTaken reports whether address already signs someone other
// than userID in, or will once they first sign in with it.
func (m *Manager) MailLoginAddressTaken(ctx context.Context, userID, address string) (bool, error) {
	return mailLoginAddressTaken(ctx, m.db.Read(), userID, address)
}

func mailLoginAddressTaken(ctx context.Context, queryer authenticationPolicyQueryer, userID, address string) (taken bool, err error) {
	if err := queryer.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mail_logins WHERE address_normalized = ?1 AND user_id <> ?2)
			OR EXISTS(SELECT 1 FROM mail_login_setups WHERE address_normalized = ?1 AND user_id <> ?2)`,
		normalizeLoginIdentifier(address), userID).Scan(&taken); err != nil {
		return false, fmt.Errorf("check whose login account has the address: %w", err)
	}
	return taken, nil
}

// MailLoginAllowed reports whether userID's policies let them sign in with a
// mail account.
func (m *Manager) MailLoginAllowed(ctx context.Context, userID string) (bool, error) {
	methods, err := userSignInMethods(ctx, m.db.Read(), userID)
	return methods&signInWithMail != 0, err
}

// AnyMailLogin reports whether anyone on this server signs in with a mail
// account, or was set up to.
func (m *Manager) AnyMailLogin(ctx context.Context) (any bool, err error) {
	if !m.HasMailLogin() {
		return false, nil
	}
	if err := m.db.Read().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mail_logins) OR EXISTS(SELECT 1 FROM mail_login_setups)`).Scan(&any); err != nil {
		return false, fmt.Errorf("check for login accounts: %w", err)
	}
	return any, nil
}

// MailLoginOf is userID's login account, nil when they have none. It may
// have been changed since it was turned on (MailLoginWorks).
func (m *Manager) MailLoginOf(ctx context.Context, userID string) (*UserMailLogin, error) {
	return queryMailLoginOf(ctx, m.db.Read(), userID)
}

// UserMailLogin is a person's login account and when it was last used.
type UserMailLogin struct {
	MailLogin
	TurnedOnAt time.Time
	LastUsedAt *time.Time
}

func queryMailLoginOf(ctx context.Context, queryer authenticationPolicyQueryer, userID string) (*UserMailLogin, error) {
	var login UserMailLogin
	var lastUsed sql.NullTime
	err := queryer.QueryRowContext(ctx, `
		SELECT user_id, account_id, address, provider, username, imap_host, imap_port, imap_tls_mode, jmap_session_url, created_at, last_used_at
		FROM mail_logins WHERE user_id = ?`, userID,
	).Scan(&login.UserID, &login.AccountID, &login.Address, &login.Provider, &login.Username,
		&login.IMAPHost, &login.IMAPPort, &login.IMAPTLSMode, &login.JMAPSessionURL, &login.TurnedOnAt, &lastUsed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read someone's login account: %w", err)
	}
	login.LastUsedAt = nullTimePointer(lastUsed)
	return &login, nil
}

// MailLoginWorks reports whether userID has a login account that is still as
// it was turned on. One that can't be read doesn't count: what's removed
// because of it couldn't be brought back.
func (m *Manager) MailLoginWorks(ctx context.Context, userID string) bool {
	if !m.HasMailLogin() {
		return false
	}
	login, err := m.MailLoginOf(ctx, userID)
	if err == nil && login != nil {
		err = m.CheckMailLoginUnchanged(ctx, login.MailLogin)
	}
	if err != nil && !errors.Is(err, ErrMailLoginAccountChanged) {
		log.Printf("auth: check the login account of user %s: %v", userID, err)
	}
	return err == nil && login != nil
}

// SetAdministratorUserMailLogin makes one of someone's mail accounts their
// login account, in place of the one they have. Gofer tries the password
// saved for it first: one the server refuses is ErrMailLoginRejected, no
// answer is ErrMailLoginServerUnavailable, and nothing changes.
//
// An account that isn't on the server approved for its address
// (MailLoginServer) takes the permission to change mail security besides the
// one to reset how the person signs in. A password typed with the address
// goes to the account's server, so whoever turns it on decides where the
// password of anyone who types that address goes, not only this person's.
func (m *Manager) SetAdministratorUserMailLogin(ctx context.Context, options AdministratorMailLoginOptions) (*MailLoginChange, error) {
	accounts := m.mailLogin.accounts.Load()
	if accounts == nil {
		return nil, ErrMailLoginAccountUnsuitable
	}
	now := m.clock.Now().UTC()
	if err := m.requireMailLoginChange(ctx, options, now, true, nil); err != nil {
		return nil, err
	}
	login, err := (*accounts).ReadMailLogin(ctx, options.TargetUserID, options.AccountID)
	if err != nil {
		return nil, err
	}
	if login.Reference() != options.Reference {
		return nil, ErrMailLoginStale
	}
	// Whoever may not turn it on doesn't get to try passwords either.
	if err := m.requireMailLoginChange(ctx, options, now, true, &login); err != nil {
		return nil, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, mailLoginTimeout)
	defer cancel()
	switch err := (*accounts).CheckSavedMailLogin(checkCtx, login); {
	case err == nil:
	case errors.Is(err, ErrMailLoginRejected), errors.Is(err, ErrMailLoginAccountChanged), errors.Is(err, ErrMailLoginAccountUnsuitable):
		return nil, err
	default:
		return nil, fmt.Errorf("%w: %w", ErrMailLoginServerUnavailable, err)
	}

	change := &MailLoginChange{Address: login.Address}
	err = m.runSecurityTransition(ctx, SecurityTransitionIdentityChange, func(tx *sql.Tx) error {
		if err := requireMailLoginChange(ctx, tx, options, now, true, &login); err != nil {
			return err
		}
		if err := m.requireSignInMethod(ctx, tx, login.UserID, 0, AuthenticationMethodMailPassword); err != nil {
			return err
		}
		if taken, err := mailLoginAddressTaken(ctx, tx, login.UserID, login.Address); err != nil {
			return err
		} else if taken {
			return ErrMailLoginAddressTaken
		}
		previous, err := queryMailLoginOf(ctx, tx, login.UserID)
		if err != nil {
			return err
		}
		if err := saveMailLogin(ctx, tx, login, now); err != nil {
			return err
		}
		// Someone whose first sign-in with another mail account didn't finish
		// has this one now.
		if _, err := removeMailLoginSetup(ctx, tx, login.UserID); err != nil {
			return err
		}
		if previous != nil && previous.AccountID != login.AccountID {
			if change.EndedSessions, err = endMailLoginSessions(ctx, tx, login.UserID, "", options.ActorUserID, now); err != nil {
				return err
			}
		}
		return m.recordAdministratorMailLogin(ctx, tx, options, AuthEventMailLoginOn, "user.mail_login_on", login, change.EndedSessions)
	})
	if err != nil {
		return nil, err
	}
	return change, nil
}

// saveMailLogin makes login its owner's login account, in place of any other.
func saveMailLogin(ctx context.Context, tx *sql.Tx, login MailLogin, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO mail_logins (user_id, account_id, address, address_normalized, provider, username,
			imap_host, imap_port, imap_tls_mode, jmap_session_url, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET account_id = excluded.account_id, address = excluded.address,
			address_normalized = excluded.address_normalized, provider = excluded.provider, username = excluded.username,
			imap_host = excluded.imap_host, imap_port = excluded.imap_port, imap_tls_mode = excluded.imap_tls_mode,
			jmap_session_url = excluded.jmap_session_url, created_at = excluded.created_at, last_used_at = NULL`,
		login.UserID, login.AccountID, login.Address, normalizeLoginIdentifier(login.Address), login.Provider, login.Username,
		login.IMAPHost, login.IMAPPort, login.IMAPTLSMode, login.JMAPSessionURL, now); err != nil {
		return fmt.Errorf("turn the login account on: %w", err)
	}
	return nil
}

// ClearAdministratorUserMailLogin turns someone's login account off and
// signs out the sessions that began with it. It works when it's their only
// way to sign in too: a mailbox someone broke into has to be cut off, and a
// reset token lets its owner back in.
func (m *Manager) ClearAdministratorUserMailLogin(ctx context.Context, options AdministratorMailLoginOptions) (*MailLoginChange, error) {
	now := m.clock.Now().UTC()
	change := &MailLoginChange{}
	err := m.runSecurityTransition(ctx, SecurityTransitionIdentityChange, func(tx *sql.Tx) error {
		if err := requireMailLoginChange(ctx, tx, options, now, false, nil); err != nil {
			return err
		}
		login, err := queryMailLoginOf(ctx, tx, options.TargetUserID)
		if err != nil {
			return err
		}
		if login == nil {
			return ErrMailLoginOff
		}
		change.Address = login.Address
		if _, err := tx.ExecContext(ctx, `DELETE FROM mail_logins WHERE user_id = ?`, login.UserID); err != nil {
			return fmt.Errorf("turn the login account off: %w", err)
		}
		if change.EndedSessions, err = endMailLoginSessions(ctx, tx, login.UserID, "", options.ActorUserID, now); err != nil {
			return err
		}
		return m.recordAdministratorMailLogin(ctx, tx, options, AuthEventMailLoginOff, "user.mail_login_off", login.MailLogin, change.EndedSessions)
	})
	if err != nil {
		return nil, err
	}
	return change, nil
}

func (m *Manager) requireMailLoginChange(ctx context.Context, options AdministratorMailLoginOptions, now time.Time, on bool, login *MailLogin) error {
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin login account permission check: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return requireMailLoginChange(ctx, tx, options, now, on, login)
}

// requireMailLoginChange checks that the administrator may turn the target's
// login account on or off, and that the target can have one: a mail user who
// isn't being deleted, and is active when it's turned on. login is the
// account to turn on, nil while it hasn't been read: it decides whether the
// permission to change mail security is needed.
func requireMailLoginChange(ctx context.Context, tx *sql.Tx, options AdministratorMailLoginOptions, now time.Time, on bool, login *MailLogin) error {
	if strings.TrimSpace(options.ActorUserID) == "" {
		return ErrAdministratorRequired
	}
	permissions := []authz.Permission{authz.UsersCredentials}
	if login != nil {
		approved, err := mailLoginApproved(ctx, tx, *login)
		if err != nil {
			return err
		}
		if !approved {
			permissions = append(permissions, authz.SecurityChange)
		}
	}
	for _, permission := range permissions {
		if err := requireAdministratorPermission(ctx, tx, options.ActorUserID, options.ActorSessionID, permission, now); err != nil {
			return err
		}
	}
	if err := requirePersonInScope(ctx, tx, options.ActorUserID, options.TargetUserID, ErrMailLoginTargetInvalid); err != nil {
		return err
	}
	var suitable bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM users WHERE id = ? AND user_type = 'webmail' AND is_admin = 0 AND deletion_pending = 0
			AND (status = 'active' OR (? AND status = 'disabled')))`, options.TargetUserID, !on,
	).Scan(&suitable); err != nil {
		return fmt.Errorf("check who the login account is for: %w", err)
	}
	if !suitable {
		return ErrMailLoginTargetInvalid
	}
	return nil
}

func (m *Manager) recordAdministratorMailLogin(ctx context.Context, tx *sql.Tx, options AdministratorMailLoginOptions, kind AuthEventType, action string, login MailLogin, ended int64) error {
	if err := m.appendTransitionEvent(ctx, tx, options.ActorUserID, login.UserID, options.ActorSessionID, kind, true,
		AuthEventReasonAdministratorAction, transitionEventMetadata{Method: AuthenticationMethodMailPassword}); err != nil {
		return err
	}
	return m.auditAdministratorChange(ctx, tx, options.ActorUserID, options.ActorSessionID, audit.Event{
		Action:   action,
		Target:   audit.Target{Kind: auditTargetUser, ID: login.UserID},
		Metadata: map[string]any{"address": login.Address, "server": login.Server(), "revoked_sessions": ended},
	})
}

// endMailLoginSessions signs out userID's working sessions that began with a
// mail account's password, except keepSessionID's, and the sign-ins with one
// that still wait for their second step. It returns how many sessions ended.
func endMailLoginSessions(ctx context.Context, tx *sql.Tx, userID, keepSessionID, revokedBy string, now time.Time) (int64, error) {
	// A waiting sign-in doesn't say how it began, and starting again is all
	// it takes, so all of them end.
	if _, err := tx.ExecContext(ctx, `
		UPDATE auth_challenges SET consumed_at = ?, payload_ciphertext = NULL
		WHERE user_id = ? AND session_id IS NULL AND consumed_at IS NULL AND purpose = ?`,
		now, userID, ChallengePurposeMFA); err != nil {
		return 0, fmt.Errorf("end the sign-ins waiting for a second step: %w", err)
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE sessions SET revoked_at = ?, revoked_by = ?, revocation_reason = ?
		WHERE user_id = ? AND id <> ? AND authentication_method = ? AND revoked_at IS NULL
		  AND idle_expires_at > ? AND absolute_expires_at > ?`,
		now, revokedBy, SessionRevocationAdminAction, userID, keepSessionID, AuthenticationMethodMailPassword, now, now)
	if err != nil {
		return 0, fmt.Errorf("sign out the sessions that began with the login account: %w", err)
	}
	return result.RowsAffected()
}

// CheckMailLoginUnchanged is ErrMailLoginAccountChanged when login's account
// doesn't sign its owner in as it is now (CheckMailLoginKept), or this server
// has no mail sign-in. Any other error says nothing about the account.
func (m *Manager) CheckMailLoginUnchanged(ctx context.Context, login MailLogin) error {
	accounts := m.mailLogin.accounts.Load()
	if accounts == nil {
		return ErrMailLoginAccountChanged
	}
	current, err := (*accounts).CurrentMailLogin(ctx, login)
	if err != nil {
		return err
	}
	return m.CheckMailLoginKept(ctx, login, current)
}

// CheckMailLoginKept is ErrMailLoginAccountChanged unless login goes on
// signing its owner in with its account as current says. It does on the
// server and under the username it was turned on for, and as the address's
// own mailbox on the server approved for its domain: a company that moves its
// mail changes that one server, and people's sign-in moves with their account.
func (m *Manager) CheckMailLoginKept(ctx context.Context, login, current MailLogin) error {
	return mailLoginKept(ctx, m.db.Read(), login, current)
}

func mailLoginKept(ctx context.Context, queryer authenticationPolicyQueryer, login, current MailLogin) error {
	if current.SameServer(login) {
		return nil
	}
	// It's about the address people sign in with, whatever the account's
	// own is now.
	current.Address = login.Address
	approved, err := mailLoginApproved(ctx, queryer, current)
	if err == nil && !approved {
		err = fmt.Errorf("%w: its server or username is another one now", ErrMailLoginAccountChanged)
	}
	return err
}

// MailLoginApproved reports whether login is on the mail server approved for
// its address, so turning it on takes no permission to change mail security.
func (m *Manager) MailLoginApproved(ctx context.Context, login MailLogin) (bool, error) {
	return mailLoginApproved(ctx, m.db.Read(), login)
}

// CanSpareMailLogin reports whether userID can still sign in without their
// login account, in another way their policies allow.
func (m *Manager) CanSpareMailLogin(ctx context.Context, userID string) (bool, error) {
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("check the other ways to sign in: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return m.canSpareMailLogin(ctx, tx, userID)
}

func (m *Manager) canSpareMailLogin(ctx context.Context, tx *sql.Tx, userID string) (bool, error) {
	allowed, err := userSignInMethods(ctx, tx, userID)
	if err != nil {
		return false, err
	}
	// One their policies leave out doesn't sign them in as it is.
	if allowed&signInWithMail == 0 {
		return true, nil
	}
	usable, err := m.usableSignInMethods(ctx, tx, []string{userID})
	if err != nil {
		return false, err
	}
	return usable[userID]&allowed&^signInWithMail != 0, nil
}

// RemoveOwnMailLogin turns userID's login account off because they are
// deleting accountID, and signs out their other sessions that began with it.
// Another account, or none, changes nothing. It's ErrLastAuthenticator when
// they would have no other way to sign in, unless the account was changed and
// no longer signs them in as it is.
func (m *Manager) RemoveOwnMailLogin(ctx context.Context, userID, accountID, sessionID string) error {
	login, err := m.MailLoginOf(ctx, userID)
	if err != nil || login == nil || login.AccountID != accountID {
		return err
	}
	// One that can't be read may be their only way in, so it stays.
	err = m.CheckMailLoginUnchanged(ctx, login.MailLogin)
	works := !errors.Is(err, ErrMailLoginAccountChanged)
	if err != nil && works {
		return err
	}
	now := m.clock.Now().UTC()
	return m.runSecurityTransition(ctx, SecurityTransitionIdentityChange, func(tx *sql.Tx) error {
		if works {
			spare, err := m.canSpareMailLogin(ctx, tx, userID)
			if err != nil {
				return err
			}
			if !spare {
				return ErrLastAuthenticator
			}
		}
		removed, err := tx.ExecContext(ctx, `DELETE FROM mail_logins WHERE user_id = ? AND account_id = ?`, userID, accountID)
		if err != nil {
			return fmt.Errorf("turn the login account off: %w", err)
		}
		if rows, err := removed.RowsAffected(); err != nil || rows == 0 {
			return err
		}
		if _, err := endMailLoginSessions(ctx, tx, userID, sessionID, userID, now); err != nil {
			return err
		}
		return m.appendTransitionEvent(ctx, tx, userID, userID, sessionID, AuthEventMailLoginOff, true,
			AuthEventReasonUserAction, transitionEventMetadata{Method: AuthenticationMethodMailPassword})
	})
}
