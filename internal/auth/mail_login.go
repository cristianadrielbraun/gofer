package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// mailLoginTimeout is the longest a sign-in waits for the mail server,
	// waiting for its turn included.
	mailLoginTimeout = 15 * time.Second
	// mailLoginFailureTime is the shortest time a refused sign-in takes, so
	// how fast the answer comes doesn't tell an address that signs someone
	// in from one that doesn't. Most mail servers refuse a password within
	// it, the ones that wait two seconds first included.
	mailLoginFailureTime = 3 * time.Second
)

var (
	// ErrMailLoginRejected means the mail server didn't take the password.
	ErrMailLoginRejected = errors.New("the mail server refused the password")
	// ErrMailLoginAccountChanged means the login account is gone, or isn't
	// on the server or under the username it was turned on for, nor on the
	// server approved for its address. The password was sent nowhere.
	ErrMailLoginAccountChanged = errors.New("the login account is gone or was changed")
)

// MailLogin is someone's login account: the mail account whose address and
// password also sign them in, with the server and username it was turned on
// for.
type MailLogin struct {
	UserID    string
	AccountID string
	Address   string
	// Provider is "imap", which has the IMAP fields, or "jmap", which has
	// JMAPSessionURL.
	Provider       string
	Username       string
	IMAPHost       string
	IMAPPort       int
	IMAPTLSMode    string
	JMAPSessionURL string
}

// MailLoginAccounts reaches the login accounts and their mail servers for
// the Manager, which knows neither.
type MailLoginAccounts interface {
	// ReadMailLogin is the account as it is now. One that is gone is
	// ErrMailLoginAccountChanged, and one that can't sign anyone in is
	// ErrMailLoginAccountUnsuitable.
	ReadMailLogin(ctx context.Context, userID, accountID string) (MailLogin, error)
	// CurrentMailLogin is login with the server and username its account
	// has now. An account that is gone, or doesn't sign in with a username
	// and a password any more, is ErrMailLoginAccountChanged. It asks no
	// server.
	CurrentMailLogin(ctx context.Context, login MailLogin) (MailLogin, error)
	// CheckSavedMailLogin is CheckMailLogin with the password saved for the
	// account.
	CheckSavedMailLogin(ctx context.Context, login MailLogin) error
	// CheckMailLogin asks login's mail server whether password is right. A
	// refused password is ErrMailLoginRejected, and an account that isn't as
	// login says is ErrMailLoginAccountChanged. Any other error means the
	// server gave no answer.
	CheckMailLogin(ctx context.Context, login MailLogin, password string) error
	// CheckNewMailLogin asks login's server whether password is right for the
	// address, and returns the mailbox as it answered, with no AccountID. A
	// refused password is ErrMailLoginRejected, and any other error means the
	// server gave no answer.
	CheckNewMailLogin(ctx context.Context, login NewMailLogin, password string) (MailLogin, error)
	// CreateMailLoginAccount adds the mailbox CheckNewMailLogin found to the
	// person's accounts, with password, and starts its sync. When they have
	// it already it's that account.
	CreateMailLoginAccount(ctx context.Context, login NewMailLogin, found MailLogin, password string) (MailLogin, error)
	// MailboxOwner is who has the mailbox CheckNewMailLogin found among their
	// mail accounts, under its address or another one, "" for nobody. People
	// who are disabled count. An account that can't be read is an error.
	MailboxOwner(ctx context.Context, found MailLogin) (userID string, err error)
	// MailAddresses are the addresses of userID's mail accounts, also when
	// they're disabled.
	MailAddresses(ctx context.Context, userID string) ([]string, error)
	// SaveMailLoginPassword keeps password, which login's server has just
	// accepted, as the account's own when it has another one saved.
	SaveMailLoginPassword(ctx context.Context, login MailLogin, password string) error
}

// MailLoginOptions is a sign-in with a mail address and its password.
type MailLoginOptions struct {
	Address   string
	Password  string
	Source    string
	UserAgent string
}

// mailLogin is the Manager's part for login accounts.
type mailLogin struct {
	accounts atomic.Pointer[MailLoginAccounts]
	// failureTime is mailLoginFailureTime, or shorter in tests.
	failureTime time.Duration
	// checking has a turn for each address with a check going on.
	mu       sync.Mutex
	checking map[string]*mailLoginTurn
}

type mailLoginTurn struct {
	// free holds a value for each place nobody has.
	free    chan struct{}
	waiting int
}

