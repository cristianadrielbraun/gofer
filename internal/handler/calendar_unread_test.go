package handler

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func unreadTestCalendar(events ...string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//Test//EN\r\nBEGIN:VEVENT\r\nDTSTAMP:20260101T000000Z\r\n" +
		strings.Join(events, "\r\nEND:VEVENT\r\nBEGIN:VEVENT\r\nDTSTAMP:20260101T000000Z\r\n") + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
}

const (
	unreadTestLunch   = "UID:lunch\r\nSUMMARY:Lunch\r\nDTSTART:20261205T100000Z\r\nDTEND:20261205T110000Z"
	unreadTestDentist = "UID:dentist\r\nSUMMARY:Dentist\r\nDTSTART:20261206T100000Z\r\nDTEND:20261206T110000Z"
)

// One event Gofer can't read used to stop its calendar from syncing. Now the
// others sync, what was saved of that one stays, and the calendar names it.
func TestCalDAVSyncKeepsEventsItCannotRead(t *testing.T) {
	for name, bad := range map[string]string{
		"ends before it starts":    unreadTestCalendar("UID:bad\r\nSUMMARY:Team call\\, weekly\r\nDTSTART:20261210T100000Z\r\nDTEND:20261210T090000Z"),
		"malformed":                unreadTestCalendar("UID:bad\r\nSUMMARY:Team call\\, wee\r\n kly\r\nDTSTART;X="),
		"unknown time zone":        unreadTestCalendar("UID:bad\r\nSUMMARY:Team call\\, weekly\r\nDTSTART;TZID=Home:20261210T100000\r\nDTEND;TZID=Home:20261210T110000"),
		"the same event twice":     unreadTestCalendar("UID:bad\r\nSUMMARY:Team call\\, weekly\r\nDTSTART:20261210T100000Z", "UID:bad\r\nSUMMARY:Again\r\nDTSTART:20261211T100000Z"),
		"the same date twice":      unreadTestCalendar("UID:bad\r\nSUMMARY:Team call\\, weekly\r\nRECURRENCE-ID:20261210T100000Z\r\nDTSTART:20261210T100000Z", "UID:bad\r\nSUMMARY:Again\r\nRECURRENCE-ID:20261210T100000Z\r\nDTSTART:20261211T100000Z"),
		"a rule that has no end":   unreadTestCalendar("UID:bad\r\nSUMMARY:Team call\\, weekly\r\nDTSTART:20261210T100000Z\r\nRRULE:FREQ=SECONDLY"),
		"first date isn't in rule": unreadTestCalendar("UID:bad\r\nSUMMARY:Team call\\, weekly\r\nDTSTART:20261210T100000Z\r\nDTEND:20261210T110000Z"),
	} {
		// The server expands series itself, or leaves that to Gofer.
		for _, expands := range []bool{true, false} {
			if expands && strings.Contains(bad, "RRULE") || !expands && strings.HasPrefix(name, "first date") {
				continue
			}
			t.Run(fmt.Sprintf("%s, server expands %t", name, expands), func(t *testing.T) {
				repaired := false
				resources := map[string]string{"/cal/bad.ics": bad, "/cal/lunch.ics": unreadTestCalendar(unreadTestLunch)}
				if !expands {
					resources["/cal/series.ics"] = unreadTestCalendar("UID:series\r\nSUMMARY:Review\r\nDTSTART:20261207T100000Z\r\nRRULE:FREQ=WEEKLY;COUNT=2")
				}
				server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					w.WriteHeader(http.StatusMultiStatus)
					fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:" xmlns:c="urn:ietf:params:xml:ns:caldav">`)
					for _, href := range slices.Sorted(maps.Keys(resources)) {
						data := resources[href]
						if strings.Contains(string(body), "calendar-multiget") {
							if !strings.Contains(string(body), href) {
								continue
							}
							if !repaired && strings.HasPrefix(name, "first date") && href == "/cal/bad.ics" {
								data = strings.Replace(data, "DTSTART:20261210T100000Z", "DTSTART:20261203T100000Z\r\nRRULE:FREQ=WEEKLY", 1)
							}
						}
						fmt.Fprintf(w, `<d:response><d:href>%s</d:href><d:propstat><d:prop><d:getetag>"1"</d:getetag><c:calendar-data>`, href)
						_ = xml.EscapeText(w, []byte(data))
						fmt.Fprint(w, `</c:calendar-data></d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>`)
					}
					fmt.Fprint(w, `</d:multistatus>`)
				}))
				defer server.Close()
				prior := davHTTPTransport
				davHTTPTransport = server.Client().Transport
				defer func() { davHTTPTransport = prior }()

				h := calendarWorkerFixture(t)
				h.calendarFetchEvents = func(_ context.Context, source storage.CalendarSource, query calendar.EventQuery) (calendar.EventPage, error) {
					source.RemoteID = server.URL + "/cal/"
					return listCalDAVCalendarEvents(davTestContext(t), source, "user", "pass", query)
				}
				start, end := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
				at := func(day int) *time.Time { at := time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC); return &at }
				href := server.URL + "/cal/bad.ics"
				if err := h.db.ReplaceCalendarEvents(t.Context(), "one", "one-source", []storage.CalendarEvent{
					{RemoteID: href, Summary: "Saved call", StartAt: at(10), EndAt: at(10)},
					{RemoteID: href + "#recurrence=1", SeriesRemoteID: href, Summary: "Saved date", StartAt: at(17), EndAt: at(17)},
					{RemoteID: server.URL + "/cal/gone.ics", Summary: "Deleted since", StartAt: at(11), EndAt: at(11)},
				}, start, end); err != nil {
					t.Fatal(err)
				}
				sync := func() (summaries string, source storage.CalendarSource) {
					t.Helper()
					sources, err := h.db.ListSelectedCalendarSources(t.Context(), "one")
					if err != nil || len(sources) != 1 {
						t.Fatal(sources, err)
					}
					if _, err := h.syncCalendarSource(t.Context(), sources[0], start, end, false, nil); err != nil {
						t.Fatal(err)
					}
					events, err := h.db.ListCalendarEvents(t.Context(), "one", start, end)
					if err != nil {
						t.Fatal(err)
					}
					var found []string
					for _, event := range events {
						found = append(found, event.Summary)
					}
					slices.Sort(found)
					if sources, err = h.db.ListSelectedCalendarSources(t.Context(), "one"); err != nil {
						t.Fatal(err)
					}
					return strings.Join(found, ", "), sources[0]
				}
				want := "Lunch, Saved call, Saved date"
				if !expands {
					want = "Lunch, Review, Review, Saved call, Saved date"
				}
				if got, source := sync(); got != want || source.SyncState != "ok" || source.SyncError != "“Team call, weekly”" {
					t.Fatalf("events %q, want %q; state %s, unread %q", got, want, source.SyncState, source.SyncError)
				}
				// Once the event is repaired, it is as any other.
				resources["/cal/bad.ics"] = unreadTestCalendar(unreadTestDentist)
				repaired = true
				want = strings.Replace("Dentist, "+want, ", Saved call, Saved date", "", 1)
				if got, source := sync(); got != want || source.SyncState != "ok" || source.SyncError != "" {
					t.Fatalf("after the repair: events %q, want %q; state %s, unread %q", got, want, source.SyncState, source.SyncError)
				}
			})
		}
	}
}

