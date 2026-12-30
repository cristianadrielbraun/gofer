package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	stdmail "net/mail"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mailauth"
	"github.com/cristianadrielbraun/gofer/internal/storage"
	gomail "github.com/emersion/go-message/mail"
)

type providerDraftFixtureEntry struct {
	ID, MessageID, InternetID, Revision string
	// Key is the X-Gofer-Draft-Key header Gmail keeps, and Saved is when
	// the draft was last saved, which Gmail searches by date.
	Key   string
	Saved time.Time
	Raw   []byte
}

func (a *providerActionAPI) serveDraftLocked(w http.ResponseWriter, r *http.Request, owner string, wire []byte, payload map[string]json.RawMessage) bool {
	base := "/users/me/drafts"
	if a.provider == "outlook" {
		base = "/me/messages"
		for _, box := range []string{"sales@example.com", "help@example.com"} {
			if path, ok := strings.CutPrefix(r.URL.Path, "/users/"+box+"/"); ok {
				owner += "/" + box
				r = r.Clone(r.Context())
				r.URL.Path = "/me/" + path
				break
			}
		}
	}
	creating := r.Method == "POST" && r.URL.Path == base
	updating := a.provider == "gmail" && r.Method == "PUT" && strings.HasPrefix(r.URL.Path, base+"/")
	if creating || updating {
		if a.draftStatus != 0 {
			http.Error(w, "synthetic draft rejection", a.draftStatus)
			return true
		}
		var raw []byte
		var err error
		if a.provider == "gmail" {
			var msg struct{ Raw string }
			_ = json.Unmarshal(payload["message"], &msg)
			raw, err = base64.RawURLEncoding.DecodeString(msg.Raw)
		} else {
			raw, err = base64.StdEncoding.DecodeString(string(wire))
			if r.Header.Get("Content-Type") != "text/plain" {
				http.Error(w, "wrong draft MIME type", 400)
				return true
			}
		}
		mime, parseErr := stdmail.ReadMessage(bytes.NewReader(raw))
		if err != nil || parseErr != nil || mime.Header.Get("Message-ID") == "" || mime.Header.Get("X-Gofer-Draft-Revision") == "" {
			http.Error(w, "invalid draft MIME", 400)
			return true
		}
		if a.drafts == nil {
			a.drafts = map[string]map[string]providerDraftFixtureEntry{}
			a.draftCreates = map[string]int{}
			a.draftVersions = map[string]int{}
		}
		if a.drafts[owner] == nil {
			a.drafts[owner] = map[string]providerDraftFixtureEntry{}
		}
		id := strings.TrimPrefix(r.URL.Path, base+"/")
		if creating {
			a.draftCreates[owner]++
			id = fmt.Sprintf("draft-%d", a.draftCreates[owner])
		}
		if updating && a.drafts[owner][id].ID == "" {
			http.NotFound(w, r)
			return true
		}
		a.draftVersions[owner]++
		messageID := id
		if a.provider == "gmail" {
			messageID = fmt.Sprintf("draft-message-%d", a.draftVersions[owner])
		}
		d := providerDraftFixtureEntry{ID: id, MessageID: messageID, InternetID: mime.Header.Get("Message-ID"), Revision: mime.Header.Get("X-Gofer-Draft-Revision"), Key: mime.Header.Get("X-Gofer-Draft-Key"), Saved: time.Now(), Raw: raw}
		if a.provider == "gmail" {
			// Gmail replaces the Message-ID of a draft uploaded through its API
			// and keeps the other headers.
			d.InternetID = fmt.Sprintf("<gmail-%d@mail.gmail.test>", a.draftVersions[owner])
		}
		a.drafts[owner][id] = d
		if a.loseDraftAck {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return true
		}
		if a.badDraftReply {
			_, _ = fmt.Fprint(w, `{`)
			return true
		}
		a.replyDraftLocked(w, d)
		return true
	}
	if r.Method == "GET" && (r.URL.Path == "/users/me/drafts" || r.URL.Path == "/me/mailFolders/drafts/messages") {
		q := r.URL.Query().Get("q")
		internetID, byID := strings.CutPrefix(q, "rfc822msgid:")
		var after, before int64
		if !byID {
			// Any other listing is read as a search by that Message-ID, as before.
			if _, err := fmt.Sscanf(q, "after:%d before:%d", &after, &before); err != nil {
				internetID, byID = q, true
			}
		}
		key := "drafts"
		if a.provider == "outlook" {
			key, byID = "value", true
			internetID = strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(r.URL.Query().Get("$filter"), "internetMessageId eq '"), "' and isDraft eq true"), "''", "'")
		}
		ids := []map[string]string{}
		for _, d := range a.drafts[owner] {
			if a.hideDrafts {
				continue
			}
			if (byID && d.InternetID == internetID) || (!byID && d.Saved.Unix() >= after && d.Saved.Unix() < before) {
				ids = append(ids, map[string]string{"id": d.ID})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{key: ids})
		return true
	}
	id := strings.TrimPrefix(r.URL.Path, base+"/")
	d := a.drafts[owner][id]
	if !strings.HasPrefix(r.URL.Path, base+"/") || (a.provider == "outlook" && d.ID == "" && !strings.HasPrefix(id, "draft-")) {
		return false
	}
	if d.ID == "" {
		http.NotFound(w, r)
		return true
	}
	if r.Method == "GET" {
		a.replyDraftLocked(w, d)
		return true
	}
	if r.Method == "DELETE" {
		if a.deleteDraftStatus != 0 {
			http.Error(w, "synthetic draft delete rejection", a.deleteDraftStatus)
			return true
		}
		delete(a.drafts[owner], id)
		w.WriteHeader(204)
		return true
	}
	return false
}

