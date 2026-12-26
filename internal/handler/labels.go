package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/mail/keywords"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"

	goimap "github.com/emersion/go-imap/v2"
)

type labelMutationResult struct {
	Updated      int
	Messages     int
	Failed       int
	RemoteFailed int
}

func flagColorOptions(targets []ownedMessageTarget) ([]views.MailLabelOption, bool) {
	counts := map[keywords.FlagColor]int{}
	eligible, total := 0, 0
	for _, target := range targets {
		for _, info := range target.Infos {
			total++
			if storage.SupportsFlagColors(info.AccountProvider) {
				eligible++
				counts[info.FlagColor]++
			}
		}
	}
	if eligible != total || eligible == 0 {
		return nil, eligible > 0
	}
	var options []views.MailLabelOption
	for _, color := range keywords.FlagColors() {
		state := views.MailLabelOnNone
		switch count := counts[color]; {
		case count == total:
			state = views.MailLabelOnAll
		case count > 0:
			state = views.MailLabelOnSome
		}
		options = append(options, views.MailLabelOption{FlagColor: color, State: state})
	}
	return options, false
}

func (h *Handler) handleLabelMessages(w http.ResponseWriter, r *http.Request) {
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}
	if payload.FlagColor != "" {
		h.handleFlagColorLabel(w, r, payload, true)
		return
	}
	labelName := strings.TrimSpace(payload.Label)
	if labelName == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.label_required"), http.StatusBadRequest)
		return
	}

	ctx := h.messageMutationContext(r.Context())
	targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.FolderID), false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	result := h.applyLabelToTargets(ctx, targets, labelName)
	if result.Messages == 0 && result.Failed > 0 {
		http.Error(w, i18n.T(r.Context(), "server.error.label_could_not_be_applied"), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]int{
		"updated":       result.Updated,
		"messages":      result.Messages,
		"failed":        result.Failed,
		"remote_failed": result.RemoteFailed,
	})
}

func (h *Handler) handleUnlabelMessages(w http.ResponseWriter, r *http.Request) {
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}
	if payload.FlagColor != "" {
		h.handleFlagColorLabel(w, r, payload, false)
		return
	}
	labelName := strings.TrimSpace(payload.Label)
	if labelName == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.label_required"), http.StatusBadRequest)
		return
	}

	ctx := h.messageMutationContext(r.Context())
	targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.FolderID), false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	result := h.removeLabelFromTargets(ctx, targets, labelName)
	if result.Messages == 0 && result.Failed > 0 {
		http.Error(w, i18n.T(r.Context(), "server.error.label_could_not_be_removed"), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]int{
		"updated":       result.Updated,
		"messages":      result.Messages,
		"failed":        result.Failed,
		"remote_failed": result.RemoteFailed,
	})
}

func (h *Handler) handleFlagColorLabel(w http.ResponseWriter, r *http.Request, payload messageBulkRequest, add bool) {
	color := keywords.ParseFlagColor(payload.FlagColor)
	if !color.Valid() {
		http.Error(w, i18n.T(r.Context(), "mail.flag_color.choose"), http.StatusBadRequest)
		return
	}
	if payload.Label != "" {
		writeMessageTargetError(w, r, errInvalidMessageTarget)
		return
	}
	ctx := h.messageMutationContext(r.Context())
	targets, err := h.resolveMessageBulkTargets(ctx, payload, strings.TrimSpace(payload.FolderID), false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	var infos []storage.ThreadMessageMutationInfo
	for _, target := range targets {
		for _, info := range target.Infos {
			if !storage.SupportsFlagColors(info.AccountProvider) {
				http.Error(w, i18n.T(ctx, "mail.flag_color.unavailable_selection"), http.StatusBadRequest)
				return
			}
			infos = append(infos, info)
		}
	}
	action := storage.MailActionLabelRemove
	if add {
		action = storage.MailActionLabelAdd
	}
	ctx = storage.WithUserMailAction(ctx, action)
	if err := h.db.SetMessageFlagColorForUser(ctx, h.userID(ctx), infos, color, add); err != nil {
		log.Printf("queue flag color: %v", err)
		http.Error(w, i18n.T(ctx, "mail.flag_color.change_failed"), http.StatusInternalServerError)
		return
	}
	h.signalMessageMutationWorker()
	h.publishThreadMutation(infos)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]int{"updated": len(targets), "messages": len(infos)})
}

