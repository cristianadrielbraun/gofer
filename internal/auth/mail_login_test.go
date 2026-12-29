package auth

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

const mailLoginTestPassword = "the mailbox password"

// fakeMailLoginAccounts is a mail server that knows one password, or fails
// with err, and remembers what it was asked and told to save.
type fakeMailLoginAccounts struct {
	mu      sync.Mutex
	err     error
	checked []string
	saved   []string
	// during runs while the server is being asked.
	during  func()
	saveErr error
	// accounts are people's mail accounts, by "user account", and
	// savedPassword the one Gofer has for all of them.
	accounts      map[string]MailLogin
	savedPassword string
	// readErr is why the accounts can't be read.
	readErr error
	// created are the accounts added at a first sign-in, and createErr why
	// they can't be.
	created   []string
	createErr error
	// owner has the mailbox of whoever is new, and ownerErr is why that can't
	// be found out. addresses are of every person's mail accounts.
	owner     string
	ownerErr  error
	addresses []string
}

func (f *fakeMailLoginAccounts) MailboxOwner(context.Context, MailLogin) (string, error) {
	return f.owner, f.ownerErr
}

func (f *fakeMailLoginAccounts) MailAddresses(context.Context, string) ([]string, error) {
	return f.addresses, nil
}

func (f *fakeMailLoginAccounts) CheckNewMailLogin(ctx context.Context, login NewMailLogin, password string) (MailLogin, error) {
	found := MailLogin{UserID: login.UserID, Address: login.Address, Provider: login.Server.Provider, Username: login.Server.Username(login.Address),
		IMAPHost: login.Server.IMAPHost, IMAPPort: login.Server.IMAPPort, IMAPTLSMode: login.Server.IMAPTLSMode, JMAPSessionURL: login.Server.JMAPSessionURL}
	return found, f.CheckMailLogin(ctx, found, password)
}

func (f *fakeMailLoginAccounts) CreateMailLoginAccount(_ context.Context, login NewMailLogin, found MailLogin, _ string) (MailLogin, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createErr != nil {
		return MailLogin{}, f.createErr
	}
	f.created = append(f.created, login.Name+" "+found.Username+"@"+found.IMAPHost)
	// Someone new was no person yet when the server was asked.
	found.UserID, found.AccountID = login.UserID, login.UserID+"-new"
	return found, nil
}

func (f *fakeMailLoginAccounts) CheckMailLogin(_ context.Context, login MailLogin, password string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checked = append(f.checked, login.AccountID+" "+login.Username+"@"+login.IMAPHost)
	if f.during != nil {
		f.during()
	}
	if f.err != nil {
		return f.err
	}
	if password != mailLoginTestPassword {
		return ErrMailLoginRejected
	}
	return nil
}

func (f *fakeMailLoginAccounts) ReadMailLogin(_ context.Context, userID, accountID string) (MailLogin, error) {
	login, ok := f.accounts[userID+" "+accountID]
	if !ok {
		return MailLogin{}, ErrMailLoginAccountChanged
	}
	return login, nil
}

func (f *fakeMailLoginAccounts) CurrentMailLogin(_ context.Context, login MailLogin) (MailLogin, error) {
	if f.readErr != nil {
		return MailLogin{}, f.readErr
	}
	if f.accounts == nil {
		return login, nil
	}
	current, ok := f.accounts[login.UserID+" "+login.AccountID]
	if !ok {
		return MailLogin{}, ErrMailLoginAccountChanged
	}
	return current, nil
}

func (f *fakeMailLoginAccounts) CheckSavedMailLogin(ctx context.Context, login MailLogin) error {
	return f.CheckMailLogin(ctx, login, f.savedPassword)
}

func (f *fakeMailLoginAccounts) SaveMailLoginPassword(_ context.Context, login MailLogin, password string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, login.AccountID+" "+password)
	return f.saveErr
}

// newMailLoginManager has ines, who also signs in as ines@example.com, and
// pavel, who has no login account. Refusals don't take their time.
func newMailLoginManager(t *testing.T) (*Manager, *fakeMailLoginAccounts, *Session) {
	t.Helper()
	manager, administrator := newGroupsManager(t)
	accounts := &fakeMailLoginAccounts{}
	if err := manager.SetMailLoginAccounts(accounts); err != nil {
		t.Fatal(err)
	}
	manager.mailLogin.failureTime = 0
	execTestSQL(t, manager, `INSERT INTO mail_logins (user_id, account_id, address, address_normalized, provider, username, imap_host, imap_port, imap_tls_mode)
		VALUES ('ines', 'ines-mail', 'Ines@Example.com', 'ines@example.com', 'imap', 'ines.m', 'mail.example.com', 993, 'tls')`)
	return manager, accounts, administrator
}

