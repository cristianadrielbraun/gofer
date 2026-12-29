package models

import (
	"crypto/x509"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/netguard"
)

type AccountConfig struct {
	AccountID          string
	Provider           string
	ProviderAccountID  string
	IMAPHost           string
	IMAPPort           int
	IMAPTLSMode        string
	IMAPAllowPlaintext bool
	// IMAPAllowPrivate is set when an administrator approved this private
	// server; otherwise Gofer refuses to connect to private addresses.
	IMAPAllowPrivate   bool
	SMTPHost           string
	SMTPPort           int
	SMTPTLSMode        string
	SMTPAllowPlaintext bool
	SMTPAllowPrivate   bool
	Username           string
	AuthMethod         string
	SmtpUsername       string
	// SMTPRootCAs are the authorities the SMTP server's certificate is
	// checked against, nil for the system's. Only tests set them.
	SMTPRootCAs *x509.CertPool
	// JMAPSessionURL is where a JMAP account's session is fetched from; it is
	// empty for every other provider.
	JMAPSessionURL string
	// JMAPAllowPlaintext and JMAPAllowPrivate are set when an administrator
	// approved plain HTTP or a private address for the session URL's server.
	JMAPAllowPlaintext bool
	JMAPAllowPrivate   bool
	// Proxy is the proxy the account's connections go through, or nil for
	// direct connections.
	Proxy *netguard.Proxy
}

type ConnectionTestResult struct {
	Success bool   `json:"success"`
	Service string `json:"service"`
	Message string `json:"message"`
	Error   string `json:"error,omitempty"`
	// Warning is a problem a successful connection still has, such as a
	// login that can read mail but not send it.
	Warning string `json:"warning,omitempty"`
}

// AccountMailLogin is what an account that signs its owner in to Gofer, or
// could, is to them. The zero value is an account that doesn't and that they
// can't choose for it.
type AccountMailLogin struct {
	// Address is what they sign in with, which stays when the account's own
	// address changes.
	Address string
	// Changed is set when the account's server or username is no longer the
	// one it was turned on with, so it doesn't sign them in any more.
	Changed bool
	// OnlyWay is set when they have no other way to sign in, so the account
	// can't be deleted.
	OnlyWay bool
	// ApprovedServer is where the account can move and go on signing them
	// in, when it isn't there: the server approved for its address.
	ApprovedServer string
	// Offered is set when they can start signing in with the account, or do
	// so again after it was changed: it's on the server approved for its
	// address.
	Offered bool
}

type EditAccountData struct {
	AccountID         string
	Provider          string
	ProviderAccountID string
	EmailAddress      string
	DisplayName       string
	// SenderName is the name the account's own address sends under, empty
	// for DisplayName.
	SenderName     string
	IMAPHost       string
	IMAPPort       int
	IMAPTLSMode    string
	SMTPHost       string
	SMTPPort       int
	SMTPTLSMode    string
	Username       string
	AuthMethod     string
	SmtpUsername   string
	JMAPSessionURL string
	// ProxyID is the account's proxy choice: "" for the default, "direct",
	// or a saved proxy's id.
	ProxyID          string
	SameSmtpAuth     bool
	EmailSyncEnabled bool
	// SyncPaused is set while the person has paused the account's sync.
	SyncPaused bool
	// ReconnectPending is set for an account imported from a profile that
	// still needs its password or sign-in.
	ReconnectPending bool
	// ReconnectNeeds are the logins the imported account still waits for.
	// ReconnectSMTP is set when its sending login is separate and is entered
	// with the mail one; ReconnectContacts and ReconnectCalendar when those
	// services come back on with it.
	ReconnectNeeds    []string
	ReconnectSMTP     bool
	ReconnectContacts bool
	ReconnectCalendar bool
	// ReconnectCalendars are the calendars the profile had selected, which
	// come back on with it.
	ReconnectCalendars []string
	// MailLogin is set on the account the person signs in to Gofer with.
	MailLogin         AccountMailLogin
	Signatures        []Signature
	SignatureSettings AccountSignatureSettings
	ContactSync       ContactSyncConfig
	CalendarSync      CalendarSyncConfig
}