func (a *providerActionAPI) replyDraftLocked(w http.ResponseWriter, d providerDraftFixtureEntry) {
	headers := []map[string]string{{"name": "Message-ID", "value": d.InternetID}, {"name": "X-Gofer-Draft-Revision", "value": d.Revision}}
	if d.Key != "" {
		headers = append(headers, map[string]string{"name": "X-Gofer-Draft-Key", "value": d.Key})
	}
	if a.provider == "gmail" {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": d.ID, "message": map[string]any{"id": d.MessageID, "payload": map[string]any{"headers": headers}}})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"id": d.ID, "internetMessageId": d.InternetID, "isDraft": true, "internetMessageHeaders": headers})
}

func newProviderDraftFixture(t *testing.T, provider string) (*Fixture, *providerActionAPI) {
	t.Helper()
	f, api := newProviderSendFixture(t, provider)
	for _, owner := range []string{"alice", "bob"} {
		if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
			_, err := db.Write().Exec(`INSERT INTO folders(id,account_id,remote_id,provider_remote_id,name,role) VALUES(?,?,?,?,?,'drafts')`, f.accounts[owner].ID+"-drafts", f.accounts[owner].ID, "DRAFT", "DRAFT", "Drafts")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return f, api
}

func (a *providerActionAPI) draftCount(owner string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.drafts[owner])
}

func (f *Fixture) saveProviderDraft(t *testing.T, owner, key, body string) int64 {
	t.Helper()
	f.compose(t, owner, "/compose/draft", url.Values{"account_id": {f.accounts[owner].ID}, "draft_id": {key}, "to": {"to@mail.test"}, "bcc": {"hidden@mail.test"}, "subject": {owner + " private draft"}, "body": {body}})
	var id int64
	if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
		var err error
		id, err = db.GetMessageLocalIDByInternetIDInternal(t.Context(), f.accounts[owner].ID, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f *Fixture) pendingProviderDrafts(t *testing.T, owner string) int {
	t.Helper()
	var n int
	if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
		return db.Read().QueryRow(`SELECT count(*) FROM gofer_provider_draft_operations`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestUserProviderDraftHTTPIsolationEditAndDiscard(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			key := "<overlapping-draft@mail.test>"
			api.blockOwner = "alice"
			alice := f.saveProviderDraft(t, "alice", key, "first alice")
			awaitIMAP(t, api.entered)
			bob := f.saveProviderDraft(t, "bob", key, "private bob")
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "bob") == 0 })
			if alice != bob {
				t.Fatal("local draft IDs did not overlap")
			}
			f.saveProviderDraft(t, "alice", key, "newest alice")
			if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				_, err := db.UpsertProviderSyncMessages(t.Context(), []storage.ProviderSyncMessage{{AccountID: f.accounts["alice"].ID, FolderID: f.accounts["alice"].ID + "-drafts", ProviderMessageID: "older-provider-id", InternetMessageID: key, Subject: "stale remote subject", IsDraft: true}})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			api.unblock()
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
			if api.draftCount("alice") != 1 || api.draftCount("bob") != 1 {
				t.Fatal("replacement duplicated a draft")
			}
			api.mu.Lock()
			entries := make([]providerDraftFixtureEntry, 0, len(api.drafts["alice"]))
			for _, d := range api.drafts["alice"] {
				entries = append(entries, d)
			}
			api.mu.Unlock()
			for _, d := range entries {
				if !bytes.Contains(d.Raw, []byte("newest alice")) || !bytes.Contains(d.Raw, []byte("hidden@mail.test")) {
					t.Fatal("newer draft MIME/Bcc lost")
				}
			}
			for _, owner := range []string{"alice", "bob"} {
				rec := f.request(owner, "GET", fmt.Sprintf("/api/drafts/%d", alice), "")
				if rec.Code != 200 || !strings.Contains(rec.Body.String(), owner+" private draft") {
					t.Fatalf("owned draft read: %d %s", rec.Code, rec.Body.String())
				}
			}
			if rec := f.request("bob", "POST", "/compose/draft/discard", url.Values{"account_id": {f.accounts["alice"].ID}, "draft_id": {key}}.Encode()); rec.Code != 404 {
				t.Fatal("foreign discard accepted")
			}
			if rec := f.request("alice", "DELETE", fmt.Sprintf("/api/drafts/%d", alice), ""); rec.Code != 200 {
				t.Fatalf("discard: %d %s", rec.Code, rec.Body.String())
			}
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 && api.draftCount("alice") == 0 })
			if api.draftCount("bob") != 1 {
				t.Fatal("discard crossed owner boundary")
			}
		})
	}
}

func TestUserProviderDraftLostCreateAckReconcilesWithoutDuplicate(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			api.loseDraftAck = true
			f.saveProviderDraft(t, "alice", "<lost-draft@mail.test>", "uncertain first")
			waitUserIMAP(t, func() bool { return api.draftCount("alice") == 1 })
			if err := f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID); err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				return db.Read().QueryRow(`SELECT id FROM gofer_provider_draft_operations WHERE account_id=?`, f.accounts["alice"].ID).Scan(&id)
			}); err != nil {
				t.Fatal(err)
			}
			if response := f.request("alice", "POST", fmt.Sprintf("/api/mail-operations/provider_draft:%d/retry", id), ""); response.Code != 200 {
				t.Fatal("owned draft reconciliation retry", response.Code, response.Body.String())
			}
			if err := f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID); err != nil {
				t.Fatal(err)
			}
			if f.pendingProviderDrafts(t, "alice") != 0 {
				t.Fatal("acknowledged draft was not reconciled")
			}
			api.mu.Lock()
			n := api.draftCreates["alice"]
			api.mu.Unlock()
			if n != 1 {
				t.Fatal("lost acknowledgment caused another POST")
			}
		})
	}
}

