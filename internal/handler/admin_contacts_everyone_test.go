package handler

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// With each person in their own store, Contacts for everyone comes from the
// health snapshots and opens no store, now or later: it answers with a
// store gone and leaves out the part that follows changes, which would read
// every store. Choosing a person reads theirs and follows it.
func TestAdminContactsEveryoneReadsSnapshots(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if err := f.system.SaveUserHealth(t.Context(), []storage.UserHealth{{UserID: "alice", ContactSyncErrors: 2}}); err != nil {
		t.Fatal(err)
	}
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

	response := f.request(views.AdminContactsPath)
	body := strings.Join(strings.Fields(response.Body.String()), " ")
	if response.Code != http.StatusOK {
		t.Fatalf("Contacts for everyone = %d", response.Code)
	}
	for _, want := range []string{
		"data-admin-diagnostics-bar", "Choose a person to read theirs now.", `data-admin-diagnostics-person="alice"`,
		`href="` + views.AdminContactsPath + `?user_id=alice"`, "2 accounts not syncing", `id="admin-contacts-backfill"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Contacts for everyone is missing %s", want)
		}
	}
	for _, unwanted := range []string{"data-contact-admin", "/api/admin/contacts/status"} {
		if strings.Contains(body, unwanted) {
			t.Errorf("Contacts for everyone has %s", unwanted)
		}
	}
	if response := f.request(views.AdminContactsPath + "?user_id=alice"); response.Code != http.StatusInternalServerError {
		t.Errorf("Contacts for a person whose store is gone = %d", response.Code)
	}
	if response := f.request(views.AdminContactsPath + "?user_id=bob"); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "data-contact-admin") {
		t.Errorf("Contacts for one person = %d without following changes", response.Code)
	}
}
