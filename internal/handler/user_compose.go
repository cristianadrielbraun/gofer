package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/google/uuid"
)

// All selected handlers below perform only local database/file work. Their
// response, events and queue wakes are flushed after releasing the user lease.
func (h *Handler) userComposeHandler(selectHandler func(*Handler) http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		stop := context.AfterFunc(h.userStorageContext, cancel)
		defer stop()
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(w, r.Body, 2*composeAttachmentMaxBytes+1<<20)
		// Parse request data outside the storage lease. Retry JSON is parsed by
		// its handler; compose uses URL-encoded forms, uploads use their own route.
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/compose") {
			if err := r.ParseForm(); err != nil {
				writeComposeJSONError(w, r, 400, "invalid form data")
				return
			}
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/outgoing-sends/") {
			// A slow request body must not hold the owner's cache lease.
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
			if err != nil {
				writeOutgoingSendError(w, r, 400, "invalid outgoing request", false)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/drafts/") && h.userIMAP != nil {
			// A draft picked up from a thread may not have its body yet. Fetch
			// it the way the reader does, before the storage lease below, so
			// the editor gets the whole draft and not only its preview.
			if id, err := strconv.ParseInt(r.PathValue("id"), 10, 64); err == nil && id > 0 {
				if err := h.userIMAP.EnsureBody(ctx, h.userID(ctx), id); err != nil && !errors.Is(err, sql.ErrNoRows) {
					log.Printf("user draft body message=%d: %v", id, err)
				}
			}
		}
		state := &userMessageMutationState{owner: h.userID(ctx), routing: h.userStorage, checked: make(map[string]bool), wake: make(map[string]bool), credentials: h.userCredentials != nil}
		response := &userMutationResponse{header: make(http.Header)}
		err := h.userAccounts.WithUser(ctx, state.owner, func(accounts *config.AccountStore, db *storage.DB) error {
			state.accounts = accounts
			defer func() { state.accounts = nil }()
			local := &Handler{db: db, accountStore: accounts, auth: h.auth, blobStore: h.blobStore, userMutationState: state}
			if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/outgoing-sends/") {
				summary, err := db.GetOutgoingSendSummaryForUser(ctx, state.owner, r.PathValue("id"))
				if err != nil || local.checkUserMessageMutation(ctx, &storage.MessageMutationInfo{AccountID: summary.AccountID, AccountProvider: "imap"}) != nil {
					http.NotFound(response, r)
					return nil
				}
			}
			selectHandler(local)(response, r)
			return nil
		})
		if err != nil {
			log.Printf("user compose unavailable: %v", err)
			http.Error(w, i18n.T(r.Context(), "server.error.mailbox_unavailable"), 503)
			return
		}
		for _, event := range state.events {
			h.userIMAP.Events().Publish(event)
			state.wake[event.AccountID] = true
		}
		for id := range state.wake {
			if err := h.userIMAP.WakeMutations(ctx, state.owner, id); err != nil {
				log.Printf("user compose saved; queue wake %s: %v", id, err)
				response.header.Set("X-Gofer-Mail-Delivery", "delayed")
			}
		}
		for key, values := range response.header {
			w.Header()[key] = append([]string(nil), values...)
		}
		if response.status == 0 {
			response.status = 200
		}
		w.WriteHeader(response.status)
		_, _ = w.Write(response.body.Bytes())
	}
}

