package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrSignInMethodNotAllowed means the person proved who they are, or asked
// to set a way to sign in up, with a method their policies leave out
// (policy.SignInMethods). Nothing else happened.
var ErrSignInMethodNotAllowed = errors.New("the policies don't allow this sign-in method")

// refuseSignInMethod records that userID proved who they are with a method
// their policies leave out, as a failed sign-in, or as a failed
// verification when sessionID is the session they verified in, and returns
// ErrSignInMethodNotAllowed. use, when given, runs in the same transaction
// first: it uses up what was presented, such as the passkey request or the
// provider's answer, so it can't be tried again.
func (m *Manager) refuseSignInMethod(ctx context.Context, userID, sessionID string, method AuthenticationMethod, use func(*sql.Tx) error) error {
	kind, actor := AuthEventLoginFailed, ""
	if sessionID != "" {
		kind, actor = AuthEventStepUpFailed, userID
	}
	err := m.runSecurityTransition(ctx, SecurityTransitionLoginCompletion, func(tx *sql.Tx) error {
		if use != nil {
			if err := use(tx); err != nil {
				return err
			}
		}
		return m.appendTransitionEvent(ctx, tx, actor, userID, sessionID, kind, false, AuthEventReasonMethodNotAllowed,
			transitionEventMetadata{Method: method})
	})
	if err != nil {
		return err
	}
	return ErrSignInMethodNotAllowed
}

// requireSignInMethod returns ErrSignInMethodNotAllowed when the person's
// policies leave method out, read with queryer as the other policy checks
// are. It's for setting a method up, so nothing is recorded.
func (m *Manager) requireSignInMethod(ctx context.Context, queryer authenticationPolicyQueryer, userID string, authVersion int64, method AuthenticationMethod) error {
	policy, err := m.loadAuthenticationPolicy(ctx, queryer, userID, authVersion)
	if err != nil {
		return err
	}
	if !policy.allowsSignInMethod(method) {
		return ErrSignInMethodNotAllowed
	}
	return nil
}

// userSignInMethods reads the ways userID's policies let them sign in,
// whatever their status, such as someone invited who hasn't signed in yet.
// Administrators and management users aren't limited. As
// queryAuthenticationPolicy.
func userSignInMethods(ctx context.Context, queryer authenticationPolicyQueryer, userID string) (signInMethodSet, error) {
	var userType UserType
	var isAdmin int
	if err := queryer.QueryRowContext(ctx, `SELECT user_type, is_admin FROM users WHERE id = ?`, userID).Scan(&userType, &isAdmin); err != nil {
		return 0, fmt.Errorf("load the person whose sign-in methods to check: %w", err)
	}
	if userType != UserTypeWebmail || isAdmin == 1 {
		return everySignInMethod, nil
	}
	return policySignInMethods(ctx, queryer, userID)
}
