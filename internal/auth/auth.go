package auth

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/audit"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

type User struct {
	ID                 string
	Username           string
	UsernameNormalized string
	Name               string
	AvatarURL          string
	Status             UserStatus
	AuthVersion        int64
	MFARequired        bool
	LastLoginAt        *time.Time
	DisabledAt         *time.Time
	DisabledBy         string
	UserType           UserType
	IsAdmin            bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

type UserType string

const (
	UserTypeWebmail    UserType = "webmail"
	UserTypeManagement UserType = "management"
)

func (userType UserType) Valid() bool {
	return userType == UserTypeWebmail || userType == UserTypeManagement
}

func (user *User) IsManagement() bool {
	return user != nil && user.UserType == UserTypeManagement
}

type AdministratorUserSummary struct {
	HasPassword            bool
	PasswordChangeRequired bool
	ID                     string
	Username               string
	Status                 UserStatus
	UserType               UserType
	IsAdmin                bool
	MFARequired            bool
	MFAPasskeyCounts       bool
	// PolicyMFARequired: a named policy requires two-factor sign-in of
	// them (internal/policy), the one with PolicyMFAPolicyID and
	// PolicyMFAPolicyName, which may let a passkey be the second step.
	PolicyMFARequired      bool
	PolicyMFAPolicyID      string
	PolicyMFAPolicyName    string
	PolicyMFAPasskeyCounts bool
	HasSecondFactor        bool // an authenticator app, or a passkey their requirement accepts
	// CantSignIn: their policies leave out every way they have to sign
	// in. SignInPolicyID and SignInPolicyName are the policy that decides
	// their ways to sign in (policy.DefaultID for the Default policy), or
	// empty when none does.
	CantSignIn                bool
	SignInPolicyID            string
	SignInPolicyName          string
	PasswordResetRequestedAt  *time.Time
	DeletionPending           bool
	DeletionProtected         bool
	InvitationState           AdministratorUserInvitationState
	InvitationExpiresAt       *time.Time
	InvitationActionReference string
	// MailSetupAddress is the mail account a pending person was set up with
	// at MailSetupAt, and joins by signing in with.
	MailSetupAddress string
	MailSetupAt      *time.Time
	CreatedAt        time.Time
	LastLoginAt      *time.Time
	// Health is their latest health snapshot, nil before the first try.
	Health *AdministratorUserHealth
}

// AdministratorUserHealth is what someone's health snapshot says about
// their mail: their mail accounts, how many fail to sync, how many the
// allowed mail lists refuse, how much mail couldn't be sent, and what their
// mail takes on disk, measured at StorageAt. CheckedAt is when it was last
// read, nil when it never could be, and CheckFailedAt when reading it last
// failed.
type AdministratorUserHealth struct {
	Accounts      int
	Failing       int
	Refused       int
	NotSent       int
	StorageBytes  int64
	StorageAt     *time.Time
	CheckedAt     *time.Time
	CheckFailedAt *time.Time
}

type UserStatus string

const (
	UserStatusPending  UserStatus = "pending"
	UserStatusActive   UserStatus = "active"
	UserStatusDisabled UserStatus = "disabled"
)

func (status UserStatus) AllowsAuthentication() bool {
	return status == UserStatusActive
}

type Session struct {
	PasswordChangeRequired bool
	ID                     string
	UserID                 string
	Token                  string
	AuthVersion            int64
	AuthenticationMethod   AuthenticationMethod
	AssuranceLevel         AssuranceLevel
	UserAgent              string
	AuthenticatedAt        time.Time
	LastUsedAt             time.Time
	IdleExpiresAt          time.Time
	AbsoluteExpiresAt      time.Time
	StepUpAt               *time.Time
	StepUpMethod           AuthenticationMethod
	RevokedAt              *time.Time
	RevokedBy              string
	RevocationReason       SessionRevocationReason
	CreatedAt              time.Time
}

type SecuritySessionSummary struct {
	ID                   string
	ActionReference      string
	Current              bool
	Active               bool
	AuthenticationMethod AuthenticationMethod
	AssuranceLevel       AssuranceLevel
	UserAgent            string
	AuthenticatedAt      time.Time
	LastUsedAt           time.Time
	RevokedAt            *time.Time
}

type SecuritySessionList struct {
	Page       int64
	TotalPages int64
	Sessions   []SecuritySessionSummary
	Truncated  bool
}

type SecurityEventSummary struct {
	OccurredAt time.Time
	EventType  AuthEventType
	Success    bool
	Reason     AuthEventReason
	UserAgent  string
}

type SecurityEventOverview struct {
	TotalEvents int64
}

type SecurityEventPage struct {
	Events      []SecurityEventSummary
	TotalEvents int64
	Page        int64
	TotalPages  int64
	PageSize    int64
}

type PreAuthChallenge struct {
	ID                string
	Token             string
	Nonce             string
	UserID            string
	SessionID         string
	Purpose           ChallengePurpose
	Origin            string
	Attempts          int
	MaxAttempts       int
	PayloadCiphertext []byte
	CreatedAt         time.Time
	ExpiresAt         time.Time
	ConsumedAt        *time.Time
}

type PreAuthChallengeOptions struct {
	UserID      string
	SessionID   string
	Purpose     ChallengePurpose
	Origin      string
	Lifetime    time.Duration
	MaxAttempts int
	IssueNonce  bool
}

type OAuthAccount struct {
	ID                string
	UserID            string
	Provider          string
	ProviderAccountID string
	AccessToken       string
	RefreshToken      string
	TokenType         string
	ExpiresAt         *time.Time
	Scopes            string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

type contextKey string

const (
	userContextKey    contextKey = "user"
	sessionContextKey contextKey = "session"
)

func UserFromContext(ctx context.Context) *User {
	u, ok := ctx.Value(userContextKey).(*User)
	if !ok {
		return nil
	}
	return u
}

func ContextWithUser(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, userContextKey, u)
}

func SessionFromContext(ctx context.Context) *Session {
	session, ok := ctx.Value(sessionContextKey).(*Session)
	if !ok {
		return nil
	}
	return session
}

func ContextWithSession(ctx context.Context, session *Session) context.Context {
	return context.WithValue(ctx, sessionContextKey, session)
}

type Config struct {
	Mode                 Mode
	Enabled              bool
	SetupToken           string
	GoogleLoginClient    *oauth2.Config
	MicrosoftLoginClient *oauth2.Config
	MicrosoftLoginTenant string
	OIDCLoginClient      *oauth2.Config
	OIDCLoginIssuer      string
	OIDCLoginName        string
	BaseURL              string
	SecureCookies        bool
	// SignInProviders is how Google, Microsoft and OpenID Connect sign-in
	// are set up, for the console's Sign-in page.
	SignInProviders []SignInProviderSetup
}

func LoadConfig(baseURL string) *Config {
	enabled := os.Getenv("GOFER_AUTH_ENABLED") == "true"
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		baseURL = "http://local.localhost:8090"
	}

	cfg := &Config{
		Enabled:    enabled,
		Mode:       Mode(strings.ToLower(strings.TrimSpace(os.Getenv("GOFER_AUTH_MODE")))),
		SetupToken: os.Getenv("GOFER_SETUP_TOKEN"),
		BaseURL:    baseURL,
	}

	// Without either setting, Gofer protects its one profile with a login.
	// The legacy GOFER_AUTH_ENABLED still picks open or managed when set.
	if _, legacy := os.LookupEnv("GOFER_AUTH_ENABLED"); cfg.Mode == "" && !legacy {
		cfg.Mode = ModePersonal
	}
	if cfg.Mode != "" {
		cfg.Enabled = cfg.Mode != ModeOpen
	}

	clientID := strings.TrimSpace(os.Getenv("GOFER_GOOGLE_LOGIN_CLIENT_ID"))
	clientSecret := strings.TrimSpace(os.Getenv("GOFER_GOOGLE_LOGIN_CLIENT_SECRET"))

	if clientID != "" && clientSecret != "" {
		cfg.GoogleLoginClient = &oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			RedirectURL:  baseURL + "/auth/google/login/callback",
			Scopes: []string{
				googleApplicationOpenIDScope,
				googleApplicationEmailScope,
				googleApplicationProfileScope,
			},
			Endpoint: google.Endpoint,
		}
	}

	microsoftClientID := strings.TrimSpace(os.Getenv("GOFER_MICROSOFT_LOGIN_CLIENT_ID"))
	microsoftClientSecret := strings.TrimSpace(os.Getenv("GOFER_MICROSOFT_LOGIN_CLIENT_SECRET"))
	microsoftTenant := normalizeMicrosoftLoginTenant(os.Getenv("GOFER_MICROSOFT_LOGIN_TENANT"))
	if microsoftClientID != "" && microsoftClientSecret != "" && microsoftTenant != "" {
		cfg.MicrosoftLoginTenant = microsoftTenant
		cfg.MicrosoftLoginClient = &oauth2.Config{
			ClientID:     microsoftClientID,
			ClientSecret: microsoftClientSecret,
			RedirectURL:  baseURL + microsoftLoginCallbackPath,
			Scopes: []string{
				microsoftApplicationOpenIDScope,
				microsoftApplicationProfileScope,
				microsoftApplicationEmailScope,
			},
			Endpoint: microsoftLoginOAuthEndpoint(microsoftTenant),
		}
	}

	oidcClientID := strings.TrimSpace(os.Getenv("GOFER_OIDC_LOGIN_CLIENT_ID"))
	oidcClientSecret := strings.TrimSpace(os.Getenv("GOFER_OIDC_LOGIN_CLIENT_SECRET"))
	oidcIssuer := normalizeOIDCLoginIssuer(os.Getenv("GOFER_OIDC_LOGIN_ISSUER"))
	if oidcClientID != "" && oidcClientSecret != "" && oidcIssuer != "" {
		cfg.OIDCLoginIssuer = oidcIssuer
		cfg.OIDCLoginName = normalizeOIDCLoginName(os.Getenv("GOFER_OIDC_LOGIN_NAME"))
		cfg.OIDCLoginClient = &oauth2.Config{
			ClientID:     oidcClientID,
			ClientSecret: oidcClientSecret,
			RedirectURL:  baseURL + oidcLoginCallbackPath,
			Scopes: []string{
				oidcApplicationOpenIDScope,
				oidcApplicationProfileScope,
				oidcApplicationEmailScope,
			},
		}
	}
	cfg.SignInProviders = loadSignInProviders(baseURL)

	return cfg
}