func execTestSQL(t *testing.T, manager *Manager, query string, args ...any) {
	t.Helper()
	if _, err := manager.db.Write().ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func mailSignIn(t *testing.T, manager *Manager, address, password string) (*PrimaryAuthenticationResult, error) {
	t.Helper()
	return manager.AuthenticateMailLogin(t.Context(), MailLoginOptions{Address: address, Password: password, Source: "198.51.100.40", UserAgent: "Browser"})
}

// mailLoginEvents are the reasons of the failed mail account sign-ins, each
// with whose account it was.
func mailLoginEvents(t *testing.T, manager *Manager) []string {
	t.Helper()
	rows, err := manager.db.Read().QueryContext(t.Context(), `
		SELECT COALESCE(subject_user_id, '-') || ' ' || reason FROM auth_events
		WHERE event_type = 'login_failed' AND json_extract(metadata_json, '$.method') = 'mail_password' ORDER BY rowid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return events
}

func TestMailAccountSignsItsOwnerIn(t *testing.T) {
	manager, accounts, _ := newMailLoginManager(t)
	if _, err := mailSignIn(t, manager, "ines@example.com", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password = %v", err)
	}
	result, err := mailSignIn(t, manager, "  INES@example.COM ", mailLoginTestPassword)
	if err != nil || result.Session == nil || result.PreAuthChallenge != nil {
		t.Fatalf("sign-in = %#v, %v", result, err)
	}
	stored, err := manager.GetSessionByToken(t.Context(), result.Session.Token)
	if err != nil || stored == nil || stored.UserID != "ines" || stored.AuthenticationMethod != AuthenticationMethodMailPassword ||
		stored.AssuranceLevel != AssuranceLevelSingleFactor || stored.StepUpMethod != AuthenticationMethodMailPassword {
		t.Fatalf("session = %#v, %v", stored, err)
	}
	if !slices.Equal(accounts.checked, []string{"ines-mail ines.m@mail.example.com", "ines-mail ines.m@mail.example.com"}) {
		t.Fatalf("the mail server was asked %q", accounts.checked)
	}
	if !slices.Equal(accounts.saved, []string{"ines-mail " + mailLoginTestPassword}) {
		t.Fatalf("saved = %q", accounts.saved)
	}
	var used bool
	if err := manager.db.Read().QueryRow(`SELECT last_used_at IS NOT NULL FROM mail_logins WHERE user_id = 'ines'`).Scan(&used); err != nil || !used {
		t.Fatalf("last use recorded = %t, %v", used, err)
	}
	// Signing in doesn't depend on the password being saved.
	accounts.saveErr = errors.New("no room")
	if result, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err != nil || result.Session == nil {
		t.Fatalf("sign-in when the password can't be saved = %#v, %v", result, err)
	}
}

// Whatever the reason, a refused sign-in has the same answer, and only the
// person's own activity says which it was.
func TestRefusedMailAccountSignInsLookTheSame(t *testing.T) {
	type refusal struct {
		name     string
		address  string
		password string
		prepare  func(*testing.T, *Manager, *fakeMailLoginAccounts)
		event    string
		asks     int
	}
	for _, test := range []refusal{
		{name: "an address nobody signs in with", address: "nobody@example.com", event: "- invalid_credentials"},
		{name: "no password", address: "ines@example.com", password: "-", event: "- invalid_credentials"},
		{name: "a wrong password", address: "ines@example.com", password: "wrong", event: "ines invalid_credentials", asks: 1},
		{name: "someone disabled", address: "ines@example.com", event: "ines user_inactive",
			prepare: func(t *testing.T, manager *Manager, _ *fakeMailLoginAccounts) {
				execTestSQL(t, manager, `UPDATE users SET status = 'disabled' WHERE id = 'ines'`)
			}},
		{name: "someone disabled meanwhile", address: "ines@example.com", event: "ines user_inactive", asks: 1,
			prepare: func(t *testing.T, manager *Manager, accounts *fakeMailLoginAccounts) {
				accounts.during = func() { execTestSQL(t, manager, `UPDATE users SET status = 'disabled' WHERE id = 'ines'`) }
			}},
		{name: "an account on another server", address: "ines@example.com", event: "ines mail_account_changed", asks: 1,
			prepare: func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts) {
				accounts.err = ErrMailLoginAccountChanged
			}},
		{name: "a login account turned off meanwhile", address: "ines@example.com", event: "ines mail_account_changed", asks: 1,
			prepare: func(t *testing.T, manager *Manager, accounts *fakeMailLoginAccounts) {
				accounts.during = func() { execTestSQL(t, manager, `DELETE FROM mail_logins`) }
			}},
		{name: "a server that doesn't answer", address: "ines@example.com", event: "ines mail_server_unavailable", asks: 1,
			prepare: func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts) {
				accounts.err = errors.New("connection refused")
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, accounts, _ := newMailLoginManager(t)
			if test.prepare != nil {
				test.prepare(t, manager, accounts)
			}
			password := mailLoginTestPassword
			switch test.password {
			case "":
			case "-":
				password = ""
			default:
				password = test.password
			}
			result, err := mailSignIn(t, manager, test.address, password)
			if result != nil || err != ErrInvalidCredentials {
				t.Fatalf("sign-in = %#v, %v; want only %v", result, err, ErrInvalidCredentials)
			}
			if events := mailLoginEvents(t, manager); !slices.Equal(events, []string{test.event}) {
				t.Fatalf("events = %q, want %q", events, test.event)
			}
			if len(accounts.checked) != test.asks || len(accounts.saved) != 0 {
				t.Fatalf("the mail server was asked %d times, want %d; saved %q", len(accounts.checked), test.asks, accounts.saved)
			}
			var sessions int
			if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM sessions WHERE user_id = 'ines'`).Scan(&sessions); err != nil || sessions != 0 {
				t.Fatalf("sessions = %d, %v", sessions, err)
			}
		})
	}
}

