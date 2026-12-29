package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/google/uuid"
)

type AuthenticationMethod string

const (
	AuthenticationMethodLegacy             AuthenticationMethod = "legacy"
	AuthenticationMethodPassword           AuthenticationMethod = "password"
	AuthenticationMethodPasskey            AuthenticationMethod = "passkey"
	AuthenticationMethodTOTP               AuthenticationMethod = "totp"
	AuthenticationMethodRecoveryCode       AuthenticationMethod = "recovery_code"
	AuthenticationMethodFederatedGoogle    AuthenticationMethod = "federated_google"
	AuthenticationMethodFederatedMicrosoft AuthenticationMethod = "federated_microsoft"
	AuthenticationMethodFederatedOIDC      AuthenticationMethod = "federated_oidc"
	// AuthenticationMethodMailPassword: the address and password of the
	// person's login account, checked with its mail server.
	AuthenticationMethodMailPassword AuthenticationMethod = "mail_password"
)

type AssuranceLevel string

const (
	AssuranceLevelLegacy            AssuranceLevel = "legacy"
	AssuranceLevelSingleFactor      AssuranceLevel = "single_factor"
	AssuranceLevelMultiFactor       AssuranceLevel = "multi_factor"
	AssuranceLevelPhishingResistant AssuranceLevel = "phishing_resistant"
)

type ChallengePurpose string

const (
	ChallengePurposeLogin               ChallengePurpose = "login"
	ChallengePurposeMFA                 ChallengePurpose = "mfa"
	ChallengePurposeEnrollment          ChallengePurpose = "enrollment"
	ChallengePurposeRecovery            ChallengePurpose = "recovery"
	ChallengePurposeStepUp              ChallengePurpose = "step_up"
	ChallengePurposeFederatedLogin      ChallengePurpose = "federated_login"
	ChallengePurposeFederatedLink       ChallengePurpose = "federated_link"
	ChallengePurposeFederatedEnrollment ChallengePurpose = "federated_enrollment"
)

type SessionRevocationReason string

const (
	SessionRevocationLogout            SessionRevocationReason = "logout"
	SessionRevocationUserDisabled      SessionRevocationReason = "user_disabled"
	SessionRevocationUserStatusChanged SessionRevocationReason = "user_status_changed"
	SessionRevocationCredentialReset   SessionRevocationReason = "credential_reset"
	SessionRevocationAdminAction       SessionRevocationReason = "admin_action"
	SessionRevocationExpired           SessionRevocationReason = "expired"
	SessionRevocationRotation          SessionRevocationReason = "rotation"
	SessionRevocationRoleChanged       SessionRevocationReason = "role_changed"
)

func (method AuthenticationMethod) Valid() bool {
	switch method {
	case AuthenticationMethodLegacy,
		AuthenticationMethodPassword,
		AuthenticationMethodPasskey,
		AuthenticationMethodTOTP,
		AuthenticationMethodRecoveryCode,
		AuthenticationMethodFederatedGoogle,
		AuthenticationMethodFederatedMicrosoft,
		AuthenticationMethodFederatedOIDC,
		AuthenticationMethodMailPassword:
		return true
	default:
		return false
	}
}

func (level AssuranceLevel) Valid() bool {
	switch level {
	case AssuranceLevelLegacy,
		AssuranceLevelSingleFactor,
		AssuranceLevelMultiFactor,
		AssuranceLevelPhishingResistant:
		return true
	default:
		return false
	}
}

func (purpose ChallengePurpose) Valid() bool {
	switch purpose {
	case ChallengePurposeLogin,
		ChallengePurposeMFA,
		ChallengePurposeEnrollment,
		ChallengePurposeRecovery,
		ChallengePurposeStepUp,
		ChallengePurposeFederatedLogin,
		ChallengePurposeFederatedLink,
		ChallengePurposeFederatedEnrollment:
		return true
	default:
		return false
	}
}