// SetMailLoginAccounts lets people sign in with their login account's
// address and password, checked through accounts. It's for managed servers,
// where each person has their own mail accounts.
func (m *Manager) SetMailLoginAccounts(accounts MailLoginAccounts) error {
	if accounts == nil || m.config.AuthenticationMode() != ModeManaged {
		return errors.New("signing in with a mail account requires managed authentication")
	}
	m.mailLogin.accounts.Store(&accounts)
	return nil
}

// HasMailLogin reports whether this server can sign people in with a mail
// account. Whether anyone has a login account is another matter.
func (m *Manager) HasMailLogin() bool {
	return m.mailLogin.accounts.Load() != nil
}

// IsMailAddress reports whether what someone typed to sign in is a mail
// address and not a username, which never has an @.
func IsMailAddress(identifier string) bool {
	return strings.Contains(identifier, "@")
}

// AuthenticateMailLogin signs someone in with the address and password of
// their login account. The password is always checked with the account's mail
// server, never with the one Gofer saved, so one changed or revoked there
// stops working here. Afterwards it works as a Gofer password does: policies
// and two-factor sign-in apply, and too many wrong ones have to wait.
//
// An unknown address, a wrong password, someone disabled, a changed account
// and a server that doesn't answer are all ErrInvalidCredentials, after the
// same minimum time; the log and the person's security activity have the
// reason. The mail server hears only of addresses that sign someone in, and of
// unknown ones when it takes new people (newPersonMailLogin). A server that
// gives no answer doesn't count as a wrong password.
func (m *Manager) AuthenticateMailLogin(ctx context.Context, options MailLoginOptions) (*PrimaryAuthenticationResult, error) {
	accounts := m.mailLogin.accounts.Load()
	if accounts == nil {
		return nil, errors.New("signing in with a mail account isn't available")
	}
	started := time.Now()
	// Someone who leaves before the answer has still tried a password: it
	// has to count, so what follows doesn't end with their request.
	work := context.WithoutCancel(ctx)
	result, err := m.authenticateMailLogin(work, *accounts, options)
	if err != nil {
		m.waitOutMailLoginFailure(ctx, started)
	}
	return result, err
}

func (m *Manager) authenticateMailLogin(ctx context.Context, accounts MailLoginAccounts, options MailLoginOptions) (*PrimaryAuthenticationResult, error) {
	address := normalizeLoginIdentifier(options.Address)
	buckets, err := m.authenticationThrottleBuckets(mailLoginThrottleAction, address, options.Source)
	if err != nil {
		return nil, err
	}
	if err := m.requireMailLoginAttempt(ctx, buckets); err != nil {
		return nil, err
	}
	userID, err := m.mailLoginOwner(ctx, address)
	if err != nil {
		return nil, err
	}
	known := userID != ""
	if !known {
		// Someone new can sign in when their domain's server takes new people.
		server, err := m.newPeopleServer(ctx, address)
		if err != nil {
			return nil, err
		}
		known = server != nil
	}
	if !known || options.Password == "" {
		return nil, m.rejectMailLogin(ctx, buckets, "", AuthEventReasonInvalidCredentials)
	}

	checkCtx, cancel := context.WithTimeout(ctx, mailLoginTimeout)
	defer cancel()
	// One at a time for each address. Otherwise many sent at once would all
	// reach the mail server before the first wrong one counts.
	done, err := m.takeMailLoginTurn(checkCtx, address, 1)
	if err != nil {
		return nil, m.failMailLogin(ctx, userID, "", fmt.Errorf("wait for other sign-ins with this address: %w", err))
	}
	defer done()
	if err := m.requireMailLoginAttempt(ctx, buckets); err != nil {
		return nil, err
	}
	attempt := mailLoginAttempt{accounts: accounts, options: options, address: address, buckets: buckets, checkCtx: checkCtx}
	// Read once it's this one's turn: the one before may have been the
	// person's first.
	login, status, err := m.findMailLogin(ctx, address)
	if err != nil {
		return nil, err
	}
	if login == nil {
		return m.firstMailLogin(ctx, attempt)
	}
	return m.knownMailLogin(ctx, attempt, login, status)
}

// mailLoginAttempt is a sign-in with a mail account whose turn it is.
type mailLoginAttempt struct {
	accounts MailLoginAccounts
	options  MailLoginOptions
	// address is options.Address, normalized.
	address string
	buckets []loginThrottleBucket
	// checkCtx is how long the mail server has.
	checkCtx context.Context
}

