package handler

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	goimap "github.com/emersion/go-imap/v2"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	imapclient "github.com/cristianadrielbraun/gofer/internal/mail/imap"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	smtpclient "github.com/cristianadrielbraun/gofer/internal/mail/smtp"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

type fakeSentCopyIMAPClient struct {
	appendResult    imapclient.AppendResult
	appendErr       error
	findUID         uint32
	findUIDValidity uint32
	findErr         error
	appendCalls     int
	findCalls       int
	deleteCalls     int
	mailbox         string
	raw             []byte
	flags           []goimap.Flag
	date            time.Time
	findHeader      string
	findValue       string
	deleteUIDs      []uint32
	deleteValidity  uint32
	deleteErr       error
}

func (c *fakeSentCopyIMAPClient) AppendMessage(_ context.Context, mailbox string, raw []byte, flags []goimap.Flag, date time.Time) (imapclient.AppendResult, error) {
	c.appendCalls++
	c.mailbox = mailbox
	c.raw = append([]byte(nil), raw...)
	c.flags = append([]goimap.Flag(nil), flags...)
	c.date = date
	return c.appendResult, c.appendErr
}

func (c *fakeSentCopyIMAPClient) FindUIDByMessageIDWithValidity(context.Context, string, string) (uint32, uint32, error) {
	c.findCalls++
	return c.findUID, c.findUIDValidity, c.findErr
}

func (c *fakeSentCopyIMAPClient) FindUIDByHeaderWithValidity(_ context.Context, _ string, headerName, headerValue string) (uint32, uint32, error) {
	c.findCalls++
	c.findHeader = headerName
	c.findValue = headerValue
	return c.findUID, c.findUIDValidity, c.findErr
}

func (c *fakeSentCopyIMAPClient) DeleteMessagesIfUIDValidity(_ context.Context, _ string, uids []uint32, expectedUIDValidity uint32) (bool, error) {
	c.deleteCalls++
	c.deleteUIDs = append([]uint32(nil), uids...)
	c.deleteValidity = expectedUIDValidity
	return false, c.deleteErr
}

func (c *fakeSentCopyIMAPClient) Close() error { return nil }

// One recipient is enough, in any of the three fields. Without one, or with
// something in a field that isn't an address, nothing is sent: the message
// must not go out to only some of the people it was written to.
func TestHandleComposeTakesARecipientInAnyField(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	for _, tc := range []struct {
		name string
		form url.Values
		want []string
		text string
	}{
		{"only Cc", url.Values{"cc": {"sam@example.com"}}, []string{"sam@example.com"}, ""},
		{"only Bcc", url.Values{"bcc": {"Casey Moore <casey@example.com>"}}, []string{"casey@example.com"}, ""},
		{"nobody", url.Values{"to": {" "}, "cc": {""}}, nil, "Please enter at least one recipient."},
		{"bad To", url.Values{"to": {"sam"}, "cc": {"casey@example.com"}}, nil, "Fix invalid recipient addresses before sending"},
		{"bad Cc", url.Values{"to": {"sam@example.com"}, "cc": {"casey"}}, nil, "Fix invalid recipient addresses before sending"},
		{"bad Bcc", url.Values{"to": {"sam@example.com"}, "bcc": {"casey"}}, nil, "Fix invalid recipient addresses before sending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.form.Set("account_id", "victim-account")
			tc.form.Set("body", "See you there")
			rec := httptest.NewRecorder()
			h.handleCompose(rec, composeIdentityRequest(t, "/compose", tc.form))
			var response map[string]string
			if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
				t.Fatal(err)
			}
			if tc.want == nil {
				if rec.Code != http.StatusBadRequest || response["error"] != tc.text {
					t.Fatalf("response = %d %v, want 400 %q", rec.Code, response, tc.text)
				}
				return
			}
			if rec.Code != http.StatusAccepted {
				t.Fatalf("response = %d %v", rec.Code, response)
			}
			queued, err := db.GetOutgoingSend(t.Context(), response["send_id"])
			if err != nil || !slices.Equal(queued.EnvelopeRecipients, tc.want) {
				t.Fatalf("envelope = %q, %v, want %q", queued.EnvelopeRecipients, err, tc.want)
			}
		})
	}
}