func (h *Handler) handleLabelMessage(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}
	labelName := strings.TrimSpace(r.FormValue("label"))
	if labelName == "" && strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var payload struct {
			Label    string `json:"label"`
			FolderID string `json:"folder_id"`
			Thread   bool   `json:"thread"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
			labelName = strings.TrimSpace(payload.Label)
			if r.Form.Get("folder_id") == "" {
				r.Form.Set("folder_id", payload.FolderID)
			}
			if payload.Thread {
				r.Form.Set("thread", "1")
			}
		}
	}
	if labelName == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.label_required"), http.StatusBadRequest)
		return
	}

	target := messageBulkTarget{
		ID:     strings.TrimSpace(r.PathValue("id")),
		Thread: r.FormValue("thread") == "1" || strings.EqualFold(r.FormValue("thread"), "true"),
	}
	ctx := h.messageMutationContext(r.Context())
	targets, err := h.resolveOwnedMessageTargets(ctx, []messageBulkTarget{target}, strings.TrimSpace(r.FormValue("folder_id")), false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	result := h.applyLabelToTargets(ctx, targets, labelName)
	if result.Messages == 0 && result.Failed > 0 {
		http.Error(w, i18n.T(r.Context(), "server.error.label_could_not_be_applied"), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]int{
		"updated":       result.Updated,
		"messages":      result.Messages,
		"failed":        result.Failed,
		"remote_failed": result.RemoteFailed,
	})
}

func (h *Handler) handleUnlabelMessage(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_form_data"), http.StatusBadRequest)
		return
	}
	labelName := strings.TrimSpace(r.FormValue("label"))
	if labelName == "" && strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var payload struct {
			Label    string `json:"label"`
			FolderID string `json:"folder_id"`
			Thread   bool   `json:"thread"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
			labelName = strings.TrimSpace(payload.Label)
			if r.Form.Get("folder_id") == "" {
				r.Form.Set("folder_id", payload.FolderID)
			}
			if payload.Thread {
				r.Form.Set("thread", "1")
			}
		}
	}
	if labelName == "" {
		http.Error(w, i18n.T(r.Context(), "server.error.label_required"), http.StatusBadRequest)
		return
	}

	target := messageBulkTarget{
		ID:     strings.TrimSpace(r.PathValue("id")),
		Thread: r.FormValue("thread") == "1" || strings.EqualFold(r.FormValue("thread"), "true"),
	}
	ctx := h.messageMutationContext(r.Context())
	targets, err := h.resolveOwnedMessageTargets(ctx, []messageBulkTarget{target}, strings.TrimSpace(r.FormValue("folder_id")), false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	result := h.removeLabelFromTargets(ctx, targets, labelName)
	if result.Messages == 0 && result.Failed > 0 {
		http.Error(w, i18n.T(r.Context(), "server.error.label_could_not_be_removed"), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]int{
		"updated":       result.Updated,
		"messages":      result.Messages,
		"failed":        result.Failed,
		"remote_failed": result.RemoteFailed,
	})
}

func (h *Handler) applyLabelToTargets(ctx context.Context, targets []ownedMessageTarget, labelName string) labelMutationResult {
	ctx = storage.WithUserMailAction(ctx, storage.MailActionLabelAdd)
	if h.userMutationState != nil {
		return h.queueUserLabels(ctx, targets, labelName, storage.LabelMutationAdd)
	}
	var result labelMutationResult
	for _, target := range targets {
		infos := target.Infos

		targetUpdated := false
		for _, info := range infos {
			remoteLabel, remoteErr := h.applyMessageLabelRemote(ctx, info.MessageID, info.MessageMutationInfo, labelName)
			if remoteErr != nil {
				result.RemoteFailed++
				log.Printf("label remote apply failed for account=%s message=%d label=%q: %v", info.AccountID, info.MessageID, labelName, remoteErr)
				h.enqueueFailedLabelMutation(ctx, info.MessageID, info.MessageMutationInfo, storage.LabelMutationAdd, labelName, remoteErr)
				remoteLabel = storage.LabelInput{
					AccountID:    info.AccountID,
					Name:         labelName,
					ProviderType: storage.LabelProviderLocal,
				}
			}
			if _, err := h.db.AddMessageLabel(ctx, info.MessageID, info.AccountID, remoteLabel); err != nil {
				result.Failed++
				log.Printf("label local apply failed for account=%s message=%d label=%q: %v", info.AccountID, info.MessageID, labelName, err)
				continue
			}
			result.Messages++
			targetUpdated = true
		}
		if targetUpdated {
			result.Updated++
			h.publishThreadMutation(infos)
		}
	}
	return result
}

