package handler

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cristianadrielbraun/gofer/internal/authz"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/views"
)

// The System health page sums the people's health snapshots, sizes the
// system database, and is for administrators who look after the whole
// server: Operator and Auditor see it, Help desk and administrators limited
// to some groups don't.
func TestAdminSystemHealthPage(t *testing.T) {
	f := newOwnedAdminDiagnosticFixture(t)
	if _, err := f.system.Write().Exec(`INSERT INTO user_health(user_id,collected_at,accounts,accounts_failing,refused_mailboxes,outgoing_failed,db_bytes,file_bytes) VALUES('alice',CURRENT_TIMESTAMP,2,1,0,0,1048576,2097152)`); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	database := filepath.Join(dir, "gofer.db")
	if err := os.WriteFile(database, make([]byte, 3<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	f.admin.SetStorageLocation(StorageLocation{SystemDatabase: database, PeopleDatabases: filepath.Join(dir, "users"), MessageFiles: filepath.Join(dir, "blobs")})

	response := f.request(views.AdminSystemHealthPath)
	body := strings.Join(strings.Fields(response.Body.String()), " ")
	if response.Code != http.StatusOK {
		t.Fatalf("System health = %d", response.Code)
	}
	for _, want := range []string{
		`data-admin-navigation-label="System health"`,
		"1 account, 1 person", `href="/admin/users?attention=sync_failing"`,
		`data-admin-system-health-total>6 MB</span>`, database, "One database per person",
		`hx-post="` + views.AdminSystemHealthUpdateCheckPath + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("System health is missing %s", want)
		}
	}

	for role, want := range map[authz.Role]int{authz.RoleOperator: http.StatusOK, authz.RoleAuditor: http.StatusOK, authz.RoleHelpDesk: http.StatusForbidden} {
		setAdministratorRole(t, f.system, role)
		if got := f.request(views.AdminSystemHealthPath).Code; got != want {
			t.Errorf("System health for %s = %d, want %d", role, got, want)
		}
	}
	setAdministratorRole(t, f.system, authz.RoleAuditor)
	if _, err := f.system.Write().Exec(`UPDATE admin_role_assignments SET scope = 'groups'`); err != nil {
		t.Fatal(err)
	}
	if got := f.request(views.AdminSystemHealthPath).Code; got != http.StatusForbidden {
		t.Errorf("System health for an Auditor limited to some groups = %d", got)
	}
}

// Background work carries over to the page as the sync worker counts it.
func TestAdminSystemCapacity(t *testing.T) {
	got := adminSystemCapacity(mail.UserIMAPCapacity{Started: true, Workers: 16, WorkersBusy: 3, Waiting: 2, PerServerLimit: 8,
		SyncServers: []mail.ServerLoad{{Host: "imap.example.test", Busy: 2, Waiting: 1}}, IdleHeld: 5, IdleLimit: 1024, IdlePerServerLimit: 256,
		IdleServers: []mail.ServerLoad{{Host: "imap.example.org", Busy: 5}}})
	if !got.Started || got.Workers != 16 || got.WorkersBusy != 3 || got.Waiting != 2 || got.PerServerLimit != 8 ||
		got.IdleHeld != 5 || got.IdleLimit != 1024 || got.IdlePerServerLimit != 256 ||
		len(got.SyncServers) != 1 || got.SyncServers[0] != (views.AdminSystemServer{Host: "imap.example.test", Busy: 2, Waiting: 1}) ||
		len(got.IdleServers) != 1 || got.IdleServers[0].Host != "imap.example.org" {
		t.Errorf("capacity = %+v", got)
	}
}
