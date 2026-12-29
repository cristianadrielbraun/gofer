package auth

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// newMailLoginAccounts adds the mail accounts of newMailLoginManager's
// people: ines's login account and another one, and pavel's. Gofer has the
// right password for all of them.
func newMailLoginAccounts(t *testing.T) (*Manager, *fakeMailLoginAccounts, *Session) {
	t.Helper()
	manager, accounts, administrator := newMailLoginManager(t)
	accounts.savedPassword = mailLoginTestPassword
	accounts.accounts = map[string]MailLogin{}
	for _, login := range []MailLogin{
		{UserID: "ines", AccountID: "ines-mail", Address: "Ines@Example.com", Username: "ines.m"},
		{UserID: "ines", AccountID: "ines-club", Address: "ines@club.example", Username: "ines"},
		{UserID: "pavel", AccountID: "pavel-mail", Address: "Pavel@Example.com", Username: "pavel"},
	} {
		login.Provider, login.IMAPHost, login.IMAPPort, login.IMAPTLSMode = "imap", "mail.example.com", 993, "tls"
		accounts.accounts[login.UserID+" "+login.AccountID] = login
	}
	return manager, accounts, administrator
}

func turnMailLoginOn(t *testing.T, manager *Manager, accounts *fakeMailLoginAccounts, administrator *Session, userID, accountID string) (*MailLoginChange, error) {
	t.Helper()
	return manager.SetAdministratorUserMailLogin(t.Context(), AdministratorMailLoginOptions{
		ActorUserID: "administrator", ActorSessionID: administrator.ID, TargetUserID: userID, AccountID: accountID,
		Reference: accounts.accounts[userID+" "+accountID].Reference(),
	})
}

func turnMailLoginOff(t *testing.T, manager *Manager, administrator *Session, userID string) (*MailLoginChange, error) {
	t.Helper()
	return manager.ClearAdministratorUserMailLogin(t.Context(), AdministratorMailLoginOptions{
		ActorUserID: "administrator", ActorSessionID: administrator.ID, TargetUserID: userID,
	})
}

func mailLoginAddress(t *testing.T, manager *Manager, userID string) string {
	t.Helper()
	login, err := manager.MailLoginOf(t.Context(), userID)
	if err != nil {
		t.Fatal(err)
	}
	if login == nil {
		return ""
	}
	return login.Address
}

func mailLoginAudit(t *testing.T, manager *Manager) []audit.Record {
	t.Helper()
	var records []audit.Record
	for _, action := range []string{"user.mail_login_on", "user.mail_login_off"} {
		page, err := audit.List(t.Context(), manager.db.Read(), audit.Filter{Action: action}, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, page.Records...)
	}
	return records
}

func sessionWorks(t *testing.T, manager *Manager, session *Session) bool {
	t.Helper()
	stored, err := manager.GetSessionByToken(t.Context(), session.Token)
	if err != nil {
		t.Fatal(err)
	}
	return stored != nil
}

