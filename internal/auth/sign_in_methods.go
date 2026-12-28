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

// ErrPasskeySignInRequired means the person proved who they are with a
// password or a sign-in provider, but needs a second step and has a passkey
// and no authenticator app, so they have to sign in with the passkey.
// Nothing else happened.
var ErrPasskeySignInRequired = errors.New("this person has to sign in with their passkey")

// refuseSignInMethod records that userID proved who they are with a method
// their policies leave out, as a failed sign-in, or as a failed
// verification when sessionID is the session they verified in, and returns
// ErrSignInMethodNotAllowed. use, when given, runs in the same transaction
// first: it uses up what was presented, such as the passkey request or the
// provider's answer, so it can't be tried again.
func (m *Manager) refuseSignInMethod(ctx context.Context, userID, sessionID string, method AuthenticationMethod, use func(*sql.Tx) error) error {
	if err := m.recordRefusedMethod(ctx, userID, sessionID, method, AuthEventReasonMethodNotAllowed, use); err != nil {
		return err
	}
	return ErrSignInMethodNotAllowed
}

// refuseWithoutPasskey records that userID proved who they are with method
// when only their passkey will do (needsPasskeySignIn), as a failed sign-in,
// and returns ErrPasskeySignInRequired. use is refuseSignInMethod's.
func (m *Manager) refuseWithoutPasskey(ctx context.Context, userID string, method AuthenticationMethod, use func(*sql.Tx) error) error {
	if err := m.recordRefusedMethod(ctx, userID, "", method, AuthEventReasonPasskeyRequired, use); err != nil {
		return err
	}
	return ErrPasskeySignInRequired
}

// recordRefusedMethod is what refuseSignInMethod and refuseWithoutPasskey
// record, with reason.
func (m *Manager) recordRefusedMethod(ctx context.Context, userID, sessionID string, method AuthenticationMethod, reason AuthEventReason, use func(*sql.Tx) error) error {
	kind, actor := AuthEventLoginFailed, ""
	if sessionID != "" {
		kind, actor = AuthEventStepUpFailed, userID
	}
	return m.runSecurityTransition(ctx, SecurityTransitionLoginCompletion, func(tx *sql.Tx) error {
		if use != nil {
			if err := use(tx); err != nil {
				return err
			}
		}
		return m.appendTransitionEvent(ctx, tx, actor, userID, sessionID, kind, false, reason,
			transitionEventMetadata{Method: method})
	})
}

// needsPasskeySignIn reports whether userID, who needs a second step and
// has no authenticator app, has to sign in with a passkey instead of with
// method. Setting up an app after a password or a sign-in provider would
// let whoever has only that choose the second step themselves, so it's for
// people who have none yet. Someone whose passkeys can't be used to sign in
// here, because their policies leave them out or this server's address
// changed, counts as having none. A lost passkey is replaced with a reset
// token.
func (m *Manager) needsPasskeySignIn(ctx context.Context, queryer authenticationPolicyQueryer, userID string, method AuthenticationMethod) (bool, error) {
	if method == AuthenticationMethodPasskey {
		return false, nil
	}
	_, rpID, err := canonicalWebAuthnRelyingParty(m.config.BaseURL)
	if err != nil {
		// Browsers offer no passkeys at this address.
		return false, nil
	}
	var hasPasskey bool
	if err := queryer.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM users u
			JOIN webauthn_users wu ON wu.user_id = u.id AND wu.rp_id = ?
			JOIN webauthn_credentials wc ON wc.user_id = u.id AND wc.rp_id = wu.rp_id
			WHERE u.id = ? AND u.user_type = 'webmail' AND wc.revoked_at IS NULL
			  AND wc.credential_ciphertext IS NOT NULL AND wc.key_version IS NOT NULL
		)`, rpID, userID,
	).Scan(&hasPasskey); err != nil {
		return false, fmt.Errorf("check for a passkey to sign in with: %w", err)
	}
	if !hasPasskey {
		return false, nil
	}
	methods, err := userSignInMethods(ctx, queryer, userID)
	if err != nil {
		return false, err
	}
	return methods&signInWithPasskey != 0, nil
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
