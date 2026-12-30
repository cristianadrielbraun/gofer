package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// verifiedSession is a session of userID's in which they just verified it's
// them.
func verifiedSession(t *testing.T, manager *Manager, userID string) *Session {
	t.Helper()
	session, err := manager.CreateAuthenticatedSession(t.Context(), userID, "Browser", AuthenticationMethodPassword, AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	if recorded, err := manager.RecordSessionStepUp(t.Context(), userID, session.ID, AuthenticationMethodPassword); err != nil || !recorded {
		t.Fatalf("verify = %t, %v", recorded, err)
	}
	return session
}

func turnOwnMailLoginOn(t *testing.T, manager *Manager, accounts *fakeMailLoginAccounts, session *Session, accountID string) (*MailLoginChange, error) {
	t.Helper()
	return manager.TurnOnOwnMailLogin(t.Context(), session.Token, accountID, accounts.accounts[session.UserID+" "+accountID].Reference())
}

func ownMailLoginEvents(t *testing.T, manager *Manager, kind AuthEventType, userID string) int {
	t.Helper()
	return countTestRows(t, manager, `SELECT COUNT(*) FROM auth_events WHERE event_type = ? AND subject_user_id = ?2 AND actor_user_id = ?2 AND reason = ?3`,
		kind, userID, AuthEventReasonUserAction)
}

func TestPersonTurnsTheirOwnLoginAccountOnAndOff(t *testing.T) {
	manager, accounts, administrator := newMailLoginAccounts(t)
	approveMailServer(t, manager, administrator, approvedTestServer())
	session := verifiedSession(t, manager, "pavel")
	change, err := turnOwnMailLoginOn(t, manager, accounts, session, "pavel-mail")
	if err != nil || change.Address != "Pavel@Example.com" {
		t.Fatalf("turn on = %+v, %v", change, err)
	}
	result, err := mailSignIn(t, manager, "pavel@example.com", mailLoginTestPassword)
	if err != nil || result.Session.UserID != "pavel" {
		t.Fatalf("sign-in after = %+v, %v", result, err)
	}
	if events := ownMailLoginEvents(t, manager, AuthEventMailLoginOn, "pavel"); events != 1 {
		t.Fatalf("turned on in the activity %d times", events)
	}

	// Without another way in he can't turn it off.
	if err := manager.TurnOffOwnMailLogin(t.Context(), session.Token, "pavel-mail"); !errors.Is(err, ErrLastAuthenticator) {
		t.Fatalf("turn the only way in off = %v", err)
	}
	insertPolicyTestPasskey(t, manager, "pavel", manager.clock.Now())
	if err := manager.TurnOffOwnMailLogin(t.Context(), session.Token, "another"); !errors.Is(err, ErrMailLoginOff) {
		t.Fatalf("turn an account off that isn't his login account = %v", err)
	}
	if mailLoginAddress(t, manager, "pavel") == "" || !sessionWorks(t, manager, result.Session) {
		t.Fatal("a refusal changed something")
	}
	if err := manager.TurnOffOwnMailLogin(t.Context(), session.Token, "pavel-mail"); err != nil {
		t.Fatal(err)
	}
	if address := mailLoginAddress(t, manager, "pavel"); address != "" || !sessionWorks(t, manager, session) || sessionWorks(t, manager, result.Session) {
		t.Fatalf("after turning it off: address %q, this session %t, the one it began %t", address, sessionWorks(t, manager, session), sessionWorks(t, manager, result.Session))
	}
	if events := ownMailLoginEvents(t, manager, AuthEventMailLoginOff, "pavel"); events != 1 {
		t.Fatalf("turned off in the activity %d times", events)
	}
	if err := manager.TurnOffOwnMailLogin(t.Context(), session.Token, "pavel-mail"); !errors.Is(err, ErrMailLoginOff) {
		t.Fatalf("turn off twice = %v", err)
	}
}

func TestOwnLoginAccountIsNotTurnedOnWhen(t *testing.T) {
	change := func(edit func(*MailLogin)) func(*testing.T, *Manager, *fakeMailLoginAccounts, *Session) {
		return func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts, _ *Session) {
			login := accounts.accounts["pavel pavel-mail"]
			edit(&login)
			accounts.accounts["pavel pavel-mail"] = login
		}
	}
	sql := func(statement string) func(*testing.T, *Manager, *fakeMailLoginAccounts, *Session) {
		return func(t *testing.T, manager *Manager, _ *fakeMailLoginAccounts, _ *Session) {
			execTestSQL(t, manager, statement)
		}
	}
	for name, test := range map[string]struct {
		account   string
		reference string
		prepare   func(*testing.T, *Manager, *fakeMailLoginAccounts, *Session)
		want      error
		asks      int
	}{
		"no server is approved for the address": {want: ErrMailLoginNotApproved, prepare: sql(`DELETE FROM mail_login_servers`)},
		"it's on another server":                {want: ErrMailLoginNotApproved, prepare: change(func(l *MailLogin) { l.IMAPHost = "mail.example.net" })},
		"the connection isn't encrypted":        {want: ErrMailLoginNotApproved, prepare: change(func(l *MailLogin) { l.IMAPTLSMode = "plaintext" })},
		// Pavel calls his own mailbox sam@example.com: the name in an account
		// is his to write, and only the username is checked by the server.
		"the address is someone else's":       {want: ErrMailLoginNotApproved, prepare: change(func(l *MailLogin) { l.Address = "sam@example.com" })},
		"the account is someone else's":       {account: "ines-club", want: ErrMailLoginAccountChanged},
		"the account changed since":           {reference: "old", want: ErrMailLoginStale},
		"the address signs someone else in":   {want: ErrMailLoginAddressTaken, asks: 1, prepare: sql(`UPDATE mail_logins SET address_normalized = 'pavel@example.com'`)},
		"someone else waits with the address": {want: ErrMailLoginAddressTaken, asks: 1, prepare: sql(`INSERT INTO mail_login_setups (user_id, address, address_normalized, created_at) VALUES ('ines', 'pavel@example.com', 'pavel@example.com', CURRENT_TIMESTAMP)`)},
		"the server refuses the password": {want: ErrMailLoginRejected, asks: 1, prepare: func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts, _ *Session) {
			accounts.savedPassword = "old"
		}},
		"the server doesn't answer": {want: ErrMailLoginServerUnavailable, asks: 1, prepare: func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts, _ *Session) {
			accounts.err = errors.New("connection refused")
		}},
		"the approval ends in the meantime": {want: ErrMailLoginNotApproved, asks: 1,
			prepare: func(t *testing.T, manager *Manager, accounts *fakeMailLoginAccounts, _ *Session) {
				accounts.during = func() { execTestSQL(t, manager, `DELETE FROM mail_login_servers`) }
			}},
		"his policies leave it out": {want: ErrSignInMethodNotAllowed, asks: 1,
			prepare: func(t *testing.T, manager *Manager, _ *fakeMailLoginAccounts, administrator *Session) {
				insertFederatedIdentityTestPassword(t, manager, "pavel", manager.clock.Now())
				id := signInMethodsPolicy(t, manager, administrator.ID, "Passwords only", policy.SignInPassword)
				if _, err := manager.AssignPolicy(t.Context(), ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: administrator.ID, PolicyID: id,
					Targets: []policy.Target{{Kind: policy.TargetUser, ID: "pavel"}}}); err != nil {
					t.Fatal(err)
				}
			}},
		"he's disabled in the meantime": {want: ErrSecuritySessionInvalid, asks: 1,
			prepare: func(t *testing.T, manager *Manager, accounts *fakeMailLoginAccounts, _ *Session) {
				accounts.during = func() { execTestSQL(t, manager, `UPDATE users SET status = 'disabled' WHERE id = 'pavel'`) }
			}},
	} {
		t.Run(name, func(t *testing.T) {
			manager, accounts, administrator := newMailLoginAccounts(t)
			approveMailServer(t, manager, administrator, approvedTestServer())
			if test.prepare != nil {
				test.prepare(t, manager, accounts, administrator)
			}
			session := verifiedSession(t, manager, "pavel")
			if test.account == "" {
				test.account = "pavel-mail"
			}
			if test.reference == "" {
				test.reference = accounts.accounts["pavel "+test.account].Reference()
			}
			if _, err := manager.TurnOnOwnMailLogin(t.Context(), session.Token, test.account, test.reference); !errors.Is(err, test.want) {
				t.Fatalf("turn on = %v, want %v", err, test.want)
			}
			if len(accounts.checked) != test.asks {
				t.Fatalf("the mail server was asked %d times, want %d", len(accounts.checked), test.asks)
			}
			if address := mailLoginAddress(t, manager, "pavel"); address != "" || ownMailLoginEvents(t, manager, AuthEventMailLoginOn, "pavel") != 0 {
				t.Fatalf("login account = %q", address)
			}
		})
	}
}

