package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/policy"
)

var ErrAuthenticationPolicyNotSatisfied = errors.New("authentication assurance does not satisfy policy")

type authenticationPolicy struct {
	AuthVersion         int64
	PasskeyTOTPRequired bool
	// PasskeyCountsAsSecondFactor is an administrator's choice for one
	// person's individual requirement: a verified passkey satisfies it on its
	// own. Administrator and instance-wide requirements always take the app.
	PasskeyCountsAsSecondFactor bool
	RequiresMFA                 bool
	MFAEnrollmentRequired       bool
	HasEnrolledMFA              bool
	UserMFARequired             bool
	AdministratorMFARequired    bool
	InstanceMFARequired         bool
	// PolicyMFARequired: a named policy requires it of the person
	// (internal/policy). Like their individual requirement, it applies at
	// their next sign-in, and their sessions until then stay.
	// PolicyPasskeyCounts: that policy lets a passkey be the second step.
	PolicyMFARequired   bool
	PolicyPasskeyCounts bool
	// SignInMethods are the ways the person's policies let them start
	// signing in. Administrators have them all.
	SignInMethods signInMethodSet
}

// signInMethodSet holds the ways to start signing in as bits, so an
// authenticationPolicy can still be compared as a whole.
type signInMethodSet uint8

const (
	signInWithPassword signInMethodSet = 1 << iota
	signInWithPasskey
	signInWithGoogle
	signInWithMicrosoft
	signInWithOIDC
	signInWithMail

	everySignInMethod = signInWithPassword | signInWithPasskey | signInWithGoogle | signInWithMicrosoft | signInWithOIDC | signInWithMail
)

// signInMethodBit is the method's bit, or false for the methods policies
// don't limit: the authenticator app and recovery codes, which are only
// ever a second step.
func signInMethodBit(method AuthenticationMethod) (signInMethodSet, bool) {
	switch method {
	case AuthenticationMethodPassword:
		return signInWithPassword, true
	case AuthenticationMethodPasskey:
		return signInWithPasskey, true
	case AuthenticationMethodFederatedGoogle:
		return signInWithGoogle, true
	case AuthenticationMethodFederatedMicrosoft:
		return signInWithMicrosoft, true
	case AuthenticationMethodFederatedOIDC:
		return signInWithOIDC, true
	case AuthenticationMethodMailPassword:
		return signInWithMail, true
	}
	return 0, false
}

// parseSignInMethodSet reads a stored policy.SignInMethods value.
func parseSignInMethodSet(raw string) (signInMethodSet, error) {
	methods, err := policy.ParseSignInMethods(raw)
	if err != nil {
		return 0, err
	}
	return newSignInMethodSet(methods), nil
}

// newSignInMethodSet is the set of policy.SignInMethods' choices.
func newSignInMethodSet(methods []string) signInMethodSet {
	var set signInMethodSet
	for _, method := range methods {
		switch method {
		case policy.SignInPassword:
			set |= signInWithPassword
		case policy.SignInPasskey:
			set |= signInWithPasskey
		case policy.SignInGoogle:
			set |= signInWithGoogle
		case policy.SignInMicrosoft:
			set |= signInWithMicrosoft
		case policy.SignInOIDC:
			set |= signInWithOIDC
		case policy.SignInMail:
			set |= signInWithMail
		}
	}
	return set
}

// policySignInMethods reads the ways the person's policies let them start
// signing in, with queryer, as policyTwoFactor does.
func policySignInMethods(ctx context.Context, queryer authenticationPolicyQueryer, userID string) (signInMethodSet, error) {
	var raw string
	if err := queryer.QueryRowContext(ctx, policy.SignInMethodsForUserSQL(), userID, userID).Scan(&raw); err != nil {
		return 0, fmt.Errorf("check which sign-in methods the policies allow: %w", err)
	}
	set, err := parseSignInMethodSet(raw)
	if err != nil {
		return 0, fmt.Errorf("read the sign-in methods the policies allow: %w", err)
	}
	return set, nil
}

