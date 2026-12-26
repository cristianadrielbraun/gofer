package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

const outlookGraphAttachmentFetchMaxBytes int64 = 64 << 20

// storeBodyAttachments runs before the reading pane gets its download links.
// MIME parts don't carry Graph IDs. Use Graph's own list for downloads, just
// as a delta does, without guessing which MIME file belongs to which ID.
func (h *Handler) storeBodyAttachments(ctx context.Context, id int64, accountID string, source *storage.BodyAttachmentSource, parts []storage.AttachmentRow) error {
	if source == nil {
		return h.db.InsertAttachmentsInternal(ctx, id, parts)
	}

	var files []storage.AttachmentRow
	var localOnly bool
	if !source.Listed && source.HasAttachments {
		lookup, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		box, _ := providers.GraphObject(source.RemoteID)
		token, err := h.outlookMailboxToken(lookup, accountID, box)
		var rows []storage.AttachmentRow
		if err == nil {
			rows, err = mail.OutlookGraphAttachmentRows(lookup, token, source.RemoteID)
		}
		if err != nil {
			// A temporary listing failure must not make the downloaded MIME
			// files inaccessible. Their local links cannot follow a later delta.
			log.Printf("outlook list attachments account=%s message=%d: %v", accountID, id, err)
			localOnly = true
		} else {
			for _, row := range rows {
				if message.ShownAsAttachment(row.Filename, row.ContentType, row.Inline) {
					files = append(files, row)
				}
			}
		}
	}
	for _, part := range parts {
		// Graph can report no attachments for embedded images and calendar
		// alternatives. Other parts in a saved original may have been removed.
		embedded := !message.ShownAsAttachment(part.Filename, part.ContentType, part.Inline)
		alternative := !source.HasAttachments && (part.Inline || part.ContentType == "text/calendar")
		if !source.Listed && (localOnly || embedded || alternative) {
			files = append(files, part)
			continue
		}
		// The parser owns a private version. Keep its raw message, but not a
		// second, unreferenced copy of each provider-backed download.
		if err := os.Remove(part.StoragePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("discard unused MIME attachment: %v", err)
		}
	}
	if source.Listed {
		return nil
	}
	err := h.db.InsertBodyAttachments(ctx, *source, files)
	if errors.Is(err, storage.ErrMessageMutationSuperseded) {
		// A concurrent sync already supplied the current list.
		return nil
	}
	return err
}

