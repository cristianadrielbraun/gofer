package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/providerquota"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"

	goimap "github.com/emersion/go-imap/v2"
)

var gmailAPIBaseURL = "https://gmail.googleapis.com/gmail/v1"

type spamDisposition string

const (
	spamDispositionSpam    spamDisposition = "spam"
	spamDispositionNotSpam spamDisposition = "not-spam"
)

func (h *Handler) handleMarkMessagesSpam(w http.ResponseWriter, r *http.Request) {
	h.handleMarkMessagesSpamState(w, r, spamDispositionSpam)
}

func (h *Handler) handleMarkMessagesNotSpam(w http.ResponseWriter, r *http.Request) {
	h.handleMarkMessagesSpamState(w, r, spamDispositionNotSpam)
}

func (h *Handler) handleMarkMessagesSpamState(w http.ResponseWriter, r *http.Request, disposition spamDisposition) {
	// Spam training and the move are one action, wherever each is queued.
	r = r.WithContext(storage.WithUserMailAction(r.Context(), spamMailAction(disposition)))
	payload, err := decodeMessageBulkRequest(r)
	if err != nil {
		http.Error(w, i18n.T(r.Context(), "server.error.invalid_request_body"), http.StatusBadRequest)
		return
	}

	ctx := h.messageMutationContext(r.Context())
	sourceFolderID := strings.TrimSpace(payload.FolderID)
	targets, err := h.resolveMessageBulkTargets(ctx, payload, sourceFolderID, false)
	if err != nil {
		writeMessageTargetError(w, r, err)
		return
	}
	if h.userMutationState != nil {
		h.queueUserSpamTargets(w, r, targets, disposition)
		return
	}
	updatedTargets := 0
	updatedMessages := 0
	failedMessages := 0
	remoteFailedMessages := 0
	var firstErr error

	for _, target := range targets {
		infos := target.Infos

		destFolderID, destRemoteID, err := h.spamDestinationFolder(ctx, infos[0].AccountID, infos[0].FolderID, disposition)
		if err != nil {
			if errors.Is(err, errNoSpamFolder) {
				noteMissingFolder(w, infos[0].AccountID, "junk")
			} else if errors.Is(err, errNoLocalInbox) {
				noteMissingFolder(w, infos[0].AccountID, "inbox")
			} else {
				missingFolder(w, infos[0].AccountID, "junk", "", err)
			}
			if firstErr == nil {
				firstErr = err
			}
			failedMessages += len(infos)
			continue
		}

		provider := h.spamAccountProvider(ctx, infos[0].MessageMutationInfo)
		if jmap := strings.EqualFold(provider, providers.ProviderJMAP); jmap || provider == providers.ProviderLocal {
			// On JMAP, spam is a move into Junk, or back to the inbox, sent to
			// the server through the queued changes like any other move. In
			// Local folders it is only the move: no server learns from it.
			var moving []storage.ThreadMessageMutationInfo
			for _, info := range infos {
				if info.FolderID != destFolderID {
					moving = append(moving, info)
				}
			}
			if len(moving) > 0 {
				if _, err := h.queueMessageMoves(ctx, moving, destFolderID); err != nil {
					if firstErr == nil {
						firstErr = err
					}
					failedMessages += len(moving)
					continue
				}
			}
			if jmap {
				h.queueJMAPSpamKeywords(ctx, infos, destFolderID, disposition)
			}
			updatedTargets++
			updatedMessages += len(infos)
			h.publishSpamMutation(infos, destFolderID)
			continue
		}

		targetUpdated := false
		for _, info := range infos {
			accountProvider := h.spamAccountProvider(ctx, info.MessageMutationInfo)
			destUID, remoteErr := h.reportMessageSpamRemote(ctx, disposition, info.MessageID, info.MessageMutationInfo, destRemoteID)
			if remoteErr != nil {
				remoteFailedMessages++
				if strings.EqualFold(accountProvider, providers.ProviderOutlook) {
					if firstErr == nil {
						firstErr = remoteErr
					}
					failedMessages++
					log.Printf("spam action %s Outlook Graph report failed for account=%s message=%d: %v", disposition, info.AccountID, info.MessageID, remoteErr)
					continue
				}
				log.Printf("spam action %s remote report failed for account=%s message=%d; falling back to local folder move: %v", disposition, info.AccountID, info.MessageID, remoteErr)
			}
			if err := h.moveMessageToSpamDestinationLocal(ctx, info, destFolderID, destUID); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				failedMessages++
				continue
			}
			targetUpdated = true
			updatedMessages++
		}

		if targetUpdated {
			updatedTargets++
			h.publishSpamMutation(infos, destFolderID)
		}
	}

	if updatedMessages == 0 && firstErr != nil {
		if errors.Is(firstErr, errNoSpamFolder) {
			http.Error(w, serverText(r.Context(), noSpamFolderMessage), http.StatusBadRequest)
			return
		}
		if errors.Is(firstErr, errNoLocalInbox) {
			http.Error(w, serverText(r.Context(), firstErr.Error()), http.StatusBadRequest)
			return
		}
		var shared *storage.SharedFolderMissingError
		if errors.As(firstErr, &shared) {
			http.Error(w, missingFolderText(r.Context(), firstErr, ""), http.StatusBadRequest)
			return
		}
		http.Error(w, serverText(r.Context(), firstErr.Error()), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]int{
		"updated":       updatedTargets,
		"messages":      updatedMessages,
		"failed":        failedMessages,
		"remote_failed": remoteFailedMessages,
	})
}

