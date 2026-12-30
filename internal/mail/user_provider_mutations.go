package mail

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

var errProviderMutationGone = errors.New("provider message no longer exists")

// Provider replay shares the receive account gate, cancellation and session
// bounds. Repository calls end before HTTP; result publication rechecks the
// account subject, original message ID, destination and exact queue attempt.
func (s *UserIMAP) applyProviderMutation(ctx context.Context, scope *userIMAPScope, m storage.MessageMutation, info storage.MessageMutationInfo) error {
	provider := scope.config.Provider
	if m.AccountID != scope.id || info.AccountID != scope.id || m.ProviderType != provider || info.AccountProvider != provider {
		return errors.New("queued mutation account or provider changed")
	}
	request, err := userProviderMutationRequest(ctx, scope, info.GraphMailbox)
	if err != nil {
		return err
	}
	if err := applyUserProviderFolderCopies(ctx, scope, m, info, request); err != nil {
		return err
	}

	// The folder the change was made in, when it was made in one.
	var sourceID string
	if err := scope.call(ctx, func(db *storage.DB) error {
		var err error
		sourceID, err = db.GetFolderProviderRemoteID(ctx, m.FolderID)
		return err
	}); err != nil {
		return err
	}

	original := strings.TrimSpace(info.RemoteMessageID)
	id := original
	if id == "" {
		id, err = resolveUserProviderMutationID(ctx, provider, info.GraphMailbox, info.InternetMessageID, sourceID, info.OtherCopyIDs, request)
		if errors.Is(err, errProviderMutationGone) && m.Kind == storage.MessageMutationDelete {
			return scope.call(ctx, func(db *storage.DB) error {
				return db.CompleteProviderMutation(ctx, m, scope.config.ProviderAccountID, original, info.InternetMessageID, "", "", true)
			})
		}
		if err != nil {
			return err
		}
	}
	movedID, destinationID := "", ""
	gone := false
	switch m.Kind {
	case storage.MessageMutationRead, storage.MessageMutationStarred:
		err = applyUserProviderFlag(provider, m, id, request)
	case storage.MessageMutationDelete:
		endpoint := gmailAPIBaseURL + "/users/me/messages/" + url.PathEscape(id)
		if provider == "outlook" {
			endpoint = outlookGraphBaseURL + providers.GraphMessagePath(id)
		}
		err = request(http.MethodDelete, endpoint, nil, nil)
		if status, ok := providerAPIStatus(err); ok && status == 404 {
			gone = true
			err = nil
		}
	case storage.MessageMutationMove:
		var role string
		err = scope.call(ctx, func(db *storage.DB) error {
			var err error
			destinationID, role, err = db.GetFolderProviderRemoteInfo(ctx, m.DestinationFolderID)
			return err
		})
		if err != nil {
			return err
		}
		if provider == "gmail" {
			err = applyUserGmailMove(id, destinationID, role, sourceID, info.FolderRole, request)
			movedID = id
		} else {
			if destinationID == "" {
				return errors.New("Outlook move destination has no provider identity")
			}
			box, rawID := providers.GraphObject(id)
			var destination string
			destination, err = providers.GraphDestination(id, destinationID)
			if err != nil {
				return err
			}
			// Retry/finalization recovery checks the current parent before repeating a
			// move. Immutable IDs remain stable, but older cached IDs may need lookup.
			if m.AttemptCount > 1 {
				var current struct {
					ID     string `json:"id"`
					Parent string `json:"parentFolderId"`
				}
				err = request(http.MethodGet, outlookGraphBaseURL+providers.GraphMessagePath(id)+"?$select=id,parentFolderId", nil, &current)
				if status, ok := providerAPIStatus(err); box == "" && ok && status == 404 {
					id, err = resolveUserProviderMutationID(ctx, provider, info.GraphMailbox, info.InternetMessageID, sourceID, info.OtherCopyIDs, request)
					if err == nil {
						err = request(http.MethodGet, outlookGraphBaseURL+providers.GraphMessagePath(id)+"?$select=id,parentFolderId", nil, &current)
					}
				}
				if err != nil {
					return err
				}
				if box == "" {
					rawID = id
				}
				if current.ID == "" || current.ID != rawID {
					return errors.New("Outlook move recovery returned a different message")
				}
				if current.Parent == destination {
					movedID = id
					break
				}
			}
			var moved struct {
				ID string `json:"id"`
			}
			err = request(http.MethodPost, outlookGraphBaseURL+providers.GraphMessagePath(id)+"/move", map[string]string{"destinationId": destination}, &moved)
			if err == nil {
				movedID = providers.GraphID(box, strings.TrimSpace(moved.ID))
				if movedID == "" {
					return errors.New("Outlook move returned no message identity")
				}
			}
		}
	default:
		return fmt.Errorf("unsupported provider mutation %q", m.Kind)
	}
	if err != nil {
		return err
	}
	if movedID == "" {
		movedID = id
	}
	err = scope.call(ctx, func(db *storage.DB) error {
		return db.CompleteProviderMutation(ctx, m, scope.config.ProviderAccountID, original, info.InternetMessageID, movedID, destinationID, gone)
	})
	if errors.Is(err, storage.ErrMessageMutationSuperseded) {
		return nil
	} // Newer intent remains durable.
	return err
}

