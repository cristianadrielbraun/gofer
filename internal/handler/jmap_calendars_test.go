package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cristianadrielbraun/gofer/internal/calendar"
	"github.com/cristianadrielbraun/gofer/internal/config"
	"github.com/cristianadrielbraun/gofer/internal/mail"
	"github.com/cristianadrielbraun/gofer/internal/mail/jmap"
	"github.com/cristianadrielbraun/gofer/internal/models"
	"github.com/cristianadrielbraun/gofer/internal/storage"
)

func jmapTestEvents(t *testing.T, raw ...string) []jmap.CalendarEvent {
	t.Helper()
	events := make([]jmap.CalendarEvent, 0, len(raw))
	for _, item := range raw {
		var event jmap.CalendarEvent
		if err := json.Unmarshal([]byte(item), &event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return events
}

// jmapTestSeries is a weekly meeting with one occurrence cancelled and one
// moved, ending on the Monday 30 November occurrence itself.
const jmapTestSeries = `{"id": "s1", "@type": "Event", "uid": "planning@example.test", "title": "Planning",
  "start": "2026-10-26T09:00:00", "timeZone": "Europe/Prague", "duration": "PT1H",
  "recurrenceRule": {"frequency": "weekly", "byDay": [{"day": "mo"}], "until": "2026-11-30T09:00:00"},
  "alerts": {"a": {"@type": "Alert", "trigger": {"@type": "OffsetTrigger", "offset": "-PT10M"}}},
  "recurrenceOverrides": {
    "2026-11-02T09:00:00": {"excluded": true},
    "2026-11-09T09:00:00": {"start": "2026-11-09T11:00:00", "title": "Planning (moved)"}
  }}`

func TestJMAPCalendarEventPageExpandsSeries(t *testing.T) {
	events := jmapTestEvents(t, jmapTestSeries,
		`{"id": "e1", "@type": "Event", "uid": "dentist@example.test", "title": "Dentist", "start": "2026-11-12T07:30:00", "timeZone": "Etc/UTC", "duration": "PT30M"}`,
		`{"id": "e2", "@type": "Event", "uid": "later@example.test", "title": "Next year", "start": "2027-02-01T07:30:00", "timeZone": "Etc/UTC", "duration": "PT30M"}`,
		`{"id": "d1", "@type": "Event", "uid": "trip@example.test", "title": "Trip", "start": "2026-11-20T00:00:00", "showWithoutTime": true, "duration": "P3D"}`)
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	collection := jmapCalendarDAVCollection("c1")
	page, err := jmapCalendarEventPage(t.Context(), events, collection, start, end, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]calendar.RemoteEvent)
	var ids []string
	for _, event := range page.Events {
		byID[event.RemoteID] = event
		ids = append(ids, event.RemoteID)
	}
	slices.Sort(ids)
	series := jmapCalendarDAVResource(collection, "s1")
	key := func(at string) string { return series + "#recurrence=" + url.QueryEscape(at) }
	want := []string{collection + "d1.ics", collection + "e1.ics", key("2026-10-26T08:00:00Z"), key("2026-11-09T08:00:00Z"), key("2026-11-16T08:00:00Z"), key("2026-11-23T08:00:00Z"), key("2026-11-30T08:00:00Z")}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("events = %v\nwant %v", ids, want)
	}
	moved := byID[key("2026-11-09T08:00:00Z")]
	if moved.Summary != "Planning (moved)" || moved.StartAt.Format(time.RFC3339) != "2026-11-09T10:00:00Z" || moved.EndAt.Format(time.RFC3339) != "2026-11-09T11:00:00Z" || moved.SeriesRemoteID != series {
		t.Errorf("moved occurrence = %+v", moved)
	}
	first := byID[key("2026-10-26T08:00:00Z")]
	if first.Summary != "Planning" || first.StartTimeZone != "Europe/Prague" || first.ReminderMinutes == nil || *first.ReminderMinutes != 10 || first.SeriesRemoteID != series {
		t.Errorf("first occurrence = %+v", first)
	}
	// After the change from summer time the meeting is still at 9:00 there.
	if later := byID[key("2026-11-16T08:00:00Z")]; later.StartAt.Format(time.RFC3339) != "2026-11-16T08:00:00Z" {
		t.Errorf("occurrence after the clock change = %+v", later)
	}
	if trip := byID[collection+"d1.ics"]; !trip.AllDay || trip.StartDate != "2026-11-20" || trip.EndDate != "2026-11-23" {
		t.Errorf("all-day event = %+v", trip)
	}
	if first.ETag == "" || first.ETag != moved.ETag || first.ETag == byID[collection+"e1.ics"].ETag {
		t.Errorf("etags = %q %q %q", first.ETag, moved.ETag, byID[collection+"e1.ics"].ETag)
	}

	// A window that starts during an occurrence still holds it.
	page, err = jmapCalendarEventPage(t.Context(), events, collection, time.Date(2026, 11, 16, 8, 30, 0, 0, time.UTC), time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC), time.UTC)
	if err != nil || len(page.Events) != 1 || page.Events[0].RemoteID != key("2026-11-16T08:00:00Z") {
		t.Fatalf("partial window = %+v, %v", page.Events, err)
	}
}