type CreateAccountRequest struct {
	Provider          string `json:"provider"`
	ProviderAccountID string `json:"provider_account_id"`
	EmailAddress      string `json:"email_address"`
	DisplayName       string `json:"display_name"`
	IMAPHost          string `json:"imap_host"`
	IMAPPort          int    `json:"imap_port"`
	IMAPTLSMode       string `json:"imap_tls_mode"`
	SMTPHost          string `json:"smtp_host"`
	SMTPPort          int    `json:"smtp_port"`
	SMTPTLSMode       string `json:"smtp_tls_mode"`
	Username          string `json:"username"`
	Password          string `json:"password"`
	AuthMethod        string `json:"auth_method"`
	SmtpUsername      string `json:"smtp_username"`
	SmtpPassword      string `json:"smtp_password"`
	JMAPSessionURL    string `json:"jmap_session_url"`
	// ProxyID is the proxy the account connects through: "" for the default,
	// "direct", or a saved proxy's id.
	ProxyID string `json:"-"`
	// EmailSyncDisabled creates the account with mail sync off, for accounts
	// imported without their credentials.
	EmailSyncDisabled bool `json:"-"`
	// SenderName is the name a new account's own address sends under, as
	// the account wizard chose it. Empty sends under DisplayName. Only
	// creating an account, or adding mail to one, saves it.
	SenderName string `json:"-"`
}

type SyncSettings struct {
	SyncIntervalMinutes int
	// MinSyncIntervalMinutes is the shortest interval the person's policies
	// let them choose, 0 for no minimum.
	MinSyncIntervalMinutes int
	Accounts               []AccountSyncStatus
	// UnifiedAccounts are the accounts whose folders the unified folders can
	// gather: those with mail, Local folders included unless disabled.
	UnifiedAccounts []AccountSyncStatus
}

type AccountSyncStatus struct {
	AccountID    string
	AccountName  string
	AccountEmail string
	Provider     string
	Color        string
	Initials     string
	Folders      []FolderSyncStatus
	// OutlookPush is set for Outlook accounts.
	OutlookPush *OutlookPushSettings
	// IdleLimit is set for IMAP accounts: how many of their folders may be
	// watched in real time.
	IdleLimit *IdleLimitStatus
	// Paused is set while the person has paused the account's sync, so none
	// of its folders is checked.
	Paused bool
}

// IdleLimitStatus is an IMAP account's real-time folder limit and, when Gofer
// learned it from the server, how.
type IdleLimitStatus struct {
	IdleConnectionLimit
	Learned bool
}

// OutlookPushSettings is an Outlook account's choice between Microsoft's
// change notifications and IMAP IDLE, with the subscription's state.
type OutlookPushSettings struct {
	AccountID string
	// Enabled is the account's choice; it only takes effect while Available.
	Enabled bool
	// Available is false while GOFER_OUTLOOK_WEBHOOKS is off on the server.
	Available bool
	// Managed hides server settings from people who can't change them.
	Managed    bool
	Subscribed bool
	Expires    time.Time
	// Error is the last failure to subscribe and RetryAt when Gofer tries
	// again on its own.
	Error   string
	RetryAt time.Time
	// Checked is set after Check now, with CheckError empty when Microsoft
	// accepted the new subscription.
	Checked    bool
	CheckError string
	// Services are the account's calendar and contacts subscriptions, in
	// that order, beside the mail one the fields above describe.
	Services []OutlookPushServiceState
	// SignInRequired is set when the account has to sign in again before its
	// folders can be watched with IMAP IDLE.
	SignInRequired bool
	// Paused is set while the person has paused the account's sync, which
	// ends its subscriptions.
	Paused bool
}