// The answer takes its time for an address nobody has too, so it doesn't
// tell which ones exist, and once too many were wrong as well.
func TestRefusedMailAccountSignInsTakeAsLong(t *testing.T) {
	manager, _, _ := newMailLoginManager(t)
	manager.mailLogin.failureTime = 60 * time.Millisecond
	for attempt := range loginThrottlePolicies[loginThrottleBucketIdentifier].delayStartsAt {
		started := time.Now()
		_, err := mailSignIn(t, manager, "nobody@example.com", mailLoginTestPassword)
		if err == nil || time.Since(started) < manager.mailLogin.failureTime {
			t.Fatalf("refusal %d = %v after %v", attempt+1, err, time.Since(started))
		}
	}
	started := time.Now()
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err != nil {
		t.Fatal(err)
	}
	// Someone who gives up doesn't keep the answer waiting.
	manager.mailLogin.failureTime = time.Minute
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := manager.AuthenticateMailLogin(ctx, MailLoginOptions{Address: "ines@example.com", Password: "wrong", Source: "198.51.100.41"}); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("sign-in of someone who left = %v", err)
	}
	if took := time.Since(started); took > 30*time.Second {
		t.Fatalf("both took %v", took)
	}
	// Their wrong password counted all the same.
	if events := mailLoginEvents(t, manager); events[len(events)-1] != "ines invalid_credentials" {
		t.Fatalf("events = %q", events)
	}
}

func TestWrongMailAccountPasswordsHaveToWait(t *testing.T) {
	manager, accounts, _ := newMailLoginManager(t)
	limit := int(loginThrottlePolicies[loginThrottleBucketIdentifier].delayStartsAt)
	// Many at once don't get more tries: they take turns, and count.
	var group sync.WaitGroup
	for range limit * 4 {
		group.Go(func() { _, _ = mailSignIn(t, manager, "ines@example.com", "wrong") })
	}
	group.Wait()
	if len(accounts.checked) != limit {
		t.Fatalf("the mail server was asked %d times, want %d", len(accounts.checked), limit)
	}
	var throttled *LoginThrottleError
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); !errors.As(err, &throttled) {
		t.Fatalf("right password while waiting = %v", err)
	}
	if len(accounts.checked) != limit {
		t.Fatal("the mail server was asked while waiting")
	}
	if len(manager.mailLogin.checking) != 0 {
		t.Fatalf("turns left behind = %d", len(manager.mailLogin.checking))
	}
	// Her Gofer password has its own count.
	if decision, err := manager.CheckLoginThrottle(t.Context(), "ines", "198.51.100.40"); err != nil || decision.Throttled {
		t.Fatalf("username sign-in = %#v, %v", decision, err)
	}
	clock := manager.clock.(*fixedClock)
	clock.now = clock.now.Add(time.Hour)
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err != nil {
		t.Fatalf("after waiting = %v", err)
	}
	// That cleared the count for the address.
	if _, err := mailSignIn(t, manager, "ines@example.com", "wrong"); err != ErrInvalidCredentials {
		t.Fatalf("first wrong one after signing in = %v", err)
	}
}

