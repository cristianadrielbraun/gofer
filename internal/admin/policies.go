package admin

import (
	"context"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// Policies are read with policies.read and changed with policies.manage;
// security settings, and assigning or deleting a policy that sets any,
// take policies.manage_security too. Every change needs a recently
// verified session and is recorded in the Activity log in the transaction
// that makes it.

// ListPolicies returns every policy in order, the Default policy last.
func (s *Service) ListPolicies(ctx context.Context, actor Actor) ([]auth.PolicySummary, error) {
	return s.auth.ListPolicies(ctx, actor.UserID)
}

// Policy returns a policy, its settings and who it's assigned to.
func (s *Service) Policy(ctx context.Context, actor Actor, policyID string) (*auth.PolicyDetail, error) {
	return s.auth.GetPolicy(ctx, actor.UserID, policyID)
}

// CreatePolicy adds a policy, last before the Default one.
func (s *Service) CreatePolicy(ctx context.Context, actor Actor, name, description string) (*policy.Policy, error) {
	return s.auth.CreatePolicy(ctx, auth.CreatePolicyOptions{
		ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, Name: name, Description: description,
	})
}

// UpdatePolicy renames a policy or changes its description, from the
// version the administrator loaded.
func (s *Service) UpdatePolicy(ctx context.Context, actor Actor, policyID string, version int64, name, description string) (*policy.Policy, error) {
	return s.auth.UpdatePolicy(ctx, auth.UpdatePolicyOptions{
		ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, PolicyID: policyID, Version: version, Name: name, Description: description,
	})
}

// DeletePolicy removes a policy, from the version the administrator loaded.
// signIn answers for the people it takes a way to sign in from, and
// impact for what else it takes from people: unconfirmed, the change is
// refused saying what it does.
func (s *Service) DeletePolicy(ctx context.Context, actor Actor, policyID string, version int64, signIn auth.SignInMethodsChoice, impact auth.PolicyImpactChoice) error {
	return s.withPolicyImpact(ctx, impact, func(impact auth.PolicyImpactChoice) error {
		return s.auth.DeletePolicy(ctx, actor.UserID, actor.SessionID, policyID, version, signIn, impact)
	})
}

// ReorderPolicies puts the policies in the order ids gives. signIn answers
// for the people the new order takes a way to sign in from, and impact
// for what else it takes from people.
func (s *Service) ReorderPolicies(ctx context.Context, actor Actor, ids []string, signIn auth.SignInMethodsChoice, impact auth.PolicyImpactChoice) error {
	return s.withPolicyImpact(ctx, impact, func(impact auth.PolicyImpactChoice) error {
		return s.auth.ReorderPolicies(ctx, actor.UserID, actor.SessionID, ids, signIn, impact)
	})
}

// SetPolicyValues changes a policy's settings, from the version the
// administrator loaded. twoFactor and signIn answer for the people it
// newly requires two-factor sign-in of, and those it takes a way to sign
// in from; impact for what else it takes from people.
func (s *Service) SetPolicyValues(ctx context.Context, actor Actor, policyID string, version int64, changes []policy.ValueChange, twoFactor auth.TwoFactorChoice, signIn auth.SignInMethodsChoice, impact auth.PolicyImpactChoice) (*policy.Policy, error) {
	var saved *policy.Policy
	err := s.withPolicyImpact(ctx, impact, func(impact auth.PolicyImpactChoice) (err error) {
		saved, err = s.auth.SetPolicyValues(ctx, auth.SetPolicyValuesOptions{
			ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, PolicyID: policyID, Version: version, Changes: changes,
			TwoFactor: twoFactor, SignInMethods: signIn, Impact: impact,
		})
		return err
	})
	return saved, err
}

// AssignPolicy gives a policy to up to MaxBulkPeople groups and people.
// twoFactor answers for the people it newly requires two-factor sign-in
// of, and signIn for those it takes a way to sign in from: unconfirmed,
// the change is refused with who they are. impact answers for what else
// it takes from people.
func (s *Service) AssignPolicy(ctx context.Context, actor Actor, policyID string, targets []policy.Target, twoFactor auth.TwoFactorChoice, signIn auth.SignInMethodsChoice, impact auth.PolicyImpactChoice) (*auth.PolicyAssignmentChange, error) {
	if err := checkPolicyTargets(targets); err != nil {
		return nil, err
	}
	var change *auth.PolicyAssignmentChange
	err := s.withPolicyImpact(ctx, impact, func(impact auth.PolicyImpactChoice) (err error) {
		change, err = s.auth.AssignPolicy(ctx, auth.ChangePolicyAssignmentsOptions{
			ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, PolicyID: policyID, Targets: targets,
			TwoFactor: twoFactor, SignInMethods: signIn, Impact: impact,
		})
		return err
	})
	return change, err
}

// UnassignPolicy takes a policy away from up to MaxBulkPeople groups and
// people. signIn answers for the people it takes a way to sign in from,
// and impact for what else it takes from people.
func (s *Service) UnassignPolicy(ctx context.Context, actor Actor, policyID string, targets []policy.Target, signIn auth.SignInMethodsChoice, impact auth.PolicyImpactChoice) (*auth.PolicyAssignmentChange, error) {
	if err := checkPolicyTargets(targets); err != nil {
		return nil, err
	}
	var change *auth.PolicyAssignmentChange
	err := s.withPolicyImpact(ctx, impact, func(impact auth.PolicyImpactChoice) (err error) {
		change, err = s.auth.UnassignPolicy(ctx, auth.ChangePolicyAssignmentsOptions{
			ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, PolicyID: policyID, Targets: targets, SignInMethods: signIn, Impact: impact,
		})
		return err
	})
	return change, err
}

func checkPolicyTargets(targets []policy.Target) error {
	switch {
	case len(targets) == 0:
		return errBulkNobody
	case len(targets) > MaxBulkPeople:
		return errBulkTooMany
	}
	return nil
}

// PoliciesOfGroup returns the policies assigned to a group, in order.
func (s *Service) PoliciesOfGroup(ctx context.Context, actor Actor, groupID string) ([]auth.TargetPolicy, error) {
	return s.auth.PoliciesOfGroup(ctx, actor.UserID, groupID)
}

// PoliciesOfPerson works out every setting's value for someone, and the
// policies that apply to them.
func (s *Service) PoliciesOfPerson(ctx context.Context, actor Actor, userID string) (*auth.PersonPolicies, error) {
	return s.auth.PoliciesOfPerson(ctx, actor.UserID, userID)
}

// ProtectedGroups returns the IDs of the groups a policy sets security
// settings for.
func (s *Service) ProtectedGroups(ctx context.Context, actor Actor) (map[string]bool, error) {
	return s.auth.ProtectedGroups(ctx, actor.UserID)
}

// ChangeProxyList changes the proxies a policy offers and its default
// proxy (auth.ChangeProxyList). impact answers for what the change takes
// from people.
func (s *Service) ChangeProxyList(ctx context.Context, actor Actor, policyID, value string, op auth.MailListOp, impact auth.PolicyImpactChoice) error {
	return s.withPolicyImpact(ctx, impact, func(impact auth.PolicyImpactChoice) error {
		return s.auth.ChangeProxyList(ctx, auth.ProxyListChange{
			ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, PolicyID: policyID, Value: value, Op: op, Impact: impact,
		})
	})
}

// ChangeMailList changes one of a policy's allowed mail lists: op adds or
// removes value, or sets a named policy's list or leaves it to the policies
// after it. impact answers for what the change takes from people.
func (s *Service) ChangeMailList(ctx context.Context, actor Actor, policyID, list, value string, op auth.MailListOp, impact auth.PolicyImpactChoice) (string, error) {
	var changed string
	err := s.withPolicyImpact(ctx, impact, func(impact auth.PolicyImpactChoice) (err error) {
		changed, err = s.auth.ChangeMailList(ctx, auth.MailListChange{
			ActorUserID: actor.UserID, ActorSessionID: actor.SessionID, PolicyID: policyID, List: list, Value: value, Op: op, Impact: impact,
		})
		return err
	})
	return changed, err
}
