package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/providers"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/store"
)

const testDraftMacros = `{"text":"13-ab-cd","items":[{"kind":"name","at":3,"length":4},{"kind":"date","at":7,"length":6}]}`

// A draft opens with the macros it was saved with, also after its copy at
// the provider was read back, and none of that is in the copy.
func TestDraftKeepsItsMacros(t *testing.T) {
	for _, provider := range []string{providers.ProviderIMAP, providers.ProviderGmail, providers.ProviderOutlook, providers.ProviderJMAP} {
		t.Run(provider, func(t *testing.T) {
			f := newProviderDrafts(t, provider)
			form := url.Values{
				"account_id": {"victim-account"}, "draft_id": {"<lunch@example.com>"}, "to": {"alex@example.com"}, "subject": {"Lunch"},
				"body": {"Hi Alex Dec 28"}, "html_body": {"<p>Hi Alex Dec 28</p>"}, "compose_format": {"html"}, "compose_macros": {testDraftMacros},
			}
			f.save(t, form)
			if provider != providers.ProviderIMAP {
				f.readBack(t, "Lunch", time.Date(2026, 3, 2, 9, 30, 15, 0, time.UTC))
			}
			draft := openTestDraft(t, f.h, f.db, "Lunch")
			if draft["compose_macros"] != testDraftMacros || draft["scheduled_for"] != "" {
				t.Errorf("draft opened with macros %v, scheduled for %q", draft["compose_macros"], draft["scheduled_for"])
			}
			f.mu.Lock()
			for id, raw := range f.copies {
				if strings.Contains(string(raw), "macro") || strings.Contains(string(raw), "13-ab-cd") {
					t.Errorf("copy %s at the provider mentions macros:\n%s", id, raw)
				}
			}
			f.mu.Unlock()

			// A draft saved without macros has none, also not the earlier ones.
			form.Set("draft_version", fmt.Sprint(draft["draft_version"]))
			form.Del("compose_macros")
			f.save(t, form)
			if draft := openTestDraft(t, f.h, f.db, "Lunch"); draft["compose_macros"] != "" {
				t.Errorf("draft kept macros %v", draft["compose_macros"])
			}
		})
	}
}