func TestUserProviderDraftScheduledEditSendAndCleanup(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			at := time.Now().UTC().Add(time.Hour).Truncate(5 * time.Minute)
			form := url.Values{"account_id": {f.accounts["alice"].ID}, "draft_id": {"<scheduled-provider@mail.test>"}, "to": {"to@mail.test"}, "subject": {"scheduled provider"}, "body": {"original scheduled"}, "schedule_timezone": {"UTC"}, "schedule_date": {at.Format("2006-01-02")}, "schedule_hour": {at.Format("15")}, "schedule_minute": {at.Format("04")}}
			f.compose(t, "alice", "/compose/schedule", form)
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
			var send storage.OutgoingSend
			load := func() {
				t.Helper()
				if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
					id, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), f.accounts["alice"].ID, form.Get("draft_id"))
					if err != nil {
						return err
					}
					send, err = db.GetOutgoingSendByMessageID(t.Context(), id)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			load()
			var original map[string]any
			_ = json.Unmarshal(send.MessageJSON, &original)
			form.Set("body", "updated scheduled")
			f.compose(t, "alice", "/compose/draft", form)
			load()
			var updated map[string]any
			_ = json.Unmarshal(send.MessageJSON, &updated)
			if updated["message_id"] != original["message_id"] || updated["text_body"] != "updated scheduled" {
				t.Fatal("waiting provider send snapshot was not refreshed")
			}
			if api.acceptedCount("alice") != 0 {
				t.Fatal("provider schedule sent early")
			}
			if rec := f.request("alice", "POST", "/api/outgoing-sends/"+send.ID+"/retry-now", ""); rec.Code != 200 {
				t.Fatalf("retry now: %d %s", rec.Code, rec.Body.String())
			}
			waitUserIMAP(t, func() bool {
				_, copy, _ := f.providerSendStatus(t, "alice", send.ID)
				return copy == "complete" && f.pendingProviderDrafts(t, "alice") == 0
			})
			if api.acceptedCount("alice") != 1 || api.draftCount("alice") != 0 {
				t.Fatal("delivery did not remove the matching remote draft")
			}
			if rec := f.request("alice", "GET", fmt.Sprintf("/api/drafts/%d", send.MessageID), ""); rec.Code != 404 {
				t.Fatal("matching delivered draft remains visible")
			}
		})
	}
}

func (f *Fixture) providerDraftsDue(t *testing.T, owner string) {
	t.Helper()
	if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
		_, err := db.Write().Exec(`UPDATE gofer_provider_draft_operations SET next_attempt_at=CURRENT_TIMESTAMP`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUserProviderDraftCandidateSurvivesPublicationFailure(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				_, err := db.Write().Exec(`CREATE TRIGGER reject_provider_draft_completion BEFORE DELETE ON gofer_provider_draft_operations BEGIN SELECT RAISE(ABORT,'injected completion failure'); END`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			f.saveProviderDraft(t, "alice", "<publication-failure@mail.test>", "confirmed remote MIME")
			waitUserIMAP(t, func() bool {
				var n int
				if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
					return db.Read().QueryRow(`SELECT count(*) FROM gofer_provider_draft_operations WHERE status='ambiguous' AND candidate_id!='' AND length(mime_data)>0`).Scan(&n)
				}); err != nil {
					t.Fatal(err)
				}
				return n == 1
			})
			if api.draftCount("alice") != 1 {
				t.Fatal("remote revision not retained")
			}
			if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				_, err := db.Write().Exec(`DROP TRIGGER reject_provider_draft_completion`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			f.saveProviderDraft(t, "bob", "<eviction@mail.test>", "evict Alice's store")
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "bob") == 0 })
			f.providerDraftsDue(t, "alice")
			if err := f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID); err != nil {
				t.Fatal(err)
			}
			api.mu.Lock()
			n := api.draftCreates["alice"]
			api.mu.Unlock()
			if f.pendingProviderDrafts(t, "alice") != 0 || n != 1 {
				t.Fatal("cache eviction/publication failure created another remote draft")
			}
		})
	}
}

func TestUserProviderDraftGraphReplacementRetainsCandidateUntilOldDelete(t *testing.T) {
	f, api := newProviderDraftFixture(t, "outlook")
	key := "<replace-graph@mail.test>"
	f.saveProviderDraft(t, "alice", key, "first")
	waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
	api.mu.Lock()
	api.deleteDraftStatus = 503
	api.mu.Unlock()
	f.saveProviderDraft(t, "alice", key, "replacement")
	waitUserIMAP(t, func() bool { return api.draftCount("alice") == 2 })
	// Wait for the serialized pass so changing the fixture cannot race its response.
	_ = f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID)
	api.mu.Lock()
	api.deleteDraftStatus = 0
	api.mu.Unlock()
	f.providerDraftsDue(t, "alice")
	if err := f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	created := api.draftCreates["alice"]
	api.mu.Unlock()
	if f.pendingProviderDrafts(t, "alice") != 0 || api.draftCount("alice") != 1 || created != 2 {
		t.Fatal("old deletion retry recreated replacement")
	}
}

func TestUserProviderDraftDiscardDuringCreateKeepsCleanup(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			api.blockOwner = "alice"
			id := f.saveProviderDraft(t, "alice", "<discard-in-flight@mail.test>", "discarded MIME")
			awaitIMAP(t, api.entered)
			if rec := f.request("alice", "DELETE", fmt.Sprintf("/api/drafts/%d", id), ""); rec.Code != 200 {
				t.Fatalf("discard: %d %s", rec.Code, rec.Body.String())
			}
			api.unblock()
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 && api.draftCount("alice") == 0 })
			if rec := f.request("alice", "GET", fmt.Sprintf("/api/drafts/%d", id), ""); rec.Code != 404 {
				t.Fatal("late create restored discarded draft")
			}
		})
	}
}