func TestHandleComposePersistsMIMEBeforeReturningAccepted(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	form := url.Values{
		"account_id": {"victim-account"},
		"to":         {"recipient@example.com"},
		"bcc":        {"hidden@example.com"},
		"subject":    {"Durable send"},
		"body":       {"This body must survive a restart."},
	}
	req := httptest.NewRequest(http.MethodPost, "/compose", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{ID: "owner", Username: "owner"}))
	rec := httptest.NewRecorder()

	h.handleCompose(rec, req)

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d body = %q, want 202", rec.Code, rec.Body.String())
	}
	var response map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response["send_id"] == "" {
		t.Fatalf("response = %#v, want durable send id", response)
	}
	queued, err := db.GetOutgoingSend(t.Context(), response["send_id"])
	if err != nil {
		t.Fatalf("GetOutgoingSend() error = %v", err)
	}
	if queued.Status != storage.OutgoingSendPending || queued.AccountID != "victim-account" || queued.Transport != storage.OutgoingTransportSMTP {
		t.Fatalf("queued send = %#v", queued)
	}
	if !strings.Contains(string(queued.MIMEData), "Subject: Durable send") || !strings.Contains(string(queued.MIMEData), "This body must survive a restart.") {
		t.Fatalf("queued MIME = %q", string(queued.MIMEData))
	}
	assertMIMEHeaders(t, queued.MIMEData, "Durable send", "", "")
	if len(queued.EnvelopeRecipients) != 2 || queued.EnvelopeRecipients[0] != "recipient@example.com" || queued.EnvelopeRecipients[1] != "hidden@example.com" {
		t.Fatalf("envelope recipients = %#v", queued.EnvelopeRecipients)
	}
}

// gmailOutgoingFake is a fake Gmail API. It keeps the last MIME sent and the
// messages filed without sending.
type gmailOutgoingFake struct {
	mu        sync.Mutex
	delivered []byte
	filed     []gmailFiledCopy
	// loseFileAnswer files the next message but answers 502, as a gateway
	// timing out after Gmail stored it.
	loseFileAnswer bool
}

type gmailFiledCopy struct {
	raw    string
	labels []string
}

func (f *gmailOutgoingFake) filedCopies() []gmailFiledCopy {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]gmailFiledCopy(nil), f.filed...)
}

// newGmailOutgoingTestHandler is a handler with a Gmail account "acc"
// (user@example.com) whose mail goes to a fake Gmail API, which reports a
// sent message as from gmailFrom.
func newGmailOutgoingTestHandler(t *testing.T, gmailFrom string) (*Handler, *storage.DB, *gmailOutgoingFake) {
	t.Helper()
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', ?, 'google-subject', 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "acc_sent", AccountID: "acc", RemoteID: "Sent", ProviderRemoteID: "SENT", Name: "Sent", Role: "sent", Selectable: true}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	expires := time.Now().Add(time.Hour)
	mailCredentials := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := mailCredentials.UpsertOAuthAccount(ctx, "acc", providers.OAuthGoogle, "google-subject", "gmail-token", "refresh-token", "Bearer", &expires, "https://mail.google.com/"); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}
	accountStore, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAccountStore() error = %v", err)
	}
	keepDAVServerPolicy(t)
	h := New(db, accountStore, mailpkg.NewSyncOrchestrator(db, accountStore, nil, nil), store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), auth.NewManager(&auth.Config{}, db), "", mailCredentials)

	fake := &gmailOutgoingFake{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/users/me/messages/gmail-sent-id" {
			_, _ = fmt.Fprintf(w, `{"id":"gmail-sent-id","payload":{"headers":[{"name":"From","value":%q}]}}`, gmailFrom)
			return
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/users/me/messages" {
			// A search by Message-ID among the filed messages.
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Query().Get("q"), "rfc822msgid:<"), ">")
			found := []map[string]string{}
			for i, filed := range fake.filed {
				if strings.Contains(strings.ToLower(filed.raw), strings.ToLower("Message-ID: <"+id+">")) {
					found = append(found, map[string]string{"id": fmt.Sprintf("gmail-filed-%d", i+1)})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"messages": found})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/users/me/messages" {
			var payload struct {
				Raw      string   `json:"raw"`
				LabelIDs []string `json:"labelIds"`
			}
			_ = json.NewDecoder(r.Body).Decode(&payload)
			raw, _ := base64.RawURLEncoding.DecodeString(payload.Raw)
			fake.filed = append(fake.filed, gmailFiledCopy{raw: string(raw), labels: payload.LabelIDs})
			if fake.loseFileAnswer {
				fake.loseFileAnswer = false
				http.Error(w, "bad gateway", http.StatusBadGateway)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":"gmail-filed-%d"}`, len(fake.filed))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/users/me/messages/send" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode request: %v", err)
		}
		raw, err := base64.RawURLEncoding.DecodeString(payload["raw"])
		if err != nil {
			t.Errorf("decode MIME: %v", err)
		}
		fake.delivered = raw
		_, _ = w.Write([]byte(`{"id":"gmail-sent-id"}`))
	}))
	t.Cleanup(server.Close)
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })
	return h, db, fake
}