func (h *Handler) removeLabelFromTargets(ctx context.Context, targets []ownedMessageTarget, labelName string) labelMutationResult {
	ctx = storage.WithUserMailAction(ctx, storage.MailActionLabelRemove)
	if h.userMutationState != nil {
		return h.queueUserLabels(ctx, targets, labelName, storage.LabelMutationRemove)
	}
	var result labelMutationResult
	for _, target := range targets {
		infos := target.Infos

		targetUpdated := false
		for _, info := range infos {
			remoteLabel, remoteErr := h.removeMessageLabelRemote(ctx, info.MessageID, info.MessageMutationInfo, labelName)
			if remoteErr != nil {
				result.RemoteFailed++
				log.Printf("label remote remove failed for account=%s message=%d label=%q: %v", info.AccountID, info.MessageID, labelName, remoteErr)
				h.enqueueFailedLabelMutation(ctx, info.MessageID, info.MessageMutationInfo, storage.LabelMutationRemove, labelName, remoteErr)
				remoteLabel = storage.LabelInput{
					AccountID: info.AccountID,
					Name:      labelName,
				}
			}
			if err := h.db.RemoveMessageLabelForProvider(ctx, info.MessageID, info.AccountID, remoteLabel.ProviderType, remoteLabel.ProviderID, remoteLabel.Name); err != nil {
				result.Failed++
				log.Printf("label local remove failed for account=%s message=%d label=%q: %v", info.AccountID, info.MessageID, labelName, err)
				continue
			}
			result.Messages++
			targetUpdated = true
		}
		if targetUpdated {
			result.Updated++
			h.publishThreadMutation(infos)
		}
	}
	return result
}

func (h *Handler) enqueueFailedLabelMutation(ctx context.Context, messageID int64, info storage.MessageMutationInfo, operation, labelName string, mutationErr error) {
	providerType := labelProviderTypeForAccountProvider(info.AccountProvider)
	if providerType == "" || providerType == storage.LabelProviderLocal {
		return
	}
	if providerType == storage.LabelProviderKeyword {
		if _, err := h.keywordForAccountLabel(ctx, info.AccountID, labelName); err != nil {
			return
		}
	}
	if err := h.db.EnqueueLabelMutation(ctx, info.AccountID, messageID, info.FolderID, providerType, operation, labelName, mutationErr); err != nil {
		log.Printf("label mutation queue enqueue failed for account=%s message=%d label=%q: %v", info.AccountID, messageID, labelName, err)
	}
}

func labelProviderTypeForAccountProvider(accountProvider string) string {
	switch strings.ToLower(strings.TrimSpace(accountProvider)) {
	case providers.ProviderGmail:
		return storage.LabelProviderGmail
	case providers.ProviderOutlook:
		return storage.LabelProviderOutlook
	case "", storage.LabelProviderLocal:
		return storage.LabelProviderLocal
	default:
		return storage.LabelProviderKeyword
	}
}

func (h *Handler) applyMessageLabelRemote(ctx context.Context, messageID int64, info storage.MessageMutationInfo, labelName string) (storage.LabelInput, error) {
	switch strings.ToLower(strings.TrimSpace(info.AccountProvider)) {
	case providers.ProviderGmail:
		return h.applyGmailMessageLabel(ctx, messageID, info, labelName)
	case providers.ProviderOutlook:
		return h.applyOutlookMessageLabel(ctx, messageID, info, labelName)
	case providers.ProviderJMAP:
		return h.setJMAPMessageKeyword(ctx, messageID, info, labelName, true)
	default:
		return h.applyIMAPMessageKeyword(ctx, info, labelName)
	}
}

