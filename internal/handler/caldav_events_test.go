package handler

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/auth"
	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func TestParseCalDAVEvents(t *testing.T) {
	prague, err := time.LoadLocation("Europe/Prague")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, properties, start, end, startDate, endDate string
	}{
		{"timezone and folded text", "DTSTART;TZID=Europe/Prague:20260917T090000\nDTEND;TZID=Europe/Prague:20260917T100000\nSUMMARY:Planning\\, te\n am\\nReview", "2026-09-17T07:00:00Z", "2026-09-17T08:00:00Z", "", ""},
		{"duration", "DTSTART:20260917T090000Z\nDURATION:PT90M", "2026-09-17T09:00:00Z", "2026-09-17T10:30:00Z", "", ""},
		{"duration across DST", "DTSTART;TZID=Europe/Prague:20261024T120000\nDURATION:P2D", "2026-10-24T10:00:00Z", "2026-10-26T11:00:00Z", "", ""},
		{"floating time", "DTSTART:20260917T090000\nDTEND:20260917T100000", "2026-09-17T07:00:00Z", "2026-09-17T08:00:00Z", "", ""},
		{"instant", "DTSTART:20260917T090000Z", "2026-09-17T09:00:00Z", "2026-09-17T09:00:00Z", "", ""},
		{"exclusive all day", "DTSTART;VALUE=DATE:20260917\nDTEND;VALUE=DATE:20260920", "", "", "2026-09-17", "2026-09-20"},
		{"all day across DST", "DTSTART;VALUE=DATE:20261025", "", "", "2026-10-25", "2026-10-26"},
		{"same-day all day end", "DTSTART;VALUE=DATE:20260917\nDTEND;VALUE=DATE:20260917", "", "", "2026-09-17", "2026-09-18"},
		{"zero all day duration", "DTSTART;VALUE=DATE:20260917\nDURATION:P0D", "", "", "2026-09-17", "2026-09-18"},
		{"all day duration", "DTSTART;VALUE=DATE:20261025\nDURATION:P2D", "", "", "2026-10-25", "2026-10-27"},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := "BEGIN:VCALENDAR\nVERSION:2.0\nBEGIN:VEVENT\nUID:meeting@example.com\n" + test.properties + "\nEND:VEVENT\nEND:VCALENDAR\n"
			events, err := parseCalDAVEvents("https://dav.example/main/event.ics", `"etag-1"`, data, prague)
			if err != nil || len(events) != 1 {
				t.Fatalf("parse = %#v, %v", events, err)
			}
			event := events[0]
			if event.StartDate != test.startDate || event.EndDate != test.endDate || event.AllDay != (test.startDate != "") {
				t.Fatalf("unexpected date range: %#v", event)
			}
			if test.start != "" && (event.StartAt.Format(time.RFC3339) != test.start || event.EndAt.Format(time.RFC3339) != test.end) {
				t.Fatalf("unexpected time range: %#v", event)
			}
			if test.name == "timezone and folded text" && event.Summary != "Planning, team\nReview" {
				t.Fatalf("unfolded summary = %q", event.Summary)
			}
		})
	}
	for _, properties := range []string{
		"DTSTART:20260917T090000Z\nRRULE:FREQ=WEEKLY",
		"DTSTART:20260917T090000Z\nDTEND:20260917T080000Z",
		"DTSTART;VALUE=DATE:20260917\nDTEND:20260918T000000Z",
		"DTSTART;TZID=Unknown/Zone:20260917T090000",
	} {
		data := "BEGIN:VCALENDAR\nVERSION:2.0\nBEGIN:VEVENT\nUID:invalid@example.com\n" + properties + "\nEND:VEVENT\nEND:VCALENDAR\n"
		if _, err := parseCalDAVEvents("https://dav.example/main/invalid.ics", "", data, time.UTC); err == nil {
			t.Fatalf("accepted unsafe event data: %s", properties)
		}
	}
}

const calDAVStoredFixture = `BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:weekly@example.com
DTSTART:20260910T090000Z
DTEND:20260910T100000Z
RRULE:FREQ=WEEKLY;COUNT=3
SUMMARY:Weekly planning
ORGANIZER;CN=Organizer:mailto:organizer@example.com
ATTENDEE;CN=Person;PARTSTAT=ACCEPTED:mailto:person@example.com
END:VEVENT
BEGIN:VEVENT
UID:weekly@example.com
RECURRENCE-ID:20260924T090000Z
DTSTART:20260924T110000Z
DTEND:20260924T120000Z
SUMMARY:Moved weekly planning
END:VEVENT
BEGIN:VEVENT
UID:weekly@example.com
RECURRENCE-ID:20260910T090000Z
DTSTART:20260910T090000Z
SUMMARY:Reminder
END:VEVENT
END:VCALENDAR
`