// OutlookPushServiceState is the state of an Outlook account's calendar or
// contacts subscription. Gofer only subscribes a service the account syncs.
type OutlookPushServiceState struct {
	// Service is "calendar" or "contacts".
	Service    string
	Synced     bool
	Subscribed bool
	Error      string
	// Checked and CheckError are as in OutlookPushSettings.
	Checked    bool
	CheckError string
}

type FolderSyncStatus struct {
	ID       string
	Name     string
	RemoteID string
	// FolderName is the folder's own name, without the folders it's in.
	FolderName         string
	Icon               string
	Role               string
	LastSyncedAt       string
	MessageCount       int
	IsIDLE             bool
	EffectiveIDLE      bool
	IDLEFallbackReason string
	IDLERetryAt        string
	// IdleRank is the folder's place in line for real-time watching, when
	// its account allows fewer than were chosen; lower comes first.
	IdleRank int
}

type Signature struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	HTMLBody  string `json:"html_body"`
	TextBody  string `json:"text_body"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	// Format is "markdown" for a signature written in Markdown, whose
	// TextBody is the Markdown and HTMLBody the HTML it makes. It isn't
	// stored: the handler tells it from the two (signatureFormat).
	Format string `json:"format,omitempty"`
}

// Identity is a further From address an account sends as. The account's own
// address is not an Identity. Provider identities come from the provider and
// only their signature is set in Gofer; manual ones are wholly the user's.
type Identity struct {
	ID                 string `json:"id"`
	AccountID          string `json:"account_id"`
	Name               string `json:"name"`
	Email              string `json:"email"`
	ReplyTo            string `json:"reply_to,omitempty"`
	SignatureID        string `json:"signature_id,omitempty"`
	Source             string `json:"source"`
	ProviderIdentityID string `json:"provider_identity_id,omitempty"`
	SortOrder          int    `json:"sort_order"`
	// SMTPHost is set for an identity that sends through its own SMTP server
	// rather than the account's way of sending.
	SMTPHost     string `json:"smtp_host,omitempty"`
	SMTPPort     int    `json:"smtp_port,omitempty"`
	SMTPTLSMode  string `json:"smtp_tls_mode,omitempty"`
	SMTPUsername string `json:"smtp_username,omitempty"`
	// HasSMTPPassword says a password for that server is stored; the
	// password itself never leaves the account store.
	HasSMTPPassword bool `json:"has_smtp_password,omitempty"`
	// SharedMailbox is the address of the shared mailbox Gofer made this
	// identity for, "" for any other identity. SharedState is "active",
	// "inactive" while the mailbox is no longer shared with the account, or
	// "disabled" while the user has it turned off; SenderCheck and
	// SenderCheckMessage are what the server said when asked whether it
	// accepts the address as a sender ("accepted", "rejected", "unknown"
	// or "" before it was asked). They belong to this Gofer, so a profile
	// export leaves them out.
	SharedMailbox      string `json:"-"`
	SharedState        string `json:"-"`
	SenderCheck        string `json:"-"`
	SenderCheckMessage string `json:"-"`
}

// Usable reports whether the identity is offered to send as: every identity
// is, but one made for a shared mailbox only while that is active.
func (i Identity) Usable() bool { return i.SharedState == "" || i.SharedState == "active" }

// HasOwnSMTP reports whether the identity sends through its own server.
func (i Identity) HasOwnSMTP() bool { return i.SMTPHost != "" }

const (
	IdentitySourceManual   = "manual"
	IdentitySourceProvider = "provider"
)

type AccountSignatureSettings struct {
	AccountID          string `json:"account_id"`
	NewSignatureID     string `json:"new_signature_id"`
	ReplySignatureID   string `json:"reply_signature_id"`
	ForwardSignatureID string `json:"forward_signature_id"`
	NewEnabled         bool   `json:"new_enabled"`
	ReplyEnabled       bool   `json:"reply_enabled"`
	ForwardEnabled     bool   `json:"forward_enabled"`
	ReplyPlacement     string `json:"reply_placement"`
	ForwardPlacement   string `json:"forward_placement"`
}

// FolderRolesData is what the folder roles dialog of an IMAP account, or of
// Local folders, shows: each role and its folder, and the folders a role can
// be given. Error says why the last change failed; Saved is set right after a
// change, and Created names a folder just made for a role. An IMAP account's
// folders follow either at its next sync.
type FolderRolesData struct {
	Account Account
	Roles   []FolderRole
	Folders []FolderOption
	// Shared are the roles of each shared mailbox the user has on, after
	// the account's own: its folders' roles inside that mailbox.
	Shared []SharedFolderRoles
	// Focus is the shared mailbox whose roles the dialog opens at, as when
	// a refusal for want of its folder offers to choose one.
	Focus   string
	Error   string
	Saved   bool
	Created string
}

// SharedFolderRoles is one shared mailbox's part of the folder roles dialog:
// its address and name, each role and its folder there, and the mailbox's
// folders a role can be given.
type SharedFolderRoles struct {
	Mailbox string
	Name    string
	Roles   []FolderRole
	Folders []FolderOption
}

// FoldersData is what an account's folders dialog shows: its folders and
// tags, or on Gmail its labels, which Gmail has instead of both.
type FoldersData struct {
	Account Account
	Folders []Folder
	Labels  []Label
	// KeepContent is how much of the account's mail is kept on the server,
	// and FolderKept each folder's share of it by folder id, set only when
	// that level keeps mail ahead and the account has folders to choose.
	KeepContent KeepContent
	FolderKept  map[string]FolderKept
}

// FolderMoveData is the dialog that picks where one of an account's
// folders moves to.
type FolderMoveData struct {
	Account    Account
	Folders    []Folder
	FolderID   string
	FolderName string
	// ParentID is the folder it's in now, or "" at the top.
	ParentID string
}

// FolderRole is one role of an account's folders. Chosen is the ID of the
// folder given it by hand; without one, Detected names the folder the server
// gave it, if any.
type FolderRole struct {
	Role     string
	Chosen   string
	Detected string
}

// FolderOption is a folder a role can be given.
type FolderOption struct {
	ID   string
	Name string
}

// AccountIdentitiesData is what the identities dialog of one account shows:
// its identities, the signatures they may use, and the identity in the form,
// which is empty when adding one. Error says why the last change failed.
type AccountIdentitiesData struct {
	Account    Account
	Identities []Identity
	Signatures []Signature
	Editing    Identity
	Error      string
	// ProviderListsIdentities is set when the account's provider can be
	// asked for the addresses it may send from.
	ProviderListsIdentities bool
	// RefreshError says why asking the provider failed.
	RefreshError string
	// CatchAllDomains are the domains the provider lets the account send
	// from at any address.
	CatchAllDomains []string
	// CanAddIdentities is set when identities can be added by hand: the
	// account's way of sending takes further addresses
	// (AccountSendsAnyAddress), or an identity can have its own SMTP server
	// (CanUseOwnSMTP). Unusable names the manual identities the account's
	// way of sending would not send as.
	CanAddIdentities       bool
	AccountSendsAnyAddress bool
	CanUseOwnSMTP          bool
	Unusable               map[string]bool
	// SMTPTest is the outcome of testing the form's SMTP server.
	SMTPTest *ConnectionTestResult
	// Adding shows the form for a new identity in place of the list.
	Adding bool
	// EditingSender shows the form for the account's sender name in place
	// of the list.
	EditingSender bool
	// CanChooseCatchAll is set when catch-all domains can be chosen for
	// the account: its way of sending takes any address. ChosenCatchAll
	// are the ones chosen, and EditingCatchAll shows the form for them in
	// place of the list, with CatchAllText as it was typed.
	CanChooseCatchAll bool
	ChosenCatchAll    []string
	EditingCatchAll   bool
	CatchAllText      string
}

type AccountSignatureData struct {
	Account    Account
	Signatures []Signature
	Settings   AccountSignatureSettings
}
