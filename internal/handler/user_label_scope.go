package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

type localLabelMutationKey struct{}

func localLabelMutation(ctx context.Context) bool {
	local, _ := ctx.Value(localLabelMutationKey{}).(bool)
	return local
}

func (h *Handler) applyUserLabelRequest(w http.ResponseWriter, r *http.Request, payload messageBulkRequest, add bool) bool {
	if payload.LabelID != "" && strings.TrimSpace(payload.LabelID) == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return true
	}
	if payload.LabelID == "" && payload.LabelScope == "" {
		return false
	}
	if payload.LabelScope == "account" && payload.LabelID == "" {
		return false
	}
	newName := strings.TrimSpace(payload.Label)
	if payload.FlagColor != "" || (payload.LabelID == "" && (!add || payload.LabelScope != "global" || newName == "" || len(newName) > 512)) ||
		(payload.LabelID != "" && payload.LabelScope != "") {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return true
	}
	ctx := context.WithValue(h.messageMutationContext(r.Context()), localLabelMutationKey{}, true)
	targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.FolderID), false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return true
	}
	var ids []int64
	var infos []storage.ThreadMessageMutationInfo
	for _, target := range targets {
		for _, info := range target.Infos {
			ids = append(ids, info.MessageID)
			infos = append(infos, info)
		}
	}
	label, err := h.db.ApplyUserLabel(ctx, h.userID(ctx), payload.LabelID, newName, ids, add)
	if err != nil {
		writeUserLabelError(w, r, err)
		return true
	}
	if state := h.userMutationState; state != nil {
		seen := make(map[string]bool)
		for _, info := range infos {
			if info.FolderID == "" || seen[info.FolderID] {
				continue
			}
			seen[info.FolderID] = true
			state.localEvents = append(state.localEvents, mail.Event{Type: mail.EventMutation, UserID: state.owner, AccountID: info.AccountID, FolderID: info.FolderID})
		}
	} else if h.syncer != nil {
		h.publishThreadMutation(infos)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"updated": len(targets), "messages": len(ids), "label_id": label.ID})
	return true
}

func writeUserLabelError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, storage.ErrAccountRoute):
		http.NotFound(w, r)
	case errors.Is(err, storage.ErrUserLabelConflict):
		http.Error(w, i18n.T(r.Context(), "mail.label_scope.provider_conflict"), http.StatusConflict)
	default:
		log.Printf("Gofer label change: %v", err)
		http.Error(w, i18n.T(r.Context(), "server.error.label_could_not_be_applied"), http.StatusInternalServerError)
	}
}

func (h *Handler) handleLabelScopeDialog(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var label models.Label
	var accounts []models.Account
	owner := h.userID(ctx)
	err := h.withUserDB(ctx, owner, func(db *storage.DB) error {
		var err error
		label, err = db.LabelForScopeChange(ctx, owner, r.PathValue("id"))
		if err != nil {
			return err
		}
		if label.AccountID == "" {
			accounts, err = db.GetAccounts(ctx, owner)
			accounts = slices.DeleteFunc(accounts, func(account models.Account) bool {
				return account.Provider == providers.ProviderDAV || account.Provider == providers.ProviderCardDAV
			})
		}
		return err
	})
	if err != nil {
		writeUserLabelError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.MailLabelScopeDialog(label, accounts).Render(ctx, w)
}

func (h *Handler) handleChangeLabelScope(w http.ResponseWriter, r *http.Request) {
	var payload struct {
		Scope       string `json:"scope"`
		AccountID   string `json:"account_id"`
		Consolidate bool   `json:"consolidate"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&payload); err != nil ||
		!((payload.Scope == "account" && payload.AccountID != "" && !payload.Consolidate) || (payload.Scope == "global" && payload.AccountID == "")) {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	owner := h.userID(ctx)
	var label models.Label
	change := func(db *storage.DB) error {
		var err error
		label, err = db.ChangeUserLabelScope(ctx, owner, r.PathValue("id"), payload.AccountID, payload.Consolidate)
		return err
	}
	var err error
	switch {
	case h.userStorage == nil:
		err = h.withUserDB(ctx, owner, change)
	case payload.AccountID != "":
		err = h.userStorage.WithAccountForUser(ctx, owner, payload.AccountID, change)
	default:
		err = h.withUserDB(ctx, owner, func(db *storage.DB) error {
			current, err := db.LabelForScopeChange(ctx, owner, r.PathValue("id"))
			if err != nil {
				return err
			}
			return h.userStorage.WithAccountActivityForUser(ctx, owner, current.AccountID, func() error { return change(db) })
		})
	}
	if err != nil {
		writeUserLabelError(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"id": label.ID, "scope": payload.Scope, "account_id": label.AccountID})
}
