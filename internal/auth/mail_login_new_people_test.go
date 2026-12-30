package auth

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// newMailLoginNewPeople is newMailLoginSetups with a server that takes new
// people, put in the group with groupID, "" for none.
func newMailLoginNewPeople(t *testing.T, groupID string) (*Manager, *fakeMailLoginAccounts, *Session) {
	t.Helper()
	manager, accounts, administrator := newMailLoginAccounts(t)
	insertTestGroup(t, manager, "field", "Field team")
	server := approvedTestServer()
	server.NewPeople, server.NewPeopleGroupID = true, groupID
	approveMailServer(t, manager, administrator, server)
	return manager, accounts, administrator
}

func insertTestGroup(t *testing.T, manager *Manager, id, name string) {
	t.Helper()
	execTestSQL(t, manager, `INSERT INTO directory_groups (id, name, name_normalized, description, created_at, updated_at) VALUES (?, ?, ?, '', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		id, name, strings.ToLower(name))
}

// groupPolicyForTest sets a setting to raw, as JSON, for a group.
func groupPolicyForTest(t *testing.T, manager *Manager, groupID, key, raw string) {
	t.Helper()
	setPolicyValue(t, manager, "policy-"+groupID, key, raw)
	execTestSQL(t, manager, `INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES (?, 'group', ?, CURRENT_TIMESTAMP)`, "policy-"+groupID, groupID)
}

func usernameOf(t *testing.T, manager *Manager, userID string) (username string) {
	t.Helper()
	if err := manager.db.Read().QueryRowContext(t.Context(), `SELECT username FROM users WHERE id = ?`, userID).Scan(&username); err != nil {
		t.Fatal(err)
	}
	return username
}

func TestSomeoneNewJoinsWithTheirMailAccount(t *testing.T) {
	manager, accounts, administrator := newMailLoginNewPeople(t, "field")
	accounts.accounts = nil
	people := countTestRows(t, manager, `SELECT COUNT(*) FROM users`)
	if _, err := mailSignIn(t, manager, "sam.ortiz@example.com", "wrong"); err != ErrInvalidCredentials {
		t.Fatalf("a wrong password = %v", err)
	}
	if now := countTestRows(t, manager, `SELECT COUNT(*) FROM users`); now != people {
		t.Fatalf("a wrong password left %d people, want %d", now, people)
	}
	result, err := mailSignIn(t, manager, " Sam.Ortiz@Example.com ", mailLoginTestPassword)
	if err != nil || result.Session == nil || result.Session.AuthenticationMethod != AuthenticationMethodMailPassword {
		t.Fatalf("first sign-in = %#v, %v", result, err)
	}
	sam := result.Session.UserID
	person := personSummary(t, manager, administrator, sam)
	if person.Status != UserStatusActive || person.Username != "sam.ortiz" || person.IsAdmin || person.MailSetupAddress != "" {
		t.Fatalf("person = %#v", person)
	}
	// The name Gofer made up isn't one to send mail under.
	if want := []string{" Sam.Ortiz@mail.example.com"}; !slices.Equal(accounts.created, want) {
		t.Fatalf("accounts added = %q, want %q", accounts.created, want)
	}
	if address := mailLoginAddress(t, manager, sam); address != "Sam.Ortiz@Example.com" {
		t.Fatalf("login account = %q", address)
	}
	if in := countTestRows(t, manager, `SELECT COUNT(*) FROM directory_group_members WHERE user_id = ? AND group_id = 'field'`, sam); in != 1 {
		t.Fatal("they aren't in the group")
	}
	page, err := audit.List(t.Context(), manager.db.Read(), audit.Filter{Action: "user.joined_with_mail"}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Records[0].Actor.Kind != audit.ActorSystem || page.Records[0].Target.ID != sam ||
		page.Records[0].Metadata["address"] != "Sam.Ortiz@Example.com" || page.Records[0].Metadata["server"] != "mail.example.com:993" {
		t.Fatalf("activity = %#v", page.Records)
	}

	// From now on they sign in like everyone, also with the switch off.
	execTestSQL(t, manager, `UPDATE mail_login_servers SET new_people = 0, new_people_group_id = NULL`)
	if _, err := mailSignIn(t, manager, "sam.ortiz@example.com", mailLoginTestPassword); err != nil {
		t.Fatal(err)
	}
	if now := countTestRows(t, manager, `SELECT COUNT(*) FROM users`); now != people+1 || len(accounts.created) != 1 {
		t.Fatalf("%d people, accounts %q", now, accounts.created)
	}
}

// Whatever keeps someone new out, the answer is the same and nobody is made.
func TestSomeoneNewIsRefused(t *testing.T) {
	during := func(query string) func(*testing.T, *Manager, *fakeMailLoginAccounts) {
		return func(t *testing.T, manager *Manager, accounts *fakeMailLoginAccounts) {
			accounts.during = func() { execTestSQL(t, manager, query) }
		}
	}
	for name, test := range map[string]struct {
		address string
		prepare func(*testing.T, *Manager, *fakeMailLoginAccounts)
		event   string
		asked   bool
	}{
		"the switch is off": {event: "- invalid_credentials", prepare: func(t *testing.T, m *Manager, _ *fakeMailLoginAccounts) {
			execTestSQL(t, m, `UPDATE mail_login_servers SET new_people = 0, new_people_group_id = NULL`)
		}},
		"another domain": {address: "sam@example.org", event: "- invalid_credentials"},
		"a subdomain":    {address: "sam@team.example.com", event: "- invalid_credentials"},
		"several @":      {address: "sam@x@example.com", event: "- invalid_credentials"},
		"a + in it":      {address: "sam+news@example.com", event: "- mail_address_kept_out"},
		"a kept address": {event: "- mail_address_kept_out", prepare: func(t *testing.T, m *Manager, _ *fakeMailLoginAccounts) {
			execTestSQL(t, m, `INSERT INTO mail_login_kept_out (address_normalized) VALUES ('sam@example.com')`)
		}},
		"the group's sign-in methods": {event: "- method_not_allowed", prepare: func(t *testing.T, m *Manager, _ *fakeMailLoginAccounts) {
			groupPolicyForTest(t, m, "field", policy.SignInMethods.Key, `["password"]`)
		}},
		"the group's allowed servers": {event: "- mail_account_not_allowed", prepare: func(t *testing.T, m *Manager, _ *fakeMailLoginAccounts) {
			groupPolicyForTest(t, m, "field", policy.MailAllowedServers.Key, `["mail.example.org"]`)
		}},
		"no answer": {event: "- mail_server_unavailable", asked: true, prepare: func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts) {
			accounts.err = errors.New("no route to host")
		}},
		"someone has the mailbox": {event: "pavel mail_account_in_use", asked: true, prepare: func(_ *testing.T, _ *Manager, accounts *fakeMailLoginAccounts) {
			accounts.owner = "pavel"
		}},
		"switched off meanwhile":    {event: "- mail_account_changed", asked: true, prepare: during(`UPDATE mail_login_servers SET new_people = 0, new_people_group_id = NULL`)},
		"another server meanwhile":  {event: "- mail_account_changed", asked: true, prepare: during(`UPDATE mail_login_servers SET imap_host = 'other.example.com'`)},
		"another group meanwhile":   {event: "- mail_account_changed", asked: true, prepare: during(`UPDATE mail_login_servers SET new_people_group_id = NULL`)},
		"kept out meanwhile":        {event: "- mail_account_changed", asked: true, prepare: during(`INSERT INTO mail_login_kept_out (address_normalized) VALUES ('sam@example.com')`)},
		"someone's address by then": {event: "- mail_account_changed", asked: true, prepare: during(`INSERT INTO mail_login_setups (user_id, address, address_normalized) VALUES ('noor', 'sam@example.com', 'sam@example.com')`)},
		"another policy meanwhile": {event: "- mail_account_changed", asked: true, prepare: func(t *testing.T, m *Manager, accounts *fakeMailLoginAccounts) {
			accounts.during = func() { groupPolicyForTest(t, m, "field", policy.SignInMethods.Key, `["password"]`) }
		}},
	} {
		t.Run(name, func(t *testing.T) {
			manager, accounts, _ := newMailLoginNewPeople(t, "field")
			people := countTestRows(t, manager, `SELECT COUNT(*) FROM users`)
			if test.prepare != nil {
				test.prepare(t, manager, accounts)
			}
			address := test.address
			if address == "" {
				address = "sam@example.com"
			}
			if result, err := mailSignIn(t, manager, address, mailLoginTestPassword); result != nil || err != ErrInvalidCredentials {
				t.Fatalf("sign-in = %#v, %v; want only %v", result, err, ErrInvalidCredentials)
			}
			if events := mailLoginEvents(t, manager); !slices.Equal(events, []string{test.event}) {
				t.Fatalf("events = %q, want %q", events, test.event)
			}
			if (len(accounts.checked) > 0) != test.asked {
				t.Fatalf("the password went to %q", accounts.checked)
			}
			if now := countTestRows(t, manager, `SELECT COUNT(*) FROM users`); now != people || len(accounts.created) != 0 {
				t.Fatalf("%d people, want %d; accounts added %q", now, people, accounts.created)
			}
		})
	}
}

// Whether someone has the mailbox has to be known: a store that can't be read
// lets nobody new in.
func TestSomeoneNewWaitsUntilEveryonesAccountsCanBeRead(t *testing.T) {
	manager, accounts, _ := newMailLoginNewPeople(t, "")
	accounts.ownerErr = errors.New("the disk can't be read")
	people := countTestRows(t, manager, `SELECT COUNT(*) FROM users`)
	if result, err := mailSignIn(t, manager, "sam@example.com", mailLoginTestPassword); result != nil || err == nil {
		t.Fatalf("sign-in = %#v, %v", result, err)
	}
	if now := countTestRows(t, manager, `SELECT COUNT(*) FROM users`); now != people {
		t.Fatalf("%d people, want %d", now, people)
	}
}

// Gofer may stop after making the person and before their account is there.
func TestSomeoneNewTakesUpASignInThatDidNotFinish(t *testing.T) {
	manager, accounts, administrator := newMailLoginNewPeople(t, "field")
	people := countTestRows(t, manager, `SELECT COUNT(*) FROM users`)
	accounts.createErr = errors.New("the disk is full")
	if _, err := mailSignIn(t, manager, "sam@example.com", mailLoginTestPassword); err == nil || errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("a failure that isn't the password's = %v", err)
	}
	// What they were made with holds, whatever the server says by now.
	execTestSQL(t, manager, `UPDATE mail_login_servers SET new_people = 0, new_people_group_id = NULL`)
	accounts.createErr = nil
	result, err := mailSignIn(t, manager, "sam@example.com", mailLoginTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if now := countTestRows(t, manager, `SELECT COUNT(*) FROM users`); now != people+1 {
		t.Fatalf("%d people, want %d", now, people+1)
	}
	if person := personSummary(t, manager, administrator, result.Session.UserID); person.Status != UserStatusActive {
		t.Fatalf("person = %#v", person)
	}
	if want := []string{" sam@mail.example.com"}; !slices.Equal(accounts.created, want) {
		t.Fatalf("accounts added = %q, want %q", accounts.created, want)
	}
}

func TestSomeoneNewAtOnceIsOnePerson(t *testing.T) {
	manager, accounts, _ := newMailLoginNewPeople(t, "")
	accounts.accounts = nil
	people := countTestRows(t, manager, `SELECT COUNT(*) FROM users`)
	var group sync.WaitGroup
	results := make([]error, 4)
	for i := range results {
		group.Go(func() { _, results[i] = mailSignIn(t, manager, "sam@example.com", mailLoginTestPassword) })
	}
	group.Wait()
	if err := errors.Join(results...); err != nil {
		t.Fatal(err)
	}
	if now := countTestRows(t, manager, `SELECT COUNT(*) FROM users`); now != people+1 || len(accounts.created) != 1 {
		t.Fatalf("%d people, want %d; accounts added %q", now, people+1, accounts.created)
	}
}

func TestSomeoneNewStillTakesTheSecondStep(t *testing.T) {
	manager, _, _ := newMailLoginNewPeople(t, "field")
	groupPolicyForTest(t, manager, "field", policy.MFARequired.Key, `true`)
	result, err := mailSignIn(t, manager, "sam@example.com", mailLoginTestPassword)
	if err != nil {
		t.Fatal(err)
	}
	if result.Session != nil || result.PreAuthChallenge == nil || !result.MFAEnrollmentRequired {
		t.Fatalf("result = %#v", result)
	}
}

// Made-up addresses can't use up the mail server's patience: after some wrong
// passwords it hears only of people Gofer knows.
func TestGuessingAtUnknownAddressesStopsReachingTheMailServer(t *testing.T) {
	manager, accounts, _ := newMailLoginNewPeople(t, "")
	accounts.accounts = nil
	guess := func(i int) {
		t.Helper()
		_, err := manager.AuthenticateMailLogin(t.Context(), MailLoginOptions{Address: fmt.Sprintf("guess%d@example.com", i), Password: "wrong",
			Source: fmt.Sprintf("198.51.100.%d", i), UserAgent: "Browser"})
		if err != ErrInvalidCredentials {
			t.Fatalf("guess %d = %v", i, err)
		}
	}
	limit := int(mailLoginNewPeopleThrottle.delayStartsAt)
	for i := range limit + 15 {
		guess(i)
	}
	if len(accounts.checked) != limit {
		t.Fatalf("the mail server was asked %d times, want %d", len(accounts.checked), limit)
	}
	// The right password isn't asked about either, with the usual answer.
	if _, err := mailSignIn(t, manager, "sam@example.com", mailLoginTestPassword); err != ErrInvalidCredentials {
		t.Fatalf("someone new meanwhile = %v", err)
	}
	if events := mailLoginEvents(t, manager); events[len(events)-1] != "- throttled" || len(accounts.checked) != limit {
		t.Fatalf("last refusal = %q, asked %d times", events[len(events)-1], len(accounts.checked))
	}
	if _, err := mailSignIn(t, manager, "ines@example.com", mailLoginTestPassword); err != nil {
		t.Fatalf("someone Gofer knows = %v", err)
	}
	clock := manager.clock.(*fixedClock)
	clock.now = clock.now.Add(time.Hour)
	if _, err := mailSignIn(t, manager, "sam@example.com", mailLoginTestPassword); err != nil {
		t.Fatalf("someone new after waiting = %v", err)
	}
}

func TestNewPeopleGetAUsernameOfTheirOwn(t *testing.T) {
	manager, _, _ := newMailLoginNewPeople(t, "")
	for _, test := range []struct{ address, want string }{
		{"pavel@example.com", "pavel2"},
		{"al@example.com", "al2"},
		{"o'neil!@example.com", "o-neil"},
		{"_._@example.com", "user"},
		{strings.Repeat("long", 12) + "@example.com", strings.Repeat("long", 8)},
		{strings.Repeat("long", 13) + "@example.com", strings.Repeat("long", 8)[:31] + "2"},
	} {
		result, err := mailSignIn(t, manager, test.address, mailLoginTestPassword)
		if err != nil {
			t.Fatalf("%s: %v", test.address, err)
		}
		if got := usernameOf(t, manager, result.Session.UserID); got != test.want {
			t.Errorf("%s: username = %q, want %q", test.address, got, test.want)
		}
	}
}

func TestWhoeverWasDeletedOrNotInvitedAnyMoreStaysOut(t *testing.T) {
	out := func(t *testing.T, manager *Manager, address string) {
		t.Helper()
		if _, err := mailSignIn(t, manager, address, mailLoginTestPassword); err != ErrInvalidCredentials {
			t.Fatalf("%s = %v", address, err)
		}
		if events := mailLoginEvents(t, manager); events[len(events)-1] != "- mail_address_kept_out" {
			t.Fatalf("%s was refused with %q", address, events[len(events)-1])
		}
	}
	t.Run("deleted", func(t *testing.T) {
		manager, accounts, administrator := newMailLoginNewPeople(t, "")
		accounts.addresses = []string{"Ines.Other@example.com", "not an address"}
		execTestSQL(t, manager, `UPDATE users SET status = 'disabled' WHERE id = 'ines'`)
		if _, err := manager.PrepareAdministratorUserDeletion(t.Context(), PrepareAdministratorUserDeletionOptions{
			ActorUserID: "administrator", ActorSessionID: administrator.ID, TargetUserID: "ines", Confirmation: usernameOf(t, manager, "ines"),
		}); err != nil {
			t.Fatal(err)
		}
		execTestSQL(t, manager, `DELETE FROM users WHERE id = 'ines'`)
		out(t, manager, "ines@example.com")
		out(t, manager, "ines.other@example.com")
	})
	t.Run("invitation withdrawn", func(t *testing.T) {
		manager, _, administrator := newMailLoginNewPeople(t, "")
		dana := setUpDana(t, manager, administrator)
		reference := personSummary(t, manager, administrator, dana).InvitationActionReference
		if err := manager.RevokeAdministratorUserInvitation(t.Context(), "administrator", administrator.ID, reference); err != nil {
			t.Fatal(err)
		}
		out(t, manager, "dana@example.com")
		// Inviting them again brings the address back.
		reference = personSummary(t, manager, administrator, dana).InvitationActionReference
		if _, err := manager.InvitePendingUserWithMailAccount(t.Context(), InviteWithMailAccountOptions{
			ActorUserID: "administrator", ActorSessionID: administrator.ID, ActionReference: reference, Address: "dana@example.com",
		}); err != nil {
			t.Fatal(err)
		}
		result, err := mailSignIn(t, manager, "dana@example.com", mailLoginTestPassword)
		if err != nil || result.Session.UserID != dana {
			t.Fatalf("after inviting them again = %#v, %v", result, err)
		}
	})
	t.Run("a link instead", func(t *testing.T) {
		manager, _, administrator := newMailLoginNewPeople(t, "")
		dana := setUpDana(t, manager, administrator)
		if _, err := manager.RotateAdministratorUserInvitation(t.Context(), RotateAdministratorUserInvitationOptions{
			ActorUserID: "administrator", ActorSessionID: administrator.ID, ActionReference: personSummary(t, manager, administrator, dana).InvitationActionReference,
		}); err != nil {
			t.Fatal(err)
		}
		out(t, manager, "dana@example.com")
	})
}

func TestGroupNewPeopleArePutInStays(t *testing.T) {
	manager, _, administrator := newMailLoginNewPeople(t, "field")
	remove := func() error {
		_, err := manager.DeleteGroup(t.Context(), "administrator", administrator.ID, "field", 1, SignInMethodsChoice{}, PolicyImpactChoice{})
		return err
	}
	var takes *GroupTakesNewPeopleError
	if err := remove(); !errors.As(err, &takes) || takes.Domain != "example.com" {
		t.Fatalf("delete = %v", err)
	}
	server := approvedTestServer()
	// With the switch off the group isn't kept either.
	server.NewPeopleGroupID = "field"
	if changed, err := manager.ChangeMailLoginServer(t.Context(), "administrator", administrator.ID, server); err != nil || changed.NewPeopleGroupID != "" {
		t.Fatalf("switch off = %#v, %v", changed, err)
	}
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	server.NewPeople = true
	var invalid *MailLoginServerInvalidError
	if _, err := manager.ChangeMailLoginServer(t.Context(), "administrator", administrator.ID, server); !errors.As(err, &invalid) || invalid.Field != MailLoginServerGroup {
		t.Fatalf("a group that's gone = %v", err)
	}
}

func TestOnlyAdministratorsOfMailSecurityLetNewPeopleIn(t *testing.T) {
	manager, _, administrator := newMailLoginNewPeople(t, "")
	server := approvedTestServer()
	server.NewPeople, server.NewPeopleGroupID = true, "field"
	groupPolicyForTest(t, manager, "field", policy.MFARequired.Key, `true`)
	limitAdministrator(t, manager, authz.RoleUserAdmin)
	if _, err := manager.ChangeMailLoginServer(t.Context(), "administrator", administrator.ID, server); !errors.Is(err, authz.ErrForbidden) {
		t.Fatalf("a user administrator = %v", err)
	}
	limitAdministrator(t, manager, authz.RoleSecurityAdmin)
	if _, err := manager.ChangeMailLoginServer(t.Context(), "administrator", administrator.ID, server); err != nil {
		t.Fatalf("a security administrator = %v", err)
	}
	page, err := audit.List(t.Context(), manager.db.Read(), audit.Filter{Action: "security.mail_login_server_changed"}, 0, 0)
	if err != nil || len(page.Records) != 1 || page.Records[0].Changes["new_people_group"].To != "Field team" {
		t.Fatalf("activity = %#v, %v", page.Records, err)
	}
}