type Manager struct {
	cleanupWorkers             sync.WaitGroup
	config                     *Config
	db                         *storage.DB
	userStorage                atomic.Pointer[storage.AccountRouting]
	mailLogin                  mailLogin
	clock                      Clock
	tokens                     TokenGenerator
	bucketHashKey              []byte
	googleIDTokenVerifier      GoogleIDTokenVerifier
	microsoftIDTokenVerifier   MicrosoftIDTokenVerifier
	oidcIDTokenVerifier        OIDCIDTokenVerifier
	oidcEndpointMu             sync.Mutex
	oidcEndpoint               *oauth2.Endpoint
	passkeyRegistrationFactory passkeyRegistrationFactory
	passkeyAssertionFactory    passkeyAssertionFactory
	// audit records administrative changes, chained with a key derived
	// from the same instance secret as bucketHashKey.
	audit *audit.Writer
	// deniedAttemptLimits keeps refused attempts from flooding the log.
	deniedAttemptLimits deniedAttemptLimits
}

func NewManager(config *Config, db *storage.DB, dependencies ...Dependencies) *Manager {
	if config.Mode != "" {
		config.Enabled = config.Mode != ModeOpen
	}
	deps := Dependencies{Clock: systemClock{}, Tokens: secureTokenGenerator{}}
	if len(dependencies) > 0 {
		if dependencies[0].Clock != nil {
			deps.Clock = dependencies[0].Clock
		}
		if dependencies[0].Tokens != nil {
			deps.Tokens = dependencies[0].Tokens
		}
		if dependencies[0].BucketHashKey != nil {
			deps.BucketHashKey = append([]byte(nil), dependencies[0].BucketHashKey...)
		}
		if dependencies[0].GoogleIDTokenVerifier != nil {
			deps.GoogleIDTokenVerifier = dependencies[0].GoogleIDTokenVerifier
		}
		if dependencies[0].MicrosoftIDTokenVerifier != nil {
			deps.MicrosoftIDTokenVerifier = dependencies[0].MicrosoftIDTokenVerifier
		}
		if dependencies[0].OIDCIDTokenVerifier != nil {
			deps.OIDCIDTokenVerifier = dependencies[0].OIDCIDTokenVerifier
		}
	}
	if deps.GoogleIDTokenVerifier == nil && config != nil && config.GoogleLoginClient != nil {
		deps.GoogleIDTokenVerifier = newDiscoveredGoogleIDTokenVerifier(config.GoogleLoginClient.ClientID)
	}
	if deps.MicrosoftIDTokenVerifier == nil && config != nil && config.MicrosoftLoginClient != nil {
		deps.MicrosoftIDTokenVerifier = newDiscoveredMicrosoftIDTokenVerifier(
			config.MicrosoftLoginClient.ClientID, config.MicrosoftLoginTenant,
		)
	}
	if deps.OIDCIDTokenVerifier == nil && config != nil && config.OIDCLoginClient != nil {
		deps.OIDCIDTokenVerifier = newDiscoveredOIDCIDTokenVerifier(
			config.OIDCLoginIssuer, config.OIDCLoginClient.ClientID,
		)
	}
	return &Manager{
		mailLogin:                  mailLogin{failureTime: mailLoginFailureTime},
		config:                     config,
		db:                         db,
		clock:                      deps.Clock,
		tokens:                     deps.Tokens,
		bucketHashKey:              deps.BucketHashKey,
		googleIDTokenVerifier:      deps.GoogleIDTokenVerifier,
		microsoftIDTokenVerifier:   deps.MicrosoftIDTokenVerifier,
		oidcIDTokenVerifier:        deps.OIDCIDTokenVerifier,
		passkeyRegistrationFactory: newPasskeyRegistrationCeremony,
		passkeyAssertionFactory:    newPasskeyAssertionCeremony,
		// Audit events name themselves, so the token generator's sequence
		// (deterministic in tests) is the same with or without them.
		audit: audit.NewWriter(audit.DeriveKey(deps.BucketHashKey), audit.WithClock(deps.Clock.Now)),
	}
}

