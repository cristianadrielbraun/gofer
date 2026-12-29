package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/mail"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/policy"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// AdministratorUserInvitationMail is a pending person who joins by signing in
// with their mail account, and has no invitation link.
const AdministratorUserInvitationMail AdministratorUserInvitationState = "mail"

// What keeps an address from setting someone up, shown on its field. The
// console translates each one (authText).
const (
	mailSetupAddressInvalid = "Enter a full mail address, such as name@example.com."
	mailSetupNoServer       = "No mail server is approved for this address's domain."
	mailSetupTaken          = "This address already signs someone else in, or is waiting to."
	mailSetupMethod         = "This person's policies don't let them sign in with a mail account."
	mailSetupLists          = "The allowed mail lists don't let this person have this mail account."
)

// mailLoginSetupError is why someone can't be set up with an address, or
// can't sign in with it for the first time any more.
type mailLoginSetupError struct {
	message string
	reason  AuthEventReason
}

func (err *mailLoginSetupError) Error() string { return err.message }

var (
	errMailSetupNoServer = &mailLoginSetupError{mailSetupNoServer, AuthEventReasonMailServerNotApproved}
	errMailSetupMethod   = &mailLoginSetupError{mailSetupMethod, AuthEventReasonMethodNotAllowed}
	errMailSetupLists    = &mailLoginSetupError{mailSetupLists, AuthEventReasonMailAccountNotAllowed}
)

// NewMailLogin is the mailbox someone was set up with and hasn't signed in
// with yet: the address's own, on the server approved for its domain. There is
// no account for it, or none Gofer knows to be it.
type NewMailLogin struct {
	UserID  string
	Address string
	// Name is what the person is called, for the mail they send.
	Name   string
	Server MailLoginServer
}

// mailLoginSetup is someone who was set up with a mail account and hasn't
// finished signing in with it for the first time.
type mailLoginSetup struct {
	userID, address, name string
	status                UserStatus
}

// cleanMailSetupAddress is the address someone is set up with, or the message
// that says it isn't one.
func cleanMailSetupAddress(raw string) (address, problem string) {
	address = strings.TrimSpace(raw)
	parsed, err := mail.ParseAddress(address)
	// A name around the address, or a comment in it, isn't the address.
	if err != nil || parsed.Name != "" || !strings.EqualFold(parsed.Address, address) || mailLoginDomain(address) == "" {
		return "", mailSetupAddressInvalid
	}
	return address, ""
}

// newMailLoginFor is how userID, someone set up with their mail account or
// policy.NewPerson, signs in with address for the first time. It is a
// mailLoginSetupError when no server is approved for the address, or the
// person's policies don't let them have that account or sign in with it.
func (m *Manager) newMailLoginFor(ctx context.Context, tx *sql.Tx, userID, address, name string) (NewMailLogin, error) {
	server, err := queryMailLoginServer(ctx, tx, mailLoginDomain(address))
	if err != nil {
		return NewMailLogin{}, err
	}
	if server == nil {
		return NewMailLogin{}, errMailSetupNoServer
	}
	effective, err := policy.ForUser(ctx, tx, userID)
	if err != nil {
		return NewMailLogin{}, fmt.Errorf("work out what someone's policies let them sign in with: %w", err)
	}
	if newSignInMethodSet(effective.Strings(policy.SignInMethods))&m.offeredSignInMethods()&signInWithMail == 0 {
		return NewMailLogin{}, errMailSetupMethod
	}
	if err := policy.MailAllowlistOf(effective).CheckMailbox(storage.MailAllowlistMailbox{
		Provider: server.Provider, Email: address, IMAPHost: server.IMAPHost, SMTPHost: server.SMTPHost, JMAPSessionURL: server.JMAPSessionURL,
	}); storage.IsMailAllowlistError(err) {
		return NewMailLogin{}, errMailSetupLists
	} else if err != nil {
		return NewMailLogin{}, err
	}
	return NewMailLogin{UserID: userID, Address: address, Name: name, Server: *server}, nil
}