func TestAdministratorTurnsALoginAccountOn(t *testing.T) {
	manager, accounts, administrator := newMailLoginAccounts(t)
	if _, err := mailSignIn(t, manager, "pavel@example.com", mailLoginTestPassword); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("sign-in before = %v", err)
	}
	accounts.checked = nil
	change, err := turnMailLoginOn(t, manager, accounts, administrator, "pavel", "pavel-mail")
	if err != nil || change.Address != "Pavel@Example.com" || change.EndedSessions != 0 {
		t.Fatalf("turn on = %+v, %v", change, err)
	}
	if !slices.Equal(accounts.checked, []string{"pavel-mail pavel@mail.example.com"}) {
		t.Fatalf("the saved password was tried at %q", accounts.checked)
	}
	if result, err := mailSignIn(t, manager, "pavel@example.com", mailLoginTestPassword); err != nil || result.Session.UserID != "pavel" {
		t.Fatalf("sign-in after = %+v, %v", result, err)
	}
	records := mailLoginAudit(t, manager)
	if len(records) != 1 || records[0].Action != "user.mail_login_on" || records[0].Target.ID != "pavel" ||
		records[0].Metadata["address"] != "Pavel@Example.com" || records[0].Metadata["server"] != "mail.example.com:993" {
		t.Fatalf("audit = %+v", records)
	}
	var events int
	if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM auth_events WHERE event_type = 'mail_login_on' AND subject_user_id = 'pavel' AND actor_user_id = 'administrator'`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("events = %d, %v", events, err)
	}
	if any, err := manager.AnyMailLogin(t.Context()); err != nil || !any {
		t.Fatalf("anyone signs in with a mail account = %t, %v", any, err)
	}
}

func TestLoginAccountIsNotTurnedOnWhen(t *testing.T) {
	for name, test := range map[string]struct {
		person, account string
		prepare         func(*testing.T, *Manager, *fakeMailLoginAccounts, *Session)
		want            error
		asks            int
	}{
		"the server refuses the saved password": {want: ErrMailLoginRejected, asks: 1,
			prepare: func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts, _ *Session) {
				accounts.savedPassword = "old"
			}},
		"the server doesn't answer": {want: ErrMailLoginServerUnavailable, asks: 1,
			prepare: func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts, _ *Session) {
				accounts.err = errors.New("connection refused")
			}},
		"the account is gone": {account: "removed", want: ErrMailLoginAccountChanged},
		"it's someone else's": {account: "ines-club", want: ErrMailLoginAccountChanged},
		"the address signs someone else in": {want: ErrMailLoginAddressTaken, asks: 1,
			prepare: func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts, _ *Session) {
				login := accounts.accounts["pavel pavel-mail"]
				login.Address = "ines@example.com"
				accounts.accounts["pavel pavel-mail"] = login
			}},
		"their policies leave it out": {want: ErrSignInMethodNotAllowed, asks: 1,
			prepare: func(t *testing.T, manager *Manager, _ *fakeMailLoginAccounts, administrator *Session) {
				insertFederatedIdentityTestPassword(t, manager, "pavel", manager.clock.Now())
				id := signInMethodsPolicy(t, manager, administrator.ID, "Passwords only", policy.SignInPassword)
				if _, err := manager.AssignPolicy(t.Context(), ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: administrator.ID, PolicyID: id,
					Targets: []policy.Target{{Kind: policy.TargetUser, ID: "pavel"}}}); err != nil {
					t.Fatal(err)
				}
			}},
		"they're disabled": {want: ErrMailLoginTargetInvalid,
			prepare: func(t *testing.T, manager *Manager, _ *fakeMailLoginAccounts, _ *Session) {
				execTestSQL(t, manager, `UPDATE users SET status = 'disabled' WHERE id = 'pavel'`)
			}},
		"they're an administrator": {person: "administrator", want: ErrMailLoginTargetInvalid},
		"there's nobody":           {person: "nobody", want: ErrMailLoginTargetInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			manager, accounts, administrator := newMailLoginAccounts(t)
			if test.person == "" {
				test.person = "pavel"
			}
			if test.account == "" {
				test.account = "pavel-mail"
			}
			if test.prepare != nil {
				test.prepare(t, manager, accounts, administrator)
			}
			if _, err := turnMailLoginOn(t, manager, accounts, administrator, test.person, test.account); !errors.Is(err, test.want) {
				t.Fatalf("turn on = %v, want %v", err, test.want)
			}
			if len(accounts.checked) != test.asks {
				t.Fatalf("the mail server was asked %d times, want %d", len(accounts.checked), test.asks)
			}
			if address := mailLoginAddress(t, manager, "pavel"); address != "" || len(mailLoginAudit(t, manager)) != 0 {
				t.Fatalf("login account = %q, audit %+v", address, mailLoginAudit(t, manager))
			}
		})
	}
}

// The administrator decided about the server they were shown.
func TestLoginAccountChangedSinceItWasShownIsRefused(t *testing.T) {
	manager, accounts, administrator := newMailLoginAccounts(t)
	shown := accounts.accounts["pavel pavel-mail"]
	moved := shown
	moved.IMAPHost = "elsewhere.example.net"
	accounts.accounts["pavel pavel-mail"] = moved
	options := AdministratorMailLoginOptions{ActorUserID: "administrator", ActorSessionID: administrator.ID, TargetUserID: "pavel", AccountID: "pavel-mail", Reference: shown.Reference()}
	if _, err := manager.SetAdministratorUserMailLogin(t.Context(), options); !errors.Is(err, ErrMailLoginStale) {
		t.Fatalf("turn on = %v", err)
	}
	if len(accounts.checked) != 0 || mailLoginAddress(t, manager, "pavel") != "" {
		t.Fatalf("the password went to %q", accounts.checked)
	}
}

// Whoever turns a login account on decides where the password of anyone who
// types its address goes, so it takes more than helping people sign in.
func TestWhoMayChangeLoginAccounts(t *testing.T) {
	for name, test := range map[string]struct {
		role    authz.Role
		groups  []string
		on, off bool
	}{
		"super administrator":      {role: authz.RoleSuperAdmin, on: true, off: true},
		"security administrator":   {role: authz.RoleSecurityAdmin, on: true, off: true},
		"user administrator":       {role: authz.RoleUserAdmin, off: true},
		"help desk":                {role: authz.RoleHelpDesk, off: true},
		"auditor":                  {role: authz.RoleAuditor},
		"operator":                 {role: authz.RoleOperator},
		"help desk of their group": {role: authz.RoleHelpDesk, groups: []string{"g-field"}, off: true},
		"help desk of another":     {role: authz.RoleHelpDesk, groups: []string{"g-office"}},
	} {
		t.Run(name, func(t *testing.T) {
			manager, accounts, administrator := newMailLoginAccounts(t)
			for _, group := range []string{"g-field", "g-office"} {
				execTestSQL(t, manager, `INSERT INTO directory_groups (id, name, name_normalized, created_at, updated_at) VALUES (?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, group, group, group)
			}
			execTestSQL(t, manager, `INSERT INTO directory_group_members (group_id, user_id, added_at) VALUES ('g-field', 'ines', CURRENT_TIMESTAMP)`)
			limitAdministrator(t, manager, test.role, test.groups...)
			_, err := turnMailLoginOn(t, manager, accounts, administrator, "ines", "ines-club")
			if (err == nil) != test.on {
				t.Fatalf("turn on = %v, want allowed %t", err, test.on)
			}
			if !test.on && len(accounts.checked) != 0 {
				t.Fatal("someone who may not turn it on had the saved password tried")
			}
			if _, err := turnMailLoginOff(t, manager, administrator, "ines"); (err == nil) != test.off {
				t.Fatalf("turn off = %v, want allowed %t", err, test.off)
			}
		})
	}
	manager, accounts, administrator := newMailLoginAccounts(t)
	execTestSQL(t, manager, `UPDATE sessions SET step_up_at = NULL, step_up_method = '' WHERE id = ?`, administrator.ID)
	if _, err := turnMailLoginOn(t, manager, accounts, administrator, "pavel", "pavel-mail"); !errors.Is(err, ErrRecentStepUpRequired) {
		t.Fatalf("turn on without a recent verification = %v", err)
	}
	if _, err := turnMailLoginOff(t, manager, administrator, "ines"); !errors.Is(err, ErrRecentStepUpRequired) {
		t.Fatalf("turn off without a recent verification = %v", err)
	}
}

