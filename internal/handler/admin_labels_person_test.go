package handler

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// Labels in the console reads one person's data at a time: with nobody
// chosen it opens no store, so it answers with a store gone, and choosing
// that person reads theirs and can't.
func TestAdminLabelsReadsOnePerson(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	var path string
	if err := f.h.withUserDB(t.Context(), "alice", func(db *storage.DB) error { path = db.Path(); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.h.userStorage.ReadUserDiagnostics(t.Context(), storage.DiagnosticsActor{ID: "administrator", AuthVersion: 1}, "bob", storage.UserDiagnosticsContacts); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	response := f.request(views.AdminLabelsPath)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "data-admin-labels-choose") {
		t.Fatalf("Labels with nobody chosen = %d without asking for a person", response.Code)
	}
	if response := f.request(views.AdminLabelsPath + "?user_id=alice"); response.Code != http.StatusInternalServerError {
		t.Errorf("Labels for a person whose store is gone = %d", response.Code)
	}
	if response := f.request(views.AdminLabelsPath + "?user_id=bob"); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `id="admin-labels-accounts"`) {
		t.Errorf("Labels for one person = %d without their accounts", response.Code)
	}
}