// queueJMAPSpamKeywords queues the spam training keywords for the next sync
// to send, $junk for spam and $notjunk for not spam, each clearing the other.
// They teach the server's filter; the move has already been queued, so a
// keyword that can't be queued is only logged.
func (h *Handler) queueJMAPSpamKeywords(ctx context.Context, infos []storage.ThreadMessageMutationInfo, destFolderID string, disposition spamDisposition) {
	add, remove := "$junk", "$notjunk"
	if disposition == spamDispositionNotSpam {
		add, remove = remove, add
	}
	for _, info := range infos {
		for _, change := range []struct{ operation, keyword string }{
			{storage.LabelMutationAdd, add}, {storage.LabelMutationRemove, remove},
		} {
			if err := h.db.ReplaceLabelMutation(ctx, info.AccountID, info.MessageID, destFolderID, storage.LabelProviderKeyword, change.operation, change.keyword); err != nil {
				log.Printf("spam action %s: queue %s for account=%s message=%d: %v", disposition, change.keyword, info.AccountID, info.MessageID, err)
			}
		}
	}
}

// The folder is that of the shared mailbox fromFolderID is in, when it is in
// one that has it.
func (h *Handler) spamDestinationFolder(ctx context.Context, accountID, fromFolderID string, disposition spamDisposition) (string, string, error) {
	if disposition == spamDispositionNotSpam {
		folderID, remoteID, err := h.db.FolderIDByRoleNear(ctx, accountID, fromFolderID, "inbox")
		if err != nil {
			return "", "", err
		}
		if folderID == "" {
			if provider, err := h.db.GetAccountProvider(ctx, accountID); err == nil && provider == providers.ProviderLocal {
				return "", "", errNoLocalInbox
			}
			return "", "", fmt.Errorf("no inbox folder found")
		}
		return folderID, remoteID, nil
	}

	var sharedMissing error
	for _, role := range []string{"junk", "spam"} {
		folderID, remoteID, err := h.db.FolderIDByRoleNear(ctx, accountID, fromFolderID, role)
		var shared *storage.SharedFolderMissingError
		if errors.As(err, &shared) {
			sharedMissing = &storage.SharedFolderMissingError{Mailbox: shared.Mailbox, Role: "junk", Choosable: shared.Choosable}
			continue
		}
		if err != nil {
			return "", "", err
		}
		if folderID != "" {
			return folderID, remoteID, nil
		}
	}
	if sharedMissing != nil {
		return "", "", sharedMissing
	}
	return "", "", errNoSpamFolder
}

// errNoLocalInbox means none of the Local folders is the Inbox yet. The page
// offers to choose one, which an account's inbox on a server never needs.
var errNoLocalInbox = errors.New("no inbox folder found")

// errNoSpamFolder means the account has no folder for spam to go to;
// noSpamFolderMessage says so to the user.
var errNoSpamFolder = errors.New("no spam folder found")

