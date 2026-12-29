// Package admin is the one way administrative work gets done. The admin
// console calls it today; the admin API and the command line will. Each
// change takes the Actor asking for it; auth checks the permission and
// records the change in the change's own transaction; once the change has
// committed, the rest of Gofer hears about it through Hooks. Errors come
// back with a Code, so every caller can answer them its own way without
// knowing auth's errors.
package admin

import (
	"context"
	"errors"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/directory"
	"github.com/cristianadrielbraun/gofer/internal/policy"
)

// Actor is the administrator asking for a change, and the session they
// ask from: permissions that need a recent verification look at it.
type Actor struct {
	UserID    string
	SessionID string
}

// ActorFromContext is the signed-in administrator making a request.
func ActorFromContext(ctx context.Context) (Actor, bool) {
	user, session := auth.GetCurrentUser(ctx), auth.GetCurrentSession(ctx)
	if user == nil || session == nil {
		return Actor{}, false
	}
	return Actor{UserID: user.ID, SessionID: session.ID}, true
}

// Code says why a change didn't go through, in words no language owns.
type Code string

const (
	// CodeForbidden: the actor may not make this change.
	CodeForbidden Code = "forbidden"
	// CodeVerificationRequired: the session must verify again first.
	CodeVerificationRequired Code = "verification_required"
	// CodeInvalid: the request itself is wrong, such as a bad field.
	CodeInvalid Code = "invalid"
	// CodeConfirmation: a typed confirmation didn't match.
	CodeConfirmation Code = "confirmation"
	// CodeUnavailable: the person or invitation can't take this change
	// now: gone, of the wrong kind, or in the wrong state.
	CodeUnavailable Code = "unavailable"
	// CodeInvitationInactive: the invitation was used, revoked or expired.
	CodeInvitationInactive Code = "invitation_inactive"
	// CodeLastAdministrator: the change would leave no active
	// administrator.
	CodeLastAdministrator Code = "last_administrator"
	// CodeNeedsAuthenticator: the change needs an authenticator app set
	// up first.
	CodeNeedsAuthenticator Code = "needs_authenticator"
	// CodeSignInMethods: the change takes a way to sign in from people who
	// use it, and waits to be confirmed (auth.SignInMethodsConfirmationError
	// says what it does).
	CodeSignInMethods Code = "sign_in_methods"
	// CodePolicyImpact: the change takes something else from people who
	// use it, and waits to be confirmed (PolicyImpactError says what).
	CodePolicyImpact Code = "policy_impact"
	// CodeNameTaken: another group or policy already has the name, or the
	// domain already has a mail server.
	CodeNameTaken Code = "name_taken"
	// CodeStale: the change was made from an outdated copy; load it again.
	CodeStale Code = "stale"
	// CodeTooMany: a bulk change names more people than it takes at once.
	CodeTooMany Code = "too_many"
	// CodeNotFound: the person, or the thing asked for, doesn't exist or
	// isn't one the actor can see.
	CodeNotFound Code = "not_found"
	// CodeInternal: something broke; the error says what.
	CodeInternal Code = "internal"
)