// applyUserProviderFlag sets or clears read or starred on one provider message.
func applyUserProviderFlag(provider string, m storage.MessageMutation, id string, request userMutationRequest) error {
	if provider == "gmail" {
		label := "UNREAD"
		add := !m.TargetValue
		if m.Kind == storage.MessageMutationStarred {
			label = "STARRED"
			add = m.TargetValue
		}
		key := "removeLabelIds"
		if add {
			key = "addLabelIds"
		}
		return request(http.MethodPost, gmailAPIBaseURL+"/users/me/messages/"+url.PathEscape(id)+"/modify", map[string][]string{key: {label}}, nil)
	}
	var payload any = map[string]bool{"isRead": m.TargetValue}
	if m.Kind == storage.MessageMutationStarred {
		status := "notFlagged"
		if m.TargetValue {
			status = "flagged"
		}
		payload = map[string]any{"flag": map[string]string{"flagStatus": status}}
	}
	return request(http.MethodPatch, outlookGraphBaseURL+providers.GraphMessagePath(id), payload, nil)
}

// applyUserProviderFolderCopies makes a change reach the further copies of
// the message in its folder. It runs before the folder state's own copy, so
// a retry repeats it; a copy the provider no longer has is done.
func applyUserProviderFolderCopies(ctx context.Context, scope *userIMAPScope, m storage.MessageMutation, info storage.MessageMutationInfo, request userMutationRequest) error {
	if len(info.FolderCopyIDs) == 0 {
		return nil
	}
	provider := scope.config.Provider
	var destinationID, role, sourceID string
	if m.Kind == storage.MessageMutationMove {
		if err := scope.call(ctx, func(db *storage.DB) error {
			var err error
			destinationID, role, err = db.GetFolderProviderRemoteInfo(ctx, m.DestinationFolderID)
			if err != nil {
				return err
			}
			sourceID, err = db.GetFolderProviderRemoteID(ctx, m.FolderID)
			return err
		}); err != nil {
			return err
		}
		if provider == "outlook" && destinationID == "" {
			return errors.New("Outlook move destination has no provider identity")
		}
	}
	for _, id := range info.FolderCopyIDs {
		endpoint := gmailAPIBaseURL + "/users/me/messages/" + url.PathEscape(id)
		if provider == "outlook" {
			endpoint = outlookGraphBaseURL + providers.GraphMessagePath(id)
		}
		var err error
		switch {
		case m.Kind == storage.MessageMutationRead || m.Kind == storage.MessageMutationStarred:
			err = applyUserProviderFlag(provider, m, id, request)
		case m.Kind == storage.MessageMutationDelete:
			err = request(http.MethodDelete, endpoint, nil, nil)
		case m.Kind != storage.MessageMutationMove:
			return fmt.Errorf("unsupported provider mutation %q", m.Kind)
		case provider == "gmail":
			err = applyUserGmailMove(id, destinationID, role, sourceID, info.FolderRole, request)
		default:
			var dest string
			dest, err = providers.GraphDestination(id, destinationID)
			if err != nil {
				return err
			}
			err = request(http.MethodPost, endpoint+"/move", map[string]string{"destinationId": dest}, nil)
		}
		if status, ok := providerAPIStatus(err); ok && status == 404 {
			err = nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func userProviderMutationRequest(ctx context.Context, scope *userIMAPScope, box string) (userMutationRequest, error) {
	provider := scope.config.Provider
	o := NewSyncOrchestrator(nil, nil, nil, scope.tokens)
	o.imapScope = scope
	var token string
	var err error
	if provider == "outlook" {
		graph, ok := scope.tokens.(graphMailTokenProvider)
		if !ok {
			return nil, errors.New("Graph mail credentials are unavailable")
		}
		token, err = graph.GetMicrosoftGraphMailTokenForAccount(ctx, scope.id)
	} else {
		token, err = scope.tokens.GetOAuthTokenForAccount(ctx, scope.id)
	}
	if err != nil {
		return nil, o.recordOutlookRetry(ctx, err)
	}
	request := func(method, endpoint string, body, out any) error {
		// Revalidate identity before each provider call without holding the lease.
		if err := scope.call(ctx, func(*storage.DB) error { return nil }); err != nil {
			return err
		}
		return o.outlookRequest(ctx, token, func(access string) error {
			headers := map[string]string(nil)
			if provider == "outlook" {
				if box != "" && !sharedGraphEnabled(ctx, scope.tokens, scope.id) {
					return errSharedGraphAccess
				}
				if err := validateUserGraphEndpoint(endpoint); err != nil {
					return err
				}
				headers = outlookImmutableIDHeaders()
			}
			err := providerJSON(ctx, method, endpoint, access, headers, body, out)
			if provider == "outlook" && box != "" {
				return outlookDelegatedError(err)
			}
			return err
		})
	}
	return request, nil
}

type userMutationRequest func(string, string, any, any) error

// resolveUserProviderMutationID looks a message up by its Message-ID, in the
// shared mailbox outlookMailbox or, when that is empty, the account's own. For a
// change to one copy, outlookFolderID is the Graph id of the folder the copy
// is in and others are the ids of the message's other copies; both are empty
// when any copy will do. An id no message has is errProviderMutationGone,
// unless there are others: then Outlook has the message under another
// Message-ID, as it does for a while with mail sent over SMTP.
func resolveUserProviderMutationID(ctx context.Context, provider, outlookMailbox, internetID, outlookFolderID string, others []string, request userMutationRequest) (string, error) {
	if strings.TrimSpace(internetID) == "" {
		return "", errors.New("provider message identity is unavailable")
	}
	if provider == "gmail" {
		values := url.Values{}
		values.Set("q", "rfc822msgid:"+internetID)
		values.Set("includeSpamTrash", "true")
		values.Set("maxResults", "2")
		var result struct {
			NextPage string `json:"nextPageToken"`
			Messages []struct {
				ID string `json:"id"`
			} `json:"messages"`
		}
		if err := request(http.MethodGet, gmailAPIBaseURL+"/users/me/messages?"+values.Encode(), nil, &result); err != nil {
			return "", err
		}
		if result.NextPage != "" {
			return "", errors.New("Gmail message identity search is incomplete")
		}
		if len(result.Messages) == 0 {
			return "", errProviderMutationGone
		}
		if len(result.Messages) != 1 || result.Messages[0].ID == "" {
			return "", errors.New("Gmail message identity is ambiguous")
		}
		return result.Messages[0].ID, nil
	}
	copies, err := FindOutlookCopies(ProviderRequest(request), outlookGraphBaseURL, outlookMailbox, internetID)
	if err != nil {
		return "", err
	}
	if len(copies) == 0 && len(others) == 0 {
		return "", errProviderMutationGone
	}
	found, err := OutlookCopyInFolder(copies, outlookFolderID, others)
	return found.ID, err
}

func applyUserGmailMove(id, destination, role, source, sourceRole string, request userMutationRequest) error {
	base := gmailAPIBaseURL + "/users/me/messages/" + url.PathEscape(id)
	if sourceRole == "trash" && role != "trash" {
		if err := request(http.MethodPost, base+"/untrash", map[string]any{}, nil); err != nil {
			return err
		}
	}
	remove := []string{}
	if sourceRole == "custom" && source != "" && source != "ARCHIVE" && source != destination {
		remove = append(remove, source)
	}
	add := []string{}
	switch role {
	case "trash":
		return request(http.MethodPost, base+"/trash", map[string]any{}, nil)
	case "inbox":
		add = append(add, "INBOX")
		remove = append(remove, "SPAM", "TRASH")
	case "junk", "spam":
		add = append(add, "SPAM")
		remove = append(remove, "INBOX", "TRASH")
	case "archive":
		remove = append(remove, "INBOX")
	case "starred":
		add = append(add, "STARRED")
		remove = append(remove, "INBOX")
	default:
		if destination == "" || destination == "ARCHIVE" {
			return errors.New("Gmail destination has no provider identity")
		}
		add = append(add, destination)
		remove = append(remove, "INBOX")
	}
	payload := map[string][]string{}
	if len(add) > 0 {
		payload["addLabelIds"] = add
	}
	if len(remove) > 0 {
		payload["removeLabelIds"] = remove
	}
	return request(http.MethodPost, base+"/modify", payload, nil)
}