func TestUserProviderDraftEditDuringSendPreservesNewerDraft(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			key := "<edit-during-send@mail.test>"
			id := f.saveProviderDraft(t, "alice", key, "original body")
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
			api.mu.Lock()
			api.blockOwner = "alice"
			api.mu.Unlock()
			result := f.compose(t, "alice", "/compose", url.Values{"account_id": {f.accounts["alice"].ID}, "draft_id": {key}, "to": {"to@mail.test"}, "bcc": {"hidden@mail.test"}, "subject": {"alice private draft"}, "body": {"original body"}})
			awaitIMAP(t, api.entered)
			f.saveProviderDraft(t, "alice", key, "newer unsent body")
			api.unblock()
			waitUserIMAP(t, func() bool {
				_, copy, _ := f.providerSendStatus(t, "alice", result["send_id"].(string))
				return copy == "complete" && f.pendingProviderDrafts(t, "alice") == 0
			})
			if rec := f.request("alice", "GET", fmt.Sprintf("/api/drafts/%d", id), ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "newer unsent body") {
				t.Fatalf("newer draft lost: %d %s", rec.Code, rec.Body.String())
			}
			if api.draftCount("alice") != 1 || api.acceptedCount("alice") != 1 {
				t.Fatal("newer remote draft removed or delivery duplicated")
			}
		})
	}
}

func TestUserProviderDraftBacklogBeyondBoundedPass(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			api.blockOwner = "alice"
			f.saveProviderDraft(t, "alice", "<backlog-0@mail.test>", "first")
			awaitIMAP(t, api.entered)
			for i := 1; i < 12; i++ {
				f.saveProviderDraft(t, "alice", fmt.Sprintf("<backlog-%d@mail.test>", i), "queued body")
			}
			f.saveProviderDraft(t, "bob", "<other-owner@mail.test>", "independent")
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "bob") == 0 })
			if _, err := f.system.Write().Exec(`INSERT INTO gofer_account_poll_schedule(account_id,next_due_ms) SELECT account_id,9999999999999 FROM gofer_account_directory WHERE account_id!=? ON CONFLICT(account_id) DO UPDATE SET next_due_ms=excluded.next_due_ms`, f.accounts["alice"].ID); err != nil {
				t.Fatal(err)
			}
			if err := f.imap.Start(mail.UserIMAPBackgroundOptions{PollInterval: 24 * time.Hour, ScanInterval: 20 * time.Millisecond, DisableIDLE: true}); err != nil {
				t.Fatal(err)
			}
			api.unblock()
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
			if api.draftCount("alice") != 12 || api.draftCount("bob") != 1 {
				t.Fatal("bounded passes lost or duplicated drafts")
			}
		})
	}
}

func TestUserProviderDraftNormalTextSendRemovesMatchingDraft(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			key := "<normal-text-draft@mail.test>"
			id := f.saveProviderDraft(t, "alice", key, "same <text> & body")
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
			result := f.compose(t, "alice", "/compose", url.Values{"account_id": {f.accounts["alice"].ID}, "draft_id": {key}, "to": {"to@mail.test"}, "bcc": {"hidden@mail.test"}, "subject": {"alice private draft"}, "body": {"same <text> & body"}})
			waitUserIMAP(t, func() bool {
				_, copy, _ := f.providerSendStatus(t, "alice", result["send_id"].(string))
				return copy == "complete" && f.pendingProviderDrafts(t, "alice") == 0
			})
			if rec := f.request("alice", "GET", fmt.Sprintf("/api/drafts/%d", id), ""); rec.Code != 404 || api.draftCount("alice") != 0 {
				t.Fatalf("unchanged sent draft retained: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestUserProviderDraftInvisibleUncertainCreateWaitsForRevision(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			api.badDraftReply = true
			key := "<hidden-uncertain@mail.test>"
			f.saveProviderDraft(t, "alice", key, "older revision")
			waitUserIMAP(t, func() bool {
				var n int
				if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
					return db.Read().QueryRow(`SELECT count(*) FROM gofer_provider_draft_operations WHERE create_attempted=1 AND status='ambiguous'`).Scan(&n)
				}); err != nil {
					t.Fatal(err)
				}
				return n == 1
			})
			api.mu.Lock()
			api.hideDrafts = true
			api.badDraftReply = false
			api.mu.Unlock()
			f.saveProviderDraft(t, "alice", key, "newer revision")
			f.providerDraftsDue(t, "alice")
			// Saving also wakes the account worker. It may consume this due
			// attempt before manual Sync acquires the gate, so inspect the
			// durable result rather than requiring that particular call to fail.
			_ = f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID)
			waitUserIMAP(t, func() bool {
				var n int
				if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
					return db.Read().QueryRow(`SELECT count(*) FROM gofer_provider_draft_operations WHERE create_attempted=1 AND status='ambiguous' AND attempt_count>=2`).Scan(&n)
				}); err != nil {
					t.Fatal(err)
				}
				return n == 1
			})
			api.mu.Lock()
			created := api.draftCreates["alice"]
			api.hideDrafts = false
			api.mu.Unlock()
			if created != 1 || f.pendingProviderDrafts(t, "alice") != 2 {
				t.Fatal("uncertain create was repeated or newer revision overwritten")
			}
			f.providerDraftsDue(t, "alice")
			if err := f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID); err != nil {
				t.Fatal(err)
			}
			if f.pendingProviderDrafts(t, "alice") != 0 || api.draftCount("alice") != 1 {
				t.Fatal("visible revision did not release later edit")
			}
		})
	}
}

