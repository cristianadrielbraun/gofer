package models

const (
	MailSecurityExceptionHTTPDiscovery      = "http_discovery"
	MailSecurityExceptionPlaintextTransport = "plaintext_transport"
	MailSecurityExceptionPrivateTarget      = "private_target"
)

// MailSecurityException is a server exception as the exception lists show
// it: its ID is the policy entry, with the entry's protocol, host and port
// read out of it, and the accounts that connect through its server.
type MailSecurityException struct {
	ID       string
	Kind     string
	Protocol string
	Host     string
	Port     int
	Accounts []MailSecurityExceptionAccount
}

type MailSecurityExceptionAccount struct {
	ID    string
	Email string
}

type MailSecurityAdminData struct {
	// ActionBase is where the panel's forms post: the admin page in managed
	// and open mode, the owner's security settings in personal mode.
	ActionBase string
	Exceptions []MailSecurityException
	// Proxies are the saved outbound proxies accounts can connect through.
	Proxies []OutboundProxyView
	// ProxyPolicies is set on the administrator's page of a managed
	// installation, where policies say who may use each proxy, which is the
	// default and whether people may add their own.
	ProxyPolicies bool
	// PeopleMayAddProxies is whether people may add proxies of their own.
	PeopleMayAddProxies bool
	// OwnProxies is set when the panel lists the proxies a person saved for
	// their own accounts, rather than an administrator's.
	OwnProxies bool
	Notice     string
	Error      string
	// StepUpRequired is set when the session must verify again before a
	// change. VerifiesOnSubmit says the page asks for that verification when
	// a change is sent, as the admin console does, instead of disabling the
	// changes until then.
	StepUpRequired   bool
	VerifiesOnSubmit bool
	CSRFTokens       map[string]string
	// ReadOnly shows what's set without the controls that change it, for
	// an administrator whose role may look but not change.
	ReadOnly bool
}

// ChangesDisabled reports whether the page's changes are disabled until the
// session verifies again.
func (data MailSecurityAdminData) ChangesDisabled() bool {
	return data.StepUpRequired && !data.VerifiesOnSubmit
}

// MailAllowlistRefusedAccount is a mailbox the allowed mail lists stop
// from connecting, and why.
type MailAllowlistRefusedAccount struct {
	ID       string
	Email    string
	Username string
	Reason   string
}

// OutboundProxyView is a saved outbound proxy as the Mail security page shows
// it. Its password is never shown, only whether it has one.
type OutboundProxyView struct {
	ID          string
	Name        string
	Type        string
	Host        string
	Port        int
	Username    string
	HasPassword bool
	// IsDefault is set on the Default policy's default proxy.
	IsDefault bool
	// OfferedBy are the policies that offer an administrator's proxy, the
	// Default policy first, on a managed installation's page.
	OfferedBy []OutboundProxyOffer
}

// OutboundProxyOffer is a policy that offers a proxy: its name, where it's
// changed, and whether the proxy is its default.
type OutboundProxyOffer struct {
	Name    string
	Href    string
	Default bool
}

// AccountProxyData is the dialog where a person picks the proxy one of their
// accounts or account groups connects through.
type AccountProxyData struct {
	AccountID string
	GroupID   string
	Name      string
	Email     string
	Color     string
	// Choice is "" to inherit (parent group or default), "direct", or a
	// proxy's id.
	Choice  string
	Proxies []OutboundProxyView
	// Default is the default proxy's name, or "" for direct connections.
	Default string
	// InheritedGroup is the parent group Choice "" inherits from; when set,
	// InheritedProxy is the proxy name that group resolves to, or "" when it
	// resolves to direct connections.
	InheritedGroup string
	InheritedProxy string
	// ManageURL is where this person adds and changes proxies, or "" when
	// only an administrator can.
	ManageURL string
	Saved     bool
	Error     string
	// Form is the form a Connect through field being added with belongs to,
	// when it sits outside it; Sidebar is set when it sits in a wizard's
	// sidebar, as a setting of the whole account; ForGroup is set when creating
	// an account group.
	Form     string
	Sidebar  bool
	ForGroup bool
}