func TestMailServerOutageLocksNobodyOut(t *testing.T) {
	manager, accounts, _ := newMailLoginManager(t)
	accounts.err = errors.New("connection refused")
	for range 30 {
		if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err != ErrInvalidCredentials {
			t.Fatalf("during the outage = %v", err)
		}
	}
	accounts.err = nil
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err != nil {
		t.Fatalf("after the outage = %v", err)
	}
}

func TestMailAccountSignInFollowsPoliciesAndTwoFactor(t *testing.T) {
	manager, _, administrator := newMailLoginManager(t)
	insertPolicyTestTOTP(t, manager, "ines", manager.clock.Now())
	result, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword)
	if err != nil || result.Session != nil || result.PreAuthChallenge == nil || result.MFAEnrollmentRequired {
		t.Fatalf("sign-in with an authenticator app = %#v, %v", result, err)
	}
	factors, err := manager.GetMFAContinuationFactors(t.Context(), result.PreAuthChallenge.Token, manager.config.BaseURL)
	if err != nil || factors.PrimaryMethod != AuthenticationMethodMailPassword || !factors.HasTOTP {
		t.Fatalf("second step = %#v, %v", factors, err)
	}

	// Ines has only her login account, so leaving it out leaves her no way.
	passwords := signInMethodsPolicy(t, manager, administrator.ID, "Passwords only", policy.SignInPassword)
	assign := ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: administrator.ID, PolicyID: passwords,
		Targets: []policy.Target{{Kind: policy.TargetUser, ID: "ines"}}}
	_, err = manager.AssignPolicy(t.Context(), assign)
	var waiting *SignInMethodsConfirmationError
	if !errors.As(err, &waiting) || waiting.Preview.BlockedTotal != 1 || waiting.Preview.Blocked[0].Username != "ines" {
		t.Fatalf("unconfirmed assignment = %v", err)
	}
	assign.SignInMethods = SignInMethodsChoice{Confirmed: true}
	if _, err := manager.AssignPolicy(t.Context(), assign); err != nil {
		t.Fatal(err)
	}
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); !errors.Is(err, ErrSignInMethodNotAllowed) {
		t.Fatalf("sign-in the policy leaves out = %v", err)
	}
	if _, err := mailSignIn(t, manager, "ines@example.com", "wrong"); err != ErrInvalidCredentials {
		t.Fatalf("wrong password the policy leaves out = %v", err)
	}
	page, err := manager.ListAdministratorUserPage(t.Context(), "administrator", administrator.ID, AdministratorUserQuery{Attention: AdministratorUserAttentionCantSignIn})
	if err != nil || len(page.Users) != 1 || page.Users[0].Username != "ines" {
		t.Fatalf("people who can't sign in = %#v, %v", page, err)
	}
}

func TestLoginAccountAddressFindsThePasskey(t *testing.T) {
	manager, _, _ := newMailLoginManager(t)
	now := manager.clock.Now()
	for _, person := range []string{"ines", "pavel"} {
		insertPolicyTestPasskey(t, manager, person, now)
	}
	insertPasskeyUserHandle(t, manager, "ines", now)
	for identifier, want := range map[string]bool{"ines": true, "INES@example.com": true, "pavel@example.com": false, "@": false} {
		offered, err := manager.HasPasskeyLogin(t.Context(), identifier, "https://gofer.example", "198.51.100.42")
		if err != nil || offered != want {
			t.Errorf("passkey offered for %q = %t, %v; want %t", identifier, offered, err, want)
		}
	}
}

func TestMailAccountSignInIsForManagedServers(t *testing.T) {
	manager := newDeterministicManager(t, &fixedClock{now: time.Now()}, secureTokenGenerator{})
	if manager.HasMailLogin() {
		t.Fatal("offered without mail accounts")
	}
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err == nil || errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("sign-in without mail accounts = %v", err)
	}
	manager.config.Mode = ModePersonal
	if err := manager.SetMailLoginAccounts(&fakeMailLoginAccounts{}); err == nil {
		t.Fatal("a personal server took it")
	}
}