// allowsSignInMethod reports whether the person may use method: to start
// signing in, to verify again, or to set it up. The authenticator app and
// recovery codes are always allowed.
func (p authenticationPolicy) allowsSignInMethod(method AuthenticationMethod) bool {
	bit, limited := signInMethodBit(method)
	return !limited || p.SignInMethods&bit != 0
}

type authenticationPolicyQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func resolveAuthenticationPolicy(authVersion int64, mfaRequired, isAdmin, instanceMFARequired bool) authenticationPolicy {
	return authenticationPolicy{
		AuthVersion:              authVersion,
		PasskeyTOTPRequired:      true,
		RequiresMFA:              mfaRequired || isAdmin || instanceMFARequired,
		MFAEnrollmentRequired:    mfaRequired || isAdmin || instanceMFARequired,
		UserMFARequired:          mfaRequired,
		AdministratorMFARequired: isAdmin,
		InstanceMFARequired:      instanceMFARequired,
		SignInMethods:            everySignInMethod,
	}
}

// policyTwoFactor reports whether a named policy requires two-factor
// sign-in of the person, and whether that policy lets a passkey be the
// second step, read with queryer: inside the caller's transaction when it
// has one, so a policy change can't come between the check and what it
// guards.
func policyTwoFactor(ctx context.Context, queryer authenticationPolicyQueryer, userID string) (required, passkeyCounts bool, err error) {
	if err := queryer.QueryRowContext(ctx, policy.TwoFactorForUserSQL(), userID, userID).Scan(&required, &passkeyCounts); err != nil {
		return false, false, fmt.Errorf("check whether a policy requires two-factor sign-in: %w", err)
	}
	return required, passkeyCounts, nil
}

// withPolicyMFA adds a named policy's requirement.
func (p authenticationPolicy) withPolicyMFA(required, passkeyCounts bool) authenticationPolicy {
	if required {
		p.PolicyMFARequired, p.RequiresMFA, p.MFAEnrollmentRequired = true, true, true
		p.PolicyPasskeyCounts = passkeyCounts
	}
	return p
}

func (policy authenticationPolicy) allowsAssurance(assurance AssuranceLevel) bool {
	if !assurance.Valid() {
		return false
	}
	if !policy.RequiresMFA {
		return true
	}
	// Verified passkeys already provide multiple factors. A separate TOTP
	// challenge is optional for webmail users, while passwords and federated
	// sign-ins still obtain multi_factor assurance through TOTP. A required
	// second step accepts a passkey only when the administrator chose that.
	return assurance == AssuranceLevelMultiFactor ||
		(assurance == AssuranceLevelPhishingResistant && !policy.PasskeyTOTPRequired &&
			(!policy.MFAEnrollmentRequired || policy.PasskeyCountsAsSecondFactor))
}

// appMustStay says whether the authenticator app has to stay: a required
// second step needs it, unless that requirement also accepts one of the
// person's passkeys.
func (policy authenticationPolicy) appMustStay(passkeyCount int) bool {
	return policy.MFAEnrollmentRequired && !(policy.PasskeyCountsAsSecondFactor && passkeyCount > 0)
}

// allowsExistingSession preserves sessions that were valid before an
// individual user's MFA policy was strengthened or enrolled MFA began being
// enforced at sign-in. Enrollment mutations explicitly revoke other sessions.
// Administrator and instance-wide MFA policy remain immediate session requirements; individual
// policy is enforced when the user's next authentication creates a session.
func (policy authenticationPolicy) allowsExistingSession(assurance AssuranceLevel) bool {
	if !assurance.Valid() {
		return false
	}
	if policy.allowsAssurance(assurance) {
		return true
	}
	return !policy.AdministratorMFARequired && !policy.InstanceMFARequired
}