const calDAVExpandedFixture = `BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:weekly@example.com
DTSTART:20260917T090000Z
DTEND:20260917T100000Z
SUMMARY:Weekly planning
ORGANIZER;CN=Organizer:mailto:organizer@example.com
ATTENDEE;CN=Person;PARTSTAT=ACCEPTED:mailto:person@example.com
END:VEVENT
BEGIN:VEVENT
UID:weekly@example.com
RECURRENCE-ID:20260924T090000Z
DTSTART:20260924T110000Z
DTEND:20260924T120000Z
SUMMARY:Moved weekly planning
END:VEVENT
BEGIN:VEVENT
UID:weekly@example.com
RECURRENCE-ID:20260910T090000Z
DTSTART:20260910T090000Z
SUMMARY:Reminder
END:VEVENT
END:VCALENDAR
`

func TestCalDAVReportRejectsCrossOriginRedirect(t *testing.T) {
	var foreignRequests atomic.Int32
	foreign := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		foreignRequests.Add(1)
	}))
	defer foreign.Close()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", foreign.URL+"/calendar/")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	previousTransport := davHTTPTransport
	davHTTPTransport = server.Client().Transport
	t.Cleanup(func() { davHTTPTransport = previousTransport })
	if _, err := calDAVRequest(davTestContext(t), "REPORT", server.URL+"/calendar/", "username", "password", "1", "<query/>", time.Second); err == nil {
		t.Fatal("accepted a redirect to a different origin")
	}
	if foreignRequests.Load() != 0 {
		t.Fatal("forwarded a CalDAV request to a different origin")
	}
}