// Changing how someone signs in takes more than an open browser.
func TestOwnLoginAccountTakesARecentVerification(t *testing.T) {
	manager, accounts, administrator := newMailLoginAccounts(t)
	approveMailServer(t, manager, administrator, approvedTestServer())
	insertPolicyTestPasskey(t, manager, "ines", manager.clock.Now())
	old := manager.clock.Now().UTC().Add(-time.Hour)
	for _, userID := range []string{"pavel", "ines"} {
		session := verifiedSession(t, manager, userID)
		execTestSQL(t, manager, `UPDATE sessions SET step_up_at = ? WHERE id = ?`, old, session.ID)
		if _, err := turnOwnMailLoginOn(t, manager, accounts, session, userID+"-mail"); !errors.Is(err, ErrRecentStepUpRequired) {
			t.Fatalf("%s turns it on = %v", userID, err)
		}
		if err := manager.TurnOffOwnMailLogin(t.Context(), session.Token, userID+"-mail"); !errors.Is(err, ErrRecentStepUpRequired) {
			t.Fatalf("%s turns it off = %v", userID, err)
		}
	}
	if _, err := manager.TurnOnOwnMailLogin(t.Context(), "nothing", "pavel-mail", ""); !errors.Is(err, ErrSecuritySessionInvalid) {
		t.Fatalf("without a session = %v", err)
	}
	if len(accounts.checked) != 0 || mailLoginAddress(t, manager, "pavel") != "" || mailLoginAddress(t, manager, "ines") == "" {
		t.Fatalf("asked %q", accounts.checked)
	}
}

