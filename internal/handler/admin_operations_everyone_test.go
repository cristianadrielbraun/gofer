package handler

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/storage"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// With each person in their own store, Operations for everyone comes from
// the health snapshots and opens no store: it still answers with a store
// gone, while choosing that person reads theirs and can't.
func TestAdminOperationsEveryoneReadsSnapshots(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if err := f.system.SaveUserHealth(t.Context(), []storage.UserHealth{{UserID: "alice", MailOpsFailed: 2, MailOpsPending: 3, OutgoingFailed: 1}}); err != nil {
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

	response := f.request(views.AdminOperationsPath)
	body := strings.Join(strings.Fields(response.Body.String()), " ")
	if response.Code != http.StatusOK {
		t.Fatalf("Operations for everyone = %d", response.Code)
	}
	for _, want := range []string{
		"data-admin-diagnostics-bar", "Choose a person to read theirs now.", `data-admin-diagnostics-person="alice"`, `href="` + views.AdminOperationsPath + `?user_id=alice"`, "Alice.Current",
		"2 need attention", "1 not sent", `id="admin-ops-retention"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("Operations for everyone is missing %s", want)
		}
	}
	if strings.Contains(body, "data-admin-ops-origins") {
		t.Error("Operations for everyone shows one store's detail")
	}
	if response := f.request(views.AdminOperationsPath + "?user_id=alice"); response.Code != http.StatusInternalServerError {
		t.Errorf("Operations for a person whose store is gone = %d", response.Code)
	}
	if response := f.request(views.AdminOperationsPath + "?user_id=bob"); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "data-admin-ops-origins") {
		t.Errorf("Operations for one person = %d without their detail", response.Code)
	}
}
