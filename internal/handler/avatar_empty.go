package handler

import (
	"context"
	"log"
)

// forgetEmptyAvatars makes the avatars earlier versions stored without an
// image due again: a server had answered with nothing in it.
func (h *Handler) forgetEmptyAvatars(ctx context.Context) {
	if h.blobStore == nil {
		return
	}
	paths, err := h.db.StoredSenderAvatarPaths(ctx)
	if err != nil {
		log.Printf("avatar: list stored avatars: %v", err)
		return
	}
	for _, path := range paths {
		if ctx.Err() != nil {
			return
		}
		data, err := h.blobStore.ReadAvatar(path)
		if err != nil || len(data) > 0 {
			continue
		}
		if err := h.db.ForgetSenderAvatarFile(ctx, path); err != nil {
			log.Printf("avatar: forget empty avatar: %v", err)
		}
	}
}
