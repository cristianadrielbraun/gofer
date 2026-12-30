package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providerquota"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/retry"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// UserProviderMail is handed only to the queue running under the account gate,
// activity guard and global session bound. It shares that session's identity,
// credentials, cancellation and durable cooldown; it holds no database lease.
type UserProviderMail struct {
	scope        *userIMAPScope
	draftMailbox string
	lifetime     context.Context
}

type UserProviderSendResult struct {
	Outcome   models.SendResult
	MessageID string
	Retryable bool
	Error     error
	// FromWarning says the provider sent the message as another address
	// than its From.
	FromWarning string
}

func (p *UserProviderMail) RetryAt() time.Time { return p.scope.retryAt }

// Send delivers mime to recipients, as from. Gmail and Graph read the
// recipients from mime itself; Outlook's SMTP server is given them.
func (p *UserProviderMail) Send(ctx context.Context, from string, recipients []string, mime []byte) UserProviderSendResult {
	result := UserProviderSendResult{Outcome: models.SendFailed}
	if p == nil || p.scope == nil || p.scope.tokens == nil || p.lifetime == nil || len(mime) == 0 {
		result.Error = errors.New("provider delivery is unavailable")
		return result
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(p.lifetime, cancel)
	defer stop()
	if p.lifetime.Err() != nil {
		result.Error = p.lifetime.Err()
		return result
	}
	scope := p.scope
	o := NewSyncOrchestrator(nil, nil, nil, scope.tokens)
	o.imapScope = scope
	var token, mailbox string
	var err error
	if scope.config.Provider == "outlook" {
		if err := scope.call(ctx, func(db *storage.DB) error {
			var err error
			mailbox, err = db.OutlookDeliveryMailbox(ctx, scope.id, from, mime)
			return err
		}); err != nil {
			result.Error = err
			if errors.Is(err, storage.ErrOutlookLookup) {
				result.Error, result.Retryable = storage.ErrOutlookLookup, true
			}
			return result
		}
		if mailbox == "" {
			if result, done := p.sendOutlookSMTP(ctx, o, from, recipients, mime); done {
				return result
			}
		}
		graph, ok := scope.tokens.(graphMailTokenProvider)
		if !ok {
			result.Error = errors.New("Graph credentials are unavailable")
			return result
		}
		token, err = graph.GetMicrosoftGraphMailTokenForAccount(ctx, scope.id)
	} else if scope.config.Provider == "gmail" {
		token, err = scope.tokens.GetOAuthTokenForAccount(ctx, scope.id)
	} else {
		result.Error = errors.New("unsupported provider delivery")
		return result
	}
	if err != nil {
		result.Error, result.Retryable = o.recordOutlookRetry(ctx, err), true
		return result // No mail request was made.
	}
	endpoint, contentType := gmailAPIBaseURL+"/users/me/messages/send", "application/json"
	threadID := ""
	if scope.config.Provider == "gmail" {
		if err := scope.call(ctx, func(db *storage.DB) error {
			threadID = GmailReplyThreadID(ctx, db, scope.id, mime)
			return nil
		}); err != nil {
			log.Printf("gmail reply thread account=%s: %v", scope.id, err)
		}
	}
	gmailBody := func(threadID string) ([]byte, error) {
		payload := map[string]string{"raw": base64.RawURLEncoding.EncodeToString(mime)}
		if threadID != "" {
			payload["threadId"] = threadID
		}
		return json.Marshal(payload)
	}
	body, err := gmailBody(threadID)
	if err != nil {
		result.Error = err
		return result
	}
	if scope.config.Provider == "outlook" {
		endpoint, contentType = outlookGraphBaseURL+providers.GraphRoot(mailbox)+"/sendMail", "text/plain"
		body = []byte(base64.StdEncoding.EncodeToString(mime))
	}
	var response struct {
		ID string `json:"id"`
	}
	var wireErr error
	attempted, accepted := false, false
	deliver := func(access string) error {
		if err := scope.call(ctx, func(*storage.DB) error { return nil }); err != nil {
			return err
		}
		headers := map[string]string(nil)
		if scope.config.Provider == "outlook" {
			headers = outlookImmutableIDHeaders()
		}
		if mailbox != "" && !sharedGraphEnabled(ctx, scope.tokens, scope.id) {
			return errSharedGraphAccess
		}
		attempted = true
		token = access
		accepted, wireErr = providerMailRaw(ctx, http.MethodPost, endpoint, access, contentType, headers, body, &response)
		if mailbox != "" {
			return outlookDelegatedError(wireErr)
		}
		return wireErr
	}
	err = o.outlookRequest(ctx, token, deliver)
	if status, definitive := providerAPIStatus(wireErr); !accepted && threadID != "" && definitive && GmailRefusedThread(status) {
		log.Printf("gmail send account=%s: Gmail refused the reply's thread (HTTP %d), sending it without one", scope.id, status)
		if body, err = gmailBody(""); err != nil {
			result.Error = err
			return result
		}
		attempted, wireErr = false, nil
		err = o.outlookRequest(ctx, token, deliver)
	}
	if accepted {
		// A success status confirms acceptance even if the optional identity body
		// is missing or corrupt. Recover its ID during Sent reconciliation.
		result.Outcome, result.MessageID = models.SendSuccess, providers.GraphID(mailbox, strings.TrimSpace(response.ID))
		if scope.config.Provider == "gmail" {
			if result.FromWarning = gmailSentFromWarning(ctx, token, result.MessageID, mime); result.FromWarning != "" {
				// The alias is likely gone from Gmail: take it out of the From menu.
				if err := o.refreshProviderIdentities(ctx, scope.id, scope.config); err != nil {
					log.Printf("provider identities %s after a changed From: %v", scope.id, err)
				}
			}
		}
		return result
	}
	result.Error = err
	if errors.Is(err, errSharedGraphAccess) {
		return result
	}
	if !attempted {
		result.Retryable = true
		return result
	}
	if status, definitive := providerAPIStatus(wireErr); definitive {
		result.Retryable = status == http.StatusRequestTimeout || status == http.StatusTooEarly || status == http.StatusTooManyRequests || status >= 500
		// A rejected first 401 followed by a failed token refresh never accepted
		// mail. Temporary refresh errors may retry; revoked grants need reconnect.
		if status == 401 && !providerAPIUnauthorized(err) {
			result.Retryable = true
		}
	} else {
		result.Outcome = models.SendAmbiguous
	}
	return result
}

func providerMailRaw(ctx context.Context, method, endpoint, token, contentType string, headers map[string]string, body []byte, out any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := providerquota.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		retryAt, _ := retry.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now().UTC())
		return false, &providerAPIError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(raw)), RetryAt: retryAt}
	}
	if out != nil && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusAccepted {
		return true, json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
	}
	return true, nil
}