func TestOutgoingWorkerDeliversStoredGmailSnapshot(t *testing.T) {
	ctx := context.Background()
	h, db, fake := newGmailOutgoingTestHandler(t, "user@example.com")
	events := h.syncer.Events().Subscribe()
	defer h.syncer.Events().Unsubscribe(events)

	to, _ := message.ParseAddressList("recipient@example.com")
	msg := &message.OutgoingMessage{
		FromEmail: "user@example.com", To: to, Subject: "Stored snapshot", TextBody: "Original body",
		MessageID: "<durable@example.com>", Date: time.Now().UTC(),
	}
	queued, err := h.queueOutgoingMessage(ctx, "acc", 0, "", msg, time.Now().Add(-time.Second), false)
	if err != nil {
		t.Fatalf("queueOutgoingMessage() error = %v", err)
	}
	msg.Subject = "Changed after queueing"
	msg.TextBody = "Changed body"

	h.runDueOutgoingSends(ctx)

	if !strings.Contains(string(fake.delivered), "Subject: Stored snapshot") || !strings.Contains(string(fake.delivered), "Original body") || strings.Contains(string(fake.delivered), "Changed after queueing") {
		t.Fatalf("delivered MIME = %q", string(fake.delivered))
	}
	completed, err := db.GetOutgoingSend(ctx, queued.ID)
	if err != nil || completed.Status != storage.OutgoingSendSent || completed.SentMessageID != "<durable@example.com>" || completed.SentCopyStatus != storage.SentCopyNotRequired {
		t.Fatalf("completed send = %#v, %v", completed, err)
	}
	localID, err := db.GetMessageLocalIDByInternetIDInternal(ctx, "acc", "<durable@example.com>")
	if err != nil || localID == 0 {
		t.Fatalf("sent message local id = %d, %v", localID, err)
	}
	if event := sentResultEvent(t, events); event.Payload["from_warning"] != nil {
		t.Fatalf("send result warns of a changed From: %v", event.Payload)
	}
}

// sentResultEvent waits for the next send-result event.
func sentResultEvent(t *testing.T, events chan mailpkg.Event) mailpkg.Event {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case event := <-events:
			if event.Type == mailpkg.EventSendResult {
				return event
			}
		case <-timeout:
			t.Fatal("no send result")
		}
	}
}

func TestOutgoingWorkerWarnsWhenGmailChangesFrom(t *testing.T) {
	ctx := context.Background()
	h, _, _ := newGmailOutgoingTestHandler(t, "User <user@example.com>")
	events := h.syncer.Events().Subscribe()
	defer h.syncer.Events().Unsubscribe(events)
	to, _ := message.ParseAddressList("recipient@example.com")
	msg := &message.OutgoingMessage{
		FromName: "Shop", FromEmail: "shop@example.com", To: to, Subject: "From the shop", TextBody: "Hello",
		MessageID: "<shop@example.com>", Date: time.Now().UTC(),
	}
	if _, err := h.queueOutgoingMessage(ctx, "acc", 0, "", msg, time.Now().Add(-time.Second), false); err != nil {
		t.Fatalf("queueOutgoingMessage() error = %v", err)
	}
	h.runDueOutgoingSends(ctx)
	event := sentResultEvent(t, events)
	if event.Status != "sent" || event.Payload["from_warning"] != "Gmail sent this as user@example.com: shop@example.com isn't a verified send-as address in Gmail." {
		t.Fatalf("send result = %s %v", event.Status, event.Payload)
	}
}

func TestOutlookSendAsRefusalIsExplained(t *testing.T) {
	for _, refusal := range []string{
		`outlook graph API status 403: {"error":{"code":"ErrorSendAsDenied","message":"The user account which was used to submit this request does not have the right to send mail on behalf of the specified sending account."}}`,
		`554 5.2.252 SendAsDenied; user@example.com not allowed to send as shop@example.com`,
	} {
		if got := sanitizeOutgoingErrorText(refusal); got != sendAsDeniedText {
			t.Errorf("sanitizeOutgoingErrorText(%q) = %q", refusal, got)
		}
	}
}