const noSpamFolderMessage = "This account has no Spam folder."

func (h *Handler) spamAccountProvider(ctx context.Context, info storage.MessageMutationInfo) string {
	provider := strings.TrimSpace(info.AccountProvider)
	if provider != "" || h.db == nil || strings.TrimSpace(info.AccountID) == "" {
		return provider
	}
	resolved, err := h.db.GetAccountProvider(ctx, info.AccountID)
	if err != nil {
		return provider
	}
	return strings.TrimSpace(resolved)
}

func (h *Handler) reportMessageSpamRemote(ctx context.Context, disposition spamDisposition, messageID int64, info storage.MessageMutationInfo, destRemoteID string) (uint32, error) {
	var providerErr error
	switch strings.ToLower(h.spamAccountProvider(ctx, info)) {
	case providers.ProviderGmail:
		if err := h.reportGmailMessageSpam(ctx, disposition, messageID, info); err == nil {
			return 0, nil
		} else {
			providerErr = err
			if gmailAPIMailRuntimeEnabled() {
				return 0, providerErr
			}
		}
	case providers.ProviderOutlook:
		if err := h.reportOutlookMessageSpam(ctx, disposition, messageID, info); err == nil {
			return 0, nil
		} else {
			return 0, err
		}
	}

	destUID, err := h.reportIMAPMessageSpam(ctx, disposition, info, destRemoteID)
	if err != nil {
		if providerErr != nil {
			return 0, fmt.Errorf("provider spam action failed: %v; imap fallback failed: %w", providerErr, err)
		}
		return 0, err
	}
	return destUID, nil
}

func (h *Handler) reportGmailMessageSpam(ctx context.Context, disposition spamDisposition, messageID int64, info storage.MessageMutationInfo) error {
	if h.mailCredentials() == nil {
		return fmt.Errorf("google oauth not configured")
	}
	token, err := h.mailCredentials().GetOAuthTokenForAccount(ctx, info.AccountID)
	if err != nil {
		return err
	}
	providerMessageID := strings.TrimSpace(info.RemoteMessageID)
	if providerMessageID == "" {
		providerMessageID, err = h.resolveGmailMessageID(ctx, token, messageID, info)
		if err != nil {
			return err
		}
	}

	payload := map[string][]string{}
	if disposition == spamDispositionNotSpam {
		payload["addLabelIds"] = []string{"INBOX"}
		payload["removeLabelIds"] = []string{"SPAM"}
	} else {
		payload["addLabelIds"] = []string{"SPAM"}
		payload["removeLabelIds"] = []string{"INBOX"}
	}

	endpoint := gmailAPIBaseURL + "/users/me/messages/" + url.PathEscape(providerMessageID) + "/modify"
	return doGoogleJSON(ctx, http.MethodPost, endpoint, token, payload, nil)
}

func (h *Handler) resolveGmailMessageID(ctx context.Context, token string, messageID int64, info storage.MessageMutationInfo) (string, error) {
	internetMessageID := strings.TrimSpace(info.InternetMessageID)
	if internetMessageID == "" {
		return "", fmt.Errorf("message has no internet message id")
	}

	values := url.Values{}
	values.Set("q", "rfc822msgid:"+internetMessageID)
	values.Set("includeSpamTrash", "true")
	values.Set("maxResults", "1")

	var response struct {
		Messages []struct {
			ID string `json:"id"`
		} `json:"messages"`
	}
	endpoint := gmailAPIBaseURL + "/users/me/messages?" + values.Encode()
	if err := doGoogleJSON(ctx, http.MethodGet, endpoint, token, nil, &response); err != nil {
		return "", err
	}
	if len(response.Messages) == 0 || strings.TrimSpace(response.Messages[0].ID) == "" {
		return "", fmt.Errorf("gmail message not found")
	}

	providerMessageID := strings.TrimSpace(response.Messages[0].ID)
	if err := h.db.SetMessageProviderMessageID(ctx, messageID, providerMessageID); err != nil {
		log.Printf("cache gmail message id failed: %v", err)
	}
	return providerMessageID, nil
}

