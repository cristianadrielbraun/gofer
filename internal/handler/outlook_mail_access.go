package handler

import (
	"context"
	"log"
	"net/http"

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
	if h.userCredentials == nil || !h.userCredentials.UsesMicrosoftDeviceCode() {
		return
	}
	for i := range accounts {
		account := &accounts[i]
		if account.Provider != providers.ProviderOutlook || account.IsDeleting {
			continue
		}
		needs, err := h.userCredentials.MicrosoftNeedsSMTPConsentForUser(ctx, owner, account.ID)
		if err != nil {
			log.Printf("Outlook mail access for %s: %v", account.ID, err)
			continue
		}
		account.NeedsMailAccess = needs
	}
}

// renderUserAccountCard answers with the owner's account card, marked again
// as the settings page marks it: an HTMX swap of the card would otherwise
// drop the mail access note.
func (h *Handler) renderUserAccountCard(ctx context.Context, w http.ResponseWriter, owner string, account models.Account) {
	accounts := []models.Account{account}
	h.markOutlookMailAccess(ctx, owner, accounts)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsAccountCard(accounts[0]).Render(ctx, w)
}