func TestJMAPCalendarEventPageExpandsAllDaySeries(t *testing.T) {
	events := jmapTestEvents(t, `{"id": "b1", "@type": "Event", "uid": "bins@example.test", "title": "Bins out", "start": "2026-11-03T00:00:00", "showWithoutTime": true,
	  "recurrenceRule": {"frequency": "weekly", "count": 3}}`)
	page, err := jmapCalendarEventPage(t.Context(), events, jmapCalendarDAVCollection("c1"), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var dates []string
	for _, event := range page.Events {
		if !event.AllDay || event.SeriesRemoteID != jmapCalendarDAVResource(jmapCalendarDAVCollection("c1"), "b1") {
			t.Errorf("occurrence = %+v", event)
		}
		dates = append(dates, event.StartDate+"/"+event.EndDate)
	}
	slices.Sort(dates)
	if !slices.Equal(dates, []string{"2026-11-03/2026-11-04", "2026-11-10/2026-11-11", "2026-11-17/2026-11-18"}) {
		t.Errorf("dates = %v", dates)
	}
}

func TestJMAPCalendarSourcesKeepRightsAndDefault(t *testing.T) {
	sources := jmapCalendarSources("owner", "acc", []jmap.Calendar{
		{ID: "c1", Name: "Shared", MyRights: jmap.CalendarRights{MayReadItems: true}},
		{ID: "c2", Name: "Home", IsDefault: true, TimeZone: "Europe/Prague", MyRights: jmap.CalendarRights{MayReadItems: true, MayWriteAll: true}},
		{ID: "c3", Name: "Busy only", MyRights: jmap.CalendarRights{MayReadFreeBusy: true}},
	})
	if len(sources) != 2 || sources[0].AccessRole != "reader" || sources[0].IsSelected || sources[1].AccessRole != "writer" || !sources[1].IsPrimary || !sources[1].IsSelected || sources[1].Provider != "jmap" || sources[1].TimeZone != "Europe/Prague" {
		t.Fatalf("sources = %+v", sources)
	}
	if !calendarSourceWritable(sources[1]) || calendarSourceWritable(sources[0]) {
		t.Error("only the calendar the user may write to is writable")
	}
}

// jmapCalendarsTestServer serves a JMAP account with two calendars to any
// username with the password; events are JSON keyed by id, all in calendar
// "c1", and state is the account's event state. Calendar/set adds calendars,
// named in created, and changes their colors, kept in colors, as
// colorAnswer says: "" keeps the color, "ignore" keeps the old one, or a
// SetError type refuses it.
type jmapCalendarsTestServer struct {
	password    string
	mu          sync.Mutex
	state       string
	events      map[string]string
	created     []string
	colors      map[string]string
	colorAnswer string
	// failingShared lists a mailbox shared with the login as account a2,
	// whose every call fails.
	failingShared bool
}

func (f *jmapCalendarsTestServer) set(state string, events map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state, f.events = state, events
}

func (f *jmapCalendarsTestServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pass, ok := r.BasicAuth(); !ok || pass != f.password {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/.well-known/jmap" {
			accounts := `"a1": {"name": "lena"}`
			if f.failingShared {
				accounts += `, "a2": {"name": "team@example.test", "accountCapabilities": {"urn:ietf:params:jmap:calendars": {}}}`
			}
			_, _ = w.Write([]byte(`{"capabilities": {"urn:ietf:params:jmap:core": {}, "urn:ietf:params:jmap:mail": {}, "urn:ietf:params:jmap:calendars": {}},
			  "accounts": {` + accounts + `}, "primaryAccounts": {"urn:ietf:params:jmap:mail": "a1", "urn:ietf:params:jmap:calendars": "a1"},
			  "apiUrl": "http://` + r.Host + `/api/", "state": "s"}`))
			return
		}
		var request struct {
			MethodCalls [][]json.RawMessage `json:"methodCalls"`
		}
		_ = json.NewDecoder(r.Body).Decode(&request)
		var first struct {
			AccountID string `json:"accountId"`
		}
		if len(request.MethodCalls) > 0 {
			_ = json.Unmarshal(request.MethodCalls[0][1], &first)
		}
		if first.AccountID == "a2" {
			_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": []any{[]any{"error", map[string]any{"type": "serverFail"}, "0"}}, "sessionState": "s"})
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		responses := []any{}
		for _, call := range request.MethodCalls {
			var name, callID string
			_ = json.Unmarshal(call[0], &name)
			_ = json.Unmarshal(call[2], &callID)
			responses = append(responses, []any{name, f.answer(name, call[1]), callID})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"methodResponses": responses, "sessionState": "s"})
	})
}