// setUpMailLogin lets userID, who is pending, join by signing in with address,
// in place of any address they had. What's wrong with the address is an
// AdministratorUserInvitationValidationError on it.
func (m *Manager) setUpMailLogin(ctx context.Context, tx *sql.Tx, userID, address string, now time.Time) (NewMailLogin, error) {
	refused := func(message string) (NewMailLogin, error) {
		return NewMailLogin{}, &AdministratorUserInvitationValidationError{Fields: map[string]string{"address": message}}
	}
	login, err := m.newMailLoginFor(ctx, tx, userID, address, "")
	var problem *mailLoginSetupError
	if errors.As(err, &problem) {
		return refused(problem.message)
	}
	if err != nil {
		return NewMailLogin{}, err
	}
	if taken, err := mailLoginAddressTaken(ctx, tx, userID, address); err != nil {
		return NewMailLogin{}, err
	} else if taken {
		return refused(mailSetupTaken)
	}
	// Inviting them is how an address that was kept out comes back.
	if _, err := tx.ExecContext(ctx, `DELETE FROM mail_login_kept_out WHERE address_normalized = ?`, normalizeLoginIdentifier(address)); err != nil {
		return NewMailLogin{}, fmt.Errorf("let an address in again: %w", err)
	}
	return login, insertMailLoginSetup(ctx, tx, userID, address, now)
}

// insertMailLoginSetup has userID join by signing in with address, in place of
// any address they had.
func insertMailLoginSetup(ctx context.Context, tx *sql.Tx, userID, address string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO mail_login_setups (user_id, address, address_normalized, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id) DO UPDATE SET address = excluded.address,
			address_normalized = excluded.address_normalized, created_at = excluded.created_at`,
		userID, address, normalizeLoginIdentifier(address), now); err != nil {
		return fmt.Errorf("set someone up with their mail account: %w", err)
	}
	return nil
}

// removeMailLoginSetup ends waiting for userID's first sign-in with their mail
// account, and reports whether Gofer was.
func removeMailLoginSetup(ctx context.Context, tx *sql.Tx, userID string) (bool, error) {
	removed, err := tx.ExecContext(ctx, `DELETE FROM mail_login_setups WHERE user_id = ?`, userID)
	if err != nil {
		return false, fmt.Errorf("remove someone's setup with a mail account: %w", err)
	}
	count, err := removed.RowsAffected()
	return count > 0, err
}

// InviteWithMailAccountOptions names the pending person, and the address they
// join with.
type InviteWithMailAccountOptions struct {
	ActorUserID     string
	ActorSessionID  string
	ActionReference string
	Address         string
}

// InvitePendingUserWithMailAccount has a pending person join by signing in with
// address and its password, instead of with a link or with another address. A
// link they had stops working. Administrators have no mail account, so they
// can't join this way.
func (m *Manager) InvitePendingUserWithMailAccount(ctx context.Context, options InviteWithMailAccountOptions) (*AdministratorUserInvitation, error) {
	actorUserID, actorSessionID := strings.TrimSpace(options.ActorUserID), strings.TrimSpace(options.ActorSessionID)
	reference := strings.TrimSpace(options.ActionReference)
	if actorUserID == "" {
		return nil, ErrAdministratorRequired
	}
	if actorSessionID == "" {
		return nil, ErrRecentStepUpRequired
	}
	if !canonicalAdministratorUserInvitationActionReference(reference) {
		return nil, ErrAdministratorUserInvitationTargetInvalid
	}
	address, problem := cleanMailSetupAddress(options.Address)
	if problem != "" {
		return nil, &AdministratorUserInvitationValidationError{Fields: map[string]string{"address": problem}}
	}
	now := m.clock.Now().UTC()
	var invitation *AdministratorUserInvitation
	err := m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if err := requireAdministratorPermission(ctx, tx, actorUserID, actorSessionID, authz.UsersInvite, now); err != nil {
			return err
		}
		target, err := m.administratorUserInvitationTarget(ctx, tx, actorUserID, actorSessionID, reference)
		if err != nil {
			return err
		}
		if target.Administrator {
			return ErrAdministratorUserInvitationTargetInvalid
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE user_enrollment_tokens SET revoked_at = ?
			WHERE user_id = ? AND purpose = 'enrollment' AND used_at IS NULL AND revoked_at IS NULL`, now, target.ID); err != nil {
			return fmt.Errorf("revoke prior administrator invitations: %w", err)
		}
		login, err := m.setUpMailLogin(ctx, tx, target.ID, address, now)
		if err != nil {
			return err
		}
		if err := m.recordMailLoginSetup(ctx, tx, actorUserID, actorSessionID, "invitation.mail_account", login, nil); err != nil {
			return err
		}
		invitation = &AdministratorUserInvitation{
			Name:        target.Name,
			User:        AdministratorUserSummary{ID: target.ID, Username: target.Username, Status: UserStatusPending, UserType: UserTypeWebmail},
			MailAddress: address,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return invitation, nil
}