func TestOutgoingWorkerRetriesTemporaryGmailFailureWithSameSnapshot(t *testing.T) {
	ctx := context.Background()
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatalf("storage.New() error = %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().ExecContext(ctx, `
		INSERT INTO users (id, username, username_normalized, name) VALUES ('default', 'default', 'default', 'Default');
		INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address)
		VALUES ('acc', 'default', ?, 'google-subject', 'user@example.com')`, providers.ProviderGmail); err != nil {
		t.Fatalf("seed Gmail account: %v", err)
	}
	expires := time.Now().Add(time.Hour)
	mailCredentials := mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	if err := mailCredentials.UpsertOAuthAccount(ctx, "acc", providers.OAuthGoogle, "google-subject", "gmail-token", "refresh-token", "Bearer", &expires, "https://mail.google.com/"); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}
	accountStore, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAccountStore() error = %v", err)
	}
	syncer := mailpkg.NewSyncOrchestrator(db, accountStore, nil, nil)
	keepDAVServerPolicy(t)
	h := New(db, accountStore, syncer, store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), auth.NewManager(&auth.Config{}, db), "", mailCredentials)
	events := syncer.Events().Subscribe()
	defer syncer.Events().Unsubscribe(events)

	var attempts int
	var delivered [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			// The From check after a send; nothing to compare here.
			http.NotFound(w, r)
			return
		}
		attempts++
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		raw, err := base64.RawURLEncoding.DecodeString(payload["raw"])
		if err != nil {
			t.Fatalf("decode MIME: %v", err)
		}
		delivered = append(delivered, raw)
		if attempts == 1 {
			http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"gmail-retried-id"}`))
	}))
	defer server.Close()
	previousBase := gmailAPIBaseURL
	gmailAPIBaseURL = server.URL
	t.Cleanup(func() { gmailAPIBaseURL = previousBase })

	to, _ := message.ParseAddressList("recipient@example.com")
	msg := &message.OutgoingMessage{
		FromEmail: "user@example.com", To: to, Subject: "Retry snapshot", TextBody: "Same body",
		MessageID: "<retry@example.com>", Date: time.Now().UTC(),
	}
	queued, err := h.queueOutgoingMessage(ctx, "acc", 0, "", msg, time.Now().Add(-time.Second), false)
	if err != nil {
		t.Fatalf("queueOutgoingMessage() error = %v", err)
	}
	h.runDueOutgoingSends(ctx)

	retrying, err := db.GetOutgoingSend(ctx, queued.ID)
	if err != nil || retrying.Status != storage.OutgoingSendPending || retrying.AttemptCount != 1 || !retrying.NextAttemptAt.After(time.Now()) {
		t.Fatalf("retrying send = %#v, %v", retrying, err)
	}
	if attempts != 1 || len(delivered) != 1 {
		t.Fatalf("first delivery attempts=%d payloads=%d, want one", attempts, len(delivered))
	}
	var retryEvent *mailpkg.Event
	for len(events) > 0 {
		event := <-events
		if event.Type == mailpkg.EventSendResult && event.Status == "retrying" {
			copy := event
			retryEvent = &copy
		}
	}
	if retryEvent == nil || retryEvent.Payload["retry_in_seconds"] == nil {
		t.Fatalf("retry event = %#v, want retry schedule", retryEvent)
	}
	if _, err := db.Write().ExecContext(ctx, `UPDATE outgoing_sends SET next_attempt_at = CURRENT_TIMESTAMP WHERE id = ?`, queued.ID); err != nil {
		t.Fatalf("make retry due: %v", err)
	}
	h.runDueOutgoingSends(ctx)

	completed, err := db.GetOutgoingSend(ctx, queued.ID)
	if err != nil || completed.Status != storage.OutgoingSendSent || completed.AttemptCount != 2 {
		t.Fatalf("completed retry = %#v, %v", completed, err)
	}
	if attempts != 2 || len(delivered) != 2 || string(delivered[0]) != string(delivered[1]) {
		t.Fatalf("retry attempts=%d payloads=%d same=%v", attempts, len(delivered), len(delivered) == 2 && string(delivered[0]) == string(delivered[1]))
	}
}

