package handler

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// providerDrafts is a mailbox at Gmail, Outlook or a JMAP server that keeps
// drafts. As at all three, each save makes a new copy with an ID of its own.
// An IMAP account only queues its drafts, so it needs no server.
type providerDrafts struct {
	h        *Handler
	db       *storage.DB
	provider string
	mu       sync.Mutex
	saves    int
	copies   map[string][]byte
	upload   []byte
	refuse   bool
}

func newProviderDrafts(t *testing.T, provider string) *providerDrafts {
	t.Helper()
	ctx := t.Context()
	h, db := newDraftTestHandler(t)
	f := &providerDrafts{h: h, db: db, provider: provider, copies: map[string][]byte{}}
	if provider == providers.ProviderIMAP {
		return f
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) }))
	t.Cleanup(server.Close)
	if provider == providers.ProviderJMAP {
		endpoint, err := jmap.ParseEndpoint(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.AddPlaintextTransportException(ctx, "http", endpoint.Host, endpoint.Port, "fixture"); err != nil {
			t.Fatal(err)
		}
		if err := db.AddPrivateTargetException(ctx, "http", endpoint.Host, endpoint.Port, "fixture"); err != nil {
			t.Fatal(err)
		}
		setTestAccountType(t, h, "owner", "victim-account", provider)
		if err := h.accountStore.UpdateAccount(ctx, "victim-account", &models.CreateAccountRequest{
			Provider: provider, JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "owner@example.com", Password: "secret",
		}); err != nil {
			t.Fatal(err)
		}
		return f
	}
	if _, err := db.Write().Exec(`UPDATE accounts SET provider = ?, provider_account_id = 'subject', auth_method = 'oauth2' WHERE id = 'victim-account'`, provider); err != nil {
		t.Fatal(err)
	}
	previousGmail, previousGraph := gmailAPIBaseURL, outlookGraphBaseURL
	gmailAPIBaseURL, outlookGraphBaseURL = server.URL, server.URL
	t.Cleanup(func() { gmailAPIBaseURL, outlookGraphBaseURL = previousGmail, previousGraph })
	h.mailboxAuth = mailauth.New(&mailauth.Config{}, db, testMailboxCredentialKey)
	service, scopes := providers.OAuthGoogle, "https://mail.google.com/"
	if provider == providers.ProviderOutlook {
		service, scopes = providers.OAuthMicrosoft, testGraphMailScopes+" https://graph.microsoft.com/MailboxSettings.ReadWrite"
	}
	expires := time.Now().Add(time.Hour)
	if err := h.mailboxAuth.UpsertOAuthAccount(ctx, "victim-account", service, "subject", "token", "", "Bearer", &expires, scopes); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *providerDrafts) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	save := func(raw []byte) string {
		f.saves++
		id := fmt.Sprintf("copy-%d", f.saves)
		f.copies[id] = raw
		return id
	}
	const messages = "/me/messages/"
	switch path := strings.TrimPrefix(r.URL.Path, "/users"); {
	case r.Method == http.MethodPost && f.refuse && (path == "/me/messages" || path == "/me/drafts"):
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	case r.Method == http.MethodPost && (path == "/me/messages" || path == "/me/drafts"):
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var draft struct{ Message struct{ Raw string } }
		raw, decodeErr := base64.StdEncoding.DecodeString(string(body))
		if path == "/me/drafts" {
			_ = json.Unmarshal(body, &draft)
			raw, decodeErr = base64.RawURLEncoding.DecodeString(draft.Message.Raw)
		}
		if decodeErr != nil {
			t.Error(decodeErr)
		}
		id := save(raw)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "message": map[string]string{"id": id}})
	case f.provider == providers.ProviderOutlook && r.Method == http.MethodGet && strings.HasPrefix(path, messages) && r.URL.Query().Get("$select") == "isDraft,changeKey,lastModifiedDateTime":
		id := strings.TrimPrefix(path, messages)
		if _, ok := f.copies[id]; !ok {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "isDraft": true, "changeKey": id})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, messages):
		delete(f.copies, strings.TrimPrefix(path, messages))
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodGet && r.URL.Query().Get("format") == "raw":
		_ = json.NewEncoder(w).Encode(map[string]string{"raw": base64.RawURLEncoding.EncodeToString(f.copies[strings.TrimPrefix(path, messages)])})
	case r.Method == http.MethodGet && strings.Contains(path, "/attachments/"):
		id, file, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(path, messages), "/$value"), "/attachments/")
		if f.copies[id] == nil {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, testDraftFiles[file])
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/$value"):
		_, _ = w.Write(f.copies[strings.TrimSuffix(strings.TrimPrefix(path, messages), "/$value")])
	case strings.HasPrefix(path, "/download/"):
		_, _ = w.Write(f.copies[strings.TrimPrefix(path, "/download/")])
	case path == "/.well-known/jmap":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"capabilities":    map[string]any{jmap.CapabilityCore: map[string]any{}, jmap.CapabilityMail: map[string]any{}},
			"primaryAccounts": map[string]string{jmap.CapabilityMail: "a1"},
			"apiUrl":          "/api", "uploadUrl": "/upload/{accountId}/", "downloadUrl": "/download/{blobId}", "state": "s",
		})
	case strings.HasPrefix(path, "/upload/"):
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		f.upload = raw
		_ = json.NewEncoder(w).Encode(map[string]any{"accountId": "a1", "blobId": "blob", "type": "message/rfc822", "size": 1})
	case path == "/api":
		var request struct {
			MethodCalls [][3]json.RawMessage `json:"methodCalls"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		var responses []any
		for _, call := range request.MethodCalls {
			var name, callID string
			var args struct {
				IDs     []string `json:"ids"`
				Destroy []string `json:"destroy"`
			}
			_ = json.Unmarshal(call[0], &name)
			_ = json.Unmarshal(call[1], &args)
			_ = json.Unmarshal(call[2], &callID)
			result := map[string]any{"accountId": "a1"}
			switch name {
			case "Mailbox/get":
				result["list"] = []any{map[string]any{"id": "drafts", "name": "Drafts", "role": "drafts"}}
			case "Email/import":
				result["created"] = map[string]any{"draft": map[string]string{"id": save(f.upload)}}
			case "Email/get":
				list := []any{}
				if len(args.IDs) == 1 && f.copies[args.IDs[0]] != nil {
					list = append(list, map[string]any{"id": args.IDs[0], "blobId": args.IDs[0], "size": len(f.copies[args.IDs[0]]), "messageId": []string{"lunch@example.com"}, "keywords": map[string]bool{jmap.KeywordDraft: true}})
				}
				result["list"] = list
			case "Email/set":
				for _, id := range args.Destroy {
					delete(f.copies, id)
				}
				result["destroyed"] = args.Destroy
			default:
				t.Errorf("unexpected JMAP call %s", name)
			}
			responses = append(responses, []any{name, result, callID})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": responses, "sessionState": "s"})
	default:
		t.Errorf("unexpected request %s %s", r.Method, r.URL)
		http.NotFound(w, r)
	}
}

// save saves the draft as the compose window does and keeps the version it is
// given.
func (f *providerDrafts) save(t *testing.T, form url.Values) {
	t.Helper()
	rec := httptest.NewRecorder()
	f.h.handleComposeDraft(rec, composeIdentityRequest(t, "/compose/draft", form))
	var saved map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&saved); err != nil || rec.Code != http.StatusOK || saved["draft_version"] == "" {
		t.Fatalf("save draft = %d %v, %v", rec.Code, saved, err)
	}
	form.Set("draft_version", saved["draft_version"])
}

// readBack does what a sync does with the copy the provider has: the dates
// become the provider's, and the stored body is dropped.
func (f *providerDrafts) readBack(t *testing.T, subject string, received time.Time) {
	t.Helper()
	info, err := f.db.GetDraftProviderInfoInternal(t.Context(), "victim-account", "<lunch@example.com>")
	if err != nil || info == nil || f.copies[info.ProviderMessageID] == nil {
		t.Fatalf("draft's copy at the provider = %+v, %v; it has %d", info, err, len(f.copies))
	}
	if _, err := f.db.UpsertProviderSyncMessages(t.Context(), []storage.ProviderSyncMessage{{
		AccountID: "victim-account", FolderID: "victim-drafts", ProviderMessageID: info.ProviderMessageID, InternetMessageID: "<lunch@example.com>",
		Subject: subject, FromEmail: "owner@example.com", DateSent: received, DateReceived: received, IsDraft: true, IsRead: true,
		ToRecipients: []storage.Recipient{{Email: "alex@example.com"}},
	}}); err != nil {
		t.Fatal(err)
	}
}

// Sync reads a draft back from Gmail, Outlook and JMAP servers soon after
// Gofer saved it there. It is still the draft being written, so it goes when
// the message is sent.
func TestSentDraftIsRemovedAfterSyncReadItBack(t *testing.T) {
	received := time.Date(2026, 3, 2, 9, 30, 15, 0, time.UTC)
	for _, provider := range []string{providers.ProviderGmail, providers.ProviderOutlook, providers.ProviderJMAP} {
		for _, test := range []struct {
			name string
			kept bool
			run  func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend
		}{
			{"before sending", false, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				f.readBack(t, "Lunch", received)
				form.Set("body", "Lunch at noon?")
				send, _ := queuedComposeSend(t, f.h, f.db, form)
				return send
			}},
			{"after sending", false, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				send, _ := queuedComposeSend(t, f.h, f.db, form)
				f.readBack(t, "Lunch", received)
				return send
			}},
			{"never", false, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				send, _ := queuedComposeSend(t, f.h, f.db, form)
				return send
			}},
			{"then reopened", false, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				f.readBack(t, "Lunch", received)
				draft := openTestDraft(t, f.h, f.db, "Lunch")
				if body, _ := draft["body"].(string); strings.TrimSpace(body) != "Lunch at noon?" {
					t.Fatalf("reopened draft = %v", draft)
				}
				form.Set("draft_version", draft["draft_version"].(string))
				send, _ := queuedComposeSend(t, f.h, f.db, form)
				f.readBack(t, "Lunch", received)
				return send
			}},
			{"with an identity's own server", false, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				shop, err := f.db.SaveAccountIdentityGuarded(t.Context(), "owner", models.Identity{AccountID: "victim-account", Name: "Shop", Email: "shop@example.org", SMTPHost: "smtp.example.org", SMTPPort: 587, SMTPTLSMode: "starttls", SMTPUsername: "shop-login"}, nil)
				if err != nil {
					t.Fatal(err)
				}
				form.Set("identity_id", shop.ID)
				f.save(t, form)
				f.readBack(t, "Lunch", received)
				send, _ := queuedComposeSend(t, f.h, f.db, form)
				if send.Transport != storage.OutgoingTransportSMTP {
					t.Fatalf("transport = %s", send.Transport)
				}
				return send
			}},
			{"while scheduled", false, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				send := scheduleTestDraft(t, f, form)
				f.readBack(t, "Lunch", received)
				return send
			}},
			{"while scheduled and edited", false, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				scheduleTestDraft(t, f, form)
				form.Set("body", "Lunch at one?")
				f.save(t, form)
				f.readBack(t, "Lunch", received)
				send, err := f.db.OutgoingSendForMessageInternal(t.Context(), f.localID(t))
				if err != nil || send == nil {
					t.Fatalf("scheduled send = %v, %v", send, err)
				}
				return *send
			}},
			{"never, scheduled before an upgrade", false, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				form.Set("body", "Lunch at noon?")
				send := scheduleTestDraft(t, f, form)
				var queued map[string]any
				if err := json.Unmarshal(send.MessageJSON, &queued); err != nil {
					t.Fatal(err)
				}
				version, _, _ := strings.Cut(fmt.Sprint(queued["draft_revision"]), " ")
				delete(queued, "draft_revision")
				queued["draft_version"] = version
				var err error
				if send.MessageJSON, err = json.Marshal(queued); err != nil {
					t.Fatal(err)
				}
				return send
			}},
			{"after another window saved", true, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				other := url.Values{}
				for name, values := range form {
					other[name] = values
				}
				other.Set("body", "Dinner?")
				f.save(t, other)
				f.readBack(t, "Lunch", received)
				send, _ := queuedComposeSend(t, f.h, f.db, form)
				return send
			}},
			{"before another window saved", true, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				send, _ := queuedComposeSend(t, f.h, f.db, form)
				f.readBack(t, "Lunch", received)
				other := url.Values{}
				for name, values := range form {
					other[name] = values
				}
				other.Set("body", "Dinner?")
				f.save(t, other)
				return send
			}},
			{"and edited since it was reopened", true, func(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
				f.readBack(t, "Lunch", received)
				form.Set("draft_version", openTestDraft(t, f.h, f.db, "Lunch")["draft_version"].(string))
				f.readBack(t, "Dinner", received.Add(time.Minute))
				send, _ := queuedComposeSend(t, f.h, f.db, form)
				return send
			}},
		} {
			if provider == providers.ProviderOutlook && test.name == "with an identity's own server" {
				continue // Outlook accounts send through Microsoft only.
			}
			t.Run(provider+"/"+test.name, func(t *testing.T) {
				f := newProviderDrafts(t, provider)
				form := url.Values{"account_id": {"victim-account"}, "draft_id": {"<lunch@example.com>"}, "to": {"alex@example.com"}, "subject": {"Lunch"}, "body": {"Lunch?"}, "compose_format": {"plain"}}
				f.save(t, form)
				form.Set("body", "Lunch at noon?")
				f.save(t, form)
				send := test.run(t, f, form)
				f.h.cleanupDeliveredDraft(t.Context(), send)
				var rows int
				if err := f.db.Read().QueryRow(`SELECT COUNT(*) FROM messages WHERE internet_message_id = '<lunch@example.com>'`).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				want := 0
				if test.kept {
					want = 1
				}
				if rows != want || len(f.copies) != want {
					t.Fatalf("after sending: %d drafts in Gofer and %d at the provider, want %d", rows, len(f.copies), want)
				}
			})
		}
	}
}

func (f *providerDrafts) localID(t *testing.T) int64 {
	t.Helper()
	id, err := f.db.GetMessageLocalIDByInternetIDInternal(t.Context(), "victim-account", "<lunch@example.com>")
	if err != nil || id == 0 {
		t.Fatalf("draft = %d, %v", id, err)
	}
	return id
}

func scheduleTestDraft(t *testing.T, f *providerDrafts, form url.Values) storage.OutgoingSend {
	t.Helper()
	form.Set("schedule_at", time.Now().Add(time.Hour).Truncate(time.Hour).Add(time.Hour).Format(time.RFC3339))
	rec := httptest.NewRecorder()
	f.h.handleComposeSchedule(rec, composeIdentityRequest(t, "/compose/schedule", form))
	form.Del("schedule_at")
	var scheduled map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&scheduled); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("schedule = %d %v, %v", rec.Code, scheduled, err)
	}
	send, err := f.db.GetOutgoingSend(t.Context(), scheduled["send_id"])
	if err != nil {
		t.Fatal(err)
	}
	return send
}

// A save the provider refused is only in Gofer. The window that saved before
// it doesn't know about it, so its send must not take the draft along.
func TestSentDraftStaysWithASaveTheProviderRefused(t *testing.T) {
	f := newProviderDrafts(t, providers.ProviderOutlook)
	form := url.Values{"account_id": {"victim-account"}, "draft_id": {"<lunch@example.com>"}, "to": {"alex@example.com"}, "subject": {"Lunch"}, "body": {"Lunch?"}, "compose_format": {"plain"}}
	f.save(t, form)
	f.refuse = true
	other := url.Values{"account_id": {"victim-account"}, "draft_id": {"<lunch@example.com>"}, "to": {"alex@example.com"}, "subject": {"Lunch"}, "body": {"Dinner?"}, "compose_format": {"plain"}}
	rec := httptest.NewRecorder()
	f.h.handleComposeDraft(rec, composeIdentityRequest(t, "/compose/draft", other))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("refused save = %d %s", rec.Code, rec.Body)
	}
	send, _ := queuedComposeSend(t, f.h, f.db, form)
	f.h.cleanupDeliveredDraft(t.Context(), send)
	draft, err := f.h.outgoingMessageFromDraft(t.Context(), f.localID(t))
	if err != nil || draft.TextBody != "Dinner?" {
		t.Fatalf("draft after sending = %+v, %v", draft, err)
	}
}
