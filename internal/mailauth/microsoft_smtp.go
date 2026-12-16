package mailauth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/providers"
)

// ErrMicrosoftSMTPNotGranted is the answer for an Outlook account whose grant
// does not allow sending over SMTP, such as one whose person has not allowed
// it yet. Its mail goes through Graph instead.
var ErrMicrosoftSMTPNotGranted = errors.New("this Outlook account's sign-in does not allow sending over SMTP")

// microsoftSMTPDeviceSignInScopes are what a device code sign-in asks to
// allow when the person allows sending over SMTP: the usual ones and SMTP
// sending, under Graph's name for the same reason as IMAP.
func microsoftSMTPDeviceSignInScopes() []string {
	return append(microsoftDeviceSignInScopes(), microsoftGraphSMTPScope)
}

// MicrosoftNeedsSMTPConsentForUser reports whether the owner's Outlook
// account has a grant that does not allow sending over SMTP yet. An account
// with no grant has nothing to add a permission to. Microsoft is asked
// nothing.
func (s *UserCredentials) MicrosoftNeedsSMTPConsentForUser(ctx context.Context, owner, id string) (bool, error) {
	found, allows, err := s.microsoftSMTPGrant(ctx, owner, id)
	return found && !allows, err
}

// MicrosoftReconnectAsksSMTP reports whether signing the owner's Outlook
// account in again asks to allow sending over SMTP: when the person asks for
// it (mailAccess), and when the grant allows it already, since the saved
// grant records only what Microsoft answers. Any other reconnect asks for
// nothing new, because a tenant may need an administrator to approve a new
// permission and the account would stay signed out until then.
func (s *UserCredentials) MicrosoftReconnectAsksSMTP(ctx context.Context, owner, id string, mailAccess bool) (bool, error) {
	if mailAccess {
		return true, nil
	}
	_, allows, err := s.microsoftSMTPGrant(ctx, owner, id)
	return allows, err
}

// microsoftSMTPGrant reads whether the account has a Microsoft grant, and
// whether that grant allows sending over SMTP.
func (s *UserCredentials) microsoftSMTPGrant(ctx context.Context, owner, id string) (found, allows bool, err error) {
	err = s.operation(ctx, owner, id, false, func(ctx context.Context) error {
		var provider, granted string
		err := s.routing.System().Read().QueryRowContext(ctx, `SELECT provider,COALESCE(NULLIF(granted_scopes,''),scopes) FROM gofer_mailbox_credentials WHERE account_id=? AND user_id=?`, id, owner).Scan(&provider, &granted)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read mailbox grant: %w", err)
		}
		found = provider == providers.OAuthMicrosoft
		allows = found && grantAllowsSMTP(granted)
		return nil
	})
	return found, allows, err
}

// grantAllowsSMTP reports whether granted names SMTP sending under Graph's
// name, bare or in full, or Outlook's.
func grantAllowsSMTP(granted string) bool {
	for _, scope := range strings.Fields(granted) {
		switch strings.ToLower(scope) {
		case "smtp.send", strings.ToLower(microsoftGraphSMTPScope), strings.ToLower(microsoftSMTPScope):
			return true
		}
	}
	return false
}

// MicrosoftNeedsSMTPConsentForAccount reports whether the Outlook account
// has a Microsoft grant that does not allow sending over SMTP yet, as the
// scopes Microsoft last answered with record it. An account with no grant
// has nothing to add a permission to. Microsoft is asked nothing.
func (m *Manager) MicrosoftNeedsSMTPConsentForAccount(ctx context.Context, accountID string) (bool, error) {
	found, allows, err := m.microsoftSMTPGrant(ctx, accountID)
	return found && !allows, err
}

// MicrosoftReconnectAsksSMTP is UserCredentials.MicrosoftReconnectAsksSMTP
// for an account of the shared database.
func (m *Manager) MicrosoftReconnectAsksSMTP(ctx context.Context, accountID string, mailAccess bool) (bool, error) {
	if mailAccess {
		return true, nil
	}
	_, allows, err := m.microsoftSMTPGrant(ctx, accountID)
	return allows, err
}

// GetMicrosoftSMTPTokenForAccount returns a token that signs an Outlook
// account in to Microsoft's SMTP server. A grant that does not allow SMTP
// sending is ErrMicrosoftSMTPNotGranted, and nothing goes to Microsoft.
func (m *Manager) GetMicrosoftSMTPTokenForAccount(ctx context.Context, accountID string) (string, error) {
	_, allows, err := m.microsoftSMTPGrant(ctx, accountID)
	if err != nil {
		return "", err
	}
	if !allows {
		return "", ErrMicrosoftSMTPNotGranted
	}
	return m.routeAccountToken(ctx, accountID, func(ctx context.Context) (string, error) {
		// The cached access token is Graph's, which the SMTP server refuses.
		return m.microsoftToken(ctx, accountID, "SMTP", false, microsoftSMTPScope)
	})
}

// microsoftSMTPGrant reads whether the Outlook account has a Microsoft grant,
// and whether that grant allows sending over SMTP.
func (m *Manager) microsoftSMTPGrant(ctx context.Context, accountID string) (found, allows bool, err error) {
	var scopes string
	err = m.db.Read().QueryRowContext(ctx, `
		SELECT oa.scopes FROM accounts account
		JOIN oauth_accounts oa ON oa.account_id = account.id
		WHERE account.id = ? AND account.provider = ? AND oa.provider = ?`,
		accountID, providers.ProviderOutlook, providers.OAuthMicrosoft).Scan(&scopes)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("read mailbox grant: %w", err)
	}
	return true, grantAllowsSMTP(scopes), nil
}
