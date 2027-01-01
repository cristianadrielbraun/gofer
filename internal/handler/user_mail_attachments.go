package handler

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"strconv"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func (h *Handler) userAttachment(w http.ResponseWriter, r *http.Request, inline, preview bool) {
	ctx := r.Context()
	owner := h.userID(ctx)
	key := "id"
	if inline {
		key = "messageID"
	}
	id, err := strconv.ParseInt(r.PathValue(key), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	var info *storage.AttachmentFetchInfo
	err = h.withUserDB(ctx, owner, func(db *storage.DB) error {
		var err error
		if inline {
			info, err = db.GetAttachmentFetchInfoByContentIDForUser(ctx, id, cleanContentID(r.PathValue("contentID")), owner)
		} else {
			info, err = db.GetAttachmentFetchInfoForUser(ctx, id, owner)
		}
		if err == nil && info == nil {
			return sql.ErrNoRows
		}
		return err
	})
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	if preview && !isPreviewableImage(info.ContentType, info.Filename) {
		http.NotFound(w, r)
		return
	}
	file, err := h.openStoredUserAttachment(ctx, owner, info)
	if h.userIMAP != nil && (errors.Is(err, sql.ErrNoRows) || errors.Is(err, os.ErrNotExist)) {
		info, err = h.userIMAP.EnsureAttachment(ctx, owner, info.ID)
		if err == nil {
			if preview && !isPreviewableImage(info.ContentType, info.Filename) {
				http.NotFound(w, r)
				return
			}
			file, err = h.openStoredUserAttachment(ctx, owner, info)
		}
	}
	if err != nil {
		userAccountError(w, r, err)
		return
	}
	defer file.Close()
	w.Header().Set("Cache-Control", "private, no-store")
	serveMailFile(w, r, file, info.Filename, info.ContentType, inline || preview)
}

// Open under account activity protection; the open file remains readable
// if file cleanup unlinks it after this callback.
func (h *Handler) openStoredUserAttachment(ctx context.Context, owner string, info *storage.AttachmentFetchInfo) (*os.File, error) {
	var file *os.File
	err := h.userStorage.WithAccountActivityForUser(ctx, owner, info.AccountID, func() error {
		if info.StoragePath == "" {
			return sql.ErrNoRows
		}
		var err error
		file, err = os.Open(info.StoragePath)
		return err
	})
	if err != nil && file != nil {
		file.Close()
		file = nil
	}
	return file, err
}

func (h *Handler) handleUserInlineContent(w http.ResponseWriter, r *http.Request) {
	h.userAttachment(w, r, true, false)
}
func (h *Handler) handleUserAttachmentDownload(w http.ResponseWriter, r *http.Request) {
	h.userAttachment(w, r, false, false)
}
func (h *Handler) handleUserAttachmentPreview(w http.ResponseWriter, r *http.Request) {
	h.userAttachment(w, r, false, true)
}
