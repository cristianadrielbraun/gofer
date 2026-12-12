package views

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/buildinfo"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// A value is amber from 80 % of its limit and red from 95 %; without a
// limit it has no level.
func TestAdminSystemLevel(t *testing.T) {
	for _, tc := range []struct {
		value, limit int
		want         string
	}{
		{0, 16, adminSystemLevelOK}, {12, 16, adminSystemLevelOK}, {79, 100, adminSystemLevelOK},
		{80, 100, adminSystemLevelWarning}, {13, 16, adminSystemLevelWarning}, {94, 100, adminSystemLevelWarning},
		{95, 100, adminSystemLevelDanger}, {16, 16, adminSystemLevelDanger}, {20, 16, adminSystemLevelDanger},
		{5, 0, adminSystemLevelOK},
	} {
		if got := adminSystemLevel(tc.value, tc.limit); got != tc.want {
			t.Errorf("%d of %d = %q, want %q", tc.value, tc.limit, got, tc.want)
		}
	}
}

// The page colors what's close to its limit and says which setting to
// raise, names the servers holding Gofer back, adds up storage, and checks
// for updates at the console's own address.
func TestAdminSystemHealthPage(t *testing.T) {
	until := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	data := AdminSystemHealthData{
		ReadAt:           until.Add(-time.Hour),
		Health:           storage.UserHealthSummary{People: 12, NotChecked: 2, Accounts: 30, AccountsFailing: 3, PeopleFailing: 2, OutgoingFailed: 1, PeopleOutgoingFailing: 1, DBBytes: 3 << 20, FileBytes: 5 << 20},
		UsersFailingHref: "/admin/users?attention=sync_failing",
		Capacity: &AdminSystemCapacity{Started: true, Workers: 16, WorkersBusy: 13, Waiting: 4, PerServerLimit: 8,
			SyncServers: []AdminSystemServer{{Host: "imap.example.test", Busy: 8, Waiting: 3}, {Host: "imap.example.org", Busy: 1}},
			IdleHeld:    10, IdleLimit: 1024, IdlePerServerLimit: 256},
		LoginCooldowns: []AdminSystemCooldown{{Host: "imap.example.net", Mailboxes: 2, Until: until}},
		GmailPaused:    1, GmailPausedUntil: until,
		OperationsHref: AdminOperationsPath,
		Storage:        AdminSystemStorage{SystemDatabaseBytes: 2 << 20, SystemDatabase: "/srv/gofer/gofer.db", PeopleDatabases: "/srv/gofer/gofer.db.users", MessageFiles: "/srv/gofer/blobs", SchemaVersion: 161},
		Build:          buildinfo.Info{Version: "v1.2.3", GoVersion: "go1.27.1"},
	}
	html := renderForTest(t, func(out *bytes.Buffer) error { return AdminSystemHealthPage(data).Render(context.Background(), out) })
	html = strings.Join(strings.Fields(html), " ")
	for _, want := range []string{
		`data-admin-system-health-meter="sync" data-admin-system-health-level="warning"`, "13 of 16 busy", "raise GOFER_SYNC_MAX_CONCURRENT",
		`data-admin-system-health-meter="idle" data-admin-system-health-level=""`,
		`data-admin-system-health-level="danger"`, "imap.example.test", "8 of 8 syncs, 3 waiting", "raise GOFER_SYNC_MAX_PER_SERVER",
		`data-admin-system-health-cooldown="imap.example.net"`, "2 mailboxes wait until",
		"data-admin-system-health-gmail", "1 mailbox waits until",
		`href="/admin/users?attention=sync_failing"`, "3 accounts, 2 people", "2 not checked yet",
		`data-admin-system-health-total>10 MB</span>`, "One database per person", "Schema version 161",
		`hx-post="` + AdminSystemHealthUpdateCheckPath + `"`, "v1.2.3",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("the page is missing %s", want)
		}
	}
	if strings.Contains(html, "raise GOFER_IDLE_MAX") {
		t.Error("the page asks to raise a limit nowhere near")
	}

	// Personal mode: no background work card, one database, and nothing
	// holding Gofer back.
	data.Capacity, data.LoginCooldowns, data.GmailPaused, data.Storage.PeopleDatabases = nil, nil, 0, ""
	html = renderForTest(t, func(out *bytes.Buffer) error { return AdminSystemHealthPage(data).Render(context.Background(), out) })
	for _, want := range []string{"No mail server is holding Gofer back.", "One database for everyone"} {
		if !strings.Contains(html, want) {
			t.Errorf("the personal page is missing %s", want)
		}
	}
	if strings.Contains(html, "data-admin-system-health-meter") {
		t.Error("the personal page shows background work limits")
	}
}