func TestOwnLoginAccountReplacesTheOther(t *testing.T) {
	manager, accounts, administrator := newMailLoginAccounts(t)
	server := approvedTestServer()
	server.Domain = "club.example"
	approveMailServer(t, manager, administrator, server)
	signIn := func() *Session {
		t.Helper()
		result, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword)
		if err != nil {
			t.Fatal(err)
		}
		return result.Session
	}
	// She does it in a session that began with the account it replaces.
	current, elsewhere := signIn(), signIn()
	change, err := turnOwnMailLoginOn(t, manager, accounts, current, "ines-club")
	if err != nil || change.EndedSessions != 1 || !sessionWorks(t, manager, current) || sessionWorks(t, manager, elsewhere) {
		t.Fatalf("replace = %+v, %v, this session %t, the other %t", change, err, sessionWorks(t, manager, current), sessionWorks(t, manager, elsewhere))
	}
	if address := mailLoginAddress(t, manager, "ines"); address != "ines@club.example" {
		t.Fatalf("login account = %q", address)
	}
}

// An administrator who doesn't want someone to have one leaves it out of
// their policy; turning it off alone doesn't forbid it.
func TestPersonTurnsLoginAccountOnAgainAfterAnAdministrator(t *testing.T) {
	manager, accounts, administrator := newMailLoginAccounts(t)
	server := approvedTestServer()
	approveMailServer(t, manager, administrator, server)
	if _, err := turnMailLoginOn(t, manager, accounts, administrator, "pavel", "pavel-mail"); err != nil {
		t.Fatal(err)
	}
	if _, err := turnMailLoginOff(t, manager, administrator, "pavel"); err != nil {
		t.Fatal(err)
	}
	if _, err := turnOwnMailLoginOn(t, manager, accounts, verifiedSession(t, manager, "pavel"), "pavel-mail"); err != nil {
		t.Fatal(err)
	}
	if address := mailLoginAddress(t, manager, "pavel"); address != "Pavel@Example.com" {
		t.Fatalf("login account = %q", address)
	}
}