func TestUserProviderDraftReceivedIdentityIsPreservedDuringReplacement(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			key := "<received-provider-draft@mail.test>"
			messageID := "legacy-draft"
			if provider == "gmail" {
				messageID = "legacy-message"
			}
			api.mu.Lock()
			api.drafts = map[string]map[string]providerDraftFixtureEntry{"alice": {"legacy-draft": {ID: "legacy-draft", MessageID: messageID, InternetID: key}}, "bob": {}}
			api.draftCreates = map[string]int{}
			api.draftVersions = map[string]int{"alice": 1}
			api.mu.Unlock()
			if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				_, err := db.UpsertProviderSyncMessages(t.Context(), []storage.ProviderSyncMessage{{AccountID: f.accounts["alice"].ID, FolderID: f.accounts["alice"].ID + "-drafts", ProviderMessageID: messageID, InternetMessageID: key, Subject: "received draft", IsDraft: true}})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			id := f.saveProviderDraft(t, "alice", key, "edited received body")
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
			api.mu.Lock()
			created := api.draftCreates["alice"]
			_, legacy := api.drafts["alice"]["legacy-draft"]
			api.mu.Unlock()
			if provider == "gmail" && (created != 0 || !legacy) {
				t.Fatal("Gmail received draft container was not reused")
			}
			if provider == "outlook" && (created != 1 || legacy) {
				t.Fatal("Graph received draft was not safely replaced")
			}
			if api.draftCount("alice") != 1 {
				t.Fatal("received draft replacement duplicated remote content")
			}
			if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				var remote string
				if err := db.Read().QueryRow(`SELECT COALESCE(MAX(remote_message_id), '') FROM message_folder_state WHERE message_id = ?`, id).Scan(&remote); err != nil {
					return err
				}
				if remote == messageID {
					return fmt.Errorf("replacement kept stale message identity")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUserProviderDraftCooldownAndAccountDeletion(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			api.throttle = true
			f.saveProviderDraft(t, "alice", "<cooldown-draft@mail.test>", "waiting")
			waitUserIMAP(t, func() bool {
				until, err := f.routing.ProviderRetryUntil(t.Context(), "alice", f.accounts["alice"].ID)
				if err != nil {
					t.Fatal(err)
				}
				return until.After(time.Now())
			})
			api.mu.Lock()
			api.throttle = false
			api.mu.Unlock()
			if err := f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID); err == nil {
				t.Fatal("manual sync bypassed durable provider cooldown")
			}
			if api.draftCount("alice") != 0 {
				t.Fatal("manual sync bypassed durable provider cooldown")
			}
			if _, err := f.system.Write().Exec(`UPDATE gofer_account_provider_retry SET retry_until_ms=0 WHERE account_id=?`, f.accounts["alice"].ID); err != nil {
				t.Fatal(err)
			}
			f.providerDraftsDue(t, "alice")
			if err := f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID); err != nil {
				t.Fatal(err)
			}
			if api.draftCount("alice") != 1 {
				t.Fatal("expired cooldown did not permit draft synchronization")
			}
			api.mu.Lock()
			api.blockOwner = "alice"
			api.mu.Unlock()
			f.saveProviderDraft(t, "alice", "<deleting-draft@mail.test>", "will be canceled")
			awaitIMAP(t, api.entered)
			if err := f.accountStore.DeleteAccount(t.Context(), "alice", f.accounts["alice"].ID, f.imap.Cleanup); err != nil {
				t.Fatal(err)
			}
			if api.draftCount("alice") != 1 {
				t.Fatal("deleting account accepted the blocked creation")
			}
			f.saveProviderDraft(t, "bob", "<remaining-owner@mail.test>", "continues independently")
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "bob") == 0 })
		})
	}
}

func TestUserProviderDraftAttachmentsRemainOwnedAndImmutable(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			api.blockOwner = "alice"
			key := "<owned-attachment@mail.test>"
			for _, owner := range []string{"alice", "bob"} {
				id, _, err := f.blobs.StoreComposeAttachment(t.Context(), owner, "private.txt", strings.NewReader(owner+" private bytes"))
				if err != nil {
					t.Fatal(err)
				}
				form := url.Values{"account_id": {f.accounts[owner].ID}, "draft_id": {key}, "to": {"to@mail.test"}, "body": {owner + " body"}, "attachment_id": {id}, "attachment_filename": {"private.txt"}, "attachment_content_type": {"text/plain"}}
				f.compose(t, owner, "/compose/draft", form)
				if owner == "alice" {
					awaitIMAP(t, api.entered)
					foreign := url.Values{"account_id": {f.accounts["bob"].ID}, "draft_id": {key}, "attachment_id": {id}, "attachment_filename": {"private.txt"}, "attachment_content_type": {"text/plain"}}
					if rec := f.request("bob", "POST", "/compose/draft", foreign.Encode()); rec.Code != 404 {
						t.Fatalf("foreign provider draft attachment accepted: %d %s", rec.Code, rec.Body.String())
					}
				}
				// Delivery must use the published immutable version even after
				// the original compose upload has been removed.
				if err := f.blobs.DeleteComposeAttachment(owner, id); err != nil {
					t.Fatal(err)
				}
			}
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "bob") == 0 })
			api.unblock()
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
			for _, owner := range []string{"alice", "bob"} {
				api.mu.Lock()
				var raw []byte
				for _, d := range api.drafts[owner] {
					raw = append([]byte(nil), d.Raw...)
				}
				api.mu.Unlock()
				reader, err := gomail.CreateReader(bytes.NewReader(raw))
				if err != nil {
					t.Fatal(err)
				}
				defer reader.Close()
				attachments := 0
				for {
					part, err := reader.NextPart()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					if header, ok := part.Header.(*gomail.AttachmentHeader); ok {
						name, err := header.Filename()
						data, readErr := io.ReadAll(part.Body)
						if err != nil || readErr != nil || name != "private.txt" || string(data) != owner+" private bytes" {
							t.Fatalf("wrong owned remote attachment: %q %q %v %v", name, data, err, readErr)
						}
						attachments++
					}
				}
				if attachments != 1 {
					t.Fatalf("remote attachments=%d", attachments)
				}
				if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
					id, err := db.GetMessageLocalIDByInternetIDInternal(t.Context(), f.accounts[owner].ID, key)
					if err != nil {
						return err
					}
					email, err := db.GetEmailByIDInternal(t.Context(), fmt.Sprint(id))
					if err != nil {
						return err
					}
					if len(email.Attachments) != 1 {
						return fmt.Errorf("local attachments=%d", len(email.Attachments))
					}
					data, err := os.ReadFile(email.Attachments[0].StoragePath)
					if err != nil || string(data) != owner+" private bytes" {
						return fmt.Errorf("wrong owned local attachment: %q %v", data, err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestUserProviderDraftMailboxChangeRejectsLateAcceptance(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			api.blockOwner = "alice"
			id := f.saveProviderDraft(t, "alice", "<old-mailbox@mail.test>", "old mailbox draft")
			awaitIMAP(t, api.entered)
			if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				_, err := db.Write().Exec(`UPDATE accounts SET provider_account_id='replacement-subject' WHERE id=?`, f.accounts["alice"].ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			api.unblock()
			waitUserIMAP(t, func() bool { return api.draftCount("alice") == 1 })
			// Wait for the old gated session and verify its accepted response
			// cannot be published into the replacement mailbox's local rows.
			if err := f.imap.Sync(t.Context(), "alice", f.accounts["alice"].ID); err != nil {
				t.Fatal(err)
			}
			if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				var bound, candidates int
				if err := db.Read().QueryRow(`SELECT count(DISTINCT message_id) FROM message_folder_state WHERE message_id=? AND COALESCE(remote_message_id,'')!=''`, id).Scan(&bound); err != nil {
					return err
				}
				if err := db.Read().QueryRow(`SELECT count(*) FROM gofer_provider_draft_operations WHERE candidate_id!=''`).Scan(&candidates); err != nil {
					return err
				}
				if bound != 0 || candidates != 0 {
					return fmt.Errorf("old mailbox result published: bound=%d candidates=%d", bound, candidates)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			f.saveProviderDraft(t, "bob", "<independent-mailbox@mail.test>", "continues independently")
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "bob") == 0 })
		})
	}
}

