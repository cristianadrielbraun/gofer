package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestGlobalLabelNativeRoutes(t *testing.T) {
	db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Write().Exec(`
		INSERT INTO users (id,username,username_normalized) VALUES ('alice','alice','alice'),('bob','bob','bob');
		INSERT INTO accounts (id,user_id,provider,email_address) VALUES ('a','alice','imap','a@example.test'),('b','alice','gmail','b@example.test');
		INSERT INTO folders (id,account_id,name,remote_id,role) VALUES ('af','a','Inbox','INBOX','inbox'),('bf','b','Inbox','INBOX','inbox');
		INSERT INTO messages (id,account_id,subject) VALUES (1,'a','One'),(2,'b','Two');
		INSERT INTO message_folder_state (message_id,folder_id) VALUES (1,'af'),(2,'bf');`); err != nil {
		t.Fatal(err)
	}
	h := &Handler{db: db}
	request := func(handler http.HandlerFunc, method, path, owner, id, body string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.SetPathValue("id", id)
		r.Header.Set("Content-Type", "application/json")
		r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: owner}))
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != want {
			t.Fatalf("%s returned %d, want %d: %s", path, w.Code, want, w.Body.String())
		}
		return w.Body.String()
	}
	targets := `"targets":[{"id":"1","folder_id":"af"},{"id":"2","folder_id":"bf"}]`
	result := request(h.handleLabelMessages, "POST", "/api/messages/label", "alice", "", `{"label_scope":"global","label":"Mixed project",`+targets+`}`, http.StatusOK)
	var saved struct {
		ID string `json:"label_id"`
	}
	if err := json.Unmarshal([]byte(result), &saved); err != nil || saved.ID == "" {
		t.Fatalf("global label result: %s %v", result, err)
	}
	html := request(h.handleLabelsDialog, "POST", "/mail/labels-dialog", "alice", "", `{`+targets+`}`, http.StatusOK)
	if !strings.Contains(html, `data-mail-label-id="`+saved.ID+`"`) || !strings.Contains(html, `data-state="all"`) {
		t.Fatal("mixed dialog did not show the same assigned global label")
	}
	request(h.handleUnlabelMessage, "POST", "/api/messages/1/unlabel", "alice", "1", `{"label_id":" ","label":"Mixed project","folder_id":"af"}`, http.StatusBadRequest)
	request(h.handleUnlabelMessage, "POST", "/api/messages/1/unlabel", "alice", "1", `{"label_id":"`+saved.ID+`","folder_id":"af"}`, http.StatusOK)
	request(h.handleLabelMessage, "POST", "/api/messages/1/label", "alice", "1", `{"label_scope":"global","label":"Mixed project","folder_id":"af"}`, http.StatusOK)
	request(h.handleChangeLabelScope, "POST", "/api/labels/scope", "bob", saved.ID, `{"scope":"account","account_id":"b"}`, http.StatusNotFound)
	request(h.handleLabelScopeDialog, "GET", "/api/labels/scope", "alice", saved.ID, "", http.StatusOK)
	request(h.handleChangeLabelScope, "POST", "/api/labels/scope", "alice", saved.ID, `{"scope":"account","account_id":"b"}`, http.StatusOK)
	labels, err := db.GetMessageLabels(t.Context(), []int64{1, 2})
	if err != nil || len(labels[1]) != 0 || len(labels[2]) != 1 || labels[2][0].ID != saved.ID || labels[2][0].AccountID != "b" {
		t.Fatalf("links after scope change: %+v %v", labels, err)
	}
	var queue int
	if err := db.Read().QueryRow(`SELECT COUNT(*) FROM label_mutation_queue`).Scan(&queue); err != nil || queue != 0 {
		t.Fatalf("global requests created provider work: %d %v", queue, err)
	}
}