func TestEditingRetryingDraftRefreshesPayloadWithoutResettingDeliveryIdentity(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	h.blobStore = store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	ctx := t.Context()
	if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{
		ID: "victim-drafts", AccountID: "victim-account", RemoteID: "Drafts", Name: "Drafts", Role: "drafts", Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	draftID := "<retrying-draft@example.com>"
	localID, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{
		AccountID: "victim-account", FolderID: "victim-drafts", InternetMessageID: draftID,
		Subject: "Original subject", FromEmail: "owner@example.com",
		ToRecipients: []storage.Recipient{{Email: "recipient@example.com"}}, Date: time.Now().UTC(),
	})
	if err != nil {
		t.Fatalf("SaveDraftMessage() error = %v", err)
	}
	originalBody, err := h.blobStore.StoreBodyText(ctx, "victim-account", localID, []byte("Original body"))
	if err != nil {
		t.Fatalf("StoreBodyText() error = %v", err)
	}
	if err := db.UpdateMessageBodyInternal(ctx, localID, originalBody, "", "", "Original body", 0); err != nil {
		t.Fatalf("UpdateMessageBodyInternal() error = %v", err)
	}

	to, _ := message.ParseAddressList("recipient@example.com")
	deliveryDate := time.Now().UTC().Add(-time.Minute).Round(time.Second)
	queued, err := h.queueOutgoingMessage(ctx, "victim-account", localID, draftID, &message.OutgoingMessage{
		FromEmail: "owner@example.com", To: to, Subject: "Original subject", TextBody: "Original body",
		MessageID: "<stable-delivery@example.com>", Date: deliveryDate,
	}, time.Now().Add(-time.Second), false)
	if err != nil {
		t.Fatalf("queueOutgoingMessage() error = %v", err)
	}
	claimed, err := db.ClaimDueOutgoingSends(ctx, time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimDueOutgoingSends() = %#v, %v", claimed, err)
	}
	nextAttempt := time.Now().UTC().Add(10 * time.Minute).Round(time.Second)
	if err := db.FinishOutgoingSendWithRetry(ctx, queued.ID, "temporary failure", nextAttempt); err != nil {
		t.Fatalf("FinishOutgoingSendWithRetry() error = %v", err)
	}

	if _, err := db.SaveDraftMessage(ctx, storage.DraftMessageInput{
		AccountID: "victim-account", FolderID: "victim-drafts", InternetMessageID: draftID,
		Subject: "Edited subject", FromEmail: "owner@example.com",
		ToRecipients: []storage.Recipient{{Email: "recipient@example.com"}}, Date: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("update draft: %v", err)
	}
	editedBody, err := h.blobStore.StoreBodyText(ctx, "victim-account", localID, []byte("Edited body"))
	if err != nil {
		t.Fatalf("StoreBodyText(edited) error = %v", err)
	}
	if err := db.UpdateMessageBodyInternal(ctx, localID, editedBody, "", "", "Edited body", 0); err != nil {
		t.Fatalf("UpdateMessageBodyInternal(edited) error = %v", err)
	}
	retrying, err := db.GetOutgoingSend(ctx, queued.ID)
	if err != nil {
		t.Fatalf("GetOutgoingSend() error = %v", err)
	}
	if h.deliveredSnapshotMatchesDraft(ctx, retrying) {
		t.Fatal("old delivery snapshot unexpectedly matches edited draft")
	}
	if err := h.refreshPendingOutgoingSend(ctx, composeDraftSaveResult{
		AccountID: "victim-account", DraftID: draftID, MessageID: localID, DraftFolderID: "victim-drafts",
	}); err != nil {
		t.Fatalf("refreshPendingOutgoingSend() error = %v", err)
	}

	refreshed, err := db.GetOutgoingSend(ctx, queued.ID)
	if err != nil {
		t.Fatalf("GetOutgoingSend(refreshed) error = %v", err)
	}
	if refreshed.AttemptCount != 1 || !refreshed.NextAttemptAt.Equal(nextAttempt) || refreshed.LastError != "temporary failure" {
		t.Fatalf("refresh reset retry state: %#v", refreshed)
	}
	var snapshot outgoingMessageSnapshot
	if err := json.Unmarshal(refreshed.MessageJSON, &snapshot); err != nil {
		t.Fatalf("decode refreshed snapshot: %v", err)
	}
	if snapshot.MessageID != "<stable-delivery@example.com>" || !snapshot.Date.Equal(deliveryDate) {
		t.Fatalf("delivery identity changed: %#v", snapshot)
	}
	if snapshot.Subject != "Edited subject" || snapshot.TextBody != "Edited body" || !strings.Contains(string(refreshed.MIMEData), "Edited body") {
		t.Fatalf("retry payload was not refreshed: snapshot=%#v MIME=%q", snapshot, refreshed.MIMEData)
	}
	if !h.deliveredSnapshotMatchesDraft(ctx, refreshed) {
		t.Fatal("refreshed delivery snapshot does not match edited draft")
	}
}

func TestProviderSendStatusRetryable(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   bool
	}{
		{status: http.StatusBadRequest, want: false},
		{status: http.StatusUnauthorized, want: false},
		{status: http.StatusRequestTimeout, want: true},
		{status: http.StatusTooManyRequests, want: true},
		{status: http.StatusInternalServerError, want: true},
		{status: http.StatusServiceUnavailable, want: true},
	} {
		if got := providerSendStatusRetryable(tc.status); got != tc.want {
			t.Fatalf("providerSendStatusRetryable(%d) = %v, want %v", tc.status, got, tc.want)
		}
	}
}