func (h *Handler) removeMessageLabelRemote(ctx context.Context, messageID int64, info storage.MessageMutationInfo, labelName string) (storage.LabelInput, error) {
	switch strings.ToLower(strings.TrimSpace(info.AccountProvider)) {
	case providers.ProviderGmail:
		return h.removeGmailMessageLabel(ctx, messageID, info, labelName)
	case providers.ProviderOutlook:
		return h.removeOutlookMessageLabel(ctx, messageID, info, labelName)
	case providers.ProviderJMAP:
		return h.setJMAPMessageKeyword(ctx, messageID, info, labelName, false)
	default:
		return h.removeIMAPMessageKeyword(ctx, messageID, info, labelName)
	}
}

type gmailLabelsResponse struct {
	Labels []gmailLabel `json:"labels"`
}

type gmailLabel struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
}

func (h *Handler) applyGmailMessageLabel(ctx context.Context, messageID int64, info storage.MessageMutationInfo, labelName string) (storage.LabelInput, error) {
	if h.mailCredentials() == nil {
		return storage.LabelInput{}, fmt.Errorf("google oauth not configured")
	}
	token, err := h.mailCredentials().GetOAuthTokenForAccount(ctx, info.AccountID)
	if err != nil {
		return storage.LabelInput{}, err
	}
	label, err := h.ensureGmailLabel(ctx, token, labelName)
	if err != nil {
		return storage.LabelInput{}, err
	}

	providerMessageID := strings.TrimSpace(info.RemoteMessageID)
	if providerMessageID == "" {
		providerMessageID, err = h.resolveGmailMessageID(ctx, token, messageID, info)
		if err != nil {
			return storage.LabelInput{}, err
		}
	}

	if err := h.modifyGmailCopyLabels(ctx, token, info.LabelCopyIDs(providerMessageID), map[string][]string{"addLabelIds": {label.ID}}); err != nil {
		return storage.LabelInput{}, err
	}
	return storage.LabelInput{
		AccountID:    info.AccountID,
		Name:         label.Name,
		ProviderID:   label.ID,
		ProviderType: storage.LabelProviderGmail,
		IsSystem:     strings.EqualFold(label.Type, "system"),
	}, nil
}

func (h *Handler) ensureGmailLabel(ctx context.Context, token, labelName string) (gmailLabel, error) {
	labelName = strings.TrimSpace(labelName)
	var response gmailLabelsResponse
	if err := doGoogleJSON(ctx, http.MethodGet, gmailAPIBaseURL+"/users/me/labels", token, nil, &response); err != nil {
		return gmailLabel{}, err
	}
	for _, label := range response.Labels {
		if strings.EqualFold(strings.TrimSpace(label.Name), labelName) && strings.TrimSpace(label.ID) != "" {
			return label, nil
		}
	}

	var created gmailLabel
	payload := map[string]string{
		"name":                  labelName,
		"labelListVisibility":   "labelShow",
		"messageListVisibility": "show",
	}
	if err := doGoogleJSON(ctx, http.MethodPost, gmailAPIBaseURL+"/users/me/labels", token, payload, &created); err != nil {
		return gmailLabel{}, err
	}
	if strings.TrimSpace(created.ID) == "" {
		return gmailLabel{}, fmt.Errorf("gmail label create returned no id")
	}
	if strings.TrimSpace(created.Name) == "" {
		created.Name = labelName
	}
	return created, nil
}

func (h *Handler) findGmailLabel(ctx context.Context, token, labelName string) (gmailLabel, bool, error) {
	labelName = strings.TrimSpace(labelName)
	var response gmailLabelsResponse
	if err := doGoogleJSON(ctx, http.MethodGet, gmailAPIBaseURL+"/users/me/labels", token, nil, &response); err != nil {
		return gmailLabel{}, false, err
	}
	for _, label := range response.Labels {
		if strings.EqualFold(strings.TrimSpace(label.Name), labelName) && strings.TrimSpace(label.ID) != "" {
			return label, true, nil
		}
	}
	return gmailLabel{}, false, nil
}

