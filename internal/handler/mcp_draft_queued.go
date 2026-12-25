package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// mcpDraftSaveKey marks the context of save_draft's request. Saving a draft
// updates its waiting send too, so a changed recipient would get mail only a
// send was meant to reach: such a save refuses a draft waiting to be sent,
// in the transaction that saves it. The web app's saves update a waiting
// send on purpose.
type mcpDraftSaveKey struct{}

func withMCPDraftSave(ctx context.Context) context.Context {
	return context.WithValue(ctx, mcpDraftSaveKey{}, true)
}

// mcpDraftSave reports whether ctx is save_draft's, so the save refuses a
// draft waiting to be sent.
func mcpDraftSave(ctx context.Context) bool {
	refuse, _ := ctx.Value(mcpDraftSaveKey{}).(bool)
	return refuse
}

// composeDraftWaitingError is the answer to a save refused because its draft
// is waiting to be sent, or nil for any other error.
func composeDraftWaitingError(err error) *composeRequestError {
	var waiting storage.DraftWaitingToSendError
	if !errors.As(err, &waiting) {
		return nil
	}
	return &composeRequestError{status: http.StatusConflict, message: "this draft is waiting to be sent (send_id " + waiting.SendID +
		"): cancel it with get_send_status and cancel: true before changing it, or send it with send_message"}
}
