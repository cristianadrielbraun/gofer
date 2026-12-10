package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// signInMethodsPolicy creates a policy that allows only methods, assigned
// to nobody, and returns its ID.
func signInMethodsPolicy(t *testing.T, manager *Manager, sessionID, name string, methods ...string) string {
	t.Helper()
	ctx := t.Context()
	created, err := manager.CreatePolicy(ctx, CreatePolicyOptions{ActorUserID: "administrator", ActorSessionID: sessionID, Name: name})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := policy.SignInMethods.Encode(methods)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SetPolicyValues(ctx, SetPolicyValuesOptions{ActorUserID: "administrator", ActorSessionID: sessionID, PolicyID: created.ID, Version: created.Version,
		Changes: []policy.ValueChange{{Key: policy.SignInMethods.Key, JSON: raw}}}); err != nil {
		t.Fatalf("set %s's sign-in methods while assigned to nobody = %v", name, err)
	}
	return created.ID
}

func passwordAllowed(t *testing.T, manager *Manager, userID string) bool {
	t.Helper()
	allowed, err := userSignInMethods(t.Context(), manager.db.Read(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return allowed&signInWithPassword != 0
}

func signInSession(t *testing.T, manager *Manager, userID string, method AuthenticationMethod) *Session {
	t.Helper()
	session, err := manager.CreateAuthenticatedSession(t.Context(), userID, userID+"'s laptop", method, AssuranceLevelSingleFactor)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

// A change that takes a way to sign in from people who use it waits to be
// confirmed, saying how many lose one, who is left with none and how many
// sessions started with one; confirmed, it can sign those sessions out.
func TestTakingAWayToSignInAsksFirstAndCanSignPeopleOut(t *testing.T) {
	manager, session := newGroupsManager(t)
	ctx := t.Context()
	now := manager.clock.Now()
	// Ines has a password only; Pavel a password and a passkey; Noor a
	// passkey only; Quinn is invited and can only set a password up, as
	// this server doesn't offer Google.
	insertActiveUser(t, manager, "quinn", false, now)
	if _, err := manager.db.Write().Exec(`UPDATE users SET status = 'pending' WHERE id = 'quinn'`); err != nil {
		t.Fatal(err)
	}
	for _, person := range []string{"ines", "pavel"} {
		insertFederatedIdentityTestPassword(t, manager, person, now)
	}
	for _, person := range []string{"pavel", "noor"} {
		insertPolicyTestPasskey(t, manager, person, now)
	}
	ines := signInSession(t, manager, "ines", AuthenticationMethodPassword)
	pavelPassword := signInSession(t, manager, "pavel", AuthenticationMethodPassword)
	pavelPasskey := signInSession(t, manager, "pavel", AuthenticationMethodPasskey)
	noor := signInSession(t, manager, "noor", AuthenticationMethodPasskey)

	passkeys := signInMethodsPolicy(t, manager, session.ID, "Passkeys only", policy.SignInPasskey)
	everyone := ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: session.ID, PolicyID: passkeys, Targets: []policy.Target{
		{Kind: policy.TargetUser, ID: "ines"}, {Kind: policy.TargetUser, ID: "pavel"}, {Kind: policy.TargetUser, ID: "noor"}, {Kind: policy.TargetUser, ID: "quinn"},
	}}
	_, err := manager.AssignPolicy(ctx, everyone)
	var waiting *SignInMethodsConfirmationError
	if !errors.As(err, &waiting) {
		t.Fatalf("unconfirmed assignment = %v", err)
	}
	// Noor loses a password she never had, so only three count.
	preview := waiting.Preview
	if preview.People != 3 || preview.BlockedTotal != 2 || len(preview.Blocked) != 2 ||
		preview.Blocked[0].Username != "ines" || preview.Blocked[1].Username != "quinn" || preview.SessionsToEnd != 2 {
		t.Fatalf("preview = %#v", preview)
	}
	if !passwordAllowed(t, manager, "ines") {
		t.Fatal("an unconfirmed assignment stayed")
	}

	everyone.SignInMethods = SignInMethodsChoice{Confirmed: true}
	if _, err := manager.AssignPolicy(ctx, everyone); err != nil {
		t.Fatal(err)
	}
	if passwordAllowed(t, manager, "ines") {
		t.Fatal("a confirmed assignment didn't apply")
	}
	// Without sign-out, the sessions keep working until they end.
	for _, kept := range []*Session{ines, pavelPassword, pavelPasskey, noor} {
		if current, err := manager.GetSessionByToken(ctx, kept.Token); err != nil || current == nil {
			t.Fatalf("%s's session after a confirmed change = %v, %v", kept.UserID, current, err)
		}
	}

	// Taking it away widens what they can do, and asks nothing.
	if _, err := manager.UnassignPolicy(ctx, ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: session.ID, PolicyID: passkeys, Targets: everyone.Targets}); err != nil {
		t.Fatalf("unassign = %v", err)
	}
	everyone.SignInMethods = SignInMethodsChoice{Confirmed: true, SignOut: true}
	if _, err := manager.AssignPolicy(ctx, everyone); err != nil {
		t.Fatal(err)
	}
	for _, session := range []struct {
		session *Session
		ended   bool
	}{{ines, true}, {pavelPassword, true}, {pavelPasskey, false}, {noor, false}} {
		current, err := manager.GetSessionByToken(ctx, session.session.Token)
		if err != nil {
			t.Fatal(err)
		}
		if (current == nil) != session.ended {
			t.Fatalf("%s's %s session ended = %v, want %v", session.session.UserID, session.session.AuthenticationMethod, current == nil, session.ended)
		}
	}
	page, err := audit.List(ctx, manager.db.Read(), audit.Filter{Action: "policy.sessions_ended"}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Records[0].Metadata["count"] != float64(2) || page.Records[0].Metadata["reason"] != "sign_in_methods" {
		t.Fatalf("sign-out records = %#v", page.Records)
	}
}

// Every change that can change which policy decides someone's ways to
// sign in asks before it takes one they use.
func TestEveryPolicyAndGroupChangeAsksBeforeTakingAWayToSignIn(t *testing.T) {
	type setup struct {
		manager   *Manager
		sessionID string
		// wide allows a password and a passkey, and comes before narrow,
		// which allows a passkey only.
		wide, narrow string
		group        string
	}
	assign := func(t *testing.T, s setup, policyID string, target policy.Target) {
		t.Helper()
		if _, err := s.manager.AssignPolicy(t.Context(), ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: s.sessionID, PolicyID: policyID,
			Targets: []policy.Target{target}, SignInMethods: SignInMethodsChoice{Confirmed: true}}); err != nil {
			t.Fatal(err)
		}
	}
	ines := policy.Target{Kind: policy.TargetUser, ID: "ines"}
	inGroup := func(t *testing.T, s setup) {
		t.Helper()
		if _, err := s.manager.AddGroupMembers(t.Context(), ChangeGroupMembersOptions{ActorUserID: "administrator", ActorSessionID: s.sessionID, GroupID: s.group, UserIDs: []string{"ines"}}); err != nil {
			t.Fatal(err)
		}
	}
	policyVersion := func(t *testing.T, s setup, id string) int64 {
		t.Helper()
		found, err := policy.Get(t.Context(), s.manager.db.Read(), id)
		if err != nil {
			t.Fatal(err)
		}
		return found.Version
	}
	for _, test := range []struct {
		name    string
		prepare func(t *testing.T, s setup)
		change  func(ctx context.Context, s setup, choice SignInMethodsChoice) error
	}{
		{
			name:    "set a policy's value",
			prepare: func(t *testing.T, s setup) { assign(t, s, s.wide, ines) },
			change: func(ctx context.Context, s setup, choice SignInMethodsChoice) error {
				raw, _ := policy.SignInMethods.Encode([]string{policy.SignInGoogle})
				found, err := policy.Get(ctx, s.manager.db.Read(), s.wide)
				if err != nil {
					return err
				}
				_, err = s.manager.SetPolicyValues(ctx, SetPolicyValuesOptions{ActorUserID: "administrator", ActorSessionID: s.sessionID, PolicyID: s.wide, Version: found.Version,
					Changes: []policy.ValueChange{{Key: policy.SignInMethods.Key, JSON: raw}}, SignInMethods: choice})
				return err
			},
		},
		{
			name: "assign a policy",
			change: func(ctx context.Context, s setup, choice SignInMethodsChoice) error {
				_, err := s.manager.AssignPolicy(ctx, ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: s.sessionID, PolicyID: s.narrow,
					Targets: []policy.Target{ines}, SignInMethods: choice})
				return err
			},
		},
		{
			name:    "take a policy away",
			prepare: func(t *testing.T, s setup) { assign(t, s, s.wide, ines); assign(t, s, s.narrow, ines) },
			change: func(ctx context.Context, s setup, choice SignInMethodsChoice) error {
				_, err := s.manager.UnassignPolicy(ctx, ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: s.sessionID, PolicyID: s.wide,
					Targets: []policy.Target{ines}, SignInMethods: choice})
				return err
			},
		},
		{
			name:    "delete a policy",
			prepare: func(t *testing.T, s setup) { assign(t, s, s.wide, ines); assign(t, s, s.narrow, ines) },
			change: func(ctx context.Context, s setup, choice SignInMethodsChoice) error {
				return s.manager.DeletePolicy(ctx, "administrator", s.sessionID, s.wide, policyVersion(t, s, s.wide), choice, PolicyImpactChoice{Confirmed: true})
			},
		},
		{
			name:    "reorder policies",
			prepare: func(t *testing.T, s setup) { assign(t, s, s.wide, ines); assign(t, s, s.narrow, ines) },
			change: func(ctx context.Context, s setup, choice SignInMethodsChoice) error {
				return s.manager.ReorderPolicies(ctx, "administrator", s.sessionID, []string{s.narrow, s.wide}, choice, PolicyImpactChoice{Confirmed: true})
			},
		},
		{
			name: "add to a group",
			prepare: func(t *testing.T, s setup) {
				assign(t, s, s.narrow, policy.Target{Kind: policy.TargetGroup, ID: s.group})
			},
			change: func(ctx context.Context, s setup, choice SignInMethodsChoice) error {
				_, err := s.manager.AddGroupMembers(ctx, ChangeGroupMembersOptions{ActorUserID: "administrator", ActorSessionID: s.sessionID, GroupID: s.group,
					UserIDs: []string{"ines"}, SignInMethods: choice})
				return err
			},
		},
		{
			name: "take out of a group",
			prepare: func(t *testing.T, s setup) {
				assign(t, s, s.wide, policy.Target{Kind: policy.TargetGroup, ID: s.group})
				inGroup(t, s)
				assign(t, s, s.narrow, ines)
			},
			change: func(ctx context.Context, s setup, choice SignInMethodsChoice) error {
				_, err := s.manager.RemoveGroupMembers(ctx, ChangeGroupMembersOptions{ActorUserID: "administrator", ActorSessionID: s.sessionID, GroupID: s.group,
					UserIDs: []string{"ines"}, SignInMethods: choice})
				return err
			},
		},
		{
			name: "delete a group",
			prepare: func(t *testing.T, s setup) {
				assign(t, s, s.wide, policy.Target{Kind: policy.TargetGroup, ID: s.group})
				inGroup(t, s)
				assign(t, s, s.narrow, ines)
			},
			change: func(ctx context.Context, s setup, choice SignInMethodsChoice) error {
				preview, err := s.manager.PreviewGroupDeletion(ctx, "administrator", s.group)
				if err != nil {
					return err
				}
				_, err = s.manager.DeleteGroup(ctx, "administrator", s.sessionID, s.group, preview.Group.Version, choice, PolicyImpactChoice{Confirmed: true})
				return err
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager, session := newGroupsManager(t)
			insertFederatedIdentityTestPassword(t, manager, "ines", manager.clock.Now())
			s := setup{manager: manager, sessionID: session.ID}
			s.wide = signInMethodsPolicy(t, manager, session.ID, "Wide", policy.SignInPassword, policy.SignInPasskey)
			s.narrow = signInMethodsPolicy(t, manager, session.ID, "Narrow", policy.SignInPasskey)
			group, err := manager.CreateGroup(t.Context(), CreateGroupOptions{ActorUserID: "administrator", ActorSessionID: session.ID, Name: "Field"})
			if err != nil {
				t.Fatal(err)
			}
			s.group = group.ID
			if test.prepare != nil {
				test.prepare(t, s)
			}
			if !passwordAllowed(t, manager, "ines") {
				t.Fatal("Ines can't use her password before the change")
			}
			var waiting *SignInMethodsConfirmationError
			if err := test.change(t.Context(), s, SignInMethodsChoice{}); !errors.As(err, &waiting) || waiting.Preview.People != 1 || waiting.Preview.BlockedTotal != 1 {
				t.Fatalf("unconfirmed = %v", err)
			}
			if !passwordAllowed(t, manager, "ines") {
				t.Fatal("an unconfirmed change stayed")
			}
			if err := test.change(t.Context(), s, SignInMethodsChoice{Confirmed: true}); err != nil {
				t.Fatalf("confirmed = %v", err)
			}
			if passwordAllowed(t, manager, "ines") {
				t.Fatal("a confirmed change didn't apply")
			}
		})
	}
}