func (reason SessionRevocationReason) Valid() bool {
	switch reason {
	case SessionRevocationLogout,
		SessionRevocationUserDisabled,
		SessionRevocationUserStatusChanged,
		SessionRevocationCredentialReset,
		SessionRevocationAdminAction,
		SessionRevocationExpired,
		SessionRevocationRotation,
		SessionRevocationRoleChanged:
		return true
	default:
		return false
	}
}

type AuthEventType string

const (
	AuthEventPrimaryVerified              AuthEventType = "primary_verified"
	AuthEventLoginSucceeded               AuthEventType = "login_succeeded"
	AuthEventLoginFailed                  AuthEventType = "login_failed"
	AuthEventSessionRevoked               AuthEventType = "session_revoked"
	AuthEventUserDisabled                 AuthEventType = "user_disabled"
	AuthEventUserEnabled                  AuthEventType = "user_enabled"
	AuthEventUserDeletionStarted          AuthEventType = "user_deletion_started"
	AuthEventUserDeleted                  AuthEventType = "user_deleted"
	AuthEventPasswordChangeRequired       AuthEventType = "password_change_required"
	AuthEventCredentialChanged            AuthEventType = "credential_changed"
	AuthEventRecoveryUsed                 AuthEventType = "recovery_used"
	AuthEventEnrollmentIssued             AuthEventType = "enrollment_token_issued"
	AuthEventEnrollmentRevoked            AuthEventType = "enrollment_token_revoked"
	AuthEventEnrollmentCompleted          AuthEventType = "enrollment_completed"
	AuthEventCredentialResetRequested     AuthEventType = "credential_reset_requested"
	AuthEventCredentialResetCompleted     AuthEventType = "credential_reset_completed"
	AuthEventLocalRecoveryStarted         AuthEventType = "local_recovery_started"
	AuthEventSetupTokenIssued             AuthEventType = "setup_token_issued"
	AuthEventSetupTokenRotated            AuthEventType = "setup_token_rotated"
	AuthEventSetupTokenVerified           AuthEventType = "setup_token_verified"
	AuthEventSetupTokenVerificationFailed AuthEventType = "setup_token_verification_failed"
	AuthEventSetupCompleted               AuthEventType = "setup_completed"
	AuthEventStepUpSucceeded              AuthEventType = "step_up_succeeded"
	AuthEventStepUpFailed                 AuthEventType = "step_up_failed"
	AuthEventSecurityPolicyChanged        AuthEventType = "security_policy_changed"
	AuthEventIdentityLinked               AuthEventType = "identity_linked"
	AuthEventIdentityUnlinked             AuthEventType = "identity_unlinked"
	AuthEventMailLoginOn                  AuthEventType = "mail_login_on"
	AuthEventMailLoginOff                 AuthEventType = "mail_login_off"
)

type AuthEventReason string

const (
	AuthEventReasonInvalidCredentials   AuthEventReason = "invalid_credentials"
	AuthEventReasonUserInactive         AuthEventReason = "user_inactive"
	AuthEventReasonChallengeExpired     AuthEventReason = "challenge_expired"
	AuthEventReasonChallengeConsumed    AuthEventReason = "challenge_consumed"
	AuthEventReasonChallengeVerified    AuthEventReason = "challenge_verified"
	AuthEventReasonThrottled            AuthEventReason = "throttled"
	AuthEventReasonPolicyRequired       AuthEventReason = "policy_required"
	AuthEventReasonAdministratorAction  AuthEventReason = "administrator_action"
	AuthEventReasonUserAction           AuthEventReason = "user_action"
	AuthEventReasonLocalOperator        AuthEventReason = "local_operator"
	AuthEventReasonSystemInitialization AuthEventReason = "system_initialization"
	// AuthEventReasonMethodNotAllowed: the person's policies leave the way
	// they signed in or verified out.
	AuthEventReasonMethodNotAllowed AuthEventReason = "method_not_allowed"
	// AuthEventReasonPasskeyRequired: they signed in another way, but need a
	// second step and have a passkey and no authenticator app.
	AuthEventReasonPasskeyRequired AuthEventReason = "passkey_required"
	// AuthEventReasonMailServerUnavailable: the login account's mail server
	// couldn't say whether the password is right.
	AuthEventReasonMailServerUnavailable AuthEventReason = "mail_server_unavailable"
	// AuthEventReasonMailAccountChanged: the login account is gone, or isn't
	// on the server or under the username it was turned on for.
	AuthEventReasonMailAccountChanged AuthEventReason = "mail_account_changed"
	// AuthEventReasonMailServerNotApproved: they were set up with their mail
	// account, and no mail server is approved for its address now.
	AuthEventReasonMailServerNotApproved AuthEventReason = "mail_server_not_approved"
	// AuthEventReasonMailAccountNotAllowed: the allowed mail lists refuse the
	// mail account they were set up with.
	AuthEventReasonMailAccountNotAllowed AuthEventReason = "mail_account_not_allowed"
	// AuthEventReasonMailAccountInUse: the address and password are those of
	// a mail account someone has and doesn't sign in with, so they can't make
	// a new person.
	AuthEventReasonMailAccountInUse AuthEventReason = "mail_account_in_use"
	// AuthEventReasonMailAddressKeptOut: the address can't make a new person.
	AuthEventReasonMailAddressKeptOut AuthEventReason = "mail_address_kept_out"
)