// A Gmail draft Gofer saved before it tagged drafts with X-Gofer-Draft-Key
// carries only Gmail's replacement Message-ID. Sending it must still delete it
// from Gmail rather than leave the cleanup retrying forever.
func TestUserProviderDraftGmailUntaggedDraftIsRemovedAfterSend(t *testing.T) {
	f, api := newProviderDraftFixture(t, "gmail")
	key := "<untagged-draft@mail.test>"
	f.saveProviderDraft(t, "alice", key, "Lunch on Friday?")
	waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
	api.mu.Lock()
	for id, d := range api.drafts["alice"] {
		d.Key = ""
		api.drafts["alice"][id] = d
	}
	api.mu.Unlock()
	result := f.compose(t, "alice", "/compose", url.Values{"account_id": {f.accounts["alice"].ID}, "draft_id": {key}, "to": {"to@mail.test"}, "bcc": {"hidden@mail.test"}, "subject": {"alice private draft"}, "body": {"Lunch on Friday?"}})
	waitUserIMAP(t, func() bool {
		_, copy, _ := f.providerSendStatus(t, "alice", result["send_id"].(string))
		return copy == "complete" && f.pendingProviderDrafts(t, "alice") == 0
	})
	if api.draftCount("alice") != 0 {
		t.Fatal("sent draft was left in Gmail")
	}
}

