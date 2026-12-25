package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/cristianadrielbraun/gofer/internal/i18n"
	"log"
	"net/http"
	"strconv"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// emailBodyFailure gives the reading pane enough information to show a
// download error and the actions available to the user.
type emailBodyFailure struct {
	Type      string `json:"type"`
	EmailID   string `json:"emailId"`
	Kind      string `json:"kind"` // reconnect, missing, large, oversize or unavailable
	Message   string `json:"message"`
	Detail    string `json:"detail,omitempty"`
	AccountID string `json:"accountId,omitempty"`
	Provider  string `json:"provider,omitempty"`
	Email     string `json:"email,omitempty"`
	Name      string `json:"name,omitempty"`
	// KeepAccountID names the account whose Keep mail dialog would have
	// kept this message, when the mail server couldn't be reached and the
	// account's level doesn't keep it.
	KeepAccountID string `json:"keepAccountId,omitempty"`
}

// errMessageBodyUnreadable means the message was obtained, but none of its
// text could be read. A message without text is not an error: it opens empty.
var errMessageBodyUnreadable = errors.New("message body could not be read")

// writeEmailBodyError answers a body iframe with a page that posts the failure
// to the reading pane so it can end the pending request.
func (h *Handler) writeEmailBodyError(w http.ResponseWriter, ctx context.Context, owner, emailID, accountID string, err error) {
	failure := emailBodyFailure{Type: "emailBodyError", EmailID: emailID, Kind: "unavailable", Message: "This message couldn't be downloaded from the mail server."}
	status := http.StatusServiceUnavailable
	var tooLarge *message.TooLargeError
	switch {
	case errors.As(err, &tooLarge):
		failure.Kind, failure.Message, status = messageTooLargeFailure(tooLarge)
	case errors.Is(err, storage.ErrAccountRoute) || errors.Is(err, sql.ErrNoRows):
		failure.Kind, failure.Message, status = "missing", "This message is no longer available.", http.StatusNotFound
	case isPermanentOAuthError(err):
		log.Printf("routed account needs reconnect: %v", err)
		failure.Kind, status = "reconnect", http.StatusConflict
		failure.Message = i18n.T(ctx, "server.msg.this_account_needs_to_be_reconnected_before")
		failure.Detail = sentence(oauthReconnectReason(err))
		failure.AccountID = accountID
		if accountID == "" || h.userAccounts == nil {
			break
		}
		if data, dataErr := h.userEditData(ctx, owner, accountID); dataErr == nil && data != nil &&
			(data.Provider == providers.ProviderGmail || data.Provider == providers.ProviderOutlook) {
			failure.Provider, failure.Email, failure.Name = data.Provider, data.EmailAddress, data.DisplayName
			failure.Message = data.EmailAddress + " needs to be reconnected before this message can be downloaded."
		}
	case errors.Is(err, errMessageBodyUnreadable):
		log.Printf("message %s body unreadable: %v", emailID, err)
		failure.Message = "This message was downloaded, but Gofer couldn't read its content."
	default:
		log.Printf("message %s body unavailable: %v", emailID, err)
		failure.Detail = err.Error()
		if h.keepWouldHaveHelped(ctx, owner, emailID, accountID, err) {
			failure.KeepAccountID = accountID
		}
	}
	failure.Message, failure.Detail = serverText(ctx, failure.Message), serverText(ctx, failure.Detail)
	payload, _ := json.Marshal(failure) // HTML-escaped, safe inside <script>.
	nonce := setEmailBodyDocumentHeaders(w)
	if failure.Kind == "reconnect" {
		w.Header().Set(accountReconnectHeader, "true")
	}
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<!DOCTYPE html><html><head><meta charset="utf-8"></head><body><script nonce="` + nonce + `">var failure=` + string(payload) + `;failure.requestId=new URLSearchParams(window.location.search).get('body_request');parent.postMessage(failure,'*')</script></body></html>`))
}

// keepWouldHaveHelped reports whether keeping the account's mail on this
// server would have shown the message: the mail server couldn't be reached,
// and the account's level doesn't keep the message ahead.
func (h *Handler) keepWouldHaveHelped(ctx context.Context, owner, emailID, accountID string, err error) bool {
	if h.contentKeeper() == nil || accountID == "" || !mail.MailServerUnreachable(err) {
		return false
	}
	id, parseErr := strconv.ParseInt(emailID, 10, 64)
	if parseErr != nil {
		return false
	}
	keeps, keepErr := h.contentKeeper().KeepsMessageAhead(ctx, owner, accountID, id)
	return keepErr == nil && !keeps
}

// messageTooLargeFailure explains a message that wasn't downloaded because of
// its size. Kind "large" lets the reader download it anyway.
func messageTooLargeFailure(err *message.TooLargeError) (kind, text string, status int) {
	if err.CanDownloadFully() {
		if err.Size > 0 {
			return "large", "This message is " + formatMessageSize(err.Size) + ", so it wasn't downloaded automatically.", http.StatusRequestEntityTooLarge
		}
		return "large", "This message is larger than " + formatMessageSize(err.Limit) + ", so it wasn't downloaded automatically.", http.StatusRequestEntityTooLarge
	}
	if err.Size > 0 {
		return "oversize", "This message is " + formatMessageSize(err.Size) + ". Gofer can show messages up to " + formatMessageSize(message.MaxDownloadBytes) + ".", http.StatusRequestEntityTooLarge
	}
	return "oversize", "This message is larger than the " + formatMessageSize(message.MaxDownloadBytes) + " Gofer can show.", http.StatusRequestEntityTooLarge
}

func formatMessageSize(size int64) string {
	return strconv.FormatInt((size+(1<<20)-1)>>20, 10) + " MB"
}