// CodeOf says why err stopped a change.
func CodeOf(err error) Code {
	var validation *auth.AdministratorUserInvitationValidationError
	switch {
	case err == nil:
		return ""
	case errors.Is(err, authz.ErrForbidden), errors.Is(err, auth.ErrAPITokenInvalid):
		return CodeForbidden
	case errors.Is(err, auth.ErrAdministratorUserNotFound):
		return CodeNotFound
	case errors.Is(err, auth.ErrRecentStepUpRequired):
		return CodeVerificationRequired
	case errors.As(err, &validation), errors.Is(err, auth.ErrAdministratorUserStatusInvalid),
		errors.Is(err, errBulkActionInvalid), errors.Is(err, errBulkNobody), errors.Is(err, errBulkNeedsGroup),
		errors.Is(err, directory.ErrNameInvalid), errors.Is(err, directory.ErrDescriptionLong),
		errors.Is(err, policy.ErrNameInvalid), errors.Is(err, policy.ErrDescriptionLong), errors.Is(err, policy.ErrValueInvalid),
		errors.Is(err, policy.ErrKeyInvalid), errors.Is(err, policy.ErrUnknownSetting), errors.Is(err, policy.ErrInstanceOnly),
		errors.Is(err, policy.ErrAdapted), errors.Is(err, policy.ErrEnforcedOutsideDefault), errors.Is(err, policy.ErrOrderInvalid),
		errors.Is(err, policy.ErrDefaultPolicy), errors.As(err, new(*auth.MailLoginServerInvalidError)),
		errors.Is(err, auth.ErrAdministratorRoleInvalid), errors.Is(err, auth.ErrAdministratorRoleNotScopable),
		errors.As(err, new(*auth.ServiceAccountValidationError)), errors.Is(err, auth.ErrServiceAccountRoleInvalid),
		errors.Is(err, auth.ErrAPITokenLifetimeInvalid):
		return CodeInvalid
	case errors.Is(err, directory.ErrNameTaken), errors.Is(err, policy.ErrNameTaken), errors.Is(err, auth.ErrMailLoginServerExists):
		return CodeNameTaken
	case errors.Is(err, directory.ErrStale), errors.Is(err, policy.ErrStale), errors.Is(err, auth.ErrMailLoginStale):
		return CodeStale
	case errors.Is(err, errBulkTooMany):
		return CodeTooMany
	case errors.Is(err, auth.ErrAdministratorUserDeletionConfirmationInvalid):
		return CodeConfirmation
	case errors.Is(err, auth.ErrAdministratorUserInvitationNotActive):
		return CodeInvitationInactive
	case errors.Is(err, auth.ErrLastActiveAdmin):
		return CodeLastAdministrator
	case errors.Is(err, auth.ErrInstanceMFAEnrollmentNeeded):
		return CodeNeedsAuthenticator
	case errors.As(err, new(*auth.SignInMethodsConfirmationError)):
		return CodeSignInMethods
	case errors.As(err, new(*PolicyImpactError)):
		return CodePolicyImpact
	case errors.Is(err, auth.ErrAdministratorUserInvitationTargetInvalid),
		errors.Is(err, auth.ErrAdministratorUserMFATargetInvalid),
		errors.Is(err, auth.ErrAdministratorUserStatusTargetInvalid),
		errors.Is(err, auth.ErrEnrollmentTokenTargetInvalid),
		errors.Is(err, auth.ErrAdministratorUserDeletionTargetInvalid),
		errors.Is(err, auth.ErrAdministratorUserSignOutTargetInvalid),
		errors.Is(err, auth.ErrAdministratorRoleTargetInvalid),
		errors.Is(err, auth.ErrAdministratorUserSessionGone),
		errors.Is(err, auth.ErrMailLoginTargetInvalid), errors.Is(err, auth.ErrMailLoginOff),
		errors.Is(err, auth.ErrMailLoginAccountUnsuitable), errors.Is(err, auth.ErrMailLoginAccountChanged),
		errors.Is(err, auth.ErrMailLoginAddressTaken), errors.Is(err, auth.ErrMailLoginRejected),
		errors.Is(err, auth.ErrMailLoginServerUnavailable), errors.Is(err, auth.ErrSignInMethodNotAllowed),
		errors.Is(err, auth.ErrMailLoginServerNotFound),
		errors.Is(err, errCredentialResetTarget),
		errors.Is(err, directory.ErrNotFound), errors.Is(err, directory.ErrPersonNotFound),
		errors.Is(err, policy.ErrNotFound), errors.Is(err, policy.ErrTargetNotFound),
		errors.Is(err, auth.ErrGroupMemberInvalid), errors.As(err, new(*auth.GroupTakesNewPeopleError)),
		errors.Is(err, auth.ErrServiceAccountNotFound), errors.Is(err, auth.ErrAPITokenNotFound),
		errors.Is(err, auth.ErrServiceAccountSignIn):
		return CodeUnavailable
	}
	return CodeInternal
}

// HookError is a change that committed, followed by something the rest of
// Gofer failed to do about it. The change stands; the caller says so.
type HookError struct {
	Err error
}

func (err *HookError) Error() string { return "after the change: " + err.Err.Error() }
func (err *HookError) Unwrap() error { return err.Err }