func TestLoginAccountChangeEndsOnlyItsOwnSessions(t *testing.T) {
	manager, accounts, administrator := newMailLoginAccounts(t)
	signIn := func() *Session {
		t.Helper()
		result, err := mailSignIn(t, manager, mailLoginAddress(t, manager, "ines"), mailLoginTestPassword)
		if err != nil || result.Session == nil {
			t.Fatalf("sign-in = %+v, %v", result, err)
		}
		return result.Session
	}
	withPassword, err := manager.CreateAuthenticatedSession(t.Context(), "ines", "Browser", AuthenticationMethodPassword, AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	first := signIn()
	// The same account again signs nobody out.
	if change, err := turnMailLoginOn(t, manager, accounts, administrator, "ines", "ines-mail"); err != nil || change.EndedSessions != 0 || !sessionWorks(t, manager, first) {
		t.Fatalf("same account again = %+v, %v", change, err)
	}
	if change, err := turnMailLoginOn(t, manager, accounts, administrator, "ines", "ines-club"); err != nil || change.EndedSessions != 1 || sessionWorks(t, manager, first) {
		t.Fatalf("another account = %+v, %v", change, err)
	}
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("sign-in with the replaced account = %v", err)
	}
	second := signIn()
	// A sign-in still waiting for its code can't finish either.
	insertPolicyTestTOTP(t, manager, "ines", manager.clock.Now())
	waiting, err := mailSignIn(t, manager, "ines@club.example", mailLoginTestPassword)
	if err != nil || waiting.PreAuthChallenge == nil {
		t.Fatalf("sign-in with an authenticator app = %+v, %v", waiting, err)
	}
	// Someone disabled can be cut off too.
	execTestSQL(t, manager, `UPDATE users SET status = 'disabled' WHERE id = 'ines'`)
	change, err := turnMailLoginOff(t, manager, administrator, "ines")
	execTestSQL(t, manager, `UPDATE users SET status = 'active' WHERE id = 'ines'`)
	if err != nil || change.EndedSessions != 1 || change.Address != "ines@club.example" || sessionWorks(t, manager, second) || !sessionWorks(t, manager, withPassword) {
		t.Fatalf("turn off = %+v, %v", change, err)
	}
	if challenge, err := manager.GetActiveMFAChallenge(t.Context(), waiting.PreAuthChallenge.Token, manager.config.BaseURL); err != nil || challenge != nil {
		t.Fatalf("waiting sign-in = %+v, %v", challenge, err)
	}
	if _, err := turnMailLoginOff(t, manager, administrator, "ines"); !errors.Is(err, ErrMailLoginOff) {
		t.Fatalf("turn off twice = %v", err)
	}
}

