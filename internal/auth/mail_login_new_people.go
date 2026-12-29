package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// A mail server approved for a domain can take new people: whoever signs in
// with an address of the domain Gofer doesn't know, and the password its mail
// server takes, becomes a person here. From the first step on they're someone
// set up with their mail account (mail_login_setups.go) who signs in for the
// first time, so what comes after is the same.

const (
	mailLoginNewPeopleThrottleAction = "mail_account_new_people"
	// mailLoginNewPeopleChecks is how many unknown addresses of a domain are
	// checked at once. Each address has a turn of its own, so many sent
	// together would otherwise all reach the mail server before any counts.
	mailLoginNewPeopleChecks = 4
	// mailLoginOwnerTimeout is how long finding out whether someone has the
	// mailbox already may take.
	mailLoginOwnerTimeout = 30 * time.Second
)

// mailLoginNewPeopleThrottle counts the wrong passwords of a domain's unknown
// addresses. Anyone can make those up, and a mail server that sees too many
// may stop answering Gofer, for everyone who has mail there.
var mailLoginNewPeopleThrottle = loginThrottlePolicy{
	delayStartsAt: 20,
	baseDelay:     time.Second,
	maximumDelay:  5 * time.Minute,
	retention:     time.Hour,
}

var (
	errMailLoginKeptOut   = &mailLoginSetupError{"The address can't join by itself: whoever had it was deleted, or their invitation was withdrawn.", AuthEventReasonMailAddressKeptOut}
	errMailLoginSubtagged = &mailLoginSetupError{"The address has a + in it, which can stand for a mailbox that has another address.", AuthEventReasonMailAddressKeptOut}
)

// GroupTakesNewPeopleError means a group can't be deleted because people who
// join with an address at Domain are put in it.
type GroupTakesNewPeopleError struct{ Domain string }

func (err *GroupTakesNewPeopleError) Error() string {
	return "new people with an address at " + err.Domain + " are put in the group"
}

// newPeopleServer is the mail server approved for the normalized address when
// it takes new people, and nil otherwise.
func (m *Manager) newPeopleServer(ctx context.Context, address string) (*MailLoginServer, error) {
	server, err := m.MailLoginServerFor(ctx, address)
	if err != nil || server == nil || !server.NewPeople {
		return nil, err
	}
	return server, nil
}