func (policy authenticationPolicy) allowsStepUpMethod(method AuthenticationMethod) bool {
	if !method.Valid() || method == AuthenticationMethodLegacy || !policy.allowsSignInMethod(method) {
		return false
	}
	if !policy.RequiresMFA {
		return true
	}
	return method == AuthenticationMethodPasskey || method == AuthenticationMethodTOTP || method == AuthenticationMethodRecoveryCode
}

func queryAuthenticationPolicy(ctx context.Context, queryer authenticationPolicyQueryer, userID string, expectedAuthVersion int64) (authenticationPolicy, error) {
	var authVersion int64
	var mfaRequired, isAdmin, passkeyTOTPRequired, mfaPasskeyCounts int
	var userType UserType
	var instanceMFAPolicy InstanceMFAPolicy
	err := queryer.QueryRowContext(ctx, `
		SELECT u.auth_version, u.mfa_required, u.is_admin, u.user_type,
		       u.passkey_totp_required, u.mfa_passkey_counts,
		       COALESCE((SELECT state.mfa_policy FROM auth_system_state state WHERE state.id = 1), 'administrators')
		FROM users u
		WHERE u.id = ? AND u.status = 'active'
		  AND (? = 0 OR u.auth_version = ?)`, userID, expectedAuthVersion, expectedAuthVersion,
	).Scan(&authVersion, &mfaRequired, &isAdmin, &userType, &passkeyTOTPRequired, &mfaPasskeyCounts, &instanceMFAPolicy)
	if errors.Is(err, sql.ErrNoRows) {
		return authenticationPolicy{}, ErrUserNotActive
	}
	if err != nil {
		return authenticationPolicy{}, fmt.Errorf("load authentication policy: %w", err)
	}
	if !instanceMFAPolicy.Valid() {
		return authenticationPolicy{}, fmt.Errorf("%w: %q", ErrInstanceMFAPolicyInvalid, instanceMFAPolicy)
	}
	if userType == UserTypeManagement && isAdmin != 1 {
		return authenticationPolicy{}, ErrUserNotActive
	}
	resolved := resolveAuthenticationPolicy(authVersion, mfaRequired == 1, isAdmin == 1, instanceMFAPolicy.RequiresAllUsers())
	// Policies reach webmail users only.
	if userType == UserTypeWebmail && isAdmin != 1 {
		required, passkeyCounts, err := policyTwoFactor(ctx, queryer, userID)
		if err != nil {
			return authenticationPolicy{}, err
		}
		resolved = resolved.withPolicyMFA(required, passkeyCounts)
		resolved.SignInMethods, err = policySignInMethods(ctx, queryer, userID)
		if err != nil {
			return authenticationPolicy{}, err
		}
	}
	policy := resolved
	// An individual requirement and a policy's can each accept a passkey on
	// a webmail user; when both apply, both must. Administrators and the
	// requirement for everyone always take the app, and a passkey the
	// policies leave out can't be the second step.
	policy.PasskeyCountsAsSecondFactor = userType == UserTypeWebmail && isAdmin != 1 && !policy.InstanceMFARequired &&
		policy.allowsSignInMethod(AuthenticationMethodPasskey) &&
		(policy.UserMFARequired || policy.PolicyMFARequired) &&
		(!policy.UserMFARequired || mfaPasskeyCounts == 1) &&
		(!policy.PolicyMFARequired || policy.PolicyPasskeyCounts)
	// Management identities are outside this feature; never permit them to
	// bypass the separate factor based on a webmail-only preference.
	policy.PasskeyTOTPRequired = userType != UserTypeWebmail || passkeyTOTPRequired == 1 ||
		(policy.MFAEnrollmentRequired && !policy.PasskeyCountsAsSecondFactor)
	return policy, nil
}