// Managed accounts queue the remote replacement. In a single store the
// remote candidate is created first, outside the local write transaction.
func (h *Handler) saveUserComposeDraft(ctx context.Context, r *http.Request) (composeDraftSaveResult, *composeRequestError) {
	fail := func(status int, text string) (composeDraftSaveResult, *composeRequestError) {
		return composeDraftSaveResult{}, &composeRequestError{status: status, message: text}
	}
	accountID := r.FormValue("account_id")
	if accountID == "" {
		accountID = h.accountStore.GetFirstAccountID(ctx, h.userID(ctx))
	}
	account, err := h.ownedAccount(ctx, accountID)
	if err != nil || account == nil {
		return fail(404, "account not found or provider unavailable")
	}
	cfg, err := h.accountStore.GetConfig(ctx, accountID)
	if err != nil {
		return fail(404, "account not found")
	}
	sender, err := h.composeSenderFor(ctx, account, r, false)
	if err != nil {
		return fail(composeSenderError(ctx, err))
	}
	// A shared mailbox's draft goes in that mailbox's Drafts.
	folder, remote, err := h.db.DraftsFolderFor(ctx, accountID, sender.Email)
	if err == nil && (folder == "" || remote == "") {
		return composeDraftSaveResult{}, noDraftsFolderError(accountID)
	}
	if err != nil {
		return composeDraftSaveResult{}, draftsFolderError(accountID, err)
	}
	draftID := strings.TrimSpace(r.FormValue("draft_id"))
	if draftID == "" {
		draftID = message.NewMessageID()
	}
	body := r.FormValue("body")
	html, err := composeDraftHTML(r, body)
	if err != nil {
		log.Printf("compose: %v", err)
		return fail(500, i18n.T(ctx, "compose.markdown.render_failed"))
	}
	macros, err := composeMacrosFromForm(r)
	if err != nil {
		log.Printf("compose: %v", err)
		return fail(400, "invalid form data")
	}
	attachments, _, err := h.collectComposeAttachments(r)
	if err != nil {
		return fail(404, err.Error())
	}
	if err := validateComposeMessageSize(attachments, body, html); err != nil {
		return fail(400, err.Error())
	}
	to := message.ParseDraftAddressList(r.FormValue("to"))
	cc := message.ParseDraftAddressList(r.FormValue("cc"))
	bcc := message.ParseDraftAddressList(r.FormValue("bcc"))
	msg := &message.OutgoingMessage{To: to, CC: cc, Bcc: bcc, Subject: r.FormValue("subject"), TextBody: body, HTMLBody: html, InReplyTo: r.FormValue("in_reply_to"), References: r.FormValue("references"), MessageID: draftID, Date: time.Now().UTC(), Attachments: attachments}
	sender.apply(msg)
	reply, references := h.validComposeThreadHeaders(ctx, accountID, msg.FromEmail, msg.Subject, msg.InReplyTo, msg.References)
	var pending *storage.OutgoingSend
	if localID, e := h.db.GetMessageLocalIDByInternetIDInternal(ctx, accountID, draftID); e == nil && localID > 0 {
		pending, err = h.db.OutgoingSendForMessageInternal(ctx, localID)
		if err != nil {
			return fail(500, "failed to load queued message")
		}
	}
	candidate, err := h.blobStore.NewMessageVersion()
	if err != nil {
		return fail(500, "failed to stage draft")
	}
	var stagedID int64
	success := false
	defer func() {
		if !success && stagedID > 0 {
			_ = candidate.DeleteMessage(accountID, stagedID)
		}
	}()
	previousDraft, err := h.db.GetDraftProviderInfoInternal(ctx, accountID, draftID)
	if err != nil && account.Provider == "outlook" {
		return fail(409, i18n.T(ctx, "compose.outlook.draft"))
	}
	draft := storage.DraftMessageInput{AccountID: accountID, FolderID: folder, InternetMessageID: draftID, InReplyTo: msg.InReplyTo, References: msg.References, Subject: msg.Subject, FromName: msg.FromName, FromEmail: msg.FromEmail, Snippet: sentSnippet(body, msg.Subject), ToRecipients: draftRecipients(to), CCRecipients: draftRecipients(cc), BCCRecipients: draftRecipients(bcc), Date: msg.Date, RefuseWaitingSend: mcpDraftSave(ctx), EditedVersion: r.FormValue("draft_version")}
	var move *storage.DraftProviderInfo
	var created string
	if account.Provider == "outlook" && previousDraft != nil && (previousDraft.FolderID != folder || h.userMutationState == nil) {
		if (previousDraft.FolderID != folder && !composeFromChanged(r)) || !previousDraft.InDraftsFolder {
			return fail(409, i18n.T(ctx, "compose.outlook.draft"))
		}
		move = previousDraft
		draft.MoveFrom = move
		if h.userMutationState == nil {
			if err := h.db.CheckOutlookDraftReplacement(ctx, draft); err != nil {
				return fail(409, i18n.T(ctx, "compose.outlook.draft"))
			}
			if pending != nil && pending.Status == storage.OutgoingSendPending && draft.RefuseWaitingSend {
				return composeDraftSaveResult{}, composeDraftWaitingError(storage.DraftWaitingToSendError{SendID: pending.ID})
			}
			if h.mailCredentials() == nil {
				return fail(500, i18n.T(ctx, "compose.outlook.lookup"))
			}
			token, err := h.outlookMailboxToken(ctx, accountID, sender.GraphMailbox)
			if err != nil {
				return fail(composeSenderError(ctx, err))
			}
			created, err = h.createOutlookDraft(ctx, token, sender.GraphMailbox, msg)
			if err != nil {
				return fail(502, i18n.T(ctx, "compose.outlook.save"))
			}
			defer func() {
				if !success && created != move.ProviderMessageID {
					h.retireOutlookDraft(ctx, accountID, created)
				}
			}()
		}
	}
	if account.Provider == "outlook" && h.userMutationState == nil && move == nil {
		return fail(409, i18n.T(ctx, "compose.outlook.draft"))
	}
	var version string
	id, err := h.db.PublishDraft(ctx, draft, func(id int64) (storage.DraftPublication, error) {
		stagedID = id
		c := storage.DraftPublication{OutlookID: created}
		if account.Provider == "outlook" {
			c.ExistingAttachmentIDs = make([]int64, len(r.Form["attachment_id"])+len(r.Form["inline_attachment_id"]))
			for _, field := range []string{"existing_attachment_id", "existing_inline_attachment_id"} {
				for _, value := range r.Form[field] {
					v, err := strconv.ParseInt(value, 10, 64)
					if err != nil {
						return c, err
					}
					c.ExistingAttachmentIDs = append(c.ExistingAttachmentIDs, v)
				}
			}
		}
		var err error
		if body != "" {
			c.TextPath, err = candidate.StoreBodyText(ctx, accountID, id, []byte(body))
			if err != nil {
				return c, err
			}
		}
		if html != "" {
			c.HTMLPath, err = candidate.StoreBodyHTML(ctx, accountID, id, []byte(html))
			if err != nil {
				return c, err
			}
		}
		if err := candidate.StoreComposeMacros(ctx, accountID, id, macros); err != nil {
			return c, err
		}
		msg.Attachments = append([]message.OutgoingAttachment(nil), attachments...)
		for i, a := range attachments {
			file, err := os.Open(a.Path)
			if err != nil {
				return c, err
			}
			path, copyErr := candidate.StoreAttachment(ctx, accountID, id, int64(i+1), a.Filename, file)
			closeErr := file.Close()
			if copyErr != nil {
				return c, copyErr
			}
			if closeErr != nil {
				return c, closeErr
			}
			stat, err := os.Stat(path)
			if err != nil {
				return c, err
			}
			msg.Attachments[i].Path = path
			msg.Attachments[i].Size = stat.Size()
			c.Attachments = append(c.Attachments, storage.AttachmentRow{Filename: a.Filename, ContentType: a.ContentType, SizeBytes: stat.Size(), ContentID: a.ContentID, Inline: a.Inline, StoragePath: path})
		}
		revision := uuid.NewString()
		raw, err := message.BuildMIMEMessageForIMAPDraft(msg, revision)
		if err != nil {
			return c, err
		}
		c.RawPath, err = candidate.StoreRaw(ctx, accountID, id, raw)
		if err != nil {
			return c, err
		}
		version = storage.ProviderDraftVersion(id, msg.Date, created)
		if account.Provider == "imap" {
			c.Sync = storage.QueueIMAPDraftUpsertInput{State: storage.IMAPDraftState{AccountID: accountID, DraftKey: draftID, FolderID: folder, FolderRemoteName: remote}, RevisionToken: revision, MIMEData: raw, MessageDate: msg.Date}
		} else if created == "" {
			version = revision
			c.ProviderSync = &storage.QueueUserProviderDraftInput{State: storage.UserProviderDraftState{AccountID: accountID, DraftKey: draftID, FolderID: folder, Provider: cfg.Provider, MailboxSubject: cfg.ProviderAccountID}, RevisionToken: revision, MIMEData: raw, MessageDate: msg.Date}
		}
		if pending != nil && pending.Status == storage.OutgoingSendPending {
			var previous outgoingMessageSnapshot
			if err := json.Unmarshal(pending.MessageJSON, &previous); err != nil {
				return c, err
			}
			delivery := *msg
			delivery.MessageID = previous.MessageID
			delivery.Date = previous.Date
			if delivery.HTMLBody != "" && !strings.Contains(strings.ToLower(delivery.HTMLBody), "<html") {
				delivery.HTMLBody = "<html><body>" + delivery.HTMLBody + "</body></html>"
			}
			delivery.InReplyTo, delivery.References = reply, references
			if len(message.AllRecipients(&delivery)) == 0 {
				return c, fmt.Errorf("queued draft needs a recipient")
			}
			transport := outgoingTransportForMessage(cfg, &delivery)
			mime, err := buildOutgoingMIME(transport, &delivery)
			if err != nil {
				return c, err
			}
			waiting := snapshotOutgoingMessage(&delivery)
			if c.ProviderSync != nil || created != "" {
				waiting.DraftRevision = version
			} else {
				waiting.DraftVersion = version
			}
			snapshot, err := json.Marshal(waiting)
			if err != nil {
				return c, err
			}
			c.Pending = &storage.QueueOutgoingSendInput{ID: pending.ID, AccountID: accountID, DraftID: draftID, Transport: transport, EnvelopeFrom: msg.FromEmail, EnvelopeRecipients: message.AllRecipients(&delivery), MIMEData: mime, MessageJSON: snapshot}
		}
		return c, nil
	})
	if errors.Is(err, storage.ErrOutlookDraftBusy) {
		return fail(http.StatusServiceUnavailable, i18n.T(ctx, "compose.outlook.busy"))
	}
	if refused := composeDraftWaitingError(err); refused != nil {
		return composeDraftSaveResult{}, refused
	}
	if move != nil && errors.Is(err, storage.ErrMessageMutationSuperseded) {
		return fail(409, i18n.T(ctx, "compose.outlook.draft"))
	}
	if err != nil {
		log.Printf("publish user draft: %v", err)
		if move != nil {
			return fail(500, i18n.T(ctx, "compose.outlook.save"))
		}
		return fail(500, "failed to save draft")
	}
	success = true
	if move != nil {
		if created != "" && move.ProviderMessageID != "" && move.ProviderMessageID != created {
			h.retireOutlookDraft(ctx, accountID, move.ProviderMessageID)
		}
		if move.FolderID != folder {
			h.publishMutation(accountID, move.FolderID)
		}
	} else {
		h.moveDraftOutOfOldFolder(ctx, account, draftID, id, previousDraft, folder)
	}
	h.publishMutation(accountID, folder)
	return composeDraftSaveResult{Version: version, AccountID: accountID, DraftID: draftID, MessageID: id, DraftFolderID: folder, Sender: &sender, Published: true}, nil
}