func (h *Handler) removeGmailMessageLabel(ctx context.Context, messageID int64, info storage.MessageMutationInfo, labelName string) (storage.LabelInput, error) {
	if h.mailCredentials() == nil {
		return storage.LabelInput{}, fmt.Errorf("google oauth not configured")
	}
	token, err := h.mailCredentials().GetOAuthTokenForAccount(ctx, info.AccountID)
	if err != nil {
		return storage.LabelInput{}, err
	}
	label, ok, err := h.findGmailLabel(ctx, token, labelName)
	if err != nil {
		return storage.LabelInput{}, err
	}
	if !ok {
		return storage.LabelInput{
			AccountID:    info.AccountID,
			Name:         labelName,
			ProviderType: storage.LabelProviderGmail,
		}, nil
	}

	providerMessageID := strings.TrimSpace(info.RemoteMessageID)
	if providerMessageID == "" {
		providerMessageID, err = h.resolveGmailMessageID(ctx, token, messageID, info)
		if err != nil {
			return storage.LabelInput{}, err
		}
	}

	if err := h.modifyGmailCopyLabels(ctx, token, info.LabelCopyIDs(providerMessageID), map[string][]string{"removeLabelIds": {label.ID}}); err != nil {
		return storage.LabelInput{}, err
	}
	return storage.LabelInput{
		AccountID:    info.AccountID,
		Name:         label.Name,
		ProviderID:   label.ID,
		ProviderType: storage.LabelProviderGmail,
		IsSystem:     strings.EqualFold(label.Type, "system"),
	}, nil
}

type outlookCategoriesResponse struct {
	Value []outlookCategory `json:"value"`
}

type outlookCategory struct {
	DisplayName string `json:"displayName"`
	Color       string `json:"color"`
}

type outlookMessageCategoryState struct {
	ID         string   `json:"id"`
	Categories []string `json:"categories"`
}

func (h *Handler) applyOutlookMessageLabel(ctx context.Context, messageID int64, info storage.MessageMutationInfo, labelName string) (storage.LabelInput, error) {
	if h.mailCredentials() == nil {
		return storage.LabelInput{}, fmt.Errorf("microsoft oauth not configured")
	}
	token, err := h.mailCredentials().GetMicrosoftGraphMailTokenForAccount(ctx, info.AccountID)
	if err != nil {
		return storage.LabelInput{}, err
	}
	providerMessageID := strings.TrimSpace(info.RemoteMessageID)
	if providerMessageID == "" {
		providerMessageID, err = h.resolveOutlookMessageID(ctx, token, messageID, info)
		if err != nil {
			return storage.LabelInput{}, err
		}
	}
	if err := h.ensureOutlookCategory(ctx, token, labelName); err != nil {
		return storage.LabelInput{}, err
	}

	if err := h.setOutlookCopyCategories(ctx, token, info.LabelCopyIDs(providerMessageID), labelName, true); err != nil {
		return storage.LabelInput{}, err
	}
	return storage.LabelInput{
		AccountID:    info.AccountID,
		Name:         labelName,
		ProviderID:   labelName,
		ProviderType: storage.LabelProviderOutlook,
	}, nil
}

func (h *Handler) ensureOutlookCategory(ctx context.Context, token, labelName string) error {
	var response outlookCategoriesResponse
	if err := h.doOutlookJSON(ctx, http.MethodGet, outlookGraphBaseURL+"/me/outlook/masterCategories", token, nil, &response); err != nil {
		return err
	}
	for _, category := range response.Value {
		if strings.EqualFold(strings.TrimSpace(category.DisplayName), strings.TrimSpace(labelName)) {
			return nil
		}
	}
	return h.doOutlookJSON(ctx, http.MethodPost, outlookGraphBaseURL+"/me/outlook/masterCategories", token, map[string]string{
		"displayName": labelName,
		"color":       "preset0",
	}, nil)
}

func (h *Handler) getOutlookMessageCategories(ctx context.Context, token, providerMessageID string) ([]string, error) {
	var state outlookMessageCategoryState
	endpoint := outlookGraphBaseURL + "/me/messages/" + url.PathEscape(providerMessageID) + "?$select=id,categories"
	if err := h.doOutlookJSON(ctx, http.MethodGet, endpoint, token, nil, &state); err != nil {
		return nil, err
	}
	return state.Categories, nil
}