func (h *Handler) ensureAttachmentStorage(ctx context.Context, info *storage.AttachmentFetchInfo) (string, error) {
	if info == nil {
		return "", fmt.Errorf("attachment fetch info not found")
	}
	if strings.TrimSpace(info.StoragePath) != "" {
		if _, err := os.Stat(info.StoragePath); err == nil {
			return info.StoragePath, nil
		}
	}
	switch strings.TrimSpace(info.AccountProvider) {
	case providers.ProviderGmail:
		if !gmailAPIMailRuntimeEnabled() {
			return strings.TrimSpace(info.StoragePath), fmt.Errorf("gmail api attachment fetch is disabled")
		}
		if h.mailCredentials() == nil || h.blobStore == nil {
			return strings.TrimSpace(info.StoragePath), fmt.Errorf("gmail api attachment fetch is unavailable")
		}
		providerMessageID := strings.TrimSpace(info.ProviderMessageID)
		if providerMessageID == "" {
			mutationInfo, err := h.db.GetMessageMutationInfoInternal(ctx, info.MessageID)
			if err != nil {
				return strings.TrimSpace(info.StoragePath), err
			}
			if mutationInfo == nil {
				return strings.TrimSpace(info.StoragePath), fmt.Errorf("message mutation info not found")
			}
			token, resolvedMessageID, ok := h.gmailMessageIdentity(ctx, info.MessageID, *mutationInfo, "attachment fetch")
			if !ok {
				return strings.TrimSpace(info.StoragePath), fmt.Errorf("gmail message identity unavailable")
			}
			content, err := h.fetchGmailAPIAttachmentContent(ctx, token, resolvedMessageID, info.ProviderAttachmentID)
			if err != nil {
				return strings.TrimSpace(info.StoragePath), err
			}
			return h.storeFetchedAttachment(ctx, info, content)
		}
		token, err := h.mailCredentials().GetOAuthTokenForAccount(ctx, info.AccountID)
		if err != nil {
			return strings.TrimSpace(info.StoragePath), err
		}
		content, err := h.fetchGmailAPIAttachmentContent(ctx, token, providerMessageID, info.ProviderAttachmentID)
		if err != nil {
			return strings.TrimSpace(info.StoragePath), err
		}
		return h.storeFetchedAttachment(ctx, info, content)
	case providers.ProviderOutlook:
	default:
		return strings.TrimSpace(info.StoragePath), fmt.Errorf("attachment is not provider backed")
	}
	if h.mailCredentials() == nil || h.blobStore == nil {
		return strings.TrimSpace(info.StoragePath), fmt.Errorf("outlook graph attachment fetch is unavailable")
	}
	source, err := h.db.GetBodyAttachmentSource(ctx, info.MessageID, info.AccountID)
	if err != nil {
		return "", err
	}
	if source.Provider != providers.ProviderOutlook || source.RemoteID != strings.TrimSpace(info.ProviderMessageID) {
		return "", storage.ErrMessageMutationSuperseded
	}
	mutationInfo, err := h.db.GetMessageMutationInfoInternal(ctx, info.MessageID)
	if err != nil {
		return "", err
	}
	if mutationInfo == nil || mutationInfo.AccountID != info.AccountID {
		return "", fmt.Errorf("attachment message identity changed")
	}
	if source.RemoteID != "" {
		if box, _ := providers.GraphObject(source.RemoteID); box != mutationInfo.GraphMailbox {
			return "", fmt.Errorf("attachment mailbox changed")
		}
		mutationInfo.RemoteMessageID = source.RemoteID
	}
	token, providerMessageID, ok := h.outlookGraphMessageIdentity(ctx, info.MessageID, *mutationInfo, "attachment fetch")
	if !ok {
		return "", fmt.Errorf("outlook message identity unavailable")
	}
	source.RemoteID = providerMessageID
	content, err := h.fetchOutlookGraphAttachmentContent(ctx, token, providerMessageID, info.ProviderAttachmentID)
	if err != nil {
		return "", err
	}

	// MIME part numbers and database IDs can coincide, even for different
	// same-named files. Never overwrite either file while fetching the other.
	candidate, err := h.blobStore.NewMessageVersion()
	if err != nil {
		return "", err
	}
	var published string
	path, err := candidate.StoreAttachment(ctx, info.AccountID, info.MessageID, info.ID, info.Filename, bytes.NewReader(content))
	if err == nil {
		published, err = h.db.PublishOutlookAttachment(ctx, source, info, path)
	}
	if err != nil || published != path {
		if cleanupErr := candidate.DeleteMessage(info.AccountID, info.MessageID); cleanupErr != nil {
			log.Printf("discard unpublished attachment: %v", cleanupErr)
		}
	}
	if err != nil {
		return "", err
	}
	info.StoragePath = published
	return published, nil
}

func (h *Handler) storeFetchedAttachment(ctx context.Context, info *storage.AttachmentFetchInfo, content []byte) (string, error) {
	path, err := h.blobStore.StoreAttachment(ctx, info.AccountID, info.MessageID, info.ID, info.Filename, bytes.NewReader(content))
	if err != nil {
		return "", err
	}
	if err := h.db.UpdateAttachmentStoragePathInternal(ctx, info.ID, path); err != nil {
		return "", err
	}
	info.StoragePath = path
	return path, nil
}

func (h *Handler) fetchOutlookGraphAttachmentContent(ctx context.Context, token, providerMessageID, providerAttachmentID string) ([]byte, error) {
	providerMessageID = strings.TrimSpace(providerMessageID)
	providerAttachmentID = strings.TrimSpace(providerAttachmentID)
	if providerMessageID == "" || providerAttachmentID == "" {
		return nil, fmt.Errorf("outlook attachment identity unavailable")
	}
	endpoint := outlookGraphBaseURL + providers.GraphMessagePath(providerMessageID) + "/attachments/" + url.PathEscape(providerAttachmentID) + "/$value"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Prefer", `IdType="ImmutableId"`)

	resp, err := (&http.Client{Transport: netguard.APITransport, Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, outlookGraphAttachmentFetchMaxBytes+1))
	if int64(len(raw)) > outlookGraphAttachmentFetchMaxBytes {
		return nil, fmt.Errorf("outlook attachment exceeds %d bytes", outlookGraphAttachmentFetchMaxBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if readErr != nil {
			return nil, readErr
		}
		return nil, newOutlookAPIError(resp, raw)
	}
	if readErr != nil {
		return nil, readErr
	}
	return raw, nil
}