// With per-user storage, each save puts the draft's files in a folder of
// their own, and the macros go with them. A draft waiting as a scheduled
// message says when it goes out, so its date shows that day.
func TestUserDraftKeepsItsMacros(t *testing.T) {
	f := newUserContactPushFixture(t, "carddav", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	id := f.accounts["alice"].ID
	setTestAccountType(t, f.h, "alice", id, "jmap")
	if err := f.h.userAccounts.UpdateAccount(t.Context(), "alice", id, &models.CreateAccountRequest{
		Provider: "jmap", JMAPSessionURL: "https://mail.example.test/.well-known/jmap", Username: "alice@example.com", Password: "secret",
	}); err != nil {
		t.Fatal(err)
	}
	ctx := auth.ContextWithUser(t.Context(), &auth.User{ID: "alice"})
	err := f.h.userAccounts.WithUser(ctx, "alice", func(local *config.AccountStore, db *storage.DB) error {
		h := &Handler{db: db, accountStore: local, blobStore: store.NewBlobStore(t.TempDir()), syncer: mail.NewSyncOrchestrator(db, nil, nil, nil)}
		if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: "drafts", AccountID: id, RemoteID: "mb-drafts", Name: "Drafts", Role: "drafts", Selectable: true}}); err != nil {
			return err
		}
		form := url.Values{"account_id": {id}, "draft_id": {"<lunch@example.com>"}, "to": {"sam@example.test"}, "subject": {"Lunch"}, "body": {"Hi Alex Dec 28"}, "compose_macros": {testDraftMacros}}
		save := func() composeDraftSaveResult {
			t.Helper()
			r := httptest.NewRequest(http.MethodPost, "/compose/draft", strings.NewReader(form.Encode())).WithContext(ctx)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			saved, failure := h.saveUserComposeDraft(ctx, r)
			if failure != nil {
				t.Fatalf("save draft: %+v", failure)
			}
			return saved
		}
		saved := save()
		if got := h.draftMacros(ctx, saved.MessageID); got != testDraftMacros {
			t.Errorf("macros = %q", got)
		}
		if got := h.draftScheduledFor(ctx, saved.MessageID); got != "" {
			t.Errorf("draft that isn't scheduled goes out %q", got)
		}
		msg, err := h.outgoingMessageFromDraft(ctx, saved.MessageID)
		if err != nil {
			return err
		}
		sendAt := time.Date(2030, 1, 4, 9, 30, 0, 0, time.UTC)
		if _, err := h.queueOutgoingMessage(ctx, id, saved.MessageID, saved.DraftID, msg, sendAt, true); err != nil {
			return err
		}
		if got := h.draftScheduledFor(ctx, saved.MessageID); got != "2030-01-04T09:30:00Z" {
			t.Errorf("scheduled draft goes out %q", got)
		}
		form.Del("compose_macros")
		if got := h.draftMacros(ctx, save().MessageID); got != "" {
			t.Errorf("draft kept macros %q", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Only what the compose window writes is kept with a draft.
func TestComposeMacrosFromForm(t *testing.T) {
	read := func(value string) (string, error) {
		r := httptest.NewRequest(http.MethodPost, "/compose/draft", strings.NewReader(url.Values{"compose_macros": {value}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		data, err := composeMacrosFromForm(r)
		return string(data), err
	}
	// A mail link with the address macro in it, such as a signature's.
	const testLink = `{"text":"0-1-2","items":[],"links":[{"at":1,"href":"mailto:{{my-address}}?subject=Lunch"}]}`
	// Any message with a signature says which part it is.
	const testSignature = `{"text":"0-1-2","items":[],"signature":{"at":2,"length":0,"id":"club","source":"auto","edited":true}}`
	// A reply knows who wrote the message it answers, with no macro yet.
	const testOriginal = `{"text":"0-1-2","items":[],"original":{"name":"","address":"kim@example.com"}}`
	// Who the message goes to, however many, and its subject.
	const testFields = `{"text":"0-1-2","items":[{"kind":"to","at":0,"length":90000},{"kind":"cc","at":90000,"length":3},{"kind":"subject","at":90003,"length":5}]}`
	// A date can have a format of its own.
	const testDates = `{"text":"0-1-2","items":[{"kind":"date_long","at":0,"length":9},{"kind":"date+%d.%m.%Y %H:%M","at":9,"length":15}]}`
	for value, want := range map[string]string{"": "", " ": "", testDraftMacros: testDraftMacros, testFields: testFields, testOriginal: testOriginal, testDates: testDates, `{"text":"0-1-2","items":[]}`: "", testLink: testLink, testSignature: testSignature} {
		if got, err := read(value); err != nil || got != want {
			t.Errorf("%q = %q, %v", value, got, err)
		}
	}
	many := strings.Repeat(`{"kind":"date","at":0,"length":0},`, composeMacrosMaxItems+1)
	for _, value := range []string{
		`x`, `[]`, `{"items":[{"kind":"name","at":0,"length":4}]}`,
		testDraftMacros + testDraftMacros,
		`{"text":"a","items":[{"kind":"bcc","at":0,"length":4}]}`,
		`{"text":"a","items":[{"kind":"date+","at":0,"length":4}]}`,
		`{"text":"a","items":[{"kind":"date+` + strings.Repeat("x", 101) + `","at":0,"length":4}]}`,
		`{"text":"a","items":[{"kind":"name","at":-1,"length":4}]}`,
		`{"text":"a","items":[{"kind":"to","at":0,"length":9000000000}]}`,
		`{"text":"a","items":[{"kind":"name","at":0,"length":0}]}`,
		`{"text":"a","items":[{"kind":"name","at":5,"length":4},{"kind":"date","at":8,"length":2}]}`,
		`{"text":"a","items":[],"html":"<b>"}`,
		`{"text":"a","items":[],"original":{"name":"","address":""}}`,
		`{"text":"a","items":[],"signature":{"at":-1,"length":4,"id":"club","source":"auto"}}`,
		`{"text":"a","items":[],"signature":{"at":0,"length":4,"id":"club","source":"other"}}`,
		`{"text":"a","items":[],"links":[{"at":0,"href":"https://example.com/{{my-address}}"}]}`,
		`{"text":"a","items":[],"links":[{"at":0,"href":"mailto:alex@example.com"}]}`,
		`{"text":"a","items":[],"links":[{"at":1,"href":"mailto:{{my-address}}"},{"at":1,"href":"mailto:{{my-address}}"}]}`,
		`{"text":"` + strings.Repeat("a", 65) + `","items":[]}`,
		`{"text":"a","items":[` + strings.TrimSuffix(many, ",") + `]}`,
		`{"text":"a","items":[]` + strings.Repeat(" ", composeMacrosMaxBytes) + `}`,
	} {
		if got, err := read(value); err == nil {
			t.Errorf("%.80q was taken as %q", value, got)
		}
	}
}

// A form with a broken macros field is refused before anything is saved.
func TestDraftWithBrokenMacrosIsRefused(t *testing.T) {
	h, db := newDraftTestHandler(t)
	rec := httptest.NewRecorder()
	h.handleComposeDraft(rec, composeIdentityRequest(t, "/compose/draft", url.Values{
		"account_id": {"victim-account"}, "subject": {"Lunch"}, "body": {"Hi"}, "compose_macros": {`{"text":"a","items":[{"kind":"bcc","at":0,"length":2}]}`},
	}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	var drafts int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM messages WHERE subject = 'Lunch'`).Scan(&drafts); err != nil || drafts != 0 {
		t.Fatalf("drafts = %d, %v", drafts, err)
	}
}