func (m *Manager) loadAuthenticationPolicy(ctx context.Context, queryer authenticationPolicyQueryer, userID string, expectedAuthVersion int64) (authenticationPolicy, error) {
	if err := m.requirePersonalProfile(ctx, queryer, userID); err != nil {
		return authenticationPolicy{}, err
	}
	policy, err := queryAuthenticationPolicy(ctx, queryer, userID, expectedAuthVersion)
	if err != nil {
		return authenticationPolicy{}, err
	}
	return m.withEnrolledMFAPolicy(ctx, queryer, userID, policy)
}

func (m *Manager) withEnrolledMFAPolicy(ctx context.Context, queryer authenticationPolicyQueryer, userID string, policy authenticationPolicy) (authenticationPolicy, error) {
	enrolled, err := userHasSecondFactor(ctx, queryer, userID)
	if err != nil {
		return authenticationPolicy{}, err
	}
	policy.HasEnrolledMFA = enrolled
	policy.RequiresMFA = policy.MFAEnrollmentRequired || enrolled
	if policy.PasskeyCountsAsSecondFactor && !enrolled {
		// "Also ask for the app code after a passkey" can only ask for an
		// app the person has; without one, the passkey is the second step.
		policy.PasskeyTOTPRequired = false
	}
	return policy, nil
}

func (m *Manager) requireAuthenticationAssurance(ctx context.Context, queryer authenticationPolicyQueryer, userID string, expectedAuthVersion int64, assurance AssuranceLevel) (authenticationPolicy, error) {
	policy, err := m.loadAuthenticationPolicy(ctx, queryer, userID, expectedAuthVersion)
	if err != nil {
		return authenticationPolicy{}, err
	}
	if !policy.allowsAssurance(assurance) {
		return authenticationPolicy{}, ErrAuthenticationPolicyNotSatisfied
	}
	return policy, nil
}

func hasRecentSecurityStepUp(session *Session, policy authenticationPolicy, now time.Time) bool {
	if session == nil || session.StepUpAt == nil || !policy.allowsAssurance(session.AssuranceLevel) ||
		!policy.allowsStepUpMethod(session.StepUpMethod) {
		return false
	}
	stepUpAt := session.StepUpAt.UTC()
	return !stepUpAt.After(now) && !stepUpAt.Before(now.Add(-securityStepUpMaximumAge))
}

// hasSecurityStepUpSince reports whether the session verified at since or
// later, by a way the policy still accepts, with no age limit.
func hasSecurityStepUpSince(session *Session, policy authenticationPolicy, since time.Time) bool {
	if session == nil || session.StepUpAt == nil || !policy.allowsAssurance(session.AssuranceLevel) ||
		!policy.allowsStepUpMethod(session.StepUpMethod) {
		return false
	}
	return !session.StepUpAt.UTC().Before(since)
}

func (m *Manager) sessionHasRecentSecurityStepUp(ctx context.Context, session *Session, now time.Time) (bool, error) {
	if session == nil {
		return false, nil
	}
	policy, err := m.loadAuthenticationPolicy(ctx, m.db.Read(), session.UserID, session.AuthVersion)
	if errors.Is(err, ErrUserNotActive) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return hasRecentSecurityStepUp(session, policy, now), nil
}

func (m *Manager) requireRecentSecurityStepUp(ctx context.Context, session *Session, now time.Time) error {
	recent, err := m.sessionHasRecentSecurityStepUp(ctx, session, now)
	if err != nil {
		return err
	}
	if !recent {
		return ErrRecentStepUpRequired
	}
	return nil
}

// RequireRecentSecurityStepUp verifies that the bearer identifies an active
// session whose current assurance policy and most recent verification permit a
// sensitive action. Callers must still enforce ownership, role, and CSRF at
// their own boundary.
func (m *Manager) RequireRecentSecurityStepUp(ctx context.Context, sessionToken string) error {
	session, err := m.GetSessionByToken(ctx, sessionToken)
	if err != nil {
		return err
	}
	if session == nil {
		return ErrSecuritySessionInvalid
	}
	return m.requireRecentSecurityStepUp(ctx, session, m.clock.Now().UTC())
}
