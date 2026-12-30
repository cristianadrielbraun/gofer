package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	mailpkg "github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/message"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/netguard"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
	"golang.org/x/oauth2"
)

const (
	testGraphMailScopes = "openid offline_access https://graph.microsoft.com/Mail.ReadWrite https://graph.microsoft.com/Mail.Send"
	testGraphSMTPScope  = "https://graph.microsoft.com/SMTP.Send"
)

// outlookSMTPCall is what Gofer handed Microsoft's SMTP server.
type outlookSMTPCall struct {
	address, token, from string
	recipients           []string
}

// outlookSMTPFixture is an Outlook account of the shared database whose
// Microsoft grant is scopes, with Microsoft's token endpoint and Graph
// faked and its SMTP server answered by smtp.
type outlookSMTPFixture struct {
	db                        *storage.DB
	h                         *Handler
	graphSends                int
	sharedSends, sharedStatus int
	smtpCalls                 []outlookSMTPCall
}

func newOutlookSMTPFixture(t *testing.T, scopes string, smtp func() (models.SendResult, bool, error)) *outlookSMTPFixture {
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
	if _, err := db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address) VALUES ('acc', 'default', ?, 'subject-id', 'alex@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	f := &outlookSMTPFixture{db: db}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/token":
			_ = r.ParseForm()
			token := "graph-token"
			if strings.Contains(r.FormValue("scope"), "SMTP.Send") {
				token = "smtp-token"
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"` + token + `","refresh_token":"refresh-token","token_type":"Bearer","expires_in":3600}`))
		case r.Method == http.MethodPost && r.URL.Path == "/users/sales@example.com/sendMail":
			f.sharedSends++
			w.WriteHeader(f.sharedStatus)
		case r.Method == http.MethodGet && r.URL.Path == "/users/sales@example.com/messages":
			// The mailbox sent it to itself too, so its Inbox has a copy.
			_, _ = w.Write([]byte(`{"value":[{"id":"received","parentFolderId":"i"},{"id":"sent","parentFolderId":"s"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/me/sendMail":
			f.graphSends++
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodGet && r.URL.Path == "/me/messages":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"value":[]}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	previousGraphBase := outlookGraphBaseURL
	outlookGraphBaseURL = server.URL
	t.Cleanup(func() { outlookGraphBaseURL = previousGraphBase })
	previousSMTP := outlookSMTPSend
	outlookSMTPSend = func(_ context.Context, address string, _ *netguard.Proxy, token, from string, recipients []string, _ []byte) (models.SendResult, bool, error) {
		f.smtpCalls = append(f.smtpCalls, outlookSMTPCall{address: address, token: token, from: from, recipients: recipients})
		return smtp()
	}
	t.Cleanup(func() { outlookSMTPSend = previousSMTP })

	credentials := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{ClientID: "client-id", Endpoint: oauth2.Endpoint{TokenURL: server.URL + "/token"}}}, db, testMailboxCredentialKey)
	expires := time.Now().Add(time.Hour)
	if err := credentials.UpsertOAuthAccount(ctx, "acc", providers.OAuthMicrosoft, "subject-id", "graph-token", "refresh-token", "Bearer", &expires, scopes); err != nil {
		t.Fatalf("UpsertOAuthAccount() error = %v", err)
	}
	accountStore, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewAccountStore() error = %v", err)
	}
	keepDAVServerPolicy(t)
	f.h = New(db, accountStore, mailpkg.NewSyncOrchestrator(db, accountStore, nil, nil), store.NewBlobStore(filepath.Join(t.TempDir(), "blobs")), auth.NewManager(&auth.Config{}, db), "", credentials)
	return f
}

// send queues a message from the account and runs the outgoing worker once.
func (f *outlookSMTPFixture) send(t *testing.T) storage.OutgoingSend {
	t.Helper()
	return f.sendFrom(t, "alex@example.com")
}
func (f *outlookSMTPFixture) sendFrom(t *testing.T, from string) storage.OutgoingSend {
	t.Helper()
	ctx := context.Background()
	to, _ := message.ParseAddressList("sam@example.com")
	msg := &message.OutgoingMessage{
		FromEmail: from, To: to, Subject: "Lunch on Friday?", TextBody: "Noon works for me.",
		MessageID: "<lunch@example.com>", Date: time.Now().UTC(),
	}
	queued, err := f.h.queueOutgoingMessage(ctx, "acc", 0, "", msg, time.Now().Add(-time.Second), false)
	if err != nil {
		t.Fatalf("queueOutgoingMessage() error = %v", err)
	}
	f.h.runDueOutgoingSends(ctx)
	send, err := f.db.GetOutgoingSend(ctx, queued.ID)
	if err != nil {
		t.Fatalf("GetOutgoingSend() error = %v", err)
	}
	return send
}

