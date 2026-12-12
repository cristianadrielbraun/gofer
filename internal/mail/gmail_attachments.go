package mail

import (
	"context"
	"errors"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// Gmail leaves the parts of a message out of format=metadata, the format a
// sync reads, so its attachments are unknown there. format=full has them, and
// a fields mask keeps the bodies and files out of the response:
//
//	https://developers.google.com/workspace/gmail/api/reference/rest/v1/users.messages/get
//	https://developers.google.com/workspace/gmail/api/guides/performance
//
// It costs 60 quota units instead of 20, out of 6,000 a minute per mailbox:
//
//	https://developers.google.com/workspace/gmail/api/reference/quota
//
// New mail is read this way. Mail stored without its parts is checked a few
// messages after each sync.
const (
	gmailAttachmentChecksPerSync = 50
	gmailAttachmentCheckTries    = 5
	storedAttachmentFlagBatch    = 200
	attachmentFlagsCorrected     = "done"
)

// gmailAttachmentCheckTime is how long one sync reads parts. The account's
// other work, such as sending, waits for the sync to end.
var gmailAttachmentCheckTime = 5 * time.Second

// gmailAPIPartDepth is how many levels of parts inside parts are asked for.
// The mask has no way to say "all of them".
const gmailAPIPartDepth = 8

var gmailAPIMessagePartsFields = func() string {
	part := "mimeType,filename,headers,body(attachmentId,size)"
	payload := part
	for range gmailAPIPartDepth {
		payload = part + ",parts(" + payload + ")"
	}
	return "id,threadId,labelIds,snippet,historyId,internalDate,sizeEstimate,payload(" + payload + ")"
}()

// getGmailAPIMessageParts reads what getGmailAPIMessageMetadata does and which
// parts the message has, without their content.
func getGmailAPIMessageParts(ctx context.Context, token, providerMessageID string) (gmailAPIMessage, error) {
	values := url.Values{}
	values.Set("format", "full")
	values.Set("fields", gmailAPIMessagePartsFields)
	endpoint := gmailAPIBaseURL + "/users/me/messages/" + url.PathEscape(strings.TrimSpace(providerMessageID)) + "?" + values.Encode()
	var msg gmailAPIMessage
	if err := providerJSON(ctx, http.MethodGet, endpoint, token, nil, nil, &msg); err != nil {
		return gmailAPIMessage{}, err
	}
	msg.PartsKnown = true
	return msg, nil
}

// gmailAPIPartHasAttachment reports whether opening the message will show a
// file, as message.ParseMessage finds them. A forwarded message is one file,
// whatever it has inside. A part without a type is text.
func gmailAPIPartHasAttachment(part gmailAPIPart) bool {
	contentType := strings.ToLower(strings.TrimSpace(part.MimeType))
	if strings.HasPrefix(contentType, "multipart/") {
		for _, child := range part.Parts {
			if gmailAPIPartHasAttachment(child) {
				return true
			}
		}
		return false
	}
	if contentType == "text/calendar" {
		return true
	}
	disposition, _, _ := mime.ParseMediaType(gmailAPIHeaderValue(part.Headers, "Content-Disposition"))
	if (contentType == "" || strings.HasPrefix(contentType, "text/")) && disposition != "attachment" {
		return false
	}
	contentID := strings.Trim(gmailAPIHeaderValue(part.Headers, "Content-ID"), "<>")
	return message.ShownAsAttachment(part.Filename, contentType, disposition == "inline" && contentID != "")
}

// correctAttachmentFlags goes once through the mail an account has stored and
// sets has_attachments to what opening the message shows. First come the
// messages whose files are stored. Then, for Gmail, those Gmail lists as having
// attachments, newest first; each sync continues where the last one stopped.
func (o *SyncOrchestrator) correctAttachmentFlags(ctx context.Context, accountID string, gmail bool) {
	if gmail && sizeLookupsPaused(accountID) {
		return
	}
	state, err := o.gmailRepository().GetLabelSyncState(ctx, accountID, storage.AttachmentFlagProvider, "messages")
	if err != nil || state.Cursor == attachmentFlagsCorrected {
		return
	}
	if state.Cursor == "" {
		err = o.correctStoredAttachmentFlags(ctx, accountID)
	}
	if err == nil && gmail {
		err = o.checkGmailAttachments(ctx, accountID, state.Cursor)
	} else if err == nil {
		err = o.gmailRepository().SaveAttachmentCheck(ctx, accountID, nil, attachmentFlagsCorrected)
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("correct attachment flags account=%s: %v", accountID, err)
		pauseSizeLookups(accountID, err)
	}
}

func (o *SyncOrchestrator) correctStoredAttachmentFlags(ctx context.Context, accountID string) error {
	after := int64(0)
	for {
		last, err := o.gmailRepository().CorrectStoredAttachmentFlags(ctx, accountID, after, storedAttachmentFlagBatch)
		if err != nil || last == 0 {
			return err
		}
		after = last
	}
}

// checkGmailAttachments reads the parts of some messages Gmail lists as having
// attachments. The list alone isn't enough: it has the messages whose only
// file is an image inside the body too.
func (o *SyncOrchestrator) checkGmailAttachments(ctx context.Context, accountID, cursor string) error {
	token, err := o.tokenProvider.GetOAuthTokenForAccount(ctx, accountID)
	if err != nil {
		return err
	}
	listed, err := listGmailAPIMessagesWithAttachments(ctx, token)
	if err != nil {
		return err
	}
	candidates, err := o.gmailRepository().ListAttachmentCandidates(ctx, accountID, listed, cursor, gmailAttachmentChecksPerSync)
	if err != nil {
		return err
	}
	readCtx, cancel := context.WithTimeout(ctx, gmailAttachmentCheckTime)
	defer cancel()
	finished := len(candidates) < gmailAttachmentChecksPerSync
	var withAttachment []string
	var checkErr error
	for i, candidate := range candidates {
		msg, err := getGmailAPIMessageParts(readCtx, token, candidate.ProviderMessageID)
		if err := ctx.Err(); err != nil {
			return err
		}
		// A message that takes the whole time by itself counts as failed.
		if err != nil && readCtx.Err() != nil && i > 0 {
			finished = false
			break
		}
		if err != nil && !providerMessageNotFound(err) {
			passOver, countErr := o.countAttachmentCheckFailure(ctx, accountID, candidate.ProviderMessageID, err)
			if !passOver {
				finished = false
				checkErr = errors.Join(err, countErr)
				break
			}
			log.Printf("gmail attachments account=%s provider_message=%s: passed over after %d tries: %v", accountID, candidate.ProviderMessageID, gmailAttachmentCheckTries, err)
		} else if err == nil && gmailAPIPartHasAttachment(msg.Payload) {
			withAttachment = append(withAttachment, candidate.ProviderMessageID)
		}
		cursor = candidate.Position
	}
	if finished {
		cursor = attachmentFlagsCorrected
	}
	return errors.Join(checkErr, o.gmailRepository().SaveAttachmentCheck(ctx, accountID, withAttachment, cursor))
}

// countAttachmentCheckFailure counts the syncs in a row that failed at one
// message and reports whether to go on without it. The count is stored, so a
// restart doesn't begin it again. A refusal that is about the account and not
// the message isn't counted.
func (o *SyncOrchestrator) countAttachmentCheckFailure(ctx context.Context, accountID, providerMessageID string, failure error) (bool, error) {
	status, _ := providerAPIStatus(failure)
	if status == http.StatusUnauthorized || status == http.StatusTooManyRequests ||
		status == http.StatusForbidden && gmailAPIShouldRetryMessageMetadata(failure) {
		return false, nil
	}
	const scope = "failed-message"
	state, err := o.gmailRepository().GetLabelSyncState(ctx, accountID, storage.AttachmentFlagProvider, scope)
	if err != nil {
		return false, err
	}
	tries := 1
	if last, count, _ := strings.Cut(state.Cursor, " "); last == providerMessageID {
		before, _ := strconv.Atoi(count)
		tries += before
	}
	err = o.gmailRepository().SaveLabelSyncCursor(ctx, accountID, storage.AttachmentFlagProvider, scope, providerMessageID+" "+strconv.Itoa(tries))
	return err == nil && tries >= gmailAttachmentCheckTries, err
}

func listGmailAPIMessagesWithAttachments(ctx context.Context, token string) ([]string, error) {
	values := url.Values{}
	values.Set("q", "has:attachment")
	values.Set("maxResults", strconv.Itoa(gmailAPIMessagePageSize))
	values.Set("includeSpamTrash", "true")
	var ids []string
	for {
		var page gmailAPIMessageListResponse
		if err := providerJSON(ctx, http.MethodGet, gmailAPIBaseURL+"/users/me/messages?"+values.Encode(), token, nil, nil, &page); err != nil {
			return nil, err
		}
		ids = append(ids, gmailAPIMessageRefIDs(page.Messages)...)
		next := strings.TrimSpace(page.NextPageToken)
		if next == "" {
			return ids, nil
		}
		values.Set("pageToken", next)
	}
}