type SecurityTransition string

const (
	SecurityTransitionSetup             SecurityTransition = "setup"
	SecurityTransitionLoginCompletion   SecurityTransition = "login_completion"
	SecurityTransitionLoginThrottle     SecurityTransition = "login_throttle"
	SecurityTransitionCredentialChange  SecurityTransition = "credential_change"
	SecurityTransitionEnrollment        SecurityTransition = "enrollment"
	SecurityTransitionRecovery          SecurityTransition = "recovery"
	SecurityTransitionSessionRevocation SecurityTransition = "session_revocation"
	SecurityTransitionSessionRotation   SecurityTransition = "session_rotation"
	SecurityTransitionUserStatus        SecurityTransition = "user_status"
	SecurityTransitionUserDeletion      SecurityTransition = "user_deletion"
	SecurityTransitionPolicyChange      SecurityTransition = "policy_change"
	SecurityTransitionIdentityChange    SecurityTransition = "identity_change"
)

type Clock interface {
	Now() time.Time
	NewTicker(time.Duration) Ticker
}

type Ticker interface {
	C() <-chan time.Time
	Stop()
}

type TokenGenerator interface {
	Token(byteCount int) (string, error)
	ID() (string, error)
}

type Dependencies struct {
	Clock                    Clock
	Tokens                   TokenGenerator
	BucketHashKey            []byte
	GoogleIDTokenVerifier    GoogleIDTokenVerifier
	MicrosoftIDTokenVerifier MicrosoftIDTokenVerifier
	OIDCIDTokenVerifier      OIDCIDTokenVerifier
}

type systemClock struct{}

func (systemClock) Now() time.Time { return time.Now() }
func (systemClock) NewTicker(interval time.Duration) Ticker {
	return systemTicker{time.NewTicker(interval)}
}

type systemTicker struct{ ticker *time.Ticker }

func (ticker systemTicker) C() <-chan time.Time { return ticker.ticker.C }
func (ticker systemTicker) Stop()               { ticker.ticker.Stop() }

type secureTokenGenerator struct{}

func (secureTokenGenerator) Token(byteCount int) (string, error) {
	if byteCount <= 0 {
		return "", fmt.Errorf("token byte count must be positive")
	}
	value := make([]byte, byteCount)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return hex.EncodeToString(value), nil
}

func (secureTokenGenerator) ID() (string, error) {
	value, err := uuid.NewRandom()
	if err != nil {
		return "", fmt.Errorf("generate random ID: %w", err)
	}
	return value.String(), nil
}

func hashToken(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func (m *Manager) runSecurityTransition(ctx context.Context, boundary SecurityTransition, action func(*sql.Tx) error) error {
	if boundary == "" {
		return fmt.Errorf("security transition boundary is required")
	}
	tx, err := m.db.Write().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin %s transition: %w", boundary, err)
	}
	defer tx.Rollback()
	if err := action(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit %s transition: %w", boundary, err)
	}
	return nil
}
