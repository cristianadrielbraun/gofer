package auth

import (
	"context"
	"database/sql"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// A policy change can take something from people who use it now: their
// mailboxes stop connecting, an export pauses, a lock overrides what they
// chose. Every policy change — a value, assigning or taking a policy
// away, deleting or reordering policies, group membership, deleting a
// group — first reports whose settings it changes, unless the
// administrator already confirmed it. What each change takes lives in
// people's own databases, so the caller works that out outside the
// change's transaction, and asks before sending the change again,
// confirmed, when it takes something.

// PolicyImpactChoice is the administrator's answer about what a change
// takes from people: confirmed, having seen it.
type PolicyImpactChoice struct {
	Confirmed bool
}

// PolicyImpactError refuses a change that changes someone's settings
// until it's confirmed, saying whose: by setting key, each person whose
// value or lock it changes, with all their settings before and after.
// Two-factor sign-in and the ways to sign in aren't in it; they have their
// own confirmations.
type PolicyImpactError struct {
	Impact policy.Impact
}

func (e *PolicyImpactError) Error() string {
	return "the change changes people's settings"
}

// ownConfirmation are the settings whose changes are confirmed on their
// own (guardTwoFactor, guardSignInMethods).
var ownConfirmation = []string{policy.MFARequired.Key, policy.MFAPasskeyCounts.Key, policy.SignInMethods.Key}

// guardPolicyImpact runs change and, unless choice confirms it, works out
// whose settings it changes. Any change is refused with a
// PolicyImpactError, and its transaction undone.
func guardPolicyImpact(ctx context.Context, tx *sql.Tx, choice PolicyImpactChoice, change func() error) error {
	if choice.Confirmed {
		return change()
	}
	before, err := policy.Everyone(ctx, tx)
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	after, err := policy.Everyone(ctx, tx)
	if err != nil {
		return err
	}
	impact := policy.Compare(before, after).Without(ownConfirmation...)
	if len(impact.Changes) == 0 {
		return nil
	}
	return &PolicyImpactError{Impact: impact}
}