func (m *Manager) Config() *Config {
	return m.config
}

func (m *Manager) IsEnabled() bool {
	return m.config.Enabled
}

func (m *Manager) HasGoogleLogin() bool {
	return m.config.GoogleLoginClient != nil
}

func (m *Manager) HasMicrosoftLogin() bool {
	return m.config.MicrosoftLoginClient != nil
}

func (m *Manager) HasOIDCLogin() bool {
	return m.config.OIDCLoginClient != nil
}

func (m *Manager) OIDCLoginName() string {
	if !m.HasOIDCLogin() {
		return ""
	}
	return normalizeOIDCLoginName(m.config.OIDCLoginName)
}

func (m *Manager) DB() *storage.DB {
	return m.db
}

func (m *Manager) EnsureDefaultUser() error {
	if m.config.Enabled {
		return nil
	}

	var count int
	err := m.db.Read().QueryRow("SELECT COUNT(*) FROM users WHERE id = 'default'").Scan(&count)
	if err != nil {
		return fmt.Errorf("check default user: %w", err)
	}
	if count > 0 {
		return nil
	}

	now := m.clock.Now()
	_, err = m.db.Write().Exec(
		`INSERT INTO users (id, username, username_normalized, name, status, user_type, is_admin, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"default", "local", "local", "Local User", UserStatusActive, UserTypeWebmail, 0, now, now,
	)
	if err != nil {
		return fmt.Errorf("create default user: %w", err)
	}

	_, err = m.db.Write().Exec(`UPDATE accounts SET user_id = 'default' WHERE user_id IS NULL`)
	if err != nil {
		return fmt.Errorf("assign accounts to default user: %w", err)
	}

	_, err = m.db.Write().Exec(`UPDATE app_settings SET user_id = 'default' WHERE user_id IS NULL`)
	if err != nil {
		return fmt.Errorf("assign settings to default user: %w", err)
	}

	return nil
}

func (m *Manager) GetDefaultUser() *User {
	if m.config.Enabled {
		return nil
	}
	return &User{
		ID:                 "default",
		Username:           "local",
		UsernameNormalized: "local",
		Name:               "Local User",
		Status:             UserStatusActive,
		AuthVersion:        1,
		UserType:           UserTypeWebmail,
		IsAdmin:            true,
	}
}

func (m *Manager) GetUserByID(ctx context.Context, id string) (*User, error) {
	u, err := scanUser(m.db.Read().QueryRowContext(ctx, userSelect+` WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u, nil
}