// Outside managed mode an Outlook account whose grant allows SMTP sends
// over SMTP, signed in as its own address, and Graph sends nothing. Without
// that grant, or when Microsoft says SMTP sign-in is turned off for the
// mailbox, it sends through Graph as before. A failure once the message may
// have gone out is never sent again through Graph.
func TestOutlookSendsOverSMTPWhenTheGrantAllowsIt(t *testing.T) {
	sent := func() (models.SendResult, bool, error) { return models.SendSuccess, true, nil }
	for _, tc := range []struct {
		name       string
		scopes     string
		smtp       func() (models.SendResult, bool, error)
		smtpCalls  int
		graphSends int
		status     string
	}{
		{"grant allows SMTP", testGraphMailScopes + " " + testGraphSMTPScope, sent, 1, 0, storage.OutgoingSendSent},
		{"grant without SMTP", testGraphMailScopes, sent, 0, 1, storage.OutgoingSendSent},
		{"SMTP sign-in turned off", testGraphMailScopes + " " + testGraphSMTPScope, func() (models.SendResult, bool, error) {
			return models.SendFailed, false, errors.New("535 5.7.139 Authentication unsuccessful, SmtpClientAuthentication is disabled for the Mailbox")
		}, 1, 1, storage.OutgoingSendSent},
		{"cut off during DATA", testGraphMailScopes + " " + testGraphSMTPScope, func() (models.SendResult, bool, error) {
			return models.SendAmbiguous, true, errors.New("connection reset")
		}, 1, 0, storage.OutgoingSendAmbiguous},
		{"refused", testGraphMailScopes + " " + testGraphSMTPScope, func() (models.SendResult, bool, error) {
			return models.SendFailed, true, errors.New("550 5.7.1 recipient refused")
		}, 1, 0, storage.OutgoingSendFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOutlookSMTPFixture(t, tc.scopes, tc.smtp)
			send := f.send(t)
			if send.Status != tc.status {
				t.Fatalf("send status = %q (%s), want %q", send.Status, send.LastError, tc.status)
			}
			if len(f.smtpCalls) != tc.smtpCalls || f.graphSends != tc.graphSends {
				t.Fatalf("SMTP sends = %d, Graph sends = %d; want %d and %d", len(f.smtpCalls), f.graphSends, tc.smtpCalls, tc.graphSends)
			}
			if tc.smtpCalls == 0 {
				return
			}
			call := f.smtpCalls[0]
			if call.address != "alex@example.com" || call.token != "smtp-token" || call.from != "alex@example.com" || len(call.recipients) != 1 || call.recipients[0] != "sam@example.com" {
				t.Fatalf("SMTP send = %#v", call)
			}
		})
	}
}