// answer is the fake's answer to one method call.
func (f *jmapCalendarsTestServer) answer(name string, raw json.RawMessage) any {
	var args struct {
		IDs    []string                  `json:"ids"`
		Filter map[string]string         `json:"filter"`
		Create map[string]map[string]any `json:"create"`
		Update map[string]map[string]any `json:"update"`
	}
	_ = json.Unmarshal(raw, &args)
	var answer any
	switch name {
	case "Calendar/get":
		list := []any{
			map[string]any{"id": "c1", "name": "Personal", "isDefault": true, "timeZone": "Europe/Prague", "color": f.colors["c1"], "myRights": map[string]bool{"mayReadItems": true, "mayWriteAll": true}},
			map[string]any{"id": "c2", "name": "Holidays", "color": f.colors["c2"], "myRights": map[string]bool{"mayReadItems": true}},
		}
		for i, name := range f.created {
			list = append(list, map[string]any{"id": fmt.Sprintf("new%d", i), "name": name, "myRights": map[string]bool{"mayReadItems": true, "mayWriteAll": true}})
		}
		answer = map[string]any{"accountId": "a1", "state": "c", "list": list}
	case "Calendar/set":
		created := map[string]any{}
		for key, calendar := range args.Create {
			created[key] = map[string]string{"id": fmt.Sprintf("new%d", len(f.created))}
			f.created = append(f.created, fmt.Sprint(calendar["name"]))
		}
		updated, notUpdated := map[string]any{}, map[string]any{}
		for id, patch := range args.Update {
			color, ok := patch["color"].(string)
			switch {
			case !ok || f.colorAnswer == "ignore":
				updated[id] = nil
			case f.colorAnswer != "":
				notUpdated[id] = map[string]string{"type": f.colorAnswer}
			default:
				if f.colors == nil {
					f.colors = map[string]string{}
				}
				f.colors[id] = strings.ToUpper(color)
				updated[id] = nil
			}
		}
		answer = map[string]any{"accountId": "a1", "created": created, "updated": updated, "notUpdated": notUpdated}
	case "CalendarEvent/get":
		list := []json.RawMessage{}
		for _, id := range args.IDs {
			if event, ok := f.events[id]; ok {
				list = append(list, json.RawMessage(event))
			}
		}
		answer = map[string]any{"accountId": "a1", "state": f.state, "list": list, "notFound": []string{}}
	case "CalendarEvent/query":
		ids := []string{}
		if args.Filter["inCalendar"] == "c1" {
			for id := range f.events {
				ids = append(ids, id)
			}
			slices.Sort(ids)
		}
		answer = map[string]any{"accountId": "a1", "ids": ids, "position": 0, "total": len(ids)}
	}
	return answer
}

