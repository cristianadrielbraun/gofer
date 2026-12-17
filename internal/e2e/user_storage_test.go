package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestUserStorageHTTPPreferencesContactsAndGlobalEndpointOwnership(t *testing.T) {
	f := newUserStorageFixture(t)
	if err := f.system.SetUISettings(t.Context(), "alice", map[string]string{"theme": "central-sentinel"}); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []string{"alice", "bob"} {
		rec := f.request(owner, http.MethodGet, "/api/settings/ui?user_id=bob", "")
		var settings map[string]string
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &settings) != nil || settings["theme"] != owner {
			t.Fatalf("settings %s: %d %s", owner, rec.Code, rec.Body.String())
		}
		for _, path := range []string{"/api/contacts/search?q=private", "/api/contacts/same-contact-id/export", "/api/contacts/export"} {
			rec := f.request(owner, http.MethodGet, path, "")
			other := "alice"
			if owner == other {
				other = "bob"
			}
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), owner+"-contact@example.com") || strings.Contains(rec.Body.String(), other+"-contact@example.com") {
				t.Fatalf("contacts %s %s: %d %s", owner, path, rec.Code, rec.Body.String())
			}
		}
	}
	if rec := f.request("alice", http.MethodPatch, "/api/settings/ui", `{"theme":"changed"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	if got := f.system.GetUISettings(t.Context(), "alice")["theme"]; got != "central-sentinel" {
		t.Fatalf("local patch wrote central preferences: %s", got)
	}
	f.subscribe(t, "alice", "https://push.example/shared")
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		if err := db.SaveWebPushSubscription(t.Context(), storage.WebPushSubscription{
			Endpoint: "https://push.example/local", UserID: "alice", P256DH: "public", Auth: "private",
		}); err == nil {
			t.Error("user database accepted a central push registration")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rec := f.request("bob", http.MethodPost, "/api/push/subscription", `{"endpoint":"https://push.example/shared","keys":{"p256dh":"other","auth":"other"}}`); rec.Code != http.StatusNotFound {
		t.Fatalf("foreign endpoint claimed: %d", rec.Code)
	}
	if rec := f.request("bob", http.MethodDelete, "/api/push/subscription", `{"endpoint":"https://push.example/shared"}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Body.String())
	}
	subs, err := f.system.ListWebPushSubscriptions(t.Context(), "alice")
	if err != nil || len(subs) != 1 {
		t.Fatalf("foreign delete removed endpoint: %v %v", subs, err)
	}
	if rec := f.request("", http.MethodGet, "/api/settings/ui", ""); rec.Code == http.StatusOK {
		t.Fatal("unauthenticated user reached local store")
	}
	if _, err := f.system.Write().Exec(`UPDATE users SET status = 'disabled' WHERE id = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if rec := f.request("alice", http.MethodGet, "/api/settings/ui", ""); rec.Code == http.StatusOK {
		t.Fatal("disabled session reached local store")
	}
}

func TestUserStorageHTTPConcurrentPreferencePatchesPreserveEachUpdate(t *testing.T) {
	f := newUserStorageFixture(t)
	var wg sync.WaitGroup
	for _, key := range []string{"timezone", "theme", "notification_mode", "contacts_observed_sources", "date_format"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			body, _ := json.Marshal(map[string]string{key: "updated-" + key})
			if rec := f.request("alice", http.MethodPatch, "/api/settings/ui", string(body)); rec.Code != http.StatusOK {
				t.Errorf("patch %s: %d", key, rec.Code)
			}
		}(key)
	}
	wg.Wait()
	if err := f.routing.WithUser(t.Context(), "alice", func(db *storage.DB) error {
		settings := db.GetUISettings(t.Context(), "alice")
		for _, key := range []string{"timezone", "theme", "notification_mode", "contacts_observed_sources", "date_format"} {
			if settings[key] != "updated-"+key {
				t.Errorf("lost concurrent patch %s", key)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestUserStorageContactBackfillWorkerKeepsOwnersSeparate(t *testing.T) {
	f := newUserStorageFixture(t)
	updates := f.events.Subscribe()
	defer f.events.Unsubscribe(updates)
	for _, owner := range []string{"alice", "bob"} {
		if err := f.routing.WithUser(t.Context(), owner, func(db *storage.DB) error {
			if err := db.MergeUISettings(t.Context(), owner, map[string]string{"contacts_auto_create_observed": "true", "contacts_observed_sources": "senders"}); err != nil {
				return err
			}
			return db.UpsertSyncMessages(t.Context(), []storage.SyncMessage{{AccountID: f.accounts[owner].ID, FolderID: owner + "-inbox", RemoteUID: 1, MessageID: "<" + owner + "@example.com>", FromName: owner + " observed", FromEmail: owner + "-observed@example.com", DateSent: time.Now().UTC()}})
		}); err != nil {
			t.Fatal(err)
		}
		if rec := f.request(owner, http.MethodGet, "/api/contacts/search?q=observed", ""); rec.Code != http.StatusOK {
			t.Fatal(rec.Body.String())
		}
	}
	completed := make(map[string]bool)
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for len(completed) < 2 {
		select {
		case event := <-updates:
			if event.Type == mail.EventContactBackfill {
				if state, ok := event.Payload["backfill"].(models.ContactBackfillState); ok && !state.InProgress {
					if state.LastError != "" {
						t.Fatal(state.LastError)
					}
					completed[event.UserID] = true
				}
			}
		case <-deadline.C:
			t.Fatal("owner backfills did not finish")
		}
	}
	for _, owner := range []string{"alice", "bob"} {
		rec := f.request(owner, http.MethodGet, "/api/contacts/search?q=observed", "")
		other := "alice"
		if owner == other {
			other = "bob"
		}
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), owner+"-observed@example.com") || strings.Contains(rec.Body.String(), other+"-observed@example.com") {
			t.Fatalf("observed contacts %s: %d %s", owner, rec.Code, rec.Body.String())
		}
	}
	var centralContacts int
	if err := f.system.Read().QueryRow(`SELECT COUNT(*) FROM contact_profiles`).Scan(&centralContacts); err != nil || centralContacts != 0 {
		t.Fatalf("backfill wrote central contacts: rows=%d err=%v", centralContacts, err)
	}
}