// Outlook and some other apps name time zones in their own way.
func TestCalDAVEventsInZonesOtherAppsName(t *testing.T) {
	for _, zone := range []string{"W. Europe Standard Time", "/freeassociation.sourceforge.net/Europe/Berlin", "Europe/Berlin"} {
		data := unreadTestCalendar("UID:lunch\r\nSUMMARY:Lunch\r\nDTSTART;TZID=" + zone + ":20261205T120000\r\nDTEND;TZID=" + zone + ":20261205T130000")
		events, err := parseCalDAVEvents("https://dav.example.test/cal/lunch.ics", `"1"`, data, time.UTC)
		if err != nil || len(events) != 1 || events[0].StartAt.UTC().Hour() != 11 || events[0].StartTimeZone != "Europe/Berlin" {
			t.Errorf("%s: %+v, %v", zone, events, err)
		}
		occurrences, err := expandCalDAVResource(newCalendarReadBudget(t.Context()), strings.Replace(data, "SUMMARY", "RRULE:FREQ=DAILY;COUNT=2\r\nSUMMARY", 1), "https://dav.example.test/cal/lunch.ics", `"1"`, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), time.UTC)
		if err != nil || len(occurrences) != 2 || occurrences[1].remote.StartAt.UTC().Hour() != 11 {
			t.Errorf("%s: series %+v, %v", zone, occurrences, err)
		}
	}
}