// Sync drops the stored body of a draft the provider reports as changed,
// which Outlook does for Gofer's own uploads. Sending the draft unchanged must
// still remove it, here and from the provider.
func TestUserProviderDraftSendRemovesDraftWhoseBodySyncDropped(t *testing.T) {
	for _, provider := range []string{"gmail", "outlook"} {
		t.Run(provider, func(t *testing.T) {
			f, api := newProviderDraftFixture(t, provider)
			key := "<synced-draft@mail.test>"
			id := f.saveProviderDraft(t, "alice", key, "Lunch on Friday?")
			waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
			if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
				var remote string
				if err := db.Read().QueryRow(`SELECT remote_message_id FROM message_folder_state WHERE message_id=?`, id).Scan(&remote); err != nil {
					return err
				}
				if _, err := db.UpsertProviderSyncMessages(t.Context(), []storage.ProviderSyncMessage{{AccountID: f.accounts["alice"].ID, FolderID: f.accounts["alice"].ID + "-drafts", ProviderMessageID: remote, InternetMessageID: key, Subject: "alice private draft", IsDraft: true, DateReceived: time.Now().UTC().Truncate(time.Second)}}); err != nil {
					return err
				}
				var dropped bool
				if err := db.Read().QueryRow(`SELECT body_text_path IS NULL AND body_html_path IS NULL FROM messages WHERE id=?`, id).Scan(&dropped); err != nil {
					return err
				}
				if !dropped {
					return fmt.Errorf("sync kept the draft body, so this test checks nothing")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			result := f.compose(t, "alice", "/compose", url.Values{"account_id": {f.accounts["alice"].ID}, "draft_id": {key}, "to": {"to@mail.test"}, "bcc": {"hidden@mail.test"}, "subject": {"alice private draft"}, "body": {"Lunch on Friday?"}})
			waitUserIMAP(t, func() bool {
				_, copy, _ := f.providerSendStatus(t, "alice", result["send_id"].(string))
				return copy == "complete" && f.pendingProviderDrafts(t, "alice") == 0
			})
			if rec := f.request("alice", "GET", fmt.Sprintf("/api/drafts/%d", id), ""); rec.Code != 404 || api.draftCount("alice") != 0 {
				t.Fatalf("sent draft kept after sync dropped its body: %d, %d left in %s", rec.Code, api.draftCount("alice"), provider)
			}
		})
	}
}

// newOutlookSharedDraftFixture has two shared mailboxes with a Drafts folder,
// and returns the identity made for each.
func newOutlookSharedDraftFixture(t *testing.T) (*Fixture, *providerActionAPI, map[string]string) {
	t.Helper()
	f, api := newProviderDraftFixture(t, "outlook")
	ctx := t.Context()
	account := f.accounts["alice"].ID
	expires := time.Now().Add(time.Hour)
	scopes := mailauth.MicrosoftGrantScopes(userOutlookHTTPScopes+" Mail.ReadWrite.Shared Mail.Send.Shared", true)
	if err := f.credentials.UpsertForUser(ctx, "alice", account, "microsoft", "same-subject", "alice-access", "alice-refresh", "Bearer", &expires, scopes); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	if err := f.routing.WithUser(ctx, "alice", func(db *storage.DB) error {
		if err := db.SetSetting(ctx, "alice", "ui_settings", `{"shared_mailboxes_auto_identities":"true"}`); err != nil {
			return err
		}
		if _, err := db.Write().Exec("UPDATE accounts SET email_sync_enabled=1 WHERE id=?", account); err != nil {
			return err
		}
		for _, box := range []string{"sales@example.com", "help@example.com"} {
			if err := db.AddOutlookMailbox(ctx, account, "same-subject", box); err != nil {
				return err
			}
			if err := db.UpsertFolders(ctx, []storage.UpsertFolderInput{{ID: box, AccountID: account, RemoteID: box + "/Drafts", ProviderRemoteID: box + ":DRAFT", Name: "Drafts", Role: "custom", SharedMailbox: box, SharedRole: "drafts", Selectable: true}}); err != nil {
				return err
			}
			var identity string
			if err := db.Read().QueryRow("SELECT identity_id FROM shared_mailbox_identities WHERE account_id=? AND mailbox_email=?", account, box).Scan(&identity); err != nil {
				return err
			}
			ids[box] = identity
		}
		_, err := db.Write().Exec("UPDATE accounts SET email_sync_enabled=0 WHERE id=?", account)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return f, api, ids
}

func TestUserOutlookSharedMoveScheduledDraft(t *testing.T) {
	f, api, ids := newOutlookSharedDraftFixture(t)
	ctx := t.Context()
	account := f.accounts["alice"].ID
	const sales = "sales@example.com"
	const help = "help@example.com"
	at := time.Now().Add(time.Hour).UTC().Truncate(5 * time.Minute)
	form := url.Values{"account_id": {account}, "draft_id": {"<switch@example.com>"}, "body": {"Lunch"}, "subject": {"Plans"}, "to": {"alex@example.com"}, "schedule_at": {at.Format(time.RFC3339)}}
	f.compose(t, "alice", "/compose/schedule", form)
	waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
	var sendID string
	for _, box := range []string{sales, help, ""} {
		if box == help {
			// Opening Custom From clears the menu's identity before an
			// address has been supplied. It must not change a waiting send.
			form.Del("identity_id")
			form.Set("from_changed", "true")
			for _, active := range []string{"1", ""} {
				form.Set("one_time_from", active)
				for _, path := range []string{"/compose/draft", "/compose/schedule", "/compose"} {
					if rec := f.request("alice", http.MethodPost, path, form.Encode()); rec.Code != http.StatusBadRequest {
						t.Fatalf("incomplete sender at %s returned HTTP %d", path, rec.Code)
					}
				}
			}
			form.Del("one_time_from")
			if err := f.routing.WithUser(ctx, "alice", func(db *storage.DB) error {
				var ok bool
				err := db.Read().QueryRow(`SELECT EXISTS(SELECT 1 FROM outgoing_sends o JOIN messages m ON m.id=o.message_id
					WHERE o.id=? AND o.status='pending' AND o.envelope_from=? AND m.graph_mailbox=? AND o.is_scheduled=1)`, sendID, sales, sales).Scan(&ok)
				if err != nil || !ok {
					return fmt.Errorf("scheduled sender changed: %v", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		form.Set("identity_id", ids[box])
		form.Set("from_changed", "true")
		if box == "" {
			form.Set("from_changed", "account")
		}
		if box == help {
			// A provider operation in flight may refuse a move temporarily.
			// It is safe to retry the same editor once that operation ends.
			if err := f.routing.WithUser(ctx, "alice", func(db *storage.DB) error {
				_, err := db.Write().Exec(`INSERT INTO gofer_provider_draft_operations(account_id,draft_key,kind,status)
					VALUES(?,?,'upsert','syncing')`, account, form.Get("draft_id"))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if rec := f.request("alice", http.MethodPost, "/compose/draft", form.Encode()); rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("temporary refusal returned HTTP %d", rec.Code)
			}
			if err := f.routing.WithUser(ctx, "alice", func(db *storage.DB) error {
				_, err := db.Write().Exec("DELETE FROM gofer_provider_draft_operations WHERE account_id=? AND draft_key=? AND status='syncing'", account, form.Get("draft_id"))
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		f.compose(t, "alice", "/compose/draft", form)
		waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
		if err := f.routing.WithUser(ctx, "alice", func(db *storage.DB) error {
			var id, from, mailbox string
			var total int
			if err := db.Read().QueryRow(`SELECT o.id,o.envelope_from,m.graph_mailbox,COUNT(*) OVER() FROM outgoing_sends o JOIN messages m ON m.id=o.message_id WHERE o.status='pending'`).Scan(&id, &from, &mailbox, &total); err != nil {
				return err
			}
			if total != 1 || (sendID != "" && id != sendID) || mailbox != box || (box != "" && from != box) {
				return fmt.Errorf("queue changed on switch to %q: %s %s %d", box, from, mailbox, total)
			}
			sendID = id
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, b := range []string{"", sales, help} {
			owner := "alice"
			if b != "" {
				owner += "/" + b
			}
			if n := api.draftCount(owner); (b == box && n != 1) || (b != box && n != 0) {
				t.Fatalf("after switch to %q, %d drafts in %q", box, n, b)
			}
		}
		if api.acceptedCount("alice") != 0 {
			t.Fatal("scheduled draft sent early")
		}
	}
}

// A draft whose From moves it out of a shared mailbox the user has since
// turned off is saved in its new mailbox. Gofer no longer reaches into the
// turned-off mailbox, so the old copy stays there.
func TestUserOutlookSharedMoveOutOfATurnedOffMailbox(t *testing.T) {
	f, api, ids := newOutlookSharedDraftFixture(t)
	ctx := t.Context()
	account := f.accounts["alice"].ID
	const sales = "sales@example.com"
	const help = "help@example.com"
	form := url.Values{"account_id": {account}, "draft_id": {"<switch-off@example.com>"}, "body": {"Lunch"}, "subject": {"Plans"}, "to": {"alex@example.com"}, "identity_id": {ids[sales]}}
	f.compose(t, "alice", "/compose/draft", form)
	waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
	if n := api.draftCount("alice/" + sales); n != 1 {
		t.Fatalf("%d drafts in the first mailbox", n)
	}
	// The move waits on Outlook, and meanwhile the mailbox is turned off.
	api.mu.Lock()
	api.throttle = true
	api.mu.Unlock()
	form.Set("identity_id", ids[help])
	form.Set("from_changed", "true")
	f.compose(t, "alice", "/compose/draft", form)
	waitUserIMAP(t, func() bool {
		// Claiming the operation increments the counter before the request.
		// Keep the fake throttled until the worker has recorded the failure.
		var failed bool
		if err := f.routing.WithUser(ctx, "alice", func(db *storage.DB) error {
			return db.Read().QueryRow(`SELECT EXISTS(SELECT 1 FROM gofer_provider_draft_operations WHERE attempt_count>0 AND status IN ('failed','ambiguous'))`).Scan(&failed)
		}); err != nil {
			t.Fatal(err)
		}
		return failed
	})
	api.mu.Lock()
	api.throttle = false
	api.mu.Unlock()
	if err := f.routing.WithUser(ctx, "alice", func(db *storage.DB) error {
		if err := db.SetSharedMailboxEnabled(ctx, account, sales, false); err != nil {
			return err
		}
		if err := db.SetOutlookMailboxStale(ctx, account, help, false, time.Time{}); err != nil {
			return err
		}
		_, err := db.Write().Exec(`UPDATE gofer_provider_draft_operations SET next_attempt_at=CURRENT_TIMESTAMP`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.system.Write().Exec(`UPDATE gofer_account_provider_retry SET retry_until_ms=0 WHERE account_id=?`, account); err != nil {
		t.Fatal(err)
	}
	if err := f.imap.Sync(ctx, "alice", account); err != nil {
		t.Fatal(err)
	}
	waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
	if n := api.draftCount("alice/" + help); n != 1 {
		t.Fatalf("%d drafts in the new mailbox", n)
	}
	if n := api.draftCount("alice/" + sales); n != 1 {
		t.Fatalf("%d drafts left in the turned-off mailbox", n)
	}
}

// Changing From and pressing Send right away saves the draft in its new
// mailbox first. It is removed there after sending, whatever was changed last,
// and a window behind another one's save doesn't move the draft.
func TestUserOutlookSharedFromChangeAndDraftVersions(t *testing.T) {
	f, api, ids := newOutlookSharedDraftFixture(t)
	const sales = "sales@example.com"
	account := f.accounts["alice"].ID
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		return db.UpsertFolders(t.Context(), []storage.UpsertFolderInput{{ID: "sales-sent", AccountID: account, RemoteID: sales + "/Sent Items", ProviderRemoteID: sales + ":SENT", Name: "Sent Items", Role: "custom", SharedMailbox: sales, SharedRole: "sent", Selectable: true}})
	}); err != nil {
		t.Fatal(err)
	}
	counts := func(personal, shared int) {
		t.Helper()
		waitUserIMAP(t, func() bool { return f.pendingProviderDrafts(t, "alice") == 0 })
		if a, b := api.draftCount("alice"), api.draftCount("alice/"+sales); a != personal || b != shared {
			t.Fatalf("%d personal and %d shared drafts, want %d and %d", a, b, personal, shared)
		}
	}
	form := url.Values{"account_id": {account}, "draft_id": {"<versions@example.com>"}, "to": {"alex@example.com"}, "subject": {"Lunch"}, "body": {"Noon?"}}
	older, _ := f.compose(t, "alice", "/compose/draft", form)["draft_version"].(string)
	form.Set("body", "Dinner instead?")
	newer, _ := f.compose(t, "alice", "/compose/draft", form)["draft_version"].(string)
	counts(1, 0)

	form.Set("identity_id", ids[sales])
	form.Set("from_changed", "true")
	form.Set("body", "Noon?")
	form.Set("draft_version", older)
	form.Set("schedule_at", time.Now().Add(time.Hour).UTC().Truncate(5*time.Minute).Format(time.RFC3339))
	for _, path := range []string{"/compose/draft", "/compose/schedule", "/compose"} {
		if rec := f.request("alice", http.MethodPost, path, form.Encode()); rec.Code != http.StatusConflict {
			t.Fatalf("%s from a window that is behind: %d %s", path, rec.Code, rec.Body)
		}
	}
	counts(1, 0)
	if api.acceptedCount("alice") != 0 {
		t.Fatal("sent from a window that is behind")
	}

	form.Set("draft_version", newer)
	form.Set("subject", "Dinner")
	result := f.compose(t, "alice", "/compose", form)
	waitUserIMAP(t, func() bool {
		_, copy, _ := f.providerSendStatus(t, "alice", result["send_id"].(string))
		return copy == "complete"
	})
	counts(0, 0)
	if api.acceptedCount("alice") != 1 {
		t.Fatalf("sent %d messages", api.acceptedCount("alice"))
	}
}
