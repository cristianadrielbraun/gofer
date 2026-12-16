package handler

import (
	"context"
	"log"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Check after acquiring the token. A refresh may have left only the
// account's personal permissions, including during replay of a queued action.
func (h *Handler) outlookMailboxToken(ctx context.Context, account, box string) (string, error) {
	token, err := h.mailCredentials().GetMicrosoftGraphMailTokenForAccount(ctx, account)
	if err == nil && box != "" && !h.mailCredentials().MicrosoftSharedEnabled(ctx, account) {
		return "", errComposeSharedMailboxOff
	}
	return token, err
}

func (h *Handler) outlookGraphMessageIdentity(ctx context.Context, messageID int64, info storage.MessageMutationInfo, operation string) (string, string, bool) {
	if strings.TrimSpace(info.AccountProvider) != providers.ProviderOutlook || h.mailCredentials() == nil {
		return "", "", false
	}
	token, err := h.outlookMailboxToken(ctx, info.AccountID, info.GraphMailbox)
	if err != nil {
		log.Printf("outlook %s token account=%s message=%d: %v", operation, info.AccountID, messageID, err)
		return "", "", false
	}
	providerMessageID := strings.TrimSpace(info.RemoteMessageID)
	if providerMessageID == "" {
		providerMessageID, err = h.resolveOutlookMessageID(ctx, token, messageID, info)
		if err != nil {
			log.Printf("outlook %s resolve account=%s message=%d: %v", operation, info.AccountID, messageID, err)
			return "", "", false
		}
	}
	if providerMessageID == "" {
		return "", "", false
	}
	return token, providerMessageID, true
}
