package handler

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

// Body reads use the local cache, optionally populated by the routed IMAP worker.
func (h *Handler) handleUserEmailBody(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	owner, id := h.userID(ctx), r.PathValue("id")
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil || number <= 0 {
		http.NotFound(w, r)
		return
	}
	mode := r.URL.Query().Get("mode")
	original := mode == "original"
	textOnly := mode == "text"
	requestedRemote := !textOnly && r.URL.Query().Get("remote") == "true"
	remote := requestedRemote
	var body, cached []byte
	var rawPath, accountID string
	attempted := false
	var cidURLs map[string]string
	var quoteSources []message.QuoteSource
load:
	body, cached, rawPath = nil, nil, ""
	remote = requestedRemote
	cidURLs = make(map[string]string)
	err = h.withUserDB(ctx, owner, func(db *storage.DB) error {
		info, err := db.GetMessageStorageInfoForUser(ctx, number, owner)
		if err != nil {
			return err
		}
		if info == nil {
			return sql.ErrNoRows
		}
		accountID = info.AccountID
		// Resolve the copied account before using its message paths, and keep its
		// scope pinned until the local reads finish. No provider network call occurs.
		return h.userStorage.WithAccountForUser(ctx, owner, info.AccountID, func(*storage.DB) error {
			if textOnly {
				cached, err = db.GetEmailTextViewForUser(ctx, id, owner)
			} else {
				cached, err = db.GetEmailBodyForUser(ctx, id, owner)
			}
			if err != nil {
				return err
			}
			quoteSources = threadQuoteSources(ctx, db, id, owner)
			if original {
				body, err = db.GetEmailOriginalHTMLBodyForUser(ctx, id, owner)
				if err != nil {
					return err
				}
				rawPath = info.RawPath
				attachments, err := db.GetAttachmentsInternal(ctx, number)
				if err != nil {
					return err
				}
				for _, attachment := range attachments {
					if attachment.Inline && attachment.ContentID != "" {
						cidURLs[attachment.ContentID] = inlineContentURL(number, attachment.ContentID)
					}
				}
			}
			if !textOnly && !remote {
				remote = db.IsRemoteContentAllowedForMessageForUser(ctx, number, owner)
				if !remote {
					sender, err := db.GetMessageSenderEmailForUser(ctx, number, owner)
					if err != nil {
						return err
					}
					if sender != "" {
						remote = db.IsRemoteContentAllowedForSenderForUser(ctx, sender, owner)
					}
				}
			}
			return nil
		})
	})
	if err != nil {
		h.writeEmailBodyError(w, ctx, owner, id, accountID, err)
		return
	}
	if original && body == nil && rawPath != "" {
		// Copy/parse saved MIME without pinning a database or writing a cached path.
		if file, err := store.OpenMessageFile(rawPath); err == nil {
			raw, readErr := io.ReadAll(io.LimitReader(file, 35<<20+1))
			_ = file.Close()
			if readErr == nil && len(raw) <= 35<<20 {
				body, _ = message.ExtractHTMLBody(bytes.NewReader(raw))
			}
		}
	}
	if original && body != nil {
		body = message.RewriteCIDReferences(message.SanitizeOriginalHTML(body), cidURLs)
	}
	if body == nil {
		body = cached
	}
	if body == nil && h.userIMAP != nil && !attempted {
		attempted = true
		if err := h.userIMAP.EnsureBody(ctx, owner, number); err != nil {
			h.writeEmailBodyError(w, ctx, owner, id, accountID, err)
			return
		}
		goto load
	}
	if body == nil {
		h.writeEmailBodyError(w, ctx, owner, id, accountID, errors.New("message body is not cached yet"))
		return
	}
	if remote {
		body = message.RestoreRemoteContent(body, h.remoteContentLinks(r.Context(), owner, number))
	}
	body = message.MarkThreadQuote(body, quoteSources)
	body = h.signMessageFileLinks(r.Context(), body, owner, number)
	nonce := setEmailBodyDocumentHeaders(w)
	doc := buildBodyDocument(r.Context(), body, emailResizeScript(id), r.URL.Query().Get("theme"), r.URL.Query().Get("bg"), r.URL.Query().Get("fg"), r.URL.Query().Get("link"), original, emailBodyTextSize(r), nonce)
	if !textOnly && !remote {
		doc = append(doc, scriptWithNonce(remoteImagesDetectScript(id), nonce)...)
	}
	if emailBodyPrinting(r) {
		doc = h.printBodyDocument(ctx, w, owner, id, doc, nonce)
	}
	_, _ = w.Write(doc)
}