func TestSMTPDeliveryProfileAggregatesResultsAndTiming(t *testing.T) {
	h, _ := newAccountOwnershipTestHandler(t)
	h.recordSMTPDelivery(models.SendSuccess, smtpclient.DeliveryTiming{
		ConnectAuth:           10 * time.Millisecond,
		Data:                  20 * time.Millisecond,
		Total:                 30 * time.Millisecond,
		QueueWait:             40 * time.Millisecond,
		ConnectionEstablished: true, MessagesPerConnection: 1,
	})
	h.recordSMTPDelivery(models.SendAmbiguous, smtpclient.DeliveryTiming{
		ConnectAuth:           20 * time.Millisecond,
		Data:                  40 * time.Millisecond,
		Total:                 60 * time.Millisecond,
		QueueWait:             60 * time.Millisecond,
		ConnectionEstablished: true, MessagesPerConnection: 1,
	})

	profile := h.smtpDeliveryProfile()
	if profile.Samples != 2 || profile.Successes != 1 || profile.Ambiguous != 1 || profile.Failures != 0 {
		t.Fatalf("SMTP profile result counts = %#v", profile)
	}
	if profile.Connections != 2 || profile.Messages != 2 {
		t.Fatalf("SMTP profile connection usage = %#v, want two connections and messages", profile)
	}
	if profile.AvgConnectAuthMs != 15 || profile.AvgDataMs != 30 || profile.AvgTotalMs != 45 {
		t.Fatalf("SMTP profile averages = %#v, want 15/30/45ms", profile)
	}
	if profile.AvgQueueWaitMs <= 0 {
		t.Fatalf("SMTP profile queue wait = %#v, want positive wait", profile)
	}
}

func TestOutgoingRetrySchedulingHonorsProviderRetryAfter(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	to, _ := message.ParseAddressList("recipient@example.com")
	queued, err := h.queueOutgoingMessage(t.Context(), "victim-account", 0, "", &message.OutgoingMessage{
		FromEmail: "owner@example.com", To: to, Subject: "Retry-After", TextBody: "body",
		MessageID: "<retry-after@example.com>", Date: time.Now().UTC(),
	}, time.Now().Add(-time.Minute), false)
	if err != nil {
		t.Fatalf("queueOutgoingMessage() error = %v", err)
	}
	claimed, err := db.ClaimDueOutgoingSends(t.Context(), time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimDueOutgoingSends() = %#v, %v", claimed, err)
	}
	fixedNow := time.Date(2026, time.July, 12, 12, 0, 0, 0, time.UTC)
	retryAt := fixedNow.Add(10 * time.Minute)
	h.outgoingNow = func() time.Time { return fixedNow }
	h.outgoingRandom = func() float64 { return 0 }
	h.finishOutgoingSendRetry(claimed[0], markOutgoingSendRetryablePreserving(googleAPIError{Status: http.StatusTooManyRequests, RetryAt: retryAt, Body: "throttled"}))

	retrying, err := db.GetOutgoingSend(t.Context(), queued.ID)
	if err != nil {
		t.Fatalf("GetOutgoingSend() error = %v", err)
	}
	if !retrying.NextAttemptAt.Equal(retryAt) {
		t.Fatalf("NextAttemptAt = %s, want provider Retry-After %s", retrying.NextAttemptAt, retryAt)
	}
}