func TestLoginAccountIsTheOnlyWayIn(t *testing.T) {
	manager, _, administrator := newMailLoginAccounts(t)
	spare := func() bool {
		t.Helper()
		can, err := manager.CanSpareMailLogin(t.Context(), "ines")
		if err != nil {
			t.Fatal(err)
		}
		return can
	}
	if spare() {
		t.Fatal("her only way in can be spared")
	}
	insertPolicyTestPasskey(t, manager, "ines", manager.clock.Now())
	if !spare() {
		t.Fatal("a login account beside a passkey can't be spared")
	}
	// A passkey her policies leave out is no way in.
	id := signInMethodsPolicy(t, manager, administrator.ID, "Mail only", policy.SignInMail)
	if _, err := manager.AssignPolicy(t.Context(), ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: administrator.ID, PolicyID: id,
		Targets: []policy.Target{{Kind: policy.TargetUser, ID: "ines"}}, SignInMethods: SignInMethodsChoice{Confirmed: true}}); err != nil {
		t.Fatal(err)
	}
	if spare() {
		t.Fatal("the only way her policies allow can be spared")
	}
	execTestSQL(t, manager, `UPDATE users SET status = 'disabled' WHERE id = 'ines'`)
	if spare() {
		t.Fatal("someone disabled")
	}
}