func (m *Manager) recordMailLoginSetup(ctx context.Context, tx *sql.Tx, actorUserID, actorSessionID, action string, login NewMailLogin, changes map[string]audit.Change) error {
	if err := m.appendTransitionEvent(ctx, tx, actorUserID, login.UserID, actorSessionID, AuthEventEnrollmentIssued, true,
		AuthEventReasonAdministratorAction, transitionEventMetadata{Method: AuthenticationMethodMailPassword}); err != nil {
		return err
	}
	return m.auditAdministratorChange(ctx, tx, actorUserID, actorSessionID, audit.Event{
		Action:   action,
		Target:   audit.Target{Kind: auditTargetUser, ID: login.UserID},
		Changes:  changes,
		Metadata: map[string]any{"address": login.Address, "server": login.Server.Server()},
	})
}

// findMailLoginSetup finds who was set up with the normalized address, nil
// when nobody was.
func (m *Manager) findMailLoginSetup(ctx context.Context, queryer authenticationPolicyQueryer, address string) (*mailLoginSetup, error) {
	var setup mailLoginSetup
	err := queryer.QueryRowContext(ctx, `
		SELECT s.user_id, s.address, u.name, u.status
		FROM mail_login_setups s JOIN users u ON u.id = s.user_id
		WHERE s.address_normalized = ? AND u.user_type = 'webmail' AND u.is_admin = 0 AND u.deletion_pending = 0`, address,
	).Scan(&setup.userID, &setup.address, &setup.name, &setup.status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look up who was set up with the address: %w", err)
	}
	return &setup, nil
}

// firstMailLogin signs in someone who was set up with their mail account. The
// mail server approved for the address says whether the password is right, and
// then Gofer activates the person, adds the account and makes it their login
// account. A sign-in that ends halfway, such as when Gofer is stopped, is taken
// up again by the next one. Refusals are the same as everyone else's
// (AuthenticateMailLogin). With nobody set up it's someone new.
func (m *Manager) firstMailLogin(ctx context.Context, attempt mailLoginAttempt) (*PrimaryAuthenticationResult, error) {
	buckets := attempt.buckets
	setup, login, err := m.readNewMailLogin(ctx, attempt.address)
	var problem *mailLoginSetupError
	switch {
	case errors.As(err, &problem):
		log.Printf("auth: first mail account sign-in of user %s refused: %v", setup.userID, err)
		return nil, m.rejectMailLogin(ctx, buckets, setup.userID, problem.reason)
	case err != nil:
		return nil, err
	case setup == nil:
		return m.newPersonMailLogin(ctx, attempt)
	case setup.status != UserStatusPending && setup.status != UserStatusActive:
		return nil, m.rejectMailLogin(ctx, buckets, setup.userID, AuthEventReasonUserInactive)
	}

	found, err := attempt.accounts.CheckNewMailLogin(attempt.checkCtx, login, attempt.options.Password)
	switch {
	case errors.Is(err, ErrMailLoginRejected):
		return nil, m.rejectMailLogin(ctx, buckets, setup.userID, AuthEventReasonInvalidCredentials)
	case err != nil:
		return nil, m.failMailLogin(ctx, setup.userID, "", err)
	case !login.Server.Has(found):
		return nil, fmt.Errorf("the first sign-in of user %s was checked on another server than the one approved", setup.userID)
	}
	return m.finishFirstMailLogin(ctx, attempt, login, found)
}

// finishFirstMailLogin is the first sign-in of someone set up with login, once
// their mail server has taken the password for the mailbox found.
func (m *Manager) finishFirstMailLogin(ctx context.Context, attempt mailLoginAttempt, login NewMailLogin, found MailLogin) (*PrimaryAuthenticationResult, error) {
	accounts, options, address, buckets := attempt.accounts, attempt.options, attempt.address, attempt.buckets
	if err := m.activateMailLoginSetup(ctx, address, login); err != nil {
		if errors.Is(err, ErrMailLoginAccountChanged) {
			return nil, m.rejectMailLogin(ctx, buckets, login.UserID, AuthEventReasonMailAccountChanged)
		}
		return nil, err
	}
	account, err := accounts.CreateMailLoginAccount(ctx, login, found, options.Password)
	if err != nil {
		return nil, fmt.Errorf("add the mail account user %s was set up with: %w", login.UserID, err)
	}
	result, err := m.completeFederatedPrimaryAuthenticationWithTransition(
		ctx, login.UserID, options.UserAgent, AuthenticationMethodMailPassword,
		func(tx *sql.Tx, now time.Time) error {
			return m.finishMailLoginSetup(ctx, tx, account, address, now)
		},
	)
	switch {
	case errors.Is(err, ErrUserNotActive):
		return nil, m.rejectMailLogin(ctx, buckets, login.UserID, AuthEventReasonUserInactive)
	case errors.Is(err, ErrMailLoginAccountChanged):
		return nil, m.rejectMailLogin(ctx, buckets, login.UserID, AuthEventReasonMailAccountChanged)
	case err != nil:
		return nil, err
	}
	// An account they had already may have another password saved.
	if err := accounts.SaveMailLoginPassword(ctx, account, options.Password); err != nil {
		log.Printf("auth: save the password user %s signed in with for account %s: %v", login.UserID, account.AccountID, err)
	}
	return result, nil
}