func TestSentCopyWorkerAppendsExactMIMEAndLinksRemoteUID(t *testing.T) {
	h, db, queued, localID := seedPendingSentCopy(t)
	fake := &fakeSentCopyIMAPClient{appendResult: imapclient.AppendResult{UID: 77, UIDValidity: 123}}
	h.sentCopyIMAPFactory = func(context.Context, *models.AccountConfig, string) (sentCopyIMAPClient, error) {
		return fake, nil
	}

	h.runDueSentCopies(t.Context())

	if fake.appendCalls != 1 || fake.findCalls != 0 || fake.mailbox != "Sent" {
		t.Fatalf("fake IMAP calls append=%d find=%d mailbox=%q", fake.appendCalls, fake.findCalls, fake.mailbox)
	}
	if !strings.Contains(string(fake.raw), "Sent copy body") {
		t.Fatalf("appended MIME = %q", string(fake.raw))
	}
	assertMIMEHeaders(t, fake.raw, "Sent copy", "<sent-copy@example.com>", "")
	if len(fake.flags) != 1 || fake.flags[0] != goimap.FlagSeen {
		t.Fatalf("append flags = %#v, want Seen", fake.flags)
	}
	completed, err := db.GetOutgoingSend(t.Context(), queued.ID)
	if err != nil || completed.Status != storage.OutgoingSendSent || completed.SentCopyStatus != storage.SentCopyComplete || completed.SentCopyUID != 77 || len(completed.MIMEData) != 0 {
		t.Fatalf("completed Sent copy = %#v, %v", completed, err)
	}
	var remoteUID uint32
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT remote_uid FROM message_folder_state
		WHERE message_id = ? AND folder_id = 'victim-sent'`, localID).Scan(&remoteUID); err != nil {
		t.Fatalf("query linked remote UID: %v", err)
	}
	if remoteUID != 77 {
		t.Fatalf("linked remote UID = %d, want 77", remoteUID)
	}
}

// The message goes out without its Bcc, which its recipients may not see, and
// the sender's copies have it: the one on the server and the one Gofer shows.
func TestSentCopyKeepsBcc(t *testing.T) {
	h, db, queued, localID := seedPendingSentCopy(t, "hidden@example.com")
	if bytes.Contains(queued.MIMEData, []byte("hidden@example.com")) {
		t.Fatalf("the message sent names its Bcc:\n%s", queued.MIMEData)
	}
	if !slices.Contains(queued.EnvelopeRecipients, "hidden@example.com") {
		t.Fatalf("envelope = %q, want the Bcc in it", queued.EnvelopeRecipients)
	}
	fake := &fakeSentCopyIMAPClient{appendResult: imapclient.AppendResult{UID: 77, UIDValidity: 123}}
	h.sentCopyIMAPFactory = func(context.Context, *models.AccountConfig, string) (sentCopyIMAPClient, error) {
		return fake, nil
	}

	h.runDueSentCopies(t.Context())

	email, err := db.GetEmailByIDInternal(t.Context(), strconv.FormatInt(localID, 10))
	if err != nil || len(email.BCC) != 1 || email.BCC[0].Email != "hidden@example.com" {
		t.Fatalf("Bcc shown = %v, %v", email.BCC, err)
	}
	var rawPath string
	if err := db.Read().QueryRowContext(t.Context(), `SELECT raw_path FROM messages WHERE id = ?`, localID).Scan(&rawPath); err != nil {
		t.Fatal(err)
	}
	local, err := store.ReadMessageFile(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"server": fake.raw, "local": local} {
		if !bytes.Contains(raw, []byte("Bcc: <hidden@example.com>\r\n")) {
			t.Fatalf("%s copy has no Bcc:\n%s", name, raw)
		}
	}
}

func TestSentCopyWorkerLinksTheUIDFoundAfterAppend(t *testing.T) {
	h, db, queued, localID := seedPendingSentCopy(t)
	fake := &fakeSentCopyIMAPClient{findUID: 77, findUIDValidity: 123}
	h.sentCopyIMAPFactory = func(context.Context, *models.AccountConfig, string) (sentCopyIMAPClient, error) {
		return fake, nil
	}
	h.runDueSentCopies(t.Context())
	if fake.appendCalls != 1 || fake.findCalls != 1 {
		t.Fatalf("append calls = %d, lookup calls = %d", fake.appendCalls, fake.findCalls)
	}
	completed, err := db.GetOutgoingSend(t.Context(), queued.ID)
	if err != nil || completed.SentCopyStatus != storage.SentCopyComplete || completed.SentCopyUID != 77 || completed.SentCopyUIDValidity != 123 {
		t.Fatalf("Sent copy = %s, %d, %d, %v", completed.SentCopyStatus, completed.SentCopyUID, completed.SentCopyUIDValidity, err)
	}
	var uid uint32
	if err := db.Read().QueryRowContext(t.Context(), `
		SELECT remote_uid FROM message_folder_state
		WHERE message_id = ? AND folder_id = 'victim-sent'`, localID).Scan(&uid); err != nil || uid != 77 {
		t.Fatalf("linked UID = %d, %v", uid, err)
	}
}

func TestInterruptedSentCopySearchesBeforeAppendingAgain(t *testing.T) {
	h, db, queued, _ := seedPendingSentCopy(t)
	claimed, err := db.ClaimDueSentCopies(t.Context(), time.Now(), 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("ClaimDueSentCopies() = %#v, %v", claimed, err)
	}
	if count, err := db.MarkInterruptedSentCopiesAmbiguous(t.Context(), "interrupted"); err != nil || count != 1 {
		t.Fatalf("MarkInterruptedSentCopiesAmbiguous() = %d, %v", count, err)
	}
	fake := &fakeSentCopyIMAPClient{findUID: 88}
	h.sentCopyIMAPFactory = func(context.Context, *models.AccountConfig, string) (sentCopyIMAPClient, error) {
		return fake, nil
	}

	h.runDueSentCopies(t.Context())

	if fake.findCalls != 1 || fake.appendCalls != 0 {
		t.Fatalf("ambiguous recovery find=%d append=%d, want search without APPEND", fake.findCalls, fake.appendCalls)
	}
	completed, err := db.GetOutgoingSend(t.Context(), queued.ID)
	if err != nil || completed.SentCopyStatus != storage.SentCopyComplete || completed.SentCopyUID != 88 {
		t.Fatalf("recovered Sent copy = %#v, %v", completed, err)
	}
}

func seedPendingSentCopy(t *testing.T, bcc ...string) (*Handler, *storage.DB, storage.OutgoingSend, int64) {
	t.Helper()
	h, db := newAccountOwnershipTestHandler(t)
	h.blobStore = store.NewBlobStore(filepath.Join(t.TempDir(), "blobs"))
	h.syncer = mailpkg.NewSyncOrchestrator(db, h.accountStore, h.blobStore, nil)
	if err := db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{
		ID: "victim-sent", AccountID: "victim-account", RemoteID: "Sent", Name: "Sent", Role: "sent", Selectable: true,
	}}); err != nil {
		t.Fatalf("UpsertFolders() error = %v", err)
	}
	to, _ := message.ParseAddressList("recipient@example.com")
	hidden, _ := message.ParseAddressList(strings.Join(bcc, ", "))
	msg := &message.OutgoingMessage{
		FromName: "Owner", FromEmail: "owner@example.com", To: to, Bcc: hidden,
		Subject: "Sent copy", TextBody: "Sent copy body",
		MessageID: "<sent-copy@example.com>", Date: time.Now().UTC(),
	}
	queued, err := h.queueOutgoingMessage(t.Context(), "victim-account", 0, "", msg, time.Now().Add(-time.Second), false)
	if err != nil {
		t.Fatalf("queueOutgoingMessage() error = %v", err)
	}
	if sends, err := db.ClaimDueOutgoingSends(t.Context(), time.Now(), 1); err != nil || len(sends) != 1 {
		t.Fatalf("ClaimDueOutgoingSends() = %#v, %v", sends, err)
	}
	h.saveSentMessageSnapshot(t.Context(), "victim-account", msg, queued.MIMEData)
	if err := db.CompleteOutgoingSend(t.Context(), queued.ID, msg.MessageID, true); err != nil {
		t.Fatalf("CompleteOutgoingSend() error = %v", err)
	}
	localID, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", msg.MessageID)
	if err != nil || localID == 0 {
		t.Fatalf("GetMessageLocalIDByInternetIDInternal() = %d, %v", localID, err)
	}
	return h, db, queued, localID
}
