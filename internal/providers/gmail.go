package providers

import "github.com/cristianadrielbraun/gofer/internal/models"

const (
	ProviderIMAP    = "imap"
	ProviderGmail   = "gmail"
	ProviderOutlook = "outlook"
	ProviderJMAP    = "jmap"
	ProviderCardDAV = "carddav"
	OAuthGoogle     = "google"
	OAuthMicrosoft  = "microsoft"
	// ProviderDAV is an account with no mail, only a CalDAV or CardDAV
	// server, signed in to with the account's own login.
	ProviderDAV = "dav"
	// ProviderLocal is the Local folders account: mail kept only on the Gofer
	// server, with no mail server behind it. Each user has exactly one.
	ProviderLocal = "local"
)

// Gmail's IMAP and SMTP servers, which every Gmail account uses.
const (
	GmailIMAPHost = "imap.gmail.com"
	GmailIMAPPort = 993
	GmailSMTPHost = "smtp.gmail.com"
	GmailSMTPPort = 465
)

// GmailServer reports whether host and port are Gmail's IMAP or SMTP
// server. Gofer names those itself, so like the Gmail API they need no
// approval when a resolver on the Gofer server answers with a reserved
// address for them.
func GmailServer(host string, port int) bool {
	return (host == GmailIMAPHost && port == GmailIMAPPort) || (host == GmailSMTPHost && port == GmailSMTPPort)
}

func GmailAccountRequest(email, displayName, providerAccountID string) *models.CreateAccountRequest {
	return &models.CreateAccountRequest{
		Provider:          ProviderGmail,
		ProviderAccountID: providerAccountID,
		EmailAddress:      email,
		DisplayName:       displayName,
		IMAPHost:          GmailIMAPHost,
		IMAPPort:          GmailIMAPPort,
		IMAPTLSMode:       "tls",
		SMTPHost:          GmailSMTPHost,
		SMTPPort:          GmailSMTPPort,
		SMTPTLSMode:       "tls",
		Username:          email,
		AuthMethod:        "oauth2",
	}
}

func OutlookAccountRequest(email, displayName, providerAccountID string) *models.CreateAccountRequest {
	return &models.CreateAccountRequest{
		Provider:          ProviderOutlook,
		ProviderAccountID: providerAccountID,
		EmailAddress:      email,
		DisplayName:       displayName,
		AuthMethod:        "oauth2",
	}
}