func TestCalDAVCalendarRefreshPreservesCacheAndAccountScope(t *testing.T) {
	for _, reuseMailbox := range []bool{false, true} {
		t.Run(fmt.Sprintf("reuseMailbox=%t", reuseMailbox), func(t *testing.T) {
			var requests, tags, lists, responseMode atomic.Int32
			wantUsername := "calendar-login"
			if reuseMailbox {
				wantUsername = "mailbox-login"
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				username, password, ok := r.BasicAuth()
				if r.Method == "PROPFIND" && r.URL.Path == "/calendars/main/" && ok && username == wantUsername && password == "test-password" && r.Header.Get("Depth") == "0" {
					// The calendar's change tag, read before each download.
					tags.Add(1)
					w.WriteHeader(http.StatusMultiStatus)
					_, _ = fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:" xmlns:cs="http://calendarserver.org/ns/"><d:response><d:href>/calendars/main/</d:href><d:propstat><d:prop><cs:getctag>1</cs:getctag></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)
					return
				}
				if r.Method == "PROPFIND" && ok && username == wantUsername && password == "test-password" {
					// The refresh button reads the calendar list too: the
					// home lists the same two calendars.
					lists.Add(1)
					w.WriteHeader(http.StatusMultiStatus)
					if r.Header.Get("Depth") == "1" {
						calendar := func(path string) string {
							return `<d:response><d:href>` + path + `</d:href><d:propstat><d:prop><d:resourcetype><d:collection/><c:calendar/></d:resourcetype></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`
						}
						_, _ = fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">`+calendar("/calendars/main/")+calendar("/calendars/unselected/")+`</d:multistatus>`)
						return
					}
					_, _ = fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:response><d:href>%s</d:href><d:propstat><d:prop><d:current-user-principal><d:href>/principal/</d:href></d:current-user-principal><c:calendar-home-set><d:href>/calendars/</d:href></c:calendar-home-set></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, r.URL.Path)
					return
				}
				requests.Add(1)
				if r.Method != "REPORT" || r.URL.Path != "/calendars/main/" || !ok || username != wantUsername || password != "test-password" {
					t.Errorf("wrong CalDAV request or credentials: method=%s path=%s username=%s", r.Method, r.URL.Path, username)
					http.Error(w, "wrong request", http.StatusBadRequest)
					return
				}
				body, _ := io.ReadAll(r.Body)
				metadata := strings.Contains(string(body), `calendar-multiget`)
				if (!metadata && (!strings.Contains(string(body), `<c:expand start=`) || !strings.Contains(string(body), `<c:time-range start=`))) || r.Header.Get("Depth") != "1" {
					t.Errorf("missing bounded, expanded CalDAV query: %s", body)
				}
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusMultiStatus)
				switch responseMode.Load() {
				case 1:
					_, _ = fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:href>/calendars/main/weekly.ics</d:href><d:propstat><d:prop><d:getetag>missing-data</d:getetag></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)
				case 2:
					_, _ = fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:"/>`)
				default:
					data := calDAVExpandedFixture
					switch {
					case metadata && strings.Contains(string(body), `<c:prop name="UID"/>`):
						data = strings.Replace(data, "DTSTART:20260917T090000Z", "DTSTART:20260917T090000Z\nRRULE:FREQ=WEEKLY", 1)
					case metadata:
						// The stored series the expansion above is of: weekly
						// from the 10th, with the 10th and the 24th changed.
						data = calDAVStoredFixture
					}
					_, _ = fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav"><d:response><d:href>/calendars/main/weekly.ics</d:href><d:propstat><d:prop><d:getetag>"version-1"</d:getetag><c:calendar-data><![CDATA[%s]]></c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`, data)
				}
			}))
			defer server.Close()
			previousTransport := davHTTPTransport
			davHTTPTransport = server.Client().Transport
			t.Cleanup(func() { davHTTPTransport = previousTransport })
			db, err := storage.New(filepath.Join(t.TempDir(), "gofer.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if _, err := db.Write().Exec(`
				INSERT INTO users (id, username, username_normalized) VALUES ('calendar-user', 'calendar-user', 'calendar-user'), ('other-user', 'other-user', 'other-user');
				INSERT INTO accounts (id, user_id, provider, email_address, username) VALUES ('calendar-account', 'calendar-user', 'imap', 'calendar@example.com', 'mailbox-login'), ('other-account', 'other-user', 'imap', 'other@example.com', 'other-login');`); err != nil {
				t.Fatal(err)
			}
			store, err := config.NewAccountStore(db, []byte("0123456789abcdef0123456789abcdef"))
			if err != nil {
				t.Fatal(err)
			}
			if err := store.SaveCalDAVConfig(t.Context(), "calendar-user", "calendar-account", server.URL, "calendar-login", "test-password", false); err != nil {
				t.Fatal(err)
			}
			if reuseMailbox {
				if err := store.UpdateAccount(t.Context(), "calendar-account", &models.CreateAccountRequest{Password: "test-password"}); err != nil {
					t.Fatal(err)
				}
				if err := store.SaveCalDAVConfig(t.Context(), "calendar-user", "calendar-account", server.URL, "", "", true); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.ReplaceCalendarSources(t.Context(), "calendar-user", "calendar-account", "caldav", []storage.CalendarSource{
				{ID: "main-source", RemoteID: server.URL + "/calendars/main/", Name: "Main", IsSelected: true},
				{ID: "unselected-source", RemoteID: server.URL + "/calendars/unselected/", Name: "Unselected"},
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.ReplaceCalendarSources(t.Context(), "other-user", "other-account", "caldav", []storage.CalendarSource{
				{ID: "private-source", RemoteID: server.URL + "/calendars/private/", Name: "Private", IsSelected: true},
			}); err != nil {
				t.Fatal(err)
			}
			h := &Handler{db: db, accountStore: store}
			request := func(method, path string) *http.Request {
				r := httptest.NewRequest(method, path, nil)
				return r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{ID: "calendar-user", Username: "calendar-user"}))
			}
			page := httptest.NewRecorder()
			h.handleCalendar(page, request(http.MethodGet, "/calendar?month=2026-09"))
			if requests.Load() != 0 || !strings.Contains(page.Body.String(), "data-calendar-auto-sync") || !strings.Contains(page.Body.String(), "Waiting for first refresh") || strings.Contains(page.Body.String(), ">Refreshing calendars</span>") {
				t.Fatalf("Calendar did not render its cache and pending status before fetching")
			}
			refresh := func() *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				h.handleCalendarSync(rec, request(http.MethodPost, "/api/calendar/sync?month=2026-09"))
				return rec
			}
			rec := refresh()
			if rec.Code != http.StatusOK || rec.Header().Get("X-Gofer-Status") == "error" || strings.Contains(rec.Body.String(), "data-calendar-auto-sync") || !strings.Contains(rec.Body.String(), "Synced 3 events") {
				t.Fatalf("refresh status=%d header=%s body=%s", rec.Code, rec.Header().Get("X-Gofer-Status"), rec.Body.String())
			}
			start := time.Date(2026, time.September, 1, 0, 0, 0, 0, time.UTC)
			cached, err := db.ListCalendarEvents(t.Context(), "calendar-user", start, start.AddDate(0, 1, 0))
			if err != nil || len(cached) != 3 || requests.Load() != 2 || tags.Load() != 1 {
				t.Fatalf("cached events=%d requests=%d tags=%d error=%v", len(cached), requests.Load(), tags.Load(), err)
			}
			if lists.Load() == 0 {
				t.Fatal("the refresh button didn't read the calendar list")
			}
			if listed, err := db.ListSelectedCalendarSources(t.Context(), "calendar-user"); err != nil || len(listed) != 1 || listed[0].ID != "main-source" {
				t.Fatalf("reading the list changed the synced calendars: %+v, %v", listed, err)
			}
			if mark, ok := h.calendarChanges.get(storage.CalendarSource{ID: "main-source", UserID: "calendar-user"}); !ok || mark.tag != "ctag:1" {
				t.Fatalf("download not marked: %+v %v", mark, ok)
			}
			ids := map[string]bool{}
			for _, event := range cached {
				if ids[event.RemoteID] || event.SourceID != "main-source" || event.ETag != `"version-1"` || event.SeriesRemoteID != server.URL+"/calendars/main/weekly.ics" {
					t.Fatalf("invalid event identity or scope: %#v", event)
				}
				ids[event.RemoteID] = true
			}
			if err := db.FailCalendarSync(t.Context(), "other-user", "main-source", "foreign error"); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("foreign source status mutation returned %v", err)
			}
			responseMode.Store(1)
			rec = refresh()
			if rec.Header().Get("X-Gofer-Status") != "error" || !strings.Contains(rec.Body.String(), "Weekly planning") || !strings.Contains(rec.Body.String(), "Calendar refresh failed:") {
				t.Fatalf("incomplete refresh did not preserve and display cached events")
			}
			var state, lastError string
			var lastSuccess sql.NullString
			if err := db.Read().QueryRow(`SELECT state, last_error, last_success_at FROM calendar_sync_state WHERE source_id = 'main-source'`).Scan(&state, &lastError, &lastSuccess); err != nil || state != "failed" || lastError == "" || !lastSuccess.Valid {
				t.Fatalf("failed sync state=%s error=%q success=%v query=%v", state, lastError, lastSuccess, err)
			}
			responseMode.Store(2)
			rec = refresh()
			cached, err = db.ListCalendarEvents(t.Context(), "calendar-user", start, start.AddDate(0, 1, 0))
			if rec.Header().Get("X-Gofer-Status") == "error" || err != nil || len(cached) != 0 {
				t.Fatalf("empty successful snapshot did not remove absent events: events=%d error=%v", len(cached), err)
			}
			if _, err := resolveCalDAVHref(server.URL, "https://foreign.example/calendar/"); err == nil {
				t.Fatal("accepted a calendar URL on a different origin")
			}
			invalidMonth := httptest.NewRecorder()
			r := request(http.MethodPost, "/api/calendar/sync")
			r.Body = io.NopCloser(strings.NewReader(url.Values{"month": {"invalid"}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			h.handleCalendarSync(invalidMonth, r)
			if invalidMonth.Code != http.StatusBadRequest {
				t.Fatalf("invalid month status=%d", invalidMonth.Code)
			}
		})
	}
}

// cPanel's CalDAV server lists the calendar itself beside its events in a
// Depth: 1 REPORT, with no calendar data, and echoes a calendar-query's
// filter as a missing property on every response. The fake lists the
// calendar in the calendar-multiget that follows too.
func TestCalDAVSyncSkipsTheCalendarListedAmongItsEvents(t *testing.T) {
	const lunch = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\n" +
		"BEGIN:VEVENT\r\nUID:lunch\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20261205T100000Z\r\nDTEND:20261205T110000Z\r\nSUMMARY:Lunch on Friday?\r\nEND:VEVENT\r\n" +
		"END:VCALENDAR\r\n"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		filter := ""
		if strings.Contains(string(body), "calendar-query") {
			filter = `<D:propstat><D:prop><C:comp-filter/></D:prop><D:status>HTTP/1.1 404 Not Found</D:status></D:propstat>`
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		fmt.Fprint(w, `<D:multistatus xmlns:D="DAV:" xmlns:C="urn:ietf:params:xml:ns:caldav">`+
			`<D:response><D:href>/calendars/alex%40example.com/calendar</D:href>`+
			`<D:propstat><D:prop><D:getetag>"c1"</D:getetag></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>`+
			`<D:propstat><D:prop><C:calendar-data/></D:prop><D:status>HTTP/1.1 404 Not Found</D:status></D:propstat>`+filter+`</D:response>`+
			`<D:response><D:href>/calendars/alex%40example.com/calendar/lunch.ics</D:href>`+
			`<D:propstat><D:prop><D:getetag>"e1"</D:getetag><C:calendar-data>`+strings.ReplaceAll(lunch, "\r", "&#13;")+`</C:calendar-data></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>`+
			filter+`</D:response>`+
			`</D:multistatus>`)
	}))
	defer server.Close()
	prior := davHTTPTransport
	davHTTPTransport = server.Client().Transport
	defer func() { davHTTPTransport = prior }()
	source := storage.CalendarSource{ID: "source", Provider: "caldav", RemoteID: server.URL + "/calendars/alex@example.com/calendar/"}
	query := calendar.EventQuery{WindowStart: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), WindowEnd: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}

	page, err := listCalDAVCalendarEvents(davTestContext(t), source, "user", "pass", query)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.Events[0].Summary != "Lunch on Friday?" {
		t.Fatalf("events = %+v, want only the lunch", page.Events)
	}
}