// mailLoginOwner is whose login account has the normalized address, or who
// was set up with it, "" when nobody.
func (m *Manager) mailLoginOwner(ctx context.Context, address string) (userID string, err error) {
	err = m.db.Read().QueryRowContext(ctx, `
		SELECT user_id FROM mail_logins WHERE address_normalized = ?1
		UNION SELECT user_id FROM mail_login_setups WHERE address_normalized = ?1 LIMIT 1`, address).Scan(&userID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("look up whose mail account the address is: %w", err)
	}
	return userID, nil
}

// knownMailLogin signs login's owner in once their mail server has taken the
// password.
func (m *Manager) knownMailLogin(ctx context.Context, attempt mailLoginAttempt, login *MailLogin, status UserStatus) (*PrimaryAuthenticationResult, error) {
	accounts, options, address, buckets, checkCtx := attempt.accounts, attempt.options, attempt.address, attempt.buckets, attempt.checkCtx
	if !status.AllowsAuthentication() {
		return nil, m.rejectMailLogin(ctx, buckets, login.UserID, AuthEventReasonUserInactive)
	}
	// The account may have moved to the mail server approved for the
	// address, and then its password goes there.
	current, err := accounts.CurrentMailLogin(checkCtx, *login)
	if err == nil {
		err = mailLoginKept(checkCtx, m.db.Read(), *login, current)
	}
	if err == nil {
		err = accounts.CheckMailLogin(checkCtx, current, options.Password)
	}
	switch {
	case err == nil:
	case errors.Is(err, ErrMailLoginRejected):
		return nil, m.rejectMailLogin(ctx, buckets, login.UserID, AuthEventReasonInvalidCredentials)
	case errors.Is(err, ErrMailLoginAccountChanged):
		log.Printf("auth: mail account sign-in of user %s refused: account %s: %v", login.UserID, login.AccountID, err)
		return nil, m.rejectMailLogin(ctx, buckets, login.UserID, AuthEventReasonMailAccountChanged)
	default:
		return nil, m.failMailLogin(ctx, login.UserID, login.AccountID, err)
	}

	result, err := m.completeFederatedPrimaryAuthenticationWithTransition(
		ctx, login.UserID, options.UserAgent, AuthenticationMethodMailPassword,
		func(tx *sql.Tx, now time.Time) error {
			return m.useMailLogin(ctx, tx, *login, current, address, now)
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
	// They're signed in either way; the account then says itself that its
	// saved password doesn't work.
	if err := accounts.SaveMailLoginPassword(ctx, current, options.Password); err != nil {
		log.Printf("auth: save the password user %s signed in with for account %s: %v", login.UserID, login.AccountID, err)
	}
	return result, nil
}

// requireMailLoginAttempt is a LoginThrottleError when buckets have to wait.
func (m *Manager) requireMailLoginAttempt(ctx context.Context, buckets []loginThrottleBucket) error {
	decision, err := m.checkLoginThrottleBuckets(ctx, buckets)
	if err != nil {
		return fmt.Errorf("check mail account login throttle: %w", err)
	}
	if decision.Throttled {
		return m.rejectThrottledAuthentication(ctx, decision, "", "", "", AuthEventLoginFailed, AuthenticationMethodMailPassword)
	}
	return nil
}

// findMailLogin finds whose login account has the normalized address, nil
// when nobody's does.
func (m *Manager) findMailLogin(ctx context.Context, address string) (*MailLogin, UserStatus, error) {
	var login MailLogin
	var status UserStatus
	err := m.db.Read().QueryRowContext(ctx, `
		SELECT l.user_id, l.account_id, l.address, l.provider, l.username,
		       l.imap_host, l.imap_port, l.imap_tls_mode, l.jmap_session_url, u.status
		FROM mail_logins l JOIN users u ON u.id = l.user_id
		WHERE l.address_normalized = ? AND u.user_type = 'webmail'`, address,
	).Scan(&login.UserID, &login.AccountID, &login.Address, &login.Provider, &login.Username,
		&login.IMAPHost, &login.IMAPPort, &login.IMAPTLSMode, &login.JMAPSessionURL, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("look up the login account: %w", err)
	}
	return &login, status, nil
}

// useMailLogin records that login's right password was given and forgets
// the wrong ones tried for its address. current is the account as the
// password was checked with it, which login is from now on when it has moved
// to the server approved for its address. A login account changed or turned
// off while the mail server was asked is ErrMailLoginAccountChanged, and so
// is one whose approval ended meanwhile.
func (m *Manager) useMailLogin(ctx context.Context, tx *sql.Tx, login, current MailLogin, address string, now time.Time) error {
	if err := mailLoginKept(ctx, tx, login, current); err != nil {
		return err
	}
	used, err := tx.ExecContext(ctx, `
		UPDATE mail_logins SET last_used_at = ?, provider = ?, username = ?,
			imap_host = ?, imap_port = ?, imap_tls_mode = ?, jmap_session_url = ?
		WHERE user_id = ? AND account_id = ? AND address_normalized = ? AND provider = ? AND username = ?
		  AND imap_host = ? AND imap_port = ? AND imap_tls_mode = ? AND jmap_session_url = ?`,
		now, current.Provider, current.Username, current.IMAPHost, current.IMAPPort, current.IMAPTLSMode, current.JMAPSessionURL,
		login.UserID, login.AccountID, address, login.Provider, login.Username,
		login.IMAPHost, login.IMAPPort, login.IMAPTLSMode, login.JMAPSessionURL)
	if err != nil {
		return fmt.Errorf("record the login account's use: %w", err)
	}
	if rows, err := used.RowsAffected(); err != nil {
		return fmt.Errorf("record the login account's use: %w", err)
	} else if rows != 1 {
		return ErrMailLoginAccountChanged
	}
	if !current.SameServer(login) {
		log.Printf("auth: the login account of user %s moved from %s to %s, approved for its address", login.UserID, login.Server(), current.Server())
	}
	return m.clearMailLoginThrottle(ctx, tx, address)
}

// clearMailLoginThrottle forgets the wrong passwords tried for the normalized
// address.
func (m *Manager) clearMailLoginThrottle(ctx context.Context, tx *sql.Tx, address string) error {
	hash, err := m.authenticationThrottleBucketHash(mailLoginThrottleAction, loginThrottleBucketIdentifier, address)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM auth_throttle WHERE bucket_hash = ? AND action = ?`, hash, mailLoginThrottleAction); err != nil {
		return fmt.Errorf("clear mail account login throttle: %w", err)
	}
	return nil
}

// rejectMailLogin counts a refused sign-in and records why, for userID when
// the address is theirs.
func (m *Manager) rejectMailLogin(ctx context.Context, buckets []loginThrottleBucket, userID string, reason AuthEventReason) error {
	decision, err := m.recordFailureBuckets(ctx, buckets, AuthenticationMethodMailPassword, userID, reason)
	if err != nil {
		return fmt.Errorf("record rejected mail account login: %w", err)
	}
	if decision.Throttled {
		return m.loginThrottleError(decision)
	}
	return ErrInvalidCredentials
}

// failMailLogin records a sign-in the mail server gave no answer for. It
// isn't counted, so an outage doesn't lock anyone out once it's over.
// accountID is "" before the person has the account.
func (m *Manager) failMailLogin(ctx context.Context, userID, accountID string, cause error) error {
	log.Printf("auth: mail account sign-in of user %s: account %q: no answer from the mail server: %v", userID, accountID, cause)
	if err := m.runSecurityTransition(ctx, SecurityTransitionLoginThrottle, func(tx *sql.Tx) error {
		return m.appendTransitionEvent(ctx, tx, "", userID, "", AuthEventLoginFailed, false,
			AuthEventReasonMailServerUnavailable, transitionEventMetadata{Method: AuthenticationMethodMailPassword})
	}); err != nil {
		return fmt.Errorf("record unanswered mail account login: %w", err)
	}
	return ErrInvalidCredentials
}

// takeMailLoginTurn waits until fewer than places other checks for address are
// going on, or ctx ends. done gives the turn to the next one.
func (m *Manager) takeMailLoginTurn(ctx context.Context, address string, places int) (done func(), err error) {
	checks := &m.mailLogin
	checks.mu.Lock()
	turn := checks.checking[address]
	if turn == nil {
		turn = &mailLoginTurn{free: make(chan struct{}, places)}
		for range places {
			turn.free <- struct{}{}
		}
		if checks.checking == nil {
			checks.checking = make(map[string]*mailLoginTurn)
		}
		checks.checking[address] = turn
	}
	turn.waiting++
	checks.mu.Unlock()
	leave := func() {
		checks.mu.Lock()
		defer checks.mu.Unlock()
		if turn.waiting--; turn.waiting == 0 {
			delete(checks.checking, address)
		}
	}
	select {
	case <-turn.free:
		return func() {
			turn.free <- struct{}{}
			leave()
		}, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// waitOutMailLoginFailure holds a refusal back until mailLoginFailureTime
// has passed since started, or ctx ends.
func (m *Manager) waitOutMailLoginFailure(ctx context.Context, started time.Time) {
	timer := time.NewTimer(m.mailLogin.failureTime - time.Since(started))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}
