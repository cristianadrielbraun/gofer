package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

type outlookGraphDraftResponse struct {
	ID                string `json:"id"`
	InternetMessageID string `json:"internetMessageId"`
}

// saveOutlookGraphDraft saves a draft to Outlook in place of the copy saved
// before, and records and returns the new copy's ID.
func (h *Handler) saveOutlookGraphDraft(ctx context.Context, accountID string, localMessageID int64, msg *message.OutgoingMessage) (string, error) {
	if h.mailCredentials() == nil {
		return "", fmt.Errorf("microsoft oauth not configured")
	}
	token, err := h.mailCredentials().GetMicrosoftGraphMailTokenForAccount(ctx, accountID)
	if err != nil {
		return "", err
	}
	if existing, err := h.db.GetDraftProviderInfoInternal(ctx, accountID, msg.MessageID); err == nil && existing != nil {
		if providerID := strings.TrimSpace(existing.ProviderMessageID); providerID != "" {
			if err := h.deleteOutlookGraphMessage(ctx, token, providerID); err != nil && !outlookAPIStatus(err, http.StatusNotFound) {
				return "", err
			}
		}
	}

	raw, err := message.BuildMIMEMessageForGraph(msg)
	if err != nil {
		return "", err
	}
	var created outlookGraphDraftResponse
	if err := h.doOutlookRaw(ctx, http.MethodPost, outlookGraphBaseURL+"/me/messages", token, "text/plain", []byte(base64.StdEncoding.EncodeToString(raw)), &created); err != nil {
		return "", err
	}
	providerID := strings.TrimSpace(created.ID)
	if providerID == "" {
		return "", fmt.Errorf("graph draft response missing id")
	}
	return providerID, h.db.SetMessageProviderMessageID(ctx, localMessageID, providerID)
}

func (h *Handler) sendOutlookGraphMessage(ctx context.Context, cfg *models.AccountConfig, msg *message.OutgoingMessage, draftID string) (bool, string, string) {
	if cfg == nil || strings.TrimSpace(cfg.Provider) != providers.ProviderOutlook {
		return false, "", ""
	}
	raw, err := message.BuildMIMEMessageForGraph(msg)
	if err != nil {
		return true, "failed", sanitizeOutgoingErrorText(err.Error())
	}
	token, err := h.sendOutlookGraphRaw(ctx, cfg, raw)
	if err != nil {
		return true, "failed", sanitizeOutgoingErrorText(err.Error())
	}

	h.saveSentMessageSnapshot(ctx, cfg.AccountID, msg, raw)
	h.cacheOutlookSentMessageID(ctx, cfg.AccountID, msg, token)
	if strings.TrimSpace(draftID) != "" {
		draftProvider, _ := h.db.GetDraftProviderInfoInternal(ctx, cfg.AccountID, draftID)
		if folderID, err := h.db.DeleteDraftMessage(ctx, cfg.AccountID, draftID); err == nil && folderID != "" {
			h.publishMutation(cfg.AccountID, folderID)
		}
		if draftProvider != nil {
			if err := h.deleteOutlookGraphDraft(ctx, cfg.AccountID, draftProvider.ProviderMessageID); err != nil {
				log.Printf("outlook draft delete after send account=%s draft=%s: %v", cfg.AccountID, draftID, err)
			}
		}
	}
	return true, "sent", ""
}

func (h *Handler) sendOutlookGraphRaw(ctx context.Context, cfg *models.AccountConfig, raw []byte) (string, error) {
	if h.mailCredentials() == nil {
		return "", fmt.Errorf("microsoft oauth not configured")
	}
	token, err := h.mailCredentials().GetMicrosoftGraphMailTokenForAccount(ctx, cfg.AccountID)
	if err != nil {
		if isPermanentOAuthError(err) {
			return "", markOutgoingSendReconnect(err)
		}
		return "", markOutgoingSendRetryable(err)
	}
	if err := h.doOutlookRaw(ctx, http.MethodPost, outlookGraphBaseURL+"/me/sendMail", token, "text/plain", []byte(base64.StdEncoding.EncodeToString(raw)), nil); err != nil {
		if apiErr, definitive := err.(outlookAPIError); definitive && providerSendStatusRetryable(apiErr.Status) {
			err = markOutgoingSendRetryable(err)
		} else if !definitive {
			err = fmt.Errorf("%w: %v", errOutgoingSendAmbiguous, err)
		}
		return token, err
	}
	return token, nil
}

// cacheOutlookSentMessageID ties the Sent copy of a message just sent to the
// one Outlook filed. When Outlook only shows the received copy of mail sent
// to oneself yet, the next sync of Sent does it instead.
func (h *Handler) cacheOutlookSentMessageID(ctx context.Context, accountID string, msg *message.OutgoingMessage, token string) {
	sentFolderID, _, err := h.db.SentFolderFor(ctx, accountID, msg.FromEmail)
	if err != nil || sentFolderID == "" {
		return
	}
	localID, err := h.db.GetMessageLocalIDByInternetIDInternal(ctx, accountID, msg.MessageID)
	if err != nil || localID == 0 {
		return
	}
	info := storage.MessageMutationInfo{
		AccountID:         accountID,
		AccountProvider:   providers.ProviderOutlook,
		FolderID:          sentFolderID,
		InternetMessageID: msg.MessageID,
	}
	// It saves the id when the copy found is the one in Sent.
	if _, err := h.resolveOutlookMessageID(ctx, token, localID, info); err != nil {
		log.Printf("outlook sent reconcile account=%s message=%d: %v", accountID, localID, err)
	}
}

func (h *Handler) deleteOutlookGraphDraft(ctx context.Context, accountID, providerMessageID string) error {
	providerMessageID = strings.TrimSpace(providerMessageID)
	if providerMessageID == "" || h.mailCredentials() == nil {
		return nil
	}
	token, err := h.mailCredentials().GetMicrosoftGraphMailTokenForAccount(ctx, accountID)
	if err != nil {
		return err
	}
	if err := h.deleteOutlookGraphMessage(ctx, token, providerMessageID); err != nil && !outlookAPIStatus(err, http.StatusNotFound) {
		return err
	}
	return nil
}

func (h *Handler) deleteOutlookGraphMessage(ctx context.Context, token, providerMessageID string) error {
	endpoint := outlookGraphBaseURL + "/me/messages/" + url.PathEscape(strings.TrimSpace(providerMessageID))
	return h.doOutlookJSON(ctx, http.MethodDelete, endpoint, token, nil, nil)
}

func outlookAPIStatus(err error, status int) bool {
	if apiErr, ok := err.(outlookAPIError); ok {
		return apiErr.Status == status
	}
	return false
}

func (h *Handler) doOutlookRaw(ctx context.Context, method, endpoint, accessToken, contentType string, payload []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Prefer", `IdType="ImmutableId"`)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if out != nil {
		req.Header.Set("Accept", "application/json")
	}

	resp, err := (&http.Client{Transport: netguard.APITransport, Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if readErr != nil {
			return readErr
		}
		return newOutlookAPIError(resp, raw)
	}
	if readErr != nil {
		return readErr
	}
	if out == nil || len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}
