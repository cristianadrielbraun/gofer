package handler

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// markOutlookMailAccess notes the owner's Outlook accounts whose grant does
// not allow sending over SMTP yet, which one consent adds. Only a device
// sign-in asks for it, so the note is shown only where Gofer signs Outlook
// in that way. A grant that cannot be read is not noted: the button would
// fail on the same read.
func (h *Handler) markOutlookMailAccess(ctx context.Context, owner string, accounts []models.Account) {
	var needsConsent func(id string) (bool, error)
	switch {
	case h.userCredentials != nil:
		if !h.userCredentials.UsesMicrosoftDeviceCode() {
			return
		}
		needsConsent = func(id string) (bool, error) {
			return h.userCredentials.MicrosoftNeedsSMTPConsentForUser(ctx, owner, id)
		}
	case h.mailCredentials() != nil:
		if !h.mailCredentials().UsesMicrosoftDeviceCode() {
			return
		}
		needsConsent = func(id string) (bool, error) {
			return h.mailCredentials().MicrosoftNeedsSMTPConsentForAccount(ctx, id)
		}
	default:
		return
	}
	for i := range accounts {
		account := &accounts[i]
		if account.Provider != providers.ProviderOutlook || account.IsDeleting {
			continue
		}
		needs, err := needsConsent(account.ID)
		if err != nil {
			log.Printf("Outlook mail access for %s: %v", account.ID, err)
			continue
		}
		account.NeedsMailAccess = needs
	}
}

// microsoftReconnectAsksSMTP reports whether signing the owner's Outlook
// account in again, in a mode without per-user storage, asks to allow
// sending over SMTP, as UserCredentials.MicrosoftReconnectAsksSMTP says. A
// new account, or one of another owner, asks for nothing more.
func (h *Handler) microsoftReconnectAsksSMTP(ctx context.Context, owner, accountID string, mailAccess bool) (bool, error) {
	if strings.TrimSpace(accountID) == "" {
		return false, nil
	}
	accountOwner, err := h.db.GetAccountUserID(ctx, accountID)
	if err != nil {
		return false, fmt.Errorf("read the account's owner: %w", err)
	}
	if accountOwner != owner {
		return false, nil
	}
	return h.mailCredentials().MicrosoftReconnectAsksSMTP(ctx, accountID, mailAccess)
}

// renderUserAccountCard answers with the owner's account card, marked again
// as the settings page marks it: an HTMX swap of the card would otherwise
// drop the notes about mail access and signing in.
func (h *Handler) renderUserAccountCard(ctx context.Context, w http.ResponseWriter, owner string, account models.Account) {
	accounts := []models.Account{account}
	h.markOutlookMailAccess(ctx, owner, accounts)
	h.ownMailLogin(ctx, owner).mark(accounts)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsAccountCard(accounts[0]).Render(ctx, w)
}