func doGoogleJSON(ctx context.Context, method, endpoint, token string, body any, out any) error {
	return doGoogleJSONWithLimit(ctx, method, endpoint, token, body, out, 0)
}

var errGoogleResponseTooLarge = errors.New("Google response is too large")

// doGoogleJSONWithLimit is doGoogleJSON reading at most limit bytes of the
// response, or any amount when limit is 0.
func doGoogleJSONWithLimit(ctx context.Context, method, endpoint, token string, body any, out any, limit int64) error {
	var reader io.Reader
	if body != nil {
		buf := &bytes.Buffer{}
		if err := json.NewEncoder(buf).Encode(body); err != nil {
			return err
		}
		reader = buf
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := providerquota.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return newGoogleAPIError(resp, raw)
	}
	if out == nil {
		io.Copy(io.Discard, resp.Body)
		return nil
	}
	if limit <= 0 {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > limit {
		return errGoogleResponseTooLarge
	}
	return json.Unmarshal(data, out)
}

func googleAPIStatus(err error, status int) bool {
	if apiErr, ok := err.(googleAPIError); ok {
		return apiErr.Status == status
	}
	return false
}

func (h *Handler) reportOutlookMessageSpam(ctx context.Context, disposition spamDisposition, messageID int64, info storage.MessageMutationInfo) error {
	if h.mailCredentials() == nil {
		return fmt.Errorf("microsoft oauth not configured")
	}
	token, err := h.outlookMailboxToken(ctx, info.AccountID, info.GraphMailbox)
	if err != nil {
		return err
	}
	// Spam is a move, so only the copy in the folder goes.
	info = info.ForFolderCopy()
	providerMessageID := strings.TrimSpace(info.RemoteMessageID)
	if providerMessageID == "" {
		providerMessageID, err = h.resolveOutlookFolderCopy(ctx, token, messageID, info)
		if err != nil {
			return err
		}
	}

	destinationID := "junkemail"
	if disposition == spamDispositionNotSpam {
		destinationID = "inbox"
	}

	var moved struct {
		ID string `json:"id"`
	}
	endpoint := outlookGraphBaseURL + providers.GraphMessagePath(providerMessageID) + "/move"
	if err := h.doOutlookJSON(ctx, http.MethodPost, endpoint, token, map[string]string{"destinationId": destinationID}, &moved); err != nil {
		return err
	}
	box, _ := providers.GraphObject(providerMessageID)
	moved.ID = providers.GraphID(box, strings.TrimSpace(moved.ID))
	if strings.TrimSpace(moved.ID) != "" && strings.TrimSpace(moved.ID) != providerMessageID {
		if err := h.db.ReplaceProviderMessageID(ctx, messageID, providerMessageID, strings.TrimSpace(moved.ID)); err != nil {
			log.Printf("cache outlook message id failed: %v", err)
		}
	}
	return nil
}

// outlookCopies returns the messages info's mailbox has with its Message-ID and
// the Graph id of info's folder.
func (h *Handler) outlookCopies(ctx context.Context, token string, info storage.MessageMutationInfo) ([]mail.OutlookCopy, string, error) {
	folderID, err := h.db.GetFolderProviderRemoteID(ctx, info.FolderID)
	if err != nil {
		return nil, "", err
	}
	request := func(method, endpoint string, body, out any) error {
		return h.doOutlookJSON(ctx, method, endpoint, token, body, out)
	}
	copies, err := mail.FindOutlookCopies(request, outlookGraphBaseURL, info.GraphMailbox, info.InternetMessageID)
	if err == nil && len(copies) == 0 {
		err = fmt.Errorf("outlook message not found")
	}
	return copies, folderID, err
}

// resolveOutlookMessageID finds a message on Outlook for what any of its
// copies will do for, such as its content. The copy in info's folder comes
// first, and only that one's id is saved: mail sent to oneself is also in
// another folder, under another id.
func (h *Handler) resolveOutlookMessageID(ctx context.Context, token string, messageID int64, info storage.MessageMutationInfo) (string, error) {
	copies, folderID, err := h.outlookCopies(ctx, token, info)
	if err != nil {
		return "", err
	}
	found, err := mail.OutlookCopyInFolder(copies, folderID, nil)
	if err != nil {
		return copies[0].ID, nil
	}
	if found.ParentFolderID == "" || found.ParentFolderID == folderID {
		h.saveOutlookCopyID(ctx, messageID, info.FolderID, found.ID)
	}
	return found.ID, nil
}

// resolveOutlookFolderCopy finds the copy of a message in info's folder on
// Outlook, for a change to that copy alone. It fails rather than give the id
// of another copy, and the change is tried again.
func (h *Handler) resolveOutlookFolderCopy(ctx context.Context, token string, messageID int64, info storage.MessageMutationInfo) (string, error) {
	copies, folderID, err := h.outlookCopies(ctx, token, info)
	if err != nil {
		return "", err
	}
	found, err := mail.OutlookCopyInFolder(copies, folderID, info.OtherCopyIDs)
	if err != nil {
		return "", err
	}
	h.saveOutlookCopyID(ctx, messageID, info.FolderID, found.ID)
	return found.ID, nil
}

func (h *Handler) saveOutlookCopyID(ctx context.Context, messageID int64, folderID, providerMessageID string) {
	if err := h.db.SetFolderCopyProviderID(ctx, messageID, folderID, providerMessageID); err != nil {
		log.Printf("cache outlook message id failed: %v", err)
	}
}

func (h *Handler) reportIMAPMessageSpam(ctx context.Context, disposition spamDisposition, info storage.MessageMutationInfo, destRemoteID string) (uint32, error) {
	sourceRemoteID := strings.TrimSpace(info.FolderRemoteID)
	if sourceRemoteID == "" {
		return 0, fmt.Errorf("message has no remote IMAP identity; sync this folder before moving it again")
	}

	client, err := h.connectIMAP(ctx, info.AccountID)
	if err != nil {
		return 0, err
	}
	defer client.Close()

	sourceUID := info.RemoteUID
	if sourceUID == 0 {
		sourceUID, err = client.FindUIDByMessageID(ctx, sourceRemoteID, info.InternetMessageID)
		if err != nil {
			return 0, err
		}
		if sourceUID == 0 {
			return 0, fmt.Errorf("message has no remote IMAP identity; sync this folder before moving it again")
		}
	}

	addFlag := goimap.FlagJunk
	removeFlag := goimap.FlagNotJunk
	if disposition == spamDispositionNotSpam {
		addFlag = goimap.FlagNotJunk
		removeFlag = goimap.FlagJunk
	}

	var flagErr error
	if err := client.StoreFlags(ctx, sourceRemoteID, sourceUID, goimap.StoreFlagsAdd, []goimap.Flag{addFlag}); err != nil {
		flagErr = err
	}
	if err := client.StoreFlags(ctx, sourceRemoteID, sourceUID, goimap.StoreFlagsDel, []goimap.Flag{removeFlag}); err != nil && flagErr == nil {
		flagErr = err
	}

	destRemoteID = strings.TrimSpace(destRemoteID)
	if destRemoteID == "" || destRemoteID == sourceRemoteID {
		return 0, flagErr
	}
	destUID, err := client.MoveMessageWithDestUID(ctx, sourceRemoteID, sourceUID, destRemoteID)
	if err != nil {
		return 0, err
	}
	return destUID, nil
}

func (h *Handler) moveMessageToSpamDestinationLocal(ctx context.Context, info storage.ThreadMessageMutationInfo, destFolderID string, destUID uint32) error {
	if strings.TrimSpace(destFolderID) == "" || info.FolderID == destFolderID {
		return nil
	}
	if err := h.db.RemoveMessageFromFolder(ctx, info.MessageID, info.FolderID); err != nil {
		return err
	}
	if destUID > 0 {
		return h.db.AddMessageToFolder(ctx, info.MessageID, destFolderID, destUID, info.IsRead, info.IsStarred)
	}
	return h.db.AddMessageToFolderWithoutRemoteUID(ctx, info.MessageID, destFolderID, info.IsRead, info.IsStarred)
}

func (h *Handler) publishSpamMutation(infos []storage.ThreadMessageMutationInfo, destFolderID string) {
	h.publishThreadMutation(infos)
	if len(infos) > 0 && strings.TrimSpace(destFolderID) != "" {
		h.publishMutation(infos[0].AccountID, destFolderID)
	}
}