// The last passkey can go while a login account that works remains.
func TestLoginAccountCountsAsAWayInWhileItWorks(t *testing.T) {
	manager, accounts, _ := newMailLoginAccounts(t)
	insertPolicyTestPasskey(t, manager, "ines", manager.clock.Now())
	removable := func() bool {
		t.Helper()
		passkeys, err := manager.listPasskeysForUser(t.Context(), "ines")
		if err != nil || len(passkeys) != 1 {
			t.Fatalf("passkeys = %+v, %v", passkeys, err)
		}
		return passkeys[0].CanRemove
	}
	if !removable() {
		t.Fatal("the passkey has to stay beside a login account")
	}
	moved := accounts.accounts["ines ines-mail"]
	moved.IMAPHost = "elsewhere.example.net"
	accounts.accounts["ines ines-mail"] = moved
	if removable() {
		t.Fatal("the last way in can be removed")
	}
	session, err := manager.CreateAuthenticatedSession(t.Context(), "ines", "Browser", AuthenticationMethodPasskey, AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RecordSessionStepUp(t.Context(), "ines", session.ID, AuthenticationMethodPasskey); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RemovePasskey(t.Context(), session.Token, "passkey-ines", "Browser"); !errors.Is(err, ErrLastAuthenticator) {
		t.Fatalf("remove the last way in = %v", err)
	}
}

// Deleting the account someone signs in with ends signing in with it, unless
// that would lock them out.
func TestOwnLoginAccountEndsWithItsAccount(t *testing.T) {
	manager, accounts, _ := newMailLoginAccounts(t)
	signIn := func() *Session {
		t.Helper()
		result, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword)
		if err != nil || result.Session == nil {
			t.Fatalf("sign-in = %+v, %v", result, err)
		}
		return result.Session
	}
	current, elsewhere := signIn(), signIn()
	if err := manager.RemoveOwnMailLogin(t.Context(), "ines", "ines-mail", current.ID); !errors.Is(err, ErrLastAuthenticator) {
		t.Fatalf("remove her only way in = %v", err)
	}
	if err := manager.RemoveOwnMailLogin(t.Context(), "ines", "ines-club", current.ID); err != nil {
		t.Fatalf("remove another account = %v", err)
	}
	insertPolicyTestPasskey(t, manager, "ines", manager.clock.Now())
	// An account that can't be read may still sign her in.
	accounts.readErr = errors.New("database is busy")
	if err := manager.RemoveOwnMailLogin(t.Context(), "ines", "ines-mail", current.ID); err == nil {
		t.Fatal("an account that can't be read was removed")
	}
	accounts.readErr = nil
	if mailLoginAddress(t, manager, "ines") == "" || !sessionWorks(t, manager, elsewhere) {
		t.Fatal("a refused removal changed something")
	}
	if err := manager.RemoveOwnMailLogin(t.Context(), "ines", "ines-mail", current.ID); err != nil {
		t.Fatal(err)
	}
	if address := mailLoginAddress(t, manager, "ines"); address != "" || !sessionWorks(t, manager, current) || sessionWorks(t, manager, elsewhere) {
		t.Fatalf("after removing: address %q, this session %t, the other %t", address, sessionWorks(t, manager, current), sessionWorks(t, manager, elsewhere))
	}
	var events int
	if err := manager.db.Read().QueryRow(`SELECT COUNT(*) FROM auth_events WHERE event_type = 'mail_login_off' AND subject_user_id = 'ines' AND actor_user_id = 'ines'`).Scan(&events); err != nil || events != 1 {
		t.Fatalf("events = %d, %v", events, err)
	}
}

// One that no longer signs her in is no reason to keep the account.
func TestChangedLoginAccountCanBeDeleted(t *testing.T) {
	manager, accounts, _ := newMailLoginAccounts(t)
	moved := accounts.accounts["ines ines-mail"]
	moved.IMAPHost = "elsewhere.example.net"
	accounts.accounts["ines ines-mail"] = moved
	if err := manager.RemoveOwnMailLogin(t.Context(), "ines", "ines-mail", ""); err != nil {
		t.Fatal(err)
	}
	if address := mailLoginAddress(t, manager, "ines"); address != "" {
		t.Fatalf("login account left = %q", address)
	}
}

func TestPasswordResetIsAskedForByLoginAddress(t *testing.T) {
	manager, _, _ := newMailLoginAccounts(t)
	for index, identifier := range []string{" INES@example.com ", "pavel@example.com"} {
		if err := manager.RequestPasswordReset(t.Context(), PasswordResetRequestOptions{Identifier: identifier, Source: "198.51.100.6" + string(rune('0'+index)), UserAgent: "Browser"}); err != nil {
			t.Fatal(err)
		}
	}
	var asked []string
	rows, err := manager.db.Read().Query(`SELECT id FROM users WHERE password_reset_requested_at IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		asked = append(asked, id)
	}
	if strings.Join(asked, " ") != "ines" {
		t.Fatalf("resets asked for = %q", asked)
	}
}

func TestReferenceNamesTheWholeLogin(t *testing.T) {
	login := MailLogin{UserID: "ines", AccountID: "a", Address: "ines@example.com", Provider: "imap", Username: "ines", IMAPHost: "mail.example.com", IMAPPort: 993, IMAPTLSMode: "tls"}
	seen := map[string]bool{login.Reference(): true}
	for _, change := range []func(*MailLogin){
		func(l *MailLogin) { l.AccountID = "b" }, func(l *MailLogin) { l.Address = "other@example.com" }, func(l *MailLogin) { l.Username = "other" },
		func(l *MailLogin) { l.IMAPHost = "other.example.com" }, func(l *MailLogin) { l.IMAPPort = 143 }, func(l *MailLogin) { l.IMAPTLSMode = "plaintext" },
		func(l *MailLogin) { l.JMAPSessionURL = "https://mail.example.com/jmap" },
	} {
		changed := login
		change(&changed)
		if seen[changed.Reference()] {
			t.Fatalf("same reference for %+v", changed)
		}
		seen[changed.Reference()] = true
	}
}
