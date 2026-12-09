package handler

import (
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/storage"
)

// The Users list shows each person's mail from their health snapshot: their
// accounts, those failing to sync or refused, mail that couldn't be sent,
// and their storage. It filters and orders by them, and the export has them
// too, and the Overview counts them. Someone not checked yet says so.
func TestAdminUsersListShowsMailHealth(t *testing.T) {
	_, db, stack, sessionCookie, _ := completedSecuritySettingsStack(t)
	addBulkPeople(t, db, "active", "health-amber", "health-birch", "health-cedar", "health-dune")
	checked := time.Date(2026, time.March, 2, 9, 0, 0, 0, time.UTC)
	later := checked.Add(time.Hour)
	if err := db.SaveUserHealth(t.Context(), []storage.UserHealth{
		{UserID: "health-amber", Accounts: 2, AccountsFailing: 1, FileBytes: 5 << 10, StorageAt: &checked, CollectedAt: &checked},
		{UserID: "health-birch", Accounts: 1, RefusedMailboxes: 1, OutgoingFailed: 3, DBBytes: 10 << 10, FileBytes: 10 << 10, StorageAt: &checked, CollectedAt: &checked, CollectFailedAt: &later},
		{UserID: "health-cedar", Accounts: 3, CollectedAt: &checked},
	}); err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.AddCookie(sessionCookie)
		response := httptest.NewRecorder()
		stack.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %q", path, response.Code, response.Body.String())
		}
		return response
	}
	page := func(path string) string { return get(path).Body.String() }
	rowOf := func(body, user string) string {
		t.Helper()
		start := strings.Index(body, ">"+user+"<")
		if start < 0 {
			t.Fatalf("%s isn't listed", user)
		}
		end := strings.Index(body[start:], "</tr>")
		return body[start : start+end]
	}
	order := func(body string, users ...string) bool {
		last := -1
		for _, user := range users {
			at := strings.Index(body, ">"+user+"<")
			if at < last {
				return false
			}
			last = at
		}
		return true
	}

	all := page("/admin/users?q=health")
	for _, want := range []struct{ user, text string }{
		{"health-amber", "2 accounts"}, {"health-amber", "1 not syncing"}, {"health-amber", "5 KB"}, {"health-amber", "Checked "},
		{"health-birch", "1 account"}, {"health-birch", "1 refused"}, {"health-birch", "3 messages not sent"}, {"health-birch", "20 KB"},
		{"health-birch", "data-admin-user-mail-check-failed"},
		{"health-cedar", "3 accounts"},
		{"health-dune", "Not checked yet"},
	} {
		if !strings.Contains(rowOf(all, want.user), want.text) {
			t.Errorf("%s's row lacks %q: %s", want.user, want.text, rowOf(all, want.user))
		}
	}
	for _, unwanted := range []struct{ user, text string }{
		{"health-amber", "data-admin-user-mail-check-failed"}, {"health-amber", "data-admin-user-mail-refused"},
		{"health-cedar", "data-admin-user-mail-failing"}, {"health-cedar", " KB"},
	} {
		if strings.Contains(rowOf(all, unwanted.user), unwanted.text) {
			t.Errorf("%s's row has %q", unwanted.user, unwanted.text)
		}
	}
	if t.Failed() {
		t.FailNow()
	}

	for _, filter := range []struct {
		attention string
		keeps     string
	}{{"sync_failing", "health-amber"}, {"mail_refused", "health-birch"}, {"mail_not_sent", "health-birch"}} {
		body := page("/admin/users?q=health&attention=" + filter.attention)
		for _, user := range []string{"health-amber", "health-birch", "health-cedar", "health-dune"} {
			if listed := strings.Contains(body, ">"+user+"<"); listed != (user == filter.keeps) {
				t.Errorf("%s filter: %s listed = %v", filter.attention, user, listed)
			}
		}
	}
	if body := page("/admin/users?q=health&sort=storage"); !order(body, "health-birch", "health-amber", "health-cedar") {
		t.Error("most storage first isn't in order")
	}
	if body := page("/admin/users?q=health&sort=mail"); !order(body, "health-birch", "health-amber", "health-cedar", "health-dune") {
		t.Error("mail problems first isn't in order")
	}

	// The Overview counts the people with each problem and leads to them.
	overview := page("/admin/overview")
	for _, want := range []string{
		`data-admin-overview-item="sync_failing"`, "1 person has a mail account that isn&#39;t syncing", `href="/admin/users?attention=sync_failing"`,
		`data-admin-overview-item="mail_refused"`, "1 person has a mailbox outside the allowed mail servers", `href="/admin/users?attention=mail_refused"`,
		`data-admin-overview-item="mail_not_sent"`, "1 person has mail that couldn&#39;t be sent", `href="/admin/users?attention=mail_not_sent"`,
	} {
		if !strings.Contains(overview, want) {
			t.Fatalf("the Overview lacks %q: %s", want, overview)
		}
	}

	rows, err := csv.NewReader(strings.NewReader(get("/admin/users/export?q=health").Body.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	header := strings.Join(rows[0], ",")
	if !strings.HasSuffix(header, "mail_accounts,mail_accounts_not_syncing,mail_accounts_refused,mail_not_sent,storage_bytes,mail_checked_at") {
		t.Fatalf("export header = %s", header)
	}
	mail := map[string]string{}
	for _, row := range rows[1:] {
		mail[row[0]] = strings.Join(row[len(row)-6:], ",")
	}
	if mail["health-birch"] != "1,0,1,3,20480,2026-03-02T09:00:00Z" || mail["health-cedar"] != "3,0,0,0,,2026-03-02T09:00:00Z" || mail["health-dune"] != ",,,,," {
		t.Fatalf("export mail columns = %v", mail)
	}

	// With no problems, the Overview doesn't mention mail.
	if err := db.SaveUserHealth(t.Context(), []storage.UserHealth{
		{UserID: "health-amber", Accounts: 2, CollectedAt: &later}, {UserID: "health-birch", Accounts: 1, CollectedAt: &later},
	}); err != nil {
		t.Fatal(err)
	}
	if overview := page("/admin/overview"); strings.Contains(overview, `data-admin-overview-item="sync_failing"`) ||
		strings.Contains(overview, `data-admin-overview-item="mail_refused"`) || strings.Contains(overview, `data-admin-overview-item="mail_not_sent"`) {
		t.Fatalf("the Overview lists mail problems no one has: %s", overview)
	}
}