func TestJMAPCalendarKeepsEventsItCannotRead(t *testing.T) {
	collection := jmapCalendarDAVCollection("c1")
	start, end := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	events := jmapTestEvents(t,
		`{"id": "e1", "@type": "Event", "uid": "dentist@example.test", "title": "Dentist", "start": "2026-11-12T07:30:00", "timeZone": "Etc/UTC", "duration": "PT30M"}`,
		`{"id": "e2", "@type": "Event", "uid": "call@example.test", "title": "Team call", "start": "2026-11-13T07:30:00", "timeZone": "Etc/UTC", "duration": "PT30M", "recurrenceRule": {"frequency": "secondly"}}`,
		`{"id": "e3", "@type": "Event", "uid": "none@example.test", "start": "someday", "timeZone": "Etc/UTC"}`)
	page, err := jmapCalendarEventPage(t.Context(), events, collection, start, end, time.UTC)
	if err != nil || len(page.Events) != 1 || page.Events[0].Summary != "Dentist" {
		t.Fatalf("events = %+v, %v", page.Events, err)
	}
	if len(page.Unread) != 2 || page.Unread[0].RemoteID != jmapCalendarDAVResource(collection, "e2") || page.Unread[0].Name != "Team call" || page.Unread[1].Name != "e3" {
		t.Errorf("unread = %+v", page.Unread)
	}
	// Running out of time is no fault of an event.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if page, err := jmapCalendarEventPage(ctx, []jmap.CalendarEvent{events[0]}, collection, start, end, time.UTC); err == nil {
		t.Errorf("read %+v after the sync was stopped", page)
	}
}

func TestCalendarUnreadNamesAFewEvents(t *testing.T) {
	var events []calendar.UnreadEvent
	for i := range 5 {
		events = append(events, calendar.UnreadEvent{RemoteID: fmt.Sprint(i), Name: "Call\n" + strings.Repeat("é", 80*(i%2)), Err: errCalendarEventRepeats})
	}
	got := calendarUnread(storage.CalendarSource{}, events)
	if want := "“Call”, “Call " + strings.Repeat("é", 55) + "…”, “Call” (+2)"; got.Names != want || len(got.RemoteIDs) != 5 {
		t.Errorf("unread = %+v, want names %s", got, want)
	}
	if got := calendarUnread(storage.CalendarSource{}, nil); got.Names != "" || got.RemoteIDs != nil {
		t.Errorf("nothing unread = %+v", got)
	}
	for data, want := range map[string]string{"": "team call.ics", "BEGIN:VEVENT\nsummary;LANGUAGE=en:Lunch\\, Friday\n": "Lunch, Friday"} {
		if got := calDAVEventName(data, "https://dav.example.test/cal/team%20call.ics"); got != want {
			t.Errorf("name = %q, want %q", got, want)
		}
	}
}
