package auth

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// newMailLoginSetups is newMailLoginAccounts with a mail server approved for
// example.com.
func newMailLoginSetups(t *testing.T) (*Manager, *fakeMailLoginAccounts, *Session) {
	t.Helper()
	manager, accounts, administrator := newMailLoginAccounts(t)
	approveMailServer(t, manager, administrator, approvedTestServer())
	return manager, accounts, administrator
}

func inviteWithMail(t *testing.T, manager *Manager, administrator *Session, address string) (*AdministratorUserInvitation, error) {
	t.Helper()
	return manager.CreateAdministratorUserInvitation(t.Context(), CreateAdministratorUserInvitationOptions{
		ActorUserID: "administrator", ActorSessionID: administrator.ID, Name: "Dana Ruiz", Username: "dana",
		WithMailAccount: true, MailAddress: address,
	})
}

// defaultPolicyForTest sets a setting of the Default policy to raw, as JSON.
func defaultPolicyForTest(t *testing.T, manager *Manager, key, raw string) {
	t.Helper()
	setPolicyValue(t, manager, policy.DefaultID, key, raw)
}

func setUpDana(t *testing.T, manager *Manager, administrator *Session) string {
	t.Helper()
	invitation, err := inviteWithMail(t, manager, administrator, "Dana@Example.com")
	if err != nil {
		t.Fatal(err)
	}
	return invitation.User.ID
}