func TestJMAPCalendarDiscoveryAndSyncForTheSharedStore(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	fake := &jmapCalendarsTestServer{password: "saved-secret"}
	fake.set("s1", map[string]string{"s1": jmapTestSeries,
		"e1": `{"id": "e1", "@type": "Event", "uid": "dentist@example.test", "title": "Dentist", "start": "2026-11-12T07:30:00", "timeZone": "Etc/UTC", "duration": "PT30M"}`})
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	address, _ := url.Parse(server.URL)
	host := address.Hostname()
	port, _ := strconv.Atoi(address.Port())
	if err := db.AddPlaintextTransportException(t.Context(), "http", host, port, "administrator"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPrivateTargetException(t.Context(), "http", host, port, "administrator"); err != nil {
		t.Fatal(err)
	}
	account, err := h.accountStore.CreateAccount(t.Context(), "owner", &models.CreateAccountRequest{
		Provider: "jmap", EmailAddress: "lena@example.test", DisplayName: "Lena",
		JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "lena@example.test", Password: "saved-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Calendars the account had over CalDAV give way to the JMAP ones.
	if err := db.ReplaceCalendarSources(t.Context(), "owner", account.ID, storage.CalendarSourceProviderCalDAV, []storage.CalendarSource{{RemoteID: "https://dav.example.test/cal/", Name: "Old", IsPrimary: true, IsSelected: true}}); err != nil {
		t.Fatal(err)
	}

	form := url.Values{"calendar_protocol": {"jmap"}}
	req := httptest.NewRequest(http.MethodPost, "/api/accounts/"+account.ID+"/calendar/discover", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", account.ID)
	rec := httptest.NewRecorder()
	h.handleDiscoverAccountCalendars(rec, ownerRequest(req))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Discovered 2 JMAP calendars.") {
		t.Fatalf("discovery = %d %s", rec.Code, rec.Body.String())
	}
	sources, err := db.ListCalendarSourcesForAccount(t.Context(), "owner", account.ID)
	if err != nil || len(sources) != 2 {
		t.Fatalf("sources = %+v, %v", sources, err)
	}
	for _, source := range sources {
		if source.Provider != "jmap" || source.IsSelected != (source.RemoteID == jmapCalendarDAVCollection("c1")) {
			t.Fatalf("source = %+v", source)
		}
	}

	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	count, err := h.syncCalendarScopedWindow(t.Context(), "owner", start, end, "", account.ID)
	if err != nil || count != 6 {
		t.Fatalf("sync = %d, %v", count, err)
	}
	events, err := db.ListCalendarEvents(t.Context(), "owner", start, end)
	if err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, event := range events {
		titles = append(titles, event.Summary)
	}
	slices.Sort(titles)
	if !slices.Equal(titles, []string{"Dentist", "Planning", "Planning", "Planning", "Planning", "Planning (moved)"}) {
		t.Fatalf("titles = %v", titles)
	}

	// The quick check asks the account's event state.
	credentials := map[string]calendarCredentials{}
	selected := sources[0]
	if selected.RemoteID != jmapCalendarDAVCollection("c1") {
		selected = sources[1]
	}
	if tag := h.calendarSourceChangeTag(t.Context(), selected, credentials); tag != "jmap:s1" {
		t.Fatalf("change tag = %q", tag)
	}
	changed, err := h.calendarSourceChanged(t.Context(), selected, calendarChangeMark{tag: "jmap:s1", since: time.Now()}, credentials)
	if err != nil || changed {
		t.Fatalf("unchanged calendar = %v, %v", changed, err)
	}
	fake.set("s2", map[string]string{"e1": `{"id": "e1", "@type": "Event", "uid": "dentist@example.test", "title": "Dentist", "start": "2026-11-12T07:30:00", "timeZone": "Etc/UTC", "duration": "PT30M"}`})
	if changed, err := h.calendarSourceChanged(t.Context(), selected, calendarChangeMark{tag: "jmap:s1", since: time.Now()}, map[string]calendarCredentials{}); err != nil || !changed {
		t.Fatalf("changed calendar = %v, %v", changed, err)
	}
	if _, err := h.syncCalendarScopedWindow(t.Context(), "owner", start, end, "", account.ID); err != nil {
		t.Fatal(err)
	}
	if events, _ := db.ListCalendarEvents(t.Context(), "owner", start, end); len(events) != 1 || events[0].Summary != "Dentist" {
		t.Fatalf("events after the series was deleted = %+v", events)
	}
}

// TestJMAPCalendarLiveExpansion saves a series on a real server and reads
// it back as Gofer's sync does; it skips unless GOFER_JMAP_TEST_URL, _USER
// and _PASSWORD are set.
func TestJMAPCalendarLiveExpansion(t *testing.T) {
	sessionURL, user, password := os.Getenv("GOFER_JMAP_TEST_URL"), os.Getenv("GOFER_JMAP_TEST_USER"), os.Getenv("GOFER_JMAP_TEST_PASSWORD")
	if sessionURL == "" || user == "" || password == "" {
		t.Skip("GOFER_JMAP_TEST_URL, GOFER_JMAP_TEST_USER and GOFER_JMAP_TEST_PASSWORD not set")
	}
	ctx := context.Background()
	cfg := &models.AccountConfig{Provider: "jmap", JMAPSessionURL: sessionURL, Username: user, JMAPAllowPlaintext: true, JMAPAllowPrivate: true}
	calendars, _, err := mail.JMAPCalendars(ctx, cfg, password)
	if err != nil || len(calendars) == 0 {
		t.Fatalf("calendars = %+v, %v", calendars, err)
	}
	sources := jmapCalendarSources("owner", "acc", calendars)
	var source storage.CalendarSource
	for _, candidate := range sources {
		if candidate.IsPrimary {
			source = candidate
		}
	}
	uid := "gofer-live-expansion-" + time.Now().UTC().Format("20060102T150405") + "@example.test"
	ics := strings.Join([]string{
		"BEGIN:VCALENDAR", "VERSION:2.0", "PRODID:-//Gofer//test//EN",
		"BEGIN:VEVENT", "UID:" + uid, "DTSTAMP:20261024T100000Z",
		"DTSTART;TZID=Europe/Prague:20261026T090000", "DTEND;TZID=Europe/Prague:20261026T100000",
		"RRULE:FREQ=WEEKLY;BYDAY=MO;UNTIL=20261130T080000Z", "EXDATE;TZID=Europe/Prague:20261102T090000",
		"SUMMARY:Live expansion", "END:VEVENT",
		"BEGIN:VEVENT", "UID:" + uid, "DTSTAMP:20261024T100000Z",
		"RECURRENCE-ID;TZID=Europe/Prague:20261109T090000",
		"DTSTART;TZID=Europe/Prague:20261109T110000", "DTEND;TZID=Europe/Prague:20261109T120000",
		"SUMMARY:Live expansion (moved)", "END:VEVENT",
		"END:VCALENDAR", "",
	}, "\r\n")
	parsed, err := mail.JMAPEventsFromICS(ctx, cfg, password, []byte(ics))
	if err != nil || len(parsed) != 1 {
		t.Fatalf("parse = %+v, %v", parsed, err)
	}
	created, err := mail.CreateJMAPCalendarEvent(ctx, cfg, password, jmapLiveCalendarID(t, source), parsed[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mail.DeleteJMAPCalendarEvent(ctx, cfg, password, created) })

	page, err := listJMAPCalendarEvents(ctx, source, cfg, password, calendar.EventQuery{WindowStart: time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC), WindowEnd: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, event := range page.Events {
		if event.SeriesRemoteID == jmapCalendarDAVResource(source.RemoteID, created) {
			got = append(got, event.StartAt.UTC().Format(time.RFC3339)+" "+event.Summary)
		}
	}
	slices.Sort(got)
	// Stalwart's own expansion lists the moved occurrence twice and leaves
	// out the last; Gofer's has each once.
	want := []string{
		"2026-10-26T08:00:00Z Live expansion",
		"2026-11-09T10:00:00Z Live expansion (moved)",
		"2026-11-16T08:00:00Z Live expansion",
		"2026-11-23T08:00:00Z Live expansion",
		"2026-11-30T08:00:00Z Live expansion",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("occurrences =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A JMAP account's Calendar sync makes a calendar with Calendar/set, then
// lists it selected beside the others.
func TestJMAPCalendarCreateForTheSharedStore(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	fake := &jmapCalendarsTestServer{password: "saved-secret"}
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	address, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(address.Port())
	if err := db.AddPlaintextTransportException(t.Context(), "http", address.Hostname(), port, "administrator"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPrivateTargetException(t.Context(), "http", address.Hostname(), port, "administrator"); err != nil {
		t.Fatal(err)
	}
	account, err := h.accountStore.CreateAccount(t.Context(), "owner", &models.CreateAccountRequest{
		Provider: "jmap", EmailAddress: "lena@example.test", DisplayName: "Lena",
		JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "lena@example.test", Password: "saved-secret",
	})
	if err != nil {
		t.Fatal(err)
	}

	form := url.Values{"calendar_protocol": {"jmap"}, "create_name": {"Book club"}}
	req := httptest.NewRequest(http.MethodPost, "/api/accounts/"+account.ID+"/calendar/discover", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("id", account.ID)
	rec := httptest.NewRecorder()
	h.handleDiscoverAccountCalendars(rec, ownerRequest(req))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Created the calendar &#34;Book club&#34;") || !strings.Contains(rec.Body.String(), "data-calendar-create-form") {
		t.Fatalf("create = %d %s", rec.Code, rec.Body.String())
	}
	if !slices.Equal(fake.created, []string{"Book club"}) {
		t.Fatalf("created = %v", fake.created)
	}
	sources, err := db.ListCalendarSourcesForAccount(t.Context(), "owner", account.ID)
	if err != nil || len(sources) != 3 {
		t.Fatalf("sources = %+v, %v", sources, err)
	}
	for _, source := range sources {
		want := source.RemoteID == jmapCalendarDAVCollection("c1") || source.RemoteID == jmapCalendarDAVCollection("new0")
		if source.IsSelected != want {
			t.Fatalf("source %s selected = %v", source.Name, source.IsSelected)
		}
	}
}

// A shared account whose calendars can't be listed keeps its stored
// calendars, ticked as they were, through discovery and the background list
// refresh, instead of losing them as if they were removed on the server.
func TestJMAPCalendarListKeepsAFailingSharedAccount(t *testing.T) {
	h, db := newAccountOwnershipTestHandler(t)
	fake := &jmapCalendarsTestServer{password: "saved-secret", failingShared: true}
	fake.set("s1", map[string]string{})
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	address, _ := url.Parse(server.URL)
	port, _ := strconv.Atoi(address.Port())
	if err := db.AddPlaintextTransportException(t.Context(), "http", address.Hostname(), port, "administrator"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddPrivateTargetException(t.Context(), "http", address.Hostname(), port, "administrator"); err != nil {
		t.Fatal(err)
	}
	account, err := h.accountStore.CreateAccount(t.Context(), "owner", &models.CreateAccountRequest{
		Provider: "jmap", EmailAddress: "lena@example.test", DisplayName: "Lena",
		JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "lena@example.test", Password: "saved-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	team := jmapCalendarDAVCollection("a2:rota")
	if err := db.ReplaceCalendarSources(t.Context(), "owner", account.ID, storage.CalendarSourceProviderJMAP, []storage.CalendarSource{
		{RemoteID: jmapCalendarDAVCollection("c1"), Name: "Lena", IsPrimary: true, IsSelected: true},
		{RemoteID: team, Name: "Team rota", IsSelected: true},
	}); err != nil {
		t.Fatal(err)
	}
	teamKept := func(step string) {
		t.Helper()
		sources, err := db.ListCalendarSourcesForAccount(t.Context(), "owner", account.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, source := range sources {
			if source.RemoteID == team {
				if !source.IsSelected {
					t.Fatalf("after %s the shared calendar is no longer ticked", step)
				}
				return
			}
		}
		t.Fatalf("after %s the shared calendar is gone: %+v", step, sources)
	}

	if _, err := h.discoverJMAPCalendarSources(t.Context(), "owner", account.ID, nil); err != nil {
		t.Fatalf("discovery: %v", err)
	}
	teamKept("discovery")
	if err := h.refreshCalendarList(t.Context(), storage.CalendarSource{UserID: "owner", AccountID: account.ID, Provider: storage.CalendarSourceProviderJMAP}, map[string]calendarCredentials{}); err != nil {
		t.Fatalf("list refresh: %v", err)
	}
	teamKept("the list refresh")
}

// The same for a per-user account, whose list is read again in the
// background through calendar discovery.
func TestUserJMAPCalendarListKeepsAFailingSharedAccount(t *testing.T) {
	fake := &jmapCalendarsTestServer{password: "synthetic", failingShared: true}
	fake.set("s1", map[string]string{})
	f := newUserContactPushFixture(t, "jmap", fake.handler())
	account := f.accounts["alice"]
	team := jmapCalendarDAVCollection("a2:rota")
	sources := func() map[string]calendarChoice {
		var out map[string]calendarChoice
		if err := f.h.userAccounts.WithAccountForUser(t.Context(), "alice", account.ID, func(_ *config.AccountStore, db *storage.DB) error {
			list, err := db.ListCalendarSourcesForAccount(t.Context(), "alice", account.ID)
			out = calendarChoices(list)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := f.h.userAccounts.WithAccountForUser(t.Context(), "alice", account.ID, func(_ *config.AccountStore, db *storage.DB) error {
		return db.ReplaceCalendarSources(t.Context(), "alice", account.ID, storage.CalendarSourceProviderJMAP, []storage.CalendarSource{
			{RemoteID: jmapCalendarDAVCollection("c1"), Name: "Lena", IsPrimary: true, IsSelected: true},
			{RemoteID: team, Name: "Team rota", IsSelected: true},
		})
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.h.runUserCalendarDiscovery(t.Context(), "alice", account.ID, nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if choice, ok := sources()[team]; !ok || !choice.selected {
		t.Fatalf("after the background read the shared calendar is %+v (kept %v), want kept and ticked: %+v", choice, ok, sources())
	}
}

// A shared account whose events can't be read leaves the login's own
// calendar changes seen.
func TestJMAPCalendarStateWhenASharedAccountFails(t *testing.T) {
	fake := &jmapCalendarsTestServer{password: "secret", failingShared: true}
	fake.set("s1", map[string]string{})
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	cfg := &models.AccountConfig{Provider: "jmap", JMAPSessionURL: server.URL + "/.well-known/jmap", Username: "lena@example.test", JMAPAllowPlaintext: true, JMAPAllowPrivate: true}

	before, err := mail.JMAPCalendarState(t.Context(), cfg, "secret")
	if err != nil {
		t.Fatalf("JMAPCalendarState() error = %v", err)
	}
	if again, err := mail.JMAPCalendarState(t.Context(), cfg, "secret"); err != nil || again != before {
		t.Fatalf("unchanged state = %q (was %q), %v", again, before, err)
	}
	fake.set("s2", map[string]string{})
	if after, err := mail.JMAPCalendarState(t.Context(), cfg, "secret"); err != nil || after == before {
		t.Fatalf("state after the login's own change = %q (was %q), %v", after, before, err)
	}
}