func (h *Handler) handleUserDiscardDraft(w http.ResponseWriter, r *http.Request) {
	accountID, draftID := r.FormValue("account_id"), r.FormValue("draft_id")
	if r.Method == http.MethodDelete {
		email, err := h.db.GetEmailByIDForUser(r.Context(), r.PathValue("id"), h.userID(r.Context()))
		if err != nil || email == nil || !email.IsDraft {
			http.NotFound(w, r)
			return
		}
		accountID, draftID = email.AccountID, email.InternetMessageID
	}
	account, err := h.ownedAccount(r.Context(), accountID)
	if err != nil || account == nil {
		http.NotFound(w, r)
		return
	}
	if draftID == "" {
		writeComposeJSONError(w, r, 400, "draft id is required")
		return
	}
	folder, err := h.db.DiscardIMAPDraft(r.Context(), accountID, draftID)
	if err != nil {
		writeComposeJSONError(w, r, 500, i18n.T(r.Context(), "server.msg.failed_to_discard_draft"))
		return
	}
	if folder != "" {
		h.publishMutation(accountID, folder)
	}
	writeOutgoingSendJSON(w, 200, map[string]string{"status": "discarded"})
}

func (h *Handler) registerUserCompose(private func(string, http.HandlerFunc)) {
	for _, route := range []struct {
		pattern string
		handler func(*Handler) http.HandlerFunc
	}{
		{"GET /compose/pane", func(h *Handler) http.HandlerFunc { return h.handleComposePane }},
		{"GET /api/compose/source", func(h *Handler) http.HandlerFunc { return h.handleComposeSource }},
		{"POST /compose", func(h *Handler) http.HandlerFunc { return h.handleCompose }},
		{"POST /compose/schedule", func(h *Handler) http.HandlerFunc { return h.handleComposeSchedule }},
		{"POST /compose/draft", func(h *Handler) http.HandlerFunc { return h.handleComposeDraft }},
		{"POST /compose/draft/discard", func(h *Handler) http.HandlerFunc { return h.handleUserDiscardDraft }},
		{"GET /api/drafts/{id}", func(h *Handler) http.HandlerFunc { return h.handleGetDraft }},
		{"DELETE /api/drafts/{id}", func(h *Handler) http.HandlerFunc { return h.handleUserDiscardDraft }},
		{"GET /api/outgoing-sends/active", func(h *Handler) http.HandlerFunc { return h.handleOutgoingSendList }},
		{"GET /api/outgoing-sends/{id}", func(h *Handler) http.HandlerFunc { return h.handleOutgoingSendGet }},
		{"POST /api/outgoing-sends/{id}/retry", func(h *Handler) http.HandlerFunc { return h.handleOutgoingSendRetry }},
		{"POST /api/outgoing-sends/{id}/retry-now", func(h *Handler) http.HandlerFunc { return h.handleOutgoingSendRetryNow }},
		{"POST /api/outgoing-sends/{id}/cancel", func(h *Handler) http.HandlerFunc { return h.handleOutgoingSendCancel }},
	} {
		private(route.pattern, h.userComposeHandler(route.handler))
	}
	private("POST /compose/attachments", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, composeAttachmentMaxBytes+1<<20)
		local := &Handler{auth: h.auth, blobStore: h.blobStore, userStorage: h.userStorage, userMutationState: &userMessageMutationState{}}
		local.handleComposeAttachmentUpload(w, r)
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	})
	local := &Handler{auth: h.auth, blobStore: h.blobStore}
	private("GET /compose/attachments/{id}/preview", local.handleComposeAttachmentPreview)
	private("DELETE /compose/attachments/{id}", local.handleComposeAttachmentDelete)
	// The Markdown preview reads and keeps nothing of the user's.
	private("POST /compose/markdown", local.handleComposeMarkdown)
}