func personSummary(t *testing.T, manager *Manager, administrator *Session, userID string) AdministratorUserSummary {
	t.Helper()
	people, err := manager.ListAdministratorUsersForSession(t.Context(), "administrator", administrator.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, person := range people {
		if person.ID == userID {
			return person
		}
	}
	t.Fatalf("%s isn't among the people", userID)
	return AdministratorUserSummary{}
}

func countTestRows(t *testing.T, manager *Manager, query string, args ...any) int {
	t.Helper()
	var count int
	if err := manager.db.Read().QueryRowContext(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func setupFieldError(err error) string {
	var invalid *AdministratorUserInvitationValidationError
	if !errors.As(err, &invalid) {
		return ""
	}
	return invalid.Fields["address"]
}

func TestInvitingSomeoneWithTheirMailAccountMakesNoToken(t *testing.T) {
	manager, accounts, administrator := newMailLoginSetups(t)
	invitation, err := inviteWithMail(t, manager, administrator, " Dana@Example.com ")
	if err != nil {
		t.Fatal(err)
	}
	if invitation.MailAddress != "Dana@Example.com" || invitation.Token != (EnrollmentToken{}) {
		t.Fatalf("invitation = %#v", invitation)
	}
	if tokens := countTestRows(t, manager, `SELECT COUNT(*) FROM user_enrollment_tokens`); tokens != 0 {
		t.Fatalf("tokens = %d", tokens)
	}
	person := personSummary(t, manager, administrator, invitation.User.ID)
	if person.Status != UserStatusPending || person.InvitationState != AdministratorUserInvitationMail ||
		person.MailSetupAddress != "Dana@Example.com" || person.MailSetupAt == nil || person.InvitationExpiresAt != nil || person.CantSignIn {
		t.Fatalf("person = %#v", person)
	}
	page, err := audit.List(t.Context(), manager.db.Read(), audit.Filter{Action: "user.invited_with_mail"}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Records[0].Metadata["address"] != "Dana@Example.com" || page.Records[0].Metadata["server"] != "mail.example.com:993" {
		t.Fatalf("activity = %#v", page.Records)
	}
	servers, err := manager.ListMailLoginServers(t.Context(), "administrator", administrator.ID)
	if err != nil || len(servers) != 1 || servers[0].People != 1 || servers[0].Waiting != 1 {
		t.Fatalf("servers = %#v, %v", servers, err)
	}
	execTestSQL(t, manager, `DELETE FROM mail_logins`)
	if any, err := manager.AnyMailLogin(t.Context()); err != nil || !any {
		t.Fatalf("the sign-in page asks for no address: %v, %v", any, err)
	}
	if len(accounts.checked) != 0 {
		t.Fatalf("a mail server was asked: %q", accounts.checked)
	}
}

func TestInvitingWithAMailAccountRefusesAddressesThatCouldntSignIn(t *testing.T) {
	limited := func(key, raw string) func(*testing.T, *Manager, *Session) {
		return func(t *testing.T, manager *Manager, _ *Session) { defaultPolicyForTest(t, manager, key, raw) }
	}
	for name, test := range map[string]struct {
		address string
		prepare func(*testing.T, *Manager, *Session)
		want    string
	}{
		"no address":                {address: " ", want: mailSetupAddressInvalid},
		"no domain":                 {address: "dana", want: mailSetupAddressInvalid},
		"a name around it":          {address: "Dana <dana@example.com>", want: mailSetupAddressInvalid},
		"two addresses":             {address: "dana@example.com, sam@example.com", want: mailSetupAddressInvalid},
		"a domain without a server": {address: "dana@example.org", want: mailSetupNoServer},
		"a subdomain":               {address: "dana@mail.example.com", want: mailSetupNoServer},
		"someone's login account":   {address: "ines@example.com", want: mailSetupTaken},
		"someone else is waiting": {address: "dana@example.com", want: mailSetupTaken, prepare: func(t *testing.T, manager *Manager, _ *Session) {
			execTestSQL(t, manager, `INSERT INTO mail_login_setups (user_id, address, address_normalized) VALUES ('noor', 'dana@example.com', 'dana@example.com')`)
		}},
		"policies without Mail account": {address: "dana@example.com", want: mailSetupMethod, prepare: limited(policy.SignInMethods.Key, `["password"]`)},
		"a list without the server":     {address: "dana@example.com", want: mailSetupLists, prepare: limited(policy.MailAllowedServers.Key, `["mail.example.org"]`)},
		"a list without the domain":     {address: "dana@example.com", want: mailSetupLists, prepare: limited(policy.MailAllowedDomains.Key, `["example.org"]`)},
	} {
		t.Run(name, func(t *testing.T) {
			manager, _, administrator := newMailLoginSetups(t)
			if test.prepare != nil {
				test.prepare(t, manager, administrator)
			}
			_, err := inviteWithMail(t, manager, administrator, test.address)
			if got := setupFieldError(err); got != test.want {
				t.Fatalf("refusal = %q (%v), want %q", got, err, test.want)
			}
			if people := countTestRows(t, manager, `SELECT COUNT(*) FROM users WHERE username = 'dana'`); people != 0 {
				t.Fatal("the person was created")
			}
		})
	}
	// Everything that isn't right is said at once.
	manager, _, administrator := newMailLoginSetups(t)
	_, err := manager.CreateAdministratorUserInvitation(t.Context(), CreateAdministratorUserInvitationOptions{
		ActorUserID: "administrator", ActorSessionID: administrator.ID, WithMailAccount: true,
	})
	var invalid *AdministratorUserInvitationValidationError
	if !errors.As(err, &invalid) || invalid.Fields["name"] == "" || invalid.Fields["username"] == "" || invalid.Fields["address"] == "" {
		t.Fatalf("an empty form = %v", err)
	}
}

func TestFirstSignInWithAMailAccountFinishesSettingUp(t *testing.T) {
	manager, accounts, administrator := newMailLoginSetups(t)
	dana := setUpDana(t, manager, administrator)

	if _, err := mailSignIn(t, manager, "dana@example.com", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("a wrong password = %v", err)
	}
	if person := personSummary(t, manager, administrator, dana); person.Status != UserStatusPending || len(accounts.created) != 0 {
		t.Fatalf("a wrong password activated %#v, accounts %q", person, accounts.created)
	}
	result, err := mailSignIn(t, manager, " DANA@example.com ", mailLoginTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if result.Session == nil || result.Session.UserID != dana || result.Session.AuthenticationMethod != AuthenticationMethodMailPassword {
		t.Fatalf("session = %#v", result.Session)
	}
	if want := []string{"Dana Ruiz Dana@mail.example.com"}; !slices.Equal(accounts.created, want) {
		t.Fatalf("accounts added = %q, want %q", accounts.created, want)
	}
	login, err := manager.MailLoginOf(t.Context(), dana)
	if err != nil || login == nil || login.Address != "Dana@Example.com" || login.Username != "Dana" || login.LastUsedAt == nil {
		t.Fatalf("login account = %#v, %v", login, err)
	}
	if person := personSummary(t, manager, administrator, dana); person.Status != UserStatusActive || person.MailSetupAddress != "" || person.LastLoginAt == nil {
		t.Fatalf("person = %#v", person)
	}
	if want := []string{dana + " invalid_credentials"}; !slices.Equal(mailLoginEvents(t, manager), want) {
		t.Fatalf("refusals = %q", mailLoginEvents(t, manager))
	}
	if done := countTestRows(t, manager, `SELECT COUNT(*) FROM auth_events WHERE event_type = ? AND subject_user_id = ?`, AuthEventEnrollmentCompleted, dana); done != 1 {
		t.Fatalf("enrollment recorded %d times", done)
	}
	if throttled := countTestRows(t, manager, `SELECT COUNT(*) FROM auth_throttle WHERE failure_count > 1`); throttled != 0 {
		t.Fatal("the wrong password still counts")
	}

	// From now on it's a login account like any other.
	accounts.accounts = nil
	if _, err := mailSignIn(t, manager, "dana@example.com", mailLoginTestPassword); err != nil {
		t.Fatal(err)
	}
	if len(accounts.created) != 1 {
		t.Fatalf("accounts added = %q", accounts.created)
	}
}

func TestFirstSignInIsRefusedWhenSomethingChangedSince(t *testing.T) {
	for name, test := range map[string]struct {
		before, during string
		policy         func(*testing.T, *Manager)
		err            error
		reason         AuthEventReason
		// asked: the mail server heard the password.
		asked, counted bool
	}{
		"the server isn't approved any more": {before: `DELETE FROM mail_login_servers`, reason: AuthEventReasonMailServerNotApproved, counted: true},
		"disabled":                           {before: `UPDATE users SET status = 'disabled' WHERE username = 'dana'`, reason: AuthEventReasonUserInactive, counted: true},
		"policies leave Mail account out": {policy: func(t *testing.T, m *Manager) {
			defaultPolicyForTest(t, m, policy.SignInMethods.Key, `["password"]`)
		}, reason: AuthEventReasonMethodNotAllowed, counted: true},
		"the lists refuse the server": {policy: func(t *testing.T, m *Manager) {
			defaultPolicyForTest(t, m, policy.MailAllowedServers.Key, `["mail.example.org"]`)
		}, reason: AuthEventReasonMailAccountNotAllowed, counted: true},
		"no answer":                                {err: errors.New("no route to host"), reason: AuthEventReasonMailServerUnavailable, asked: true},
		"withdrawn while the server is asked":      {during: `DELETE FROM mail_login_setups`, reason: AuthEventReasonMailAccountChanged, asked: true, counted: true},
		"another server while the server is asked": {during: `UPDATE mail_login_servers SET imap_host = 'other.example.com'`, reason: AuthEventReasonMailAccountChanged, asked: true, counted: true},
	} {
		t.Run(name, func(t *testing.T) {
			manager, accounts, administrator := newMailLoginSetups(t)
			dana := setUpDana(t, manager, administrator)
			if test.before != "" {
				execTestSQL(t, manager, test.before)
			}
			if test.policy != nil {
				test.policy(t, manager)
			}
			if test.during != "" {
				accounts.during = func() { execTestSQL(t, manager, test.during) }
			}
			accounts.err = test.err
			if _, err := mailSignIn(t, manager, "dana@example.com", mailLoginTestPassword); !errors.Is(err, ErrInvalidCredentials) {
				t.Fatalf("sign-in = %v", err)
			}
			if want := []string{dana + " " + string(test.reason)}; !slices.Equal(mailLoginEvents(t, manager), want) {
				t.Fatalf("refusals = %q, want %q", mailLoginEvents(t, manager), want)
			}
			if (len(accounts.checked) > 0) != test.asked {
				t.Fatalf("the password went to %q", accounts.checked)
			}
			if active := countTestRows(t, manager, `SELECT COUNT(*) FROM users WHERE id = ? AND status = 'active'`, dana); active != 0 || len(accounts.created) != 0 {
				t.Fatalf("active %d, accounts added %q", active, accounts.created)
			}
			if counted := countTestRows(t, manager, `SELECT COUNT(*) FROM auth_throttle WHERE failure_count > 0`) > 0; counted != test.counted {
				t.Fatalf("counted as a wrong password = %v", counted)
			}
		})
	}
}

// Gofer may stop, or the account's store fail, between activating someone and
// their first session.
func TestFirstSignInTakesUpOneThatDidNotFinish(t *testing.T) {
	manager, accounts, administrator := newMailLoginSetups(t)
	dana := setUpDana(t, manager, administrator)
	accounts.createErr = errors.New("the disk is full")
	if _, err := mailSignIn(t, manager, "dana@example.com", mailLoginTestPassword); err == nil || errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("a failure that isn't the password's = %v", err)
	}
	if address := mailLoginAddress(t, manager, dana); address != "" {
		t.Fatalf("login account = %q", address)
	}
	accounts.createErr = nil
	if _, err := mailSignIn(t, manager, "dana@example.com", mailLoginTestPassword); err != nil {
		t.Fatal(err)
	}
	if address := mailLoginAddress(t, manager, dana); address != "Dana@Example.com" {
		t.Fatalf("login account = %q", address)
	}
	if done := countTestRows(t, manager, `SELECT COUNT(*) FROM auth_events WHERE event_type = ? AND subject_user_id = ?`, AuthEventEnrollmentCompleted, dana); done != 1 {
		t.Fatalf("enrollment recorded %d times", done)
	}
}

func TestFirstSignInsAtOnceAddOneAccount(t *testing.T) {
	manager, accounts, administrator := newMailLoginSetups(t)
	setUpDana(t, manager, administrator)
	accounts.accounts = nil
	var group sync.WaitGroup
	results := make([]error, 4)
	for i := range results {
		group.Go(func() {
			_, results[i] = mailSignIn(t, manager, "dana@example.com", mailLoginTestPassword)
		})
	}
	group.Wait()
	if err := errors.Join(results...); err != nil {
		t.Fatal(err)
	}
	if len(accounts.created) != 1 {
		t.Fatalf("accounts added = %q", accounts.created)
	}
}

func TestFirstSignInStillTakesTheSecondStep(t *testing.T) {
	manager, _, administrator := newMailLoginSetups(t)
	dana := setUpDana(t, manager, administrator)
	execTestSQL(t, manager, `UPDATE users SET mfa_required = 1 WHERE id = ?`, dana)
	result, err := mailSignIn(t, manager, "dana@example.com", mailLoginTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if result.Session != nil || result.PreAuthChallenge == nil || !result.MFAEnrollmentRequired {
		t.Fatalf("result = %#v", result)
	}
	if address := mailLoginAddress(t, manager, dana); address != "Dana@Example.com" {
		t.Fatalf("login account = %q", address)
	}
}

func TestPendingPersonJoinsWithALinkOrTheirMailAccount(t *testing.T) {
	manager, _, administrator := newMailLoginSetups(t)
	dana := setUpDana(t, manager, administrator)
	reference := func() string { return personSummary(t, manager, administrator, dana).InvitationActionReference }
	state := func() string {
		person := personSummary(t, manager, administrator, dana)
		return strings.TrimSpace(string(person.InvitationState) + " " + person.MailSetupAddress)
	}
	withMail := func(address string) error {
		_, err := manager.InvitePendingUserWithMailAccount(t.Context(), InviteWithMailAccountOptions{
			ActorUserID: "administrator", ActorSessionID: administrator.ID, ActionReference: reference(), Address: address,
		})
		return err
	}

	// A mistyped address is put right.
	if err := withMail("dana.ruiz@example.com"); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "mail dana.ruiz@example.com" {
		t.Fatalf("state = %q", got)
	}
	if _, err := mailSignIn(t, manager, "dana@example.com", mailLoginTestPassword); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("the old address = %v", err)
	}

	link, err := manager.RotateAdministratorUserInvitation(t.Context(), RotateAdministratorUserInvitationOptions{
		ActorUserID: "administrator", ActorSessionID: administrator.ID, ActionReference: reference(),
	})
	if err != nil || link.Token.Token == "" {
		t.Fatalf("link = %#v, %v", link, err)
	}
	if got := state(); got != "active" {
		t.Fatalf("state = %q", got)
	}
	if _, err := mailSignIn(t, manager, "dana.ruiz@example.com", mailLoginTestPassword); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("the mail account beside a link = %v", err)
	}

	// A refused address leaves the link as it was.
	if err := withMail("dana@example.org"); setupFieldError(err) != mailSetupNoServer {
		t.Fatalf("no server = %v", err)
	}
	if got := state(); got != "active" {
		t.Fatalf("state = %q", got)
	}
	if err := withMail("dana@example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.RedeemEnrollmentToken(t.Context(), RedeemEnrollmentTokenOptions{
		Token: link.Token.Token, NewPassword: "a long enough passphrase", Purpose: EnrollmentTokenPurposeEnrollment,
	}); !errors.Is(err, ErrEnrollmentTokenInvalid) {
		t.Fatalf("the link beside the mail account = %v", err)
	}

	if err := manager.RevokeAdministratorUserInvitation(t.Context(), "administrator", administrator.ID, reference()); err != nil {
		t.Fatal(err)
	}
	if got := state(); got != "revoked" {
		t.Fatalf("state = %q", got)
	}
	if _, err := mailSignIn(t, manager, "dana@example.com", mailLoginTestPassword); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("a withdrawn mail account = %v", err)
	}
	if err := manager.RevokeAdministratorUserInvitation(t.Context(), "administrator", administrator.ID, reference()); !errors.Is(err, ErrAdministratorUserInvitationNotActive) {
		t.Fatalf("withdrawing it twice = %v", err)
	}
	limitAdministrator(t, manager, authz.RoleAuditor)
	if err := withMail("dana@example.com"); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("an auditor = %v", err)
	}
}

func TestPolicyLeavingMailAccountOutShowsWhoWaitsWithIt(t *testing.T) {
	manager, _, administrator := newMailLoginSetups(t)
	dana := setUpDana(t, manager, administrator)
	defaultPolicyForTest(t, manager, policy.SignInMethods.Key, `["password"]`)
	if person := personSummary(t, manager, administrator, dana); !person.CantSignIn {
		t.Fatal("someone waiting to sign in with a mail account isn't told apart from someone with a link")
	}
}

func TestAddressSomeoneWaitsWithIsTaken(t *testing.T) {
	manager, accounts, administrator := newMailLoginSetups(t)
	setUpDana(t, manager, administrator)
	login := accounts.accounts["pavel pavel-mail"]
	login.Address, login.Username = "dana@example.com", "dana"
	accounts.accounts["pavel pavel-mail"] = login
	if _, err := turnMailLoginOn(t, manager, accounts, administrator, "pavel", "pavel-mail"); !errors.Is(err, ErrMailLoginAddressTaken) {
		t.Fatalf("turn on = %v", err)
	}
}
