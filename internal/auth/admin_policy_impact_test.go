package auth

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// impactPeople are the people a refused change changes key for.
func impactPeople(t *testing.T, err error, key string) []string {
	t.Helper()
	var waiting *PolicyImpactError
	if !errors.As(err, &waiting) {
		t.Fatalf("change = %v, want it waiting for its impact to be confirmed", err)
	}
	var ids []string
	for _, change := range waiting.Impact.Changes[key] {
		ids = append(ids, change.UserID)
	}
	return ids
}

// A policy change that changes people's settings waits to be confirmed,
// says whose, and isn't made until it is. Two-factor sign-in and the ways
// to sign in have their own confirmations.
func TestPolicyChangesWaitWithWhoseSettingsTheyChange(t *testing.T) {
	manager, session := newGroupsManager(t)
	ctx := t.Context()
	exportOff := []policy.ValueChange{{Key: policy.MailExport.Key, JSON: json.RawMessage(`false`)}}
	set := func(policyID string, version int64, changes []policy.ValueChange, impact PolicyImpactChoice) error {
		_, err := manager.SetPolicyValues(ctx, SetPolicyValuesOptions{
			ActorUserID: "administrator", ActorSessionID: session.ID, PolicyID: policyID, Version: version, Changes: changes,
			TwoFactor: TwoFactorChoice{Confirmed: true}, SignInMethods: SignInMethodsChoice{Confirmed: true}, Impact: impact,
		})
		return err
	}
	exportFor := func(id string) bool {
		t.Helper()
		effective, err := policy.ForUser(ctx, manager.db.Read(), id)
		if err != nil {
			t.Fatal(err)
		}
		return effective.Bool(policy.MailExport)
	}

	// The Default policy reaches every webmail user, not administrators.
	err := set(policy.DefaultID, 0, exportOff, PolicyImpactChoice{})
	if got, want := impactPeople(t, err, policy.MailExport.Key), []string{"ines", "noor", "pavel"}; !slices.Equal(got, want) {
		t.Fatalf("turning export off changes it for %v, want %v", got, want)
	}
	if !exportFor("ines") {
		t.Fatal("an unconfirmed change was made")
	}
	if err := set(policy.DefaultID, 0, exportOff, PolicyImpactChoice{Confirmed: true}); err != nil {
		t.Fatalf("confirmed change = %v", err)
	}
	if exportFor("ines") {
		t.Fatal("the confirmed change wasn't made")
	}
	// Changing it to what it is changes nobody's.
	if err := set(policy.DefaultID, 1, exportOff, PolicyImpactChoice{}); err != nil {
		t.Fatalf("a change that changes nobody's settings = %v", err)
	}

	// Ways to sign in are confirmed on their own.
	passwordOnly := []policy.ValueChange{{Key: policy.SignInMethods.Key, JSON: json.RawMessage(`["password"]`)}}
	if err := set(policy.DefaultID, 1, passwordOnly, PolicyImpactChoice{}); err != nil {
		t.Fatalf("a change to the ways to sign in = %v, want only their own confirmation", err)
	}

	// Putting someone in a group with a policy changes only theirs.
	contractors, err := manager.CreatePolicy(ctx, CreatePolicyOptions{ActorUserID: "administrator", ActorSessionID: session.ID, Name: "Contractors"})
	if err != nil {
		t.Fatal(err)
	}
	if err := set(contractors.ID, contractors.Version, []policy.ValueChange{{Key: policy.MailExport.Key, JSON: json.RawMessage(`true`)}}, PolicyImpactChoice{}); err != nil {
		t.Fatalf("a policy assigned to nobody = %v", err)
	}
	group, err := manager.CreateGroup(ctx, CreateGroupOptions{ActorUserID: "administrator", ActorSessionID: session.ID, Name: "Field team"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.AssignPolicy(ctx, ChangePolicyAssignmentsOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, PolicyID: contractors.ID,
		Targets: []policy.Target{{Kind: policy.TargetGroup, ID: group.ID}},
	}); err != nil {
		t.Fatalf("assign to an empty group = %v", err)
	}
	_, err = manager.AddGroupMembers(ctx, ChangeGroupMembersOptions{
		ActorUserID: "administrator", ActorSessionID: session.ID, GroupID: group.ID, UserIDs: []string{"noor"},
	})
	if got := impactPeople(t, err, policy.MailExport.Key); !slices.Equal(got, []string{"noor"}) {
		t.Fatalf("adding Noor changes export for %v", got)
	}
	if exportFor("noor") {
		t.Fatal("Noor was added before the change was confirmed")
	}
}