func (h *Handler) removeOutlookMessageLabel(ctx context.Context, messageID int64, info storage.MessageMutationInfo, labelName string) (storage.LabelInput, error) {
	if h.mailCredentials() == nil {
		return storage.LabelInput{}, fmt.Errorf("microsoft oauth not configured")
	}
	token, err := h.mailCredentials().GetMicrosoftGraphMailTokenForAccount(ctx, info.AccountID)
	if err != nil {
		return storage.LabelInput{}, err
	}
	providerMessageID := strings.TrimSpace(info.RemoteMessageID)
	if providerMessageID == "" {
		providerMessageID, err = h.resolveOutlookMessageID(ctx, token, messageID, info)
		if err != nil {
			return storage.LabelInput{}, err
		}
	}

	if err := h.setOutlookCopyCategories(ctx, token, info.LabelCopyIDs(providerMessageID), labelName, false); err != nil {
		return storage.LabelInput{}, err
	}
	return storage.LabelInput{
		AccountID:    info.AccountID,
		Name:         labelName,
		ProviderID:   labelName,
		ProviderType: storage.LabelProviderOutlook,
	}, nil
}

// modifyGmailCopyLabels changes the labels of every copy of a message. A
// further copy Gmail no longer has is skipped.
func (h *Handler) modifyGmailCopyLabels(ctx context.Context, token string, ids []string, payload map[string][]string) error {
	for i, id := range ids {
		err := doGoogleJSON(ctx, http.MethodPost, gmailAPIBaseURL+"/users/me/messages/"+url.PathEscape(id)+"/modify", token, payload, nil)
		if i > 0 && googleAPIStatus(err, http.StatusNotFound) {
			err = nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// setOutlookCopyCategories adds a category to every copy of a message, or
// removes it. A further copy Outlook no longer has is skipped.
func (h *Handler) setOutlookCopyCategories(ctx context.Context, token string, ids []string, labelName string, add bool) error {
	for i, id := range ids {
		err := h.setOutlookMessageCategory(ctx, token, id, labelName, add)
		if i > 0 && outlookAPIStatus(err, http.StatusNotFound) {
			err = nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) setOutlookMessageCategory(ctx context.Context, token, providerMessageID, labelName string, add bool) error {
	categories, err := h.getOutlookMessageCategories(ctx, token, providerMessageID)
	if err != nil {
		return err
	}
	if add {
		categories = appendUniqueFold(categories, labelName)
		sort.SliceStable(categories, func(i, j int) bool {
			return strings.ToLower(categories[i]) < strings.ToLower(categories[j])
		})
	} else {
		var removed bool
		if categories, removed = removeFold(categories, labelName); !removed {
			return nil
		}
	}
	endpoint := outlookGraphBaseURL + "/me/messages/" + url.PathEscape(providerMessageID)
	return h.doOutlookJSON(ctx, http.MethodPatch, endpoint, token, map[string][]string{"categories": categories}, nil)
}

func appendUniqueFold(values []string, value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return values
	}
	for _, existing := range values {
		if strings.EqualFold(strings.TrimSpace(existing), value) {
			return values
		}
	}
	return append(values, value)
}

func removeFold(values []string, value string) ([]string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return values, false
	}
	next := values[:0]
	removed := false
	for _, existing := range values {
		if strings.EqualFold(strings.TrimSpace(existing), value) {
			removed = true
			continue
		}
		next = append(next, existing)
	}
	return next, removed
}

func (h *Handler) applyIMAPMessageKeyword(ctx context.Context, info storage.MessageMutationInfo, labelName string) (storage.LabelInput, error) {
	keyword, err := h.keywordForAccountLabel(ctx, info.AccountID, labelName)
	if err != nil {
		return storage.LabelInput{}, err
	}
	sourceRemoteID := strings.TrimSpace(info.FolderRemoteID)
	if sourceRemoteID == "" {
		return storage.LabelInput{}, fmt.Errorf("message has no remote IMAP folder identity")
	}
	client, err := h.connectIMAP(ctx, info.AccountID)
	if err != nil {
		return storage.LabelInput{}, err
	}
	defer client.Close()

	uid := info.RemoteUID
	if uid == 0 {
		uid, err = client.FindUIDByMessageID(ctx, sourceRemoteID, info.InternetMessageID)
		if err != nil {
			return storage.LabelInput{}, err
		}
		if uid == 0 {
			return storage.LabelInput{}, fmt.Errorf("message has no remote IMAP identity")
		}
	}
	if err := client.StoreKeyword(ctx, sourceRemoteID, uid, goimap.StoreFlagsAdd, keyword); err != nil {
		return storage.LabelInput{}, err
	}
	return storage.LabelInput{
		AccountID:    info.AccountID,
		Name:         labelName,
		ProviderID:   keyword,
		ProviderType: storage.LabelProviderKeyword,
	}, nil
}

func (h *Handler) removeIMAPMessageKeyword(ctx context.Context, messageID int64, info storage.MessageMutationInfo, labelName string) (storage.LabelInput, error) {
	keyword, err := h.keywordForMessageLabel(ctx, messageID, info.AccountID, labelName)
	if err != nil {
		return storage.LabelInput{}, err
	}
	sourceRemoteID := strings.TrimSpace(info.FolderRemoteID)
	if sourceRemoteID == "" {
		return storage.LabelInput{}, fmt.Errorf("message has no remote IMAP folder identity")
	}
	client, err := h.connectIMAP(ctx, info.AccountID)
	if err != nil {
		return storage.LabelInput{}, err
	}
	defer client.Close()

	uid := info.RemoteUID
	if uid == 0 {
		uid, err = client.FindUIDByMessageID(ctx, sourceRemoteID, info.InternetMessageID)
		if err != nil {
			return storage.LabelInput{}, err
		}
		if uid == 0 {
			return storage.LabelInput{}, fmt.Errorf("message has no remote IMAP identity")
		}
	}
	if err := client.StoreKeyword(ctx, sourceRemoteID, uid, goimap.StoreFlagsDel, keyword); err != nil {
		return storage.LabelInput{}, err
	}
	return storage.LabelInput{
		AccountID:    info.AccountID,
		Name:         labelName,
		ProviderID:   keyword,
		ProviderType: storage.LabelProviderKeyword,
	}, nil
}

func (h *Handler) keywordForAccountLabel(ctx context.Context, accountID, labelName string) (string, error) {
	if h.db != nil {
		providerID, ok, err := h.db.ResolveLabelAliasProviderID(ctx, accountID, storage.LabelProviderKeyword, labelName)
		if err != nil {
			return "", err
		}
		if ok {
			return keywords.Validate(providerID)
		}
	}
	return keywordFromLabel(labelName)
}

func (h *Handler) keywordForMessageLabel(ctx context.Context, messageID int64, accountID, labelName string) (string, error) {
	if h.db != nil && messageID > 0 {
		labels, err := h.db.GetProviderMessageLabels(ctx, messageID, accountID, storage.LabelProviderKeyword)
		if err != nil {
			return "", err
		}
		for _, label := range labels {
			if !strings.EqualFold(strings.TrimSpace(label.Name), strings.TrimSpace(labelName)) {
				continue
			}
			keyword := strings.TrimSpace(label.ProviderID)
			if keyword == "" {
				keyword = strings.TrimSpace(label.Name)
			}
			return keywords.Validate(keyword)
		}
	}
	return h.keywordForAccountLabel(ctx, accountID, labelName)
}

// labelFitsTargets returns a check for whether a label of another account can
// go on every message of targets. IMAP and JMAP servers don't take spaces or
// special characters in a name, unless the account knows the name under a
// keyword of its own. Gmail, Outlook and Local folders take any name.
func labelFitsTargets(ctx context.Context, db *storage.DB, targets []ownedMessageTarget) (func(name string) bool, error) {
	seen := make(map[string]bool)
	var aliases []map[string]string
	for _, target := range targets {
		for _, info := range target.Infos {
			if seen[info.AccountID] {
				continue
			}
			seen[info.AccountID] = true
			if labelProviderTypeForAccountProvider(info.AccountProvider) != storage.LabelProviderKeyword {
				continue
			}
			names, err := db.GetKeywordLabelAliases(ctx, info.AccountID)
			if err != nil {
				return nil, err
			}
			aliases = append(aliases, names)
		}
	}
	return func(name string) bool {
		for _, names := range aliases {
			keyword, ok := names[strings.ToLower(strings.TrimSpace(name))]
			if !ok {
				keyword = name
			}
			if _, err := keywords.Validate(keyword); err != nil {
				return false
			}
		}
		return true
	}, nil
}

func keywordFromLabel(labelName string) (string, error) {
	return keywords.Validate(labelName)
}