// The settings note marks the Outlook accounts whose grant does not allow
// SMTP yet, and only where Gofer signs Outlook in with a device code. The
// note's button asks for SMTP only for the person's own account.
func TestOutlookMailAccessNoteOutsideManagedMode(t *testing.T) {
	ctx := context.Background()
	f := newOutlookSMTPFixture(t, testGraphMailScopes, func() (models.SendResult, bool, error) { return models.SendSuccess, true, nil })
	if _, err := f.db.Write().ExecContext(ctx, `INSERT INTO users (id, username, username_normalized, name) VALUES ('other', 'other', 'other', 'Other')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := f.db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address) VALUES ('allowed', 'default', ?, 'subject-allowed', 'robin@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	if _, err := f.db.Write().ExecContext(ctx, `INSERT INTO accounts (id, user_id, provider, provider_account_id, email_address) VALUES ('theirs', 'other', ?, 'subject-theirs', 'kim@example.com')`, providers.ProviderOutlook); err != nil {
		t.Fatalf("insert account: %v", err)
	}
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	for _, device := range []bool{false, true} {
		credentials := mailauth.New(&mailauth.Config{MicrosoftClient: &oauth2.Config{ClientID: "client-id", Endpoint: oauth2.Endpoint{TokenURL: server.URL}}, MicrosoftDeviceCode: device}, f.db, testMailboxCredentialKey)
		expires := time.Now().Add(time.Hour)
		if err := credentials.UpsertOAuthAccount(ctx, "allowed", providers.OAuthMicrosoft, "subject-allowed", "graph-token", "refresh-token", "Bearer", &expires, testGraphMailScopes+" "+testGraphSMTPScope); err != nil {
			t.Fatalf("UpsertOAuthAccount() error = %v", err)
		}
		h := &Handler{db: f.db, mailboxAuth: credentials}
		accounts := []models.Account{{ID: "acc", Provider: providers.ProviderOutlook}, {ID: "allowed", Provider: providers.ProviderOutlook}}
		h.markOutlookMailAccess(ctx, "default", accounts)
		if accounts[0].NeedsMailAccess != device || accounts[1].NeedsMailAccess {
			t.Fatalf("device code %t: needs mail access = %t, %t; want %t, false", device, accounts[0].NeedsMailAccess, accounts[1].NeedsMailAccess, device)
		}
	}

	h := &Handler{db: f.db, mailboxAuth: mailauth.New(&mailauth.Config{}, f.db, testMailboxCredentialKey)}
	for _, tc := range []struct {
		name, account string
		mailAccess    bool
		want          bool
	}{
		{"a new account", "", true, false},
		{"the button", "acc", true, true},
		{"a reconnect without SMTP", "acc", false, false},
		{"a reconnect of a grant with SMTP", "allowed", false, true},
		{"another person's account", "theirs", true, false},
	} {
		asks, err := h.microsoftReconnectAsksSMTP(ctx, "default", tc.account, tc.mailAccess)
		if err != nil || asks != tc.want {
			t.Errorf("%s: asks for SMTP = %t, %v; want %t", tc.name, asks, err, tc.want)
		}
	}
}

func TestOutlookSharedQueueBypassesSMTP(t *testing.T) {
	const box = "sales@example.com"
	for _, tc := range []struct {
		name          string
		status        int
		granted       bool
		wantStatus    string
		sends, copies int
	}{
		{"accepted", 202, true, storage.OutgoingSendSent, 1, 1},
		{"Send As denied", 403, true, storage.OutgoingSendFailed, 1, 0},
		{"grant withdrawn", 403, false, storage.OutgoingSendFailed, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			scopes := testGraphMailScopes + " " + testGraphSMTPScope
			if tc.granted {
				scopes = mailauth.MicrosoftGrantScopes(scopes+" https://graph.microsoft.com/MailboxSettings.ReadWrite Mail.ReadWrite.Shared Mail.Send.Shared", true)
			}
			f := newOutlookSMTPFixture(t, scopes, func() (models.SendResult, bool, error) { return models.SendSuccess, true, nil })
			f.sharedStatus = tc.status
			if _, err := f.db.SyncSharedMailboxes(ctx, "acc", []string{box}, false, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := f.db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "sales", AccountID: "acc", RemoteID: box + "/Sent", ProviderRemoteID: box + ":s", Name: "Sent", Role: "custom", SharedMailbox: box, SharedRole: "sent", Selectable: true}}); err != nil {
				t.Fatal(err)
			}
			// A personal copy with the same RFC Message-ID must not receive the
			// delegated provider ID, body or attachments.
			if err := f.db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "mine", AccountID: "acc", RemoteID: "Sent", ProviderRemoteID: "s", Name: "Sent", Role: "sent", Selectable: true}}); err != nil {
				t.Fatal(err)
			}
			if err := f.db.UpsertSyncMessages(ctx, []storage.SyncMessage{{AccountID: "acc", FolderID: "mine", MessageID: "<lunch@example.com>", Subject: "Personal"}}); err != nil {
				t.Fatal(err)
			}
			send := f.sendFrom(t, box)
			f.h.runDueOutgoingSends(ctx)
			var copies int
			if err := f.db.Read().QueryRow(`SELECT COUNT(*) FROM message_folder_state WHERE folder_id='sales'`).Scan(&copies); err != nil {
				t.Fatal(err)
			}
			if tc.copies > 0 {
				var linked int
				if err := f.db.Read().QueryRow(`SELECT COUNT(*) FROM messages m JOIN message_folder_state s ON s.message_id=m.id
                    WHERE (s.folder_id='sales' AND s.remote_message_id='sales@example.com:sent' AND m.raw_path!='')
                       OR (s.folder_id='mine' AND COALESCE(s.remote_message_id,'')='' AND COALESCE(m.raw_path,'')='')`).Scan(&linked); err != nil || linked != 2 {
					t.Errorf("Sent message linked to wrong mailbox: %d %v", linked, err)
				}
			}
			if send.Status != tc.wantStatus || len(f.smtpCalls) != 0 || f.graphSends != 0 || f.sharedSends != tc.sends || copies != tc.copies {
				t.Fatalf("status=%s (%s), SMTP=%d personal=%d delegated=%d copies=%d", send.Status, send.LastError, len(f.smtpCalls), f.graphSends, f.sharedSends, copies)
			}
		})
	}
}

func TestOutlookSharedSenderLookupRetries(t *testing.T) {
	f := newOutlookSMTPFixture(t, testGraphMailScopes, func() (models.SendResult, bool, error) {
		t.Fatal("unexpected SMTP")
		return models.SendFailed, false, nil
	})
	// The account and the shared mailbox are readable, but the query checking
	// sender history fails. No provider submission has been attempted.
	if _, err := f.db.Write().Exec("ALTER TABLE shared_mailbox_identities RENAME TO unavailable_identities"); err != nil {
		t.Fatal(err)
	}
	send := f.sendFrom(t, "sales@example.com")
	if send.Status != storage.OutgoingSendPending || f.graphSends != 0 || f.sharedSends != 0 {
		t.Errorf("lookup failure: %s (%s)", send.Status, send.LastError)
	}
}
