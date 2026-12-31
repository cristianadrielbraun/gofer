package handler

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// mcpCheckFrom refuses to send a message whose caller gave no From (chosen)
// when there is more than one address to send from, in any of accounts, and
// says which one Gofer would have used (usual). The addresses are those the
// token may send as: the accounts' own and their identities, except the ones
// turned off. usual counts too, as a reply can go out from an address at a
// catch-all domain, which is neither.
func (h *Handler) mcpCheckFrom(ctx context.Context, accounts []models.Account, chosen, usual string) error {
	if strings.TrimSpace(chosen) != "" {
		return nil
	}
	addresses := map[string]bool{mcpBareAddress(usual): true}
	for _, account := range views.SendingAccounts(accounts) {
		allows, err := h.mcpSenders(ctx, &account)
		if err != nil {
			return err
		}
		usable := slices.DeleteFunc(slices.Clone(account.Identities), func(identity models.Identity) bool { return !identity.Usable() })
		err = h.withMCPStore(ctx, func(db *storage.DB) error {
			for _, address := range ownAddresses(&account, usable) {
				// An identity added by hand stays usable when the shared
				// mailbox whose address it has is turned off.
				off, err := db.SharedMailboxOff(ctx, account.ID, address)
				if err != nil {
					return err
				}
				if !off && allows(address) {
					addresses[address] = true
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if len(addresses) == 1 {
		return nil
	}
	return fmt.Errorf("nothing was sent: from is needed, as there is more than one address to send from (see list_accounts). Without it Gofer would have used %s", usual)
}
