package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
)

const outlookGraphMIMEFetchMaxBytes = message.MaxDownloadBytes

func (h *Handler) fetchOutlookGraphMessageMIME(ctx context.Context, messageID int64) ([]byte, bool, error) {
	info, err := h.db.GetMessageMutationInfoInternal(ctx, messageID)
	if err != nil || info == nil {
		return nil, false, err
	}
	token, providerMessageID, ok := h.outlookGraphMessageIdentity(ctx, messageID, *info, "body fetch")
	if !ok {
		return nil, false, nil
	}
	bodyData, err := h.fetchOutlookGraphMessageMIMEByID(ctx, token, providerMessageID)
	return bodyData, true, err
}

func (h *Handler) fetchOutlookGraphMessageMIMEByID(ctx context.Context, token, providerMessageID string) ([]byte, error) {
	endpoint := outlookGraphBaseURL + providers.GraphMessagePath(providerMessageID) + "/$value"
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

	limit := message.DownloadLimit(ctx, outlookGraphMIMEFetchMaxBytes)
	success := resp.StatusCode >= 200 && resp.StatusCode < 300
	if success && resp.ContentLength > limit {
		return nil, &message.TooLargeError{Size: resp.ContentLength, Limit: limit}
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(raw)) > limit {
		if success {
			return nil, &message.TooLargeError{Limit: limit}
		}
		return nil, fmt.Errorf("outlook message MIME exceeds %d bytes", limit)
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