// Administrators aren't limited, so no change to policies asks about them.
func TestTakingAWayToSignInDoesNotAskAboutAdministrators(t *testing.T) {
	manager, session := newGroupsManager(t)
	insertFederatedIdentityTestPassword(t, manager, "administrator", manager.clock.Now())
	signInMethodsPolicy(t, manager, session.ID, "Passkeys only", policy.SignInPasskey)
	people, err := func() (map[string]signInMethodSet, error) {
		tx, err := manager.db.Write().BeginTx(t.Context(), nil)
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) SELECT id, 'user', 'administrator', ? FROM policies WHERE name = 'Passkeys only'`, time.Now()); err != nil {
			return nil, err
		}
		return signInMethodPeople(t.Context(), tx)
	}()
	if _, limited := people["administrator"]; err != nil || limited || people["ines"] != everySignInMethod {
		t.Fatalf("people policies limit = %v, %v", people, err)
	}
}

// A policy that leaves passkeys out stops a passkey counting as someone's
// second step, so it asks about two-factor sign-in too.
func TestLeavingPasskeysOutAsksAboutTwoFactorSignIn(t *testing.T) {
	manager, session := newGroupsManager(t)
	ctx := t.Context()
	now := manager.clock.Now()
	insertFederatedIdentityTestPassword(t, manager, "ines", now)
	insertPolicyTestPasskey(t, manager, "ines", now)
	phones, err := manager.CreatePolicy(ctx, CreatePolicyOptions{ActorUserID: "administrator", ActorSessionID: session.ID, Name: "Phones"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.SetPolicyValues(ctx, SetPolicyValuesOptions{ActorUserID: "administrator", ActorSessionID: session.ID, PolicyID: phones.ID, Version: phones.Version,
		Changes: []policy.ValueChange{{Key: policy.MFARequired.Key, JSON: []byte(`true`)}, {Key: policy.MFAPasskeyCounts.Key, JSON: []byte(`true`)}}}); err != nil {
		t.Fatal(err)
	}
	ines := []policy.Target{{Kind: policy.TargetUser, ID: "ines"}}
	if _, err := manager.AssignPolicy(ctx, ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: session.ID, PolicyID: phones.ID, Targets: ines,
		TwoFactor: TwoFactorChoice{Confirmed: true}}); err != nil {
		t.Fatal(err)
	}

	passwords := signInMethodsPolicy(t, manager, session.ID, "Passwords only", policy.SignInPassword)
	assign := ChangePolicyAssignmentsOptions{ActorUserID: "administrator", ActorSessionID: session.ID, PolicyID: passwords, Targets: ines}
	// Ines uses a passkey, so the sign-in methods are asked about first.
	var methods *SignInMethodsConfirmationError
	if _, err := manager.AssignPolicy(ctx, assign); !errors.As(err, &methods) || methods.Preview.People != 1 || methods.Preview.BlockedTotal != 0 {
		t.Fatalf("unconfirmed = %v", err)
	}
	assign.SignInMethods = SignInMethodsChoice{Confirmed: true}
	var twoFactor *TwoFactorConfirmationError
	if _, err := manager.AssignPolicy(ctx, assign); !errors.As(err, &twoFactor) || twoFactor.Preview.People != 1 || twoFactor.Preview.WithoutApp[0].Username != "ines" {
		t.Fatalf("sign-in methods confirmed = %v", err)
	}
	assign.TwoFactor = TwoFactorChoice{Confirmed: true}
	if _, err := manager.AssignPolicy(ctx, assign); err != nil {
		t.Fatalf("both confirmed = %v", err)
	}
}

// The Users page finds the people whose policies leave out every way to
// sign in they have, and the policy pages count them by the policy that
// decides it.
func TestPeopleWhoseWaysToSignInAreAllLeftOutAreListedAndCounted(t *testing.T) {
	manager, session := newGroupsManager(t)
	ctx := t.Context()
	now := manager.clock.Now()
	// Ines has a password only; Pavel a password and a passkey; Noor a
	// passkey only; Quinn is invited and can only set a password up, as
	// this server doesn't offer Google. Olga has a password and no policy,
	// and Wren has no way to sign in at all, which no policy caused.
	for _, person := range []string{"quinn", "olga", "wren"} {
		insertActiveUser(t, manager, person, false, now)
	}
	if _, err := manager.db.Write().Exec(`UPDATE users SET status = 'pending' WHERE id = 'quinn'`); err != nil {
		t.Fatal(err)
	}
	for _, person := range []string{"ines", "pavel", "olga"} {
		insertFederatedIdentityTestPassword(t, manager, person, now)
	}
	for _, person := range []string{"pavel", "noor"} {
		insertPolicyTestPasskey(t, manager, person, now)
	}
	passkeys := signInMethodsPolicy(t, manager, session.ID, "Passkeys only", policy.SignInPasskey)
	for _, person := range []string{"ines", "pavel", "noor", "quinn", "wren"} {
		if _, err := manager.db.Write().Exec(`INSERT INTO policy_assignments (policy_id, target_kind, target_id, created_at) VALUES (?, 'user', ?, ?)`, passkeys, person, now); err != nil {
			t.Fatal(err)
		}
	}

	page, err := manager.ListAdministratorUserPage(ctx, "administrator", session.ID, AdministratorUserQuery{Attention: AdministratorUserAttentionCantSignIn})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, person := range page.Users {
		ids = append(ids, person.ID)
		if !person.CantSignIn || person.SignInPolicyID != passkeys || person.SignInPolicyName != "Passkeys only" {
			t.Errorf("%s = can't sign in %v, policy %q %q", person.ID, person.CantSignIn, person.SignInPolicyID, person.SignInPolicyName)
		}
	}
	if strings.Join(ids, ",") != "ines,quinn" || page.Counts.CantSignIn != 2 {
		t.Fatalf("can't sign in = %v, counted %d", ids, page.Counts.CantSignIn)
	}
	everyone, err := manager.ListAdministratorUserPage(ctx, "administrator", session.ID, AdministratorUserQuery{UserIDs: []string{"olga", "pavel"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, person := range everyone.Users {
		if person.CantSignIn {
			t.Errorf("%s is listed as unable to sign in", person.ID)
		}
		// The Default policy stores no ways to sign in here, so nothing
		// decides Olga's.
		if want := map[string]string{"olga": "", "pavel": passkeys}[person.ID]; person.SignInPolicyID != want {
			t.Errorf("%s's ways to sign in come from %q, want %q", person.ID, person.SignInPolicyID, want)
		}
	}
	counts, err := manager.CantSignInByPolicy(ctx, "administrator")
	if err != nil || len(counts) != 1 || counts[passkeys] != 2 {
		t.Fatalf("by policy = %v, %v", counts, err)
	}
	if _, err := manager.CantSignInByPolicy(ctx, "ines"); err == nil {
		t.Fatal("someone who isn't an administrator counted people")
	}

	// Allowing passwords again lets them in.
	found, err := manager.GetPolicy(ctx, "administrator", passkeys)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := policy.SignInMethods.Encode([]string{policy.SignInPasskey, policy.SignInPassword})
	if _, err := manager.SetPolicyValues(ctx, SetPolicyValuesOptions{ActorUserID: "administrator", ActorSessionID: session.ID, PolicyID: passkeys, Version: found.Policy.Version,
		Changes: []policy.ValueChange{{Key: policy.SignInMethods.Key, JSON: raw}}}); err != nil {
		t.Fatal(err)
	}
	if counts, err := manager.CantSignInByPolicy(ctx, "administrator"); err != nil || len(counts) != 0 {
		t.Fatalf("after allowing passwords = %v, %v", counts, err)
	}
}
