package admin

import (
	"context"
	"errors"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// A policy change asks first only when it takes something from people who
// use it now. auth reports whose settings a change changes
// (auth.PolicyImpactError); what that takes from them lives in their own
// databases, which the Hooks count (PolicyLossCounter). A change that
// takes nothing is sent again, confirmed, without asking.

// PolicyLoss is one thing a policy change takes from people: What names
// it ("mailboxes_stop", …), for Setting; Count of them, belonging to
// People people; Examples name the first few, as people see them: each
// thing when they're Named, such as mail accounts, otherwise each person.
type PolicyLoss struct {
	Setting  string
	What     string
	Count    int
	People   int
	Named    bool
	Examples []PolicyLossExample
}

// PolicyLossExample is one thing lost, named: whose, and what it's called,
// such as a mail account's name, when it has a name.
type PolicyLossExample struct {
	UserID   string
	Username string
	Name     string
	// Tab is the tab of the person's page that shows it.
	Tab string
}

// PolicyLossCounter is what Hooks implement to say what a policy change
// takes from people, given what it does to their settings. Hooks that
// don't implement it take nothing, so every change goes through.
type PolicyLossCounter interface {
	PolicyLosses(ctx context.Context, impact policy.Impact) ([]PolicyLoss, error)
}

// PolicyImpactError is a policy change waiting to be confirmed, with what
// it takes from people.
type PolicyImpactError struct {
	Losses []PolicyLoss
}

func (e *PolicyImpactError) Error() string {
	return "the change takes something from people who use it"
}

// withPolicyImpact runs a policy change with impact as its answer. When
// auth reports whose settings it changes, it counts what that takes: if
// nothing, it runs the change again, confirmed; otherwise it refuses it
// with the losses, to be confirmed.
func (s *Service) withPolicyImpact(ctx context.Context, impact auth.PolicyImpactChoice, run func(auth.PolicyImpactChoice) error) error {
	err := run(impact)
	var waiting *auth.PolicyImpactError
	if !errors.As(err, &waiting) {
		return err
	}
	var losses []PolicyLoss
	if counter, ok := s.hooks.(PolicyLossCounter); ok {
		if losses, err = counter.PolicyLosses(ctx, waiting.Impact); err != nil {
			return err
		}
	}
	if len(losses) > 0 {
		return &PolicyImpactError{Losses: losses}
	}
	return run(auth.PolicyImpactChoice{Confirmed: true})
}