// readNewMailLogin is who was set up with the normalized address and how they
// sign in, both as they are now. The person is nil when nobody was, and set
// when the error is a mailLoginSetupError.
func (m *Manager) readNewMailLogin(ctx context.Context, address string) (*mailLoginSetup, NewMailLogin, error) {
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, NewMailLogin{}, fmt.Errorf("begin first mail account sign-in: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	setup, err := m.findMailLoginSetup(ctx, tx, address)
	if err != nil || setup == nil {
		return nil, NewMailLogin{}, err
	}
	name := setup.name
	if name == nameFromAddress(setup.address) {
		// Gofer made the name up from the address (createPerson), so it isn't
		// one to send mail under. They choose that themselves.
		name = ""
	}
	login, err := m.newMailLoginFor(ctx, tx, setup.userID, setup.address, name)
	return setup, login, err
}

// activateMailLoginSetup makes the person active once their mail server has
// taken the password: only active people have accounts. It's
// ErrMailLoginAccountChanged when anything the password was checked with isn't
// so any more.
func (m *Manager) activateMailLoginSetup(ctx context.Context, address string, login NewMailLogin) error {
	return m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		setup, err := m.findMailLoginSetup(ctx, tx, address)
		if err != nil {
			return err
		}
		if setup == nil || setup.userID != login.UserID {
			return fmt.Errorf("%w: nobody is set up with its address now", ErrMailLoginAccountChanged)
		}
		now, err := m.newMailLoginFor(ctx, tx, setup.userID, setup.address, setup.name)
		var problem *mailLoginSetupError
		if errors.As(err, &problem) {
			return fmt.Errorf("%w: %w", ErrMailLoginAccountChanged, err)
		}
		if err != nil {
			return err
		}
		if now.Server != login.Server {
			return fmt.Errorf("%w: another server is approved for its address now", ErrMailLoginAccountChanged)
		}
		at := m.clock.Now().UTC()
		activated, err := tx.ExecContext(ctx, `
			UPDATE users SET status = 'active', disabled_at = NULL, disabled_by = NULL, updated_at = ?
			WHERE id = ? AND status = 'pending'`, at, setup.userID)
		if err != nil {
			return fmt.Errorf("activate the person set up with a mail account: %w", err)
		}
		count, err := activated.RowsAffected()
		if err != nil || count == 0 {
			// An earlier sign-in that didn't finish did it.
			return err
		}
		return m.appendTransitionEvent(ctx, tx, "", setup.userID, "", AuthEventEnrollmentCompleted, true,
			AuthEventReasonUserAction, transitionEventMetadata{Method: AuthenticationMethodMailPassword})
	})
}

// finishMailLoginSetup turns the setup with the normalized address into
// login, its person's login account.
func (m *Manager) finishMailLoginSetup(ctx context.Context, tx *sql.Tx, login MailLogin, address string, now time.Time) error {
	if setup, err := m.findMailLoginSetup(ctx, tx, address); err != nil {
		return err
	} else if setup == nil || setup.userID != login.UserID {
		return fmt.Errorf("%w: nobody is set up with its address now", ErrMailLoginAccountChanged)
	}
	if approved, err := mailLoginApproved(ctx, tx, login); err != nil {
		return err
	} else if !approved {
		return fmt.Errorf("%w: another server is approved for its address now", ErrMailLoginAccountChanged)
	}
	if err := saveMailLogin(ctx, tx, login, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mail_logins SET last_used_at = ? WHERE user_id = ?`, now, login.UserID); err != nil {
		return fmt.Errorf("record the login account's use: %w", err)
	}
	if _, err := removeMailLoginSetup(ctx, tx, login.UserID); err != nil {
		return err
	}
	return m.clearMailLoginThrottle(ctx, tx, address)
}