// newPersonLogin is how someone Gofer doesn't know signs in with address, for
// userID: policy.NewPerson before they're a person here. It's a
// mailLoginSetupError when they can't.
func (m *Manager) newPersonLogin(ctx context.Context, tx *sql.Tx, userID, address string) (NewMailLogin, error) {
	if local, _, _ := strings.Cut(address, "@"); strings.Contains(local, "+") {
		return NewMailLogin{}, errMailLoginSubtagged
	}
	var keptOut bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM mail_login_kept_out WHERE address_normalized = ?)`,
		normalizeLoginIdentifier(address)).Scan(&keptOut); err != nil {
		return NewMailLogin{}, fmt.Errorf("check whether the address is kept out: %w", err)
	}
	if keptOut {
		return NewMailLogin{}, errMailLoginKeptOut
	}
	return m.newMailLoginFor(ctx, tx, userID, address, "")
}

// newPersonMailLogin signs in someone Gofer doesn't know, with an address of a
// domain whose mail server takes new people. Nothing is saved until the mail
// server has taken the password, and then they're a person set up with their
// mail account who signs in for the first time. Refusals are the same as
// everyone else's (AuthenticateMailLogin).
func (m *Manager) newPersonMailLogin(ctx context.Context, attempt mailLoginAttempt) (*PrimaryAuthenticationResult, error) {
	refuse := func(userID string, reason AuthEventReason, why error) (*PrimaryAuthenticationResult, error) {
		log.Printf("auth: sign-in of someone new at %s refused: %v", mailLoginDomain(attempt.address), why)
		return nil, m.rejectMailLogin(ctx, attempt.buckets, userID, reason)
	}
	server, err := m.newPeopleServer(ctx, attempt.address)
	if err != nil {
		return nil, err
	}
	address, problem := cleanMailSetupAddress(attempt.options.Address)
	if server == nil || problem != "" {
		return nil, m.rejectMailLogin(ctx, attempt.buckets, "", AuthEventReasonInvalidCredentials)
	}
	login, err := m.readNewPersonLogin(ctx, *server, address)
	var refused *mailLoginSetupError
	if errors.As(err, &refused) {
		return refuse("", refused.reason, err)
	}
	if err != nil {
		return nil, err
	}
	found, asked, err := m.checkNewPerson(attempt, login)
	switch {
	case err == nil && !asked:
		return refuse("", AuthEventReasonThrottled, errors.New("too many wrong passwords for unknown addresses of the domain, so its mail server wasn't asked"))
	case errors.Is(err, ErrMailLoginRejected):
		return nil, m.rejectMailLogin(ctx, attempt.buckets, "", AuthEventReasonInvalidCredentials)
	case err != nil:
		return nil, m.failMailLogin(ctx, "", "", err)
	case !login.Server.Has(found):
		return nil, fmt.Errorf("the sign-in of someone new was checked on another server than the one approved for %s", login.Server.Domain)
	}

	// Someone who is disabled here, or has the mailbox among their accounts,
	// would otherwise get a second Gofer.
	ownerCtx, cancel := context.WithTimeout(ctx, mailLoginOwnerTimeout)
	defer cancel()
	owner, err := attempt.accounts.MailboxOwner(ownerCtx, found)
	if err != nil {
		return nil, fmt.Errorf("check whether someone has the mailbox of a new person already: %w", err)
	}
	if owner != "" {
		return refuse(owner, AuthEventReasonMailAccountInUse, fmt.Errorf("user %s has the mailbox and doesn't sign in with it", owner))
	}

	login, err = m.createPersonWithMail(ctx, login)
	if errors.Is(err, ErrMailLoginAccountChanged) {
		return refuse("", AuthEventReasonMailAccountChanged, err)
	}
	if err != nil {
		return nil, err
	}
	return m.finishFirstMailLogin(ctx, attempt, login, found)
}

// readNewPersonLogin is newPersonLogin before there is a person: with the
// policies of the group they would be put in.
func (m *Manager) readNewPersonLogin(ctx context.Context, server MailLoginServer, address string) (NewMailLogin, error) {
	tx, err := m.db.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return NewMailLogin{}, fmt.Errorf("begin sign-in of someone new: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return m.newPersonLogin(ctx, tx, policy.NewPerson(server.NewPeopleGroupID), address)
}

// checkNewPerson asks login's mail server about the password. asked is false
// when too many were wrong for unknown addresses of the domain lately: then
// only people Gofer knows can sign in there. They aren't told apart by it, as
// the answer is the usual one.
func (m *Manager) checkNewPerson(attempt mailLoginAttempt, login NewMailLogin) (found MailLogin, asked bool, err error) {
	ctx := attempt.checkCtx
	done, err := m.takeMailLoginTurn(ctx, "@"+login.Server.Domain, mailLoginNewPeopleChecks)
	if err != nil {
		return MailLogin{}, false, fmt.Errorf("wait for other new people at %s: %w", login.Server.Domain, err)
	}
	defer done()
	hash, err := m.authenticationThrottleBucketHash(mailLoginNewPeopleThrottleAction, loginThrottleBucketDomain, login.Server.Domain)
	if err != nil {
		return MailLogin{}, false, err
	}
	buckets := []loginThrottleBucket{{hash: hash, action: mailLoginNewPeopleThrottleAction, policy: mailLoginNewPeopleThrottle}}
	if decision, err := m.checkLoginThrottleBuckets(ctx, buckets); err != nil {
		return MailLogin{}, false, fmt.Errorf("check new people throttle: %w", err)
	} else if decision.Throttled {
		return MailLogin{}, false, nil
	}
	found, err = attempt.accounts.CheckNewMailLogin(ctx, login, attempt.options.Password)
	if errors.Is(err, ErrMailLoginRejected) {
		if _, countErr := m.recordLoginThrottleBuckets(context.WithoutCancel(ctx), buckets); countErr != nil {
			return MailLogin{}, true, fmt.Errorf("count wrong password of someone new: %w", countErr)
		}
	}
	return found, true, err
}

// createPersonWithMail makes the person login was checked for, set up with
// their mail account, and is how they sign in from now on. It's
// ErrMailLoginAccountChanged when anything the password was checked with isn't
// so any more.
func (m *Manager) createPersonWithMail(ctx context.Context, login NewMailLogin) (NewMailLogin, error) {
	changed := func(why error) error { return fmt.Errorf("%w: %w", ErrMailLoginAccountChanged, why) }
	var created NewMailLogin
	err := m.runSecurityTransition(ctx, SecurityTransitionEnrollment, func(tx *sql.Tx) error {
		if taken, err := mailLoginAddressTaken(ctx, tx, "", login.Address); err != nil {
			return err
		} else if taken {
			return changed(errors.New("someone has its address now"))
		}
		now, err := queryMailLoginServer(ctx, tx, login.Server.Domain)
		if err != nil {
			return err
		}
		if now == nil || *now != login.Server {
			return changed(errors.New("its domain's approved server was changed"))
		}
		person, err := m.createPerson(ctx, tx, login.Address, login.Server.NewPeopleGroupID)
		if err != nil {
			return err
		}
		// They're in their group now, so this is what holds for them.
		created, err = m.newPersonLogin(ctx, tx, person.id, login.Address)
		var refused *mailLoginSetupError
		if errors.As(err, &refused) {
			return changed(err)
		}
		if err != nil {
			return err
		}
		if err := insertMailLoginSetup(ctx, tx, person.id, login.Address, person.createdAt); err != nil {
			return err
		}
		return m.auditChange(ctx, tx, audit.Event{
			Action:   "user.joined_with_mail",
			Actor:    audit.Actor{Kind: audit.ActorSystem},
			Target:   audit.Target{Kind: auditTargetUser, ID: person.id, Label: person.username},
			Changes:  person.changes,
			Metadata: map[string]any{"address": login.Address, "server": login.Server.Server()},
		})
	})
	return created, err
}

// createdPerson is someone Gofer made a person by itself.
type createdPerson struct {
	id, username string
	createdAt    time.Time
	changes      map[string]audit.Change
}

// createPerson adds a pending person known by address, in the group with
// groupID, "" for none. The caller gives them their way to sign in and records
// it.
func (m *Manager) createPerson(ctx context.Context, tx *sql.Tx, address, groupID string) (createdPerson, error) {
	username, err := freeUsername(ctx, tx, addressLocalPart(address))
	if err != nil {
		return createdPerson{}, err
	}
	invitation, err := m.newUserInvitation(nameFromAddress(address), username, 0, "")
	if err != nil {
		return createdPerson{}, err
	}
	invitation.withoutToken = true
	if err := insertUserInvitation(ctx, tx, invitation); err != nil {
		return createdPerson{}, err
	}
	person := createdPerson{id: invitation.result.User.ID, username: username, createdAt: invitation.result.Token.CreatedAt, changes: map[string]audit.Change{
		"name":     {To: invitation.result.Name},
		"username": {To: username},
		"status":   {To: UserStatusPending},
	}}
	if groupID == "" {
		return person, nil
	}
	group, err := directory.Get(ctx, tx, groupID)
	if err != nil {
		return createdPerson{}, err
	}
	if _, err := directory.AddMembers(ctx, tx, group.ID, []string{person.id}, "", person.createdAt); err != nil {
		return createdPerson{}, err
	}
	person.changes["groups"] = audit.Change{To: []string{group.Name}}
	return person, nil
}

func addressLocalPart(address string) string {
	return address[:max(strings.LastIndex(address, "@"), 0)]
}

// nameFromAddress is the name of someone who hasn't said theirs: the part of
// their address before the @.
func nameFromAddress(address string) string {
	name := []rune(addressLocalPart(address))
	return string(name[:min(len(name), displayNameMaximumLength)])
}

// freeUsername is wanted as a username nobody has, in small letters: characters
// a username can't have become a -, and one that is taken or too short gets a
// number.
func freeUsername(ctx context.Context, tx *sql.Tx, wanted string) (string, error) {
	trimmed := func(name string) string {
		return strings.TrimFunc(name, func(r rune) bool { return r == '.' || r == '_' || r == '-' })
	}
	base := trimmed(strings.Map(func(r rune) rune {
		if r < 0x80 && (isASCIIAlphanumeric(byte(r)) || r == '.' || r == '_' || r == '-') {
			return r
		}
		return '-'
	}, strings.ToLower(wanted)))
	if base == "" {
		base = "user"
	}
	for number := 1; number < 100000; number++ {
		suffix := ""
		if number > 1 {
			suffix = strconv.Itoa(number)
		}
		candidate := trimmed(base[:min(len(base), usernameMaximumLength-len(suffix))]) + suffix
		username, normalized, err := PrepareUsername(candidate)
		if err != nil {
			continue
		}
		taken, err := administratorInvitationIdentifierCollisions(ctx, tx, normalized)
		if err != nil {
			return "", err
		}
		if len(taken) == 0 {
			return username, nil
		}
	}
	return "", fmt.Errorf("no username like %q is free", base)
}

// keepMailAddressesOut keeps the addresses userID signs in with or was set up
// with, and also, from making a new person: whoever is deleted, or no longer
// invited, stays out until an administrator invites them again. It holds
// whether or not a mail server takes new people now.
func keepMailAddressesOut(ctx context.Context, tx *sql.Tx, userID string, also []string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO mail_login_kept_out (address_normalized, created_at)
		SELECT address_normalized, ?2 FROM mail_logins WHERE user_id = ?1
		UNION SELECT address_normalized, ?2 FROM mail_login_setups WHERE user_id = ?1
		ON CONFLICT(address_normalized) DO NOTHING`, userID, now); err != nil {
		return fmt.Errorf("keep someone's addresses out: %w", err)
	}
	for _, address := range also {
		if address = normalizeLoginIdentifier(address); strings.LastIndex(address, "@") < 1 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO mail_login_kept_out (address_normalized, created_at) VALUES (?, ?)
			ON CONFLICT(address_normalized) DO NOTHING`, address, now); err != nil {
			return fmt.Errorf("keep someone's address out: %w", err)
		}
	}
	return nil
}

// mailAddressesOf are the addresses of userID's mail accounts, for keeping them
// out once the person is deleted. Accounts that can't be read don't stop
// anyone from being deleted.
func (m *Manager) mailAddressesOf(ctx context.Context, userID string) []string {
	accounts := m.mailLogin.accounts.Load()
	if accounts == nil {
		return nil
	}
	addresses, err := (*accounts).MailAddresses(ctx, userID)
	if err != nil {
		log.Printf("auth: the mail addresses of user %s, who is being deleted, couldn't be read, so they aren't kept from joining again: %v", userID, err)
		return nil
	}
	return addresses
}

// requireNewPeopleGroup checks the group new people of server are put in, when
// that's new: it exists, and an administrator who puts people in a group with
// security settings may do so.
func (m *Manager) requireNewPeopleGroup(ctx context.Context, tx *sql.Tx, actorUserID, actorSessionID string, server MailLoginServer, before *MailLoginServer, now time.Time) error {
	if server.NewPeopleGroupID == "" || before != nil && before.NewPeopleGroupID == server.NewPeopleGroupID {
		return nil
	}
	_, err := m.invitationGroup(ctx, tx, actorUserID, actorSessionID, server.NewPeopleGroupID, now)
	if errors.Is(err, directory.ErrNotFound) {
		return &MailLoginServerInvalidError{Field: MailLoginServerGroup}
	}
	return err
}

// requireNoNewPeople refuses to delete a group new people are put in, with a
// GroupTakesNewPeopleError: they would go on joining without its policies.
func requireNoNewPeople(ctx context.Context, tx *sql.Tx, groupID string) error {
	var domain string
	err := tx.QueryRowContext(ctx, `SELECT domain FROM mail_login_servers WHERE new_people_group_id = ? ORDER BY domain LIMIT 1`, groupID).Scan(&domain)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check whether new people are put in the group: %w", err)
	}
	return &GroupTakesNewPeopleError{Domain: domain}
}
